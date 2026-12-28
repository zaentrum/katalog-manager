package automation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/querylimit"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// KeyHeader is the header a call's key is sent in.
const KeyHeader = "Idempotency-Key"

// The codes a refusal of the gate carries.
const (
	CodeRefused      = "refused"
	CodeUnavailable  = "unavailable"
	CodeKeyUsed      = "key-used"
	CodeKeyRunning   = "key-running"
	CodeKeyBrokenOff = "key-broken-off"
)

const (
	// keyKept is how long a key and its first answer are kept.
	keyKept = 7 * 24 * time.Hour
	// keyBeat is how often the call that runs says so, keyStale how long
	// without a word it is taken for one that broke off.
	keyBeat  = 10 * time.Second
	keyStale = time.Minute
	// keyKeep is how long writing a key or its answer down may take.
	keyKeep = 30 * time.Second
)

// Gate stands before the service's sign-in: it takes an automation's pass in
// its place, and keeps the key of a call of a command that declares one.
type Gate struct {
	commands    *Commands
	keys        *Keys
	store       *store.Store
	policy      auth.Policy
	now         func() time.Time
	beat, stale time.Duration
}

// New is the gate of a service that declares descriptor, checking passes
// against the keys of portal, portal-api's address inside the platform.
func New(descriptor []byte, portal string, st *store.Store, pol auth.Policy) (*Gate, error) {
	commands, err := Load(descriptor)
	if err != nil {
		return nil, err
	}
	for name, why := range commands.Refused {
		log.Printf("automation: %s %s says automation and stays closed: %s", commands.service, name, why)
	}
	return &Gate{commands: commands, keys: NewKeys(portal), store: st, policy: pol, now: time.Now,
		beat: keyBeat, stale: keyStale}, nil
}

// Authenticate is authn, the sign-in of the service's routes, with the gate
// about it: a request that carries a pass is checked as a pass and as nothing
// else, and every other one signs in as before.
func (g *Gate) Authenticate(authn func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		person := authn(g.personKey(next))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if carriesPass(r) {
				g.automation(w, r, next)
				return
			}
			person.ServeHTTP(w, r)
		})
	}
}

// personKey keeps the key of a person's call where they send one with a
// command that declares a key. A call without a key, and every other request,
// goes on as it came.
func (g *Gate) personKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent := r.Header.Values(KeyHeader)
		p, _ := auth.PrincipalFrom(r.Context())
		if len(sent) == 0 || r.Method != http.MethodPost || !g.policy.IsAdmin(p) ||
			!(slices.Contains(endpoints, r.URL.Path) || slices.Contains(graphqlAliases, r.URL.Path)) {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, querylimit.Default.Body+1))
		rest := r.Body
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), rest), rest}
		// The document as the endpoint reads it (querylimit).
		var params struct {
			Query string `json:"query"`
		}
		if err != nil || int64(len(body)) > querylimit.Default.Body ||
			json.NewDecoder(bytes.NewReader(body)).Decode(&params) != nil {
			next.ServeHTTP(w, r)
			return
		}
		command, keyed := g.commands.keyedCall(r.Method, r.URL.Path, params.Query)
		if !keyed {
			next.ServeHTTP(w, r)
			return
		}
		key := sent[0]
		if len(sent) != 1 || key == "" || len(key) > 700 || strings.ContainsFunc(key, func(c rune) bool {
			return c > unicode.MaxASCII || !unicode.IsPrint(c)
		}) {
			refuse(w, http.StatusBadRequest, CodeRefused, "one "+KeyHeader+" of at most 700 printable characters")
			return
		}
		who := p.Subject
		if who == "" {
			who = "client " + p.Client
		}
		command = g.commands.service + " " + command
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		g.once(w, r, next, store.CommandKey{Caller: "person:" + who, Key: key,
			Request: requestHash(r.Method, r.RequestURI, body), Command: command, By: who},
			"key: "+command+" by "+strconv.Quote(who))
	})
}

// once carries out a call that changes something at most once for its key,
// and answers every further call of the key with what became of the first.
// said names the call in the log.
func (g *Gate) once(w http.ResponseWriter, r *http.Request, next http.Handler, k store.CommandKey, said string) {
	say := func(outcome string) { log.Printf("%s: %s", said, outcome) }
	unkept := func(err error) {
		log.Printf("catalog: the key of a call can't be kept: %v", err)
		say("nothing done, its key can't be kept")
		refuse(w, http.StatusServiceUnavailable, CodeUnavailable, "nothing was done: the call's key can't be kept")
	}
	if ok, err := g.store.CommandKeysReady(r.Context()); err != nil || !ok {
		if err == nil {
			err = errors.New("migration db/migrations/081_command_keys.sql is not in place")
		}
		unkept(err)
		return
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		unkept(err)
		return
	}
	holder := hex.EncodeToString(id)
	// Not the request's context: a caller that goes away while the key is
	// written would leave a key nobody carries out.
	ctx := context.WithoutCancel(r.Context())
	claiming, claimed := context.WithTimeout(ctx, keyKeep)
	state, first, err := g.store.ClaimCommandKey(claiming, k, holder, g.stale, keyKept)
	claimed()
	if err != nil {
		unkept(err)
		return
	}
	switch state {
	case store.KeyTaken:
	case store.KeyAnswered:
		say("answered with the first call's answer")
		if first.Type != "" {
			w.Header().Set("Content-Type", first.Type)
		}
		w.WriteHeader(first.Status)
		_, _ = w.Write(first.Body)
		return
	case store.KeyRunning:
		say("the first call with this key still runs")
		refuse(w, http.StatusConflict, CodeKeyRunning, "the first call with this key still runs")
		return
	case store.KeyUsed:
		say("refused, the key is another request's")
		refuse(w, http.StatusConflict, CodeKeyUsed, "this key is another request's")
		return
	default:
		// Never carried out again. A server's error, so that a caller takes
		// it for what it is: not known, never for nothing done.
		say("the first call with this key broke off, what it did is not known; not carried out again")
		refuse(w, http.StatusInternalServerError, CodeKeyBrokenOff,
			"the first call with this key broke off: what it did is not known, and it is not carried out again")
		return
	}

	// The call is carried out to its end whether or not its caller waits, so
	// that the answer that is kept is the whole call's.
	beating, stop := context.WithCancel(ctx)
	beaten := make(chan struct{})
	go func() {
		defer close(beaten)
		t := time.NewTicker(g.beat)
		defer t.Stop()
		for {
			select {
			case <-beating.Done():
				return
			case <-t.C:
				if err := g.store.BeatCommandKey(beating, k, holder); err != nil && beating.Err() == nil {
					log.Printf("catalog: a running call's key: %v", err)
				}
			}
		}
	}()
	answered := false
	defer func() {
		stop()
		<-beaten
		if answered {
			return
		}
		// It ended without an answer: what it did is not known.
		say("broke off, what it did is not known")
		short, cancel := context.WithTimeout(ctx, keyKeep)
		defer cancel()
		if err := g.store.BreakCommandKey(short, k, holder); err != nil {
			log.Printf("catalog: a call that broke off: %v", err)
		}
	}()
	rec := &recorder{header: http.Header{}}
	run, report := querylimit.Watched(ctx)
	report.Bare = k.Caller == callerAutomation
	if !carriedOut(next, rec, r.WithContext(run)) || report.BrokeOff {
		// Said so now, as at every further call of the key: nothing says it
		// failed with nothing done, and it is not made again.
		logFailed(said, report.Errors)
		refuse(w, http.StatusInternalServerError, CodeKeyBrokenOff,
			"the call broke off: what it did is not known, and it is not carried out again")
		return
	}
	logFailed(said, report.Withheld)
	answered = true

	short, cancel := context.WithTimeout(ctx, keyKeep)
	defer cancel()
	a := store.CommandAnswer{Status: rec.code(), Type: rec.header.Get("Content-Type"), Body: rec.body.Bytes()}
	if err := g.store.AnswerCommandKey(short, k, holder, a); err != nil {
		// The caller is told the truth; a further call of the key is told that
		// what this one did is not known.
		log.Printf("catalog: the answer of a call can't be kept: %v", err)
		say("answered, the answer can't be kept")
	} else {
		say("carried out, answered " + strconv.Itoa(a.Status))
	}
	for name, v := range rec.header {
		w.Header()[name] = v
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// logFailed writes what a call failed with to the log, named as said names it.
func logFailed(said string, messages []string) {
	for _, m := range messages {
		log.Printf("%s: it failed: %q", said, m)
	}
}

// carriedOut makes the call and reports whether it came to an end: a panic
// ends it, and is logged.
func carriedOut(next http.Handler, w http.ResponseWriter, r *http.Request) (ended bool) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("automation: a call panicked: %v\n%s", v, debug.Stack())
		}
	}()
	next.ServeHTTP(w, r)
	return true
}

// recorder keeps an answer until it is written down.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(b)
}

func (r *recorder) code() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

// refuse answers a refusal as a route and a GraphQL operation both are read:
// its sentence at error, and as a GraphQL error with its code.
func refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": message, "code": code,
		"errors": []any{map[string]any{"message": message, "extensions": map[string]any{"code": code}}},
	})
}
