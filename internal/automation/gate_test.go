package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// signedIn stands for the service's sign-in: admin and admin2 are two
// administrators, user is nobody's administrator.
func signedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p *auth.Principal
		switch r.Header.Get("Authorization") {
		case "Bearer admin":
			p = &auth.Principal{Subject: "person-1", Unrestricted: true}
		case "Bearer admin2":
			p = &auth.Principal{Subject: "person-2", Unrestricted: true}
		case "Bearer user":
			p = &auth.Principal{Subject: "person-3"}
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

// gated is a gate before a handler of the test's own.
type gated struct {
	t    testing.TB
	gate *Gate
	h    http.Handler
	// ran counts the times the work was carried out; work is what it does.
	ran  atomic.Int32
	work func(w http.ResponseWriter, r *http.Request)
}

func newGated(t testing.TB, st *store.Store) *gated {
	t.Helper()
	// No pass is checked in these tests: there is no portal-api to ask.
	g, err := New(capability.Descriptor(), "http://127.0.0.1:1", st, auth.Policy{AdminRole: "zaentrum-admin"})
	if err != nil {
		t.Fatal(err)
	}
	in := &gated{t: t, gate: g}
	in.h = g.Authenticate(signedIn)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := in.ran.Add(1)
		if in.work != nil {
			in.work(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"done":`+string(rune('0'+n%10))+`}}`)
	}))
	return in
}

func setUp(t *testing.T) (*gated, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	return newGated(t, st), st
}

// bodyOf is the body zae sends for a command that declares a key: its document
// and the variables.
func (in *gated) bodyOf(command, variables string) string {
	for _, c := range in.gate.commands.keyed {
		if c.name != command {
			continue
		}
		doc, err := json.Marshal(c.document)
		if err != nil {
			in.t.Fatal(err)
		}
		return `{"query":` + string(doc) + `,"variables":` + variables + `}`
	}
	in.t.Fatalf("%q keeps no key", command)
	return ""
}

type answer struct {
	code       int
	ctype      string
	body, what string
}

func (in *gated) serve(method, uri, body string, headers ...string) answer {
	r := httptest.NewRequest(method, uri, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	in.h.ServeHTTP(w, r)
	var said struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &said)
	return answer{w.Code, w.Header().Get("Content-Type"), w.Body.String(), said.Code}
}

// call is an administrator's call of command with a key.
func (in *gated) call(command, variables, key string) answer {
	return in.serve("POST", "/query", in.bodyOf(command, variables), "Authorization", "Bearer admin", KeyHeader, key)
}

const retryM1 = `{"id":"m1","step":"transcode"}`

func keyRows(t *testing.T, st *store.Store) (n, answered int) {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_commandkeys`),
		storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_commandkeys WHERE status IS NOT NULL`)
}

func TestTheSameCallTwiceActsOnce(t *testing.T) {
	in, st := setUp(t)
	first := in.call("retry", retryM1, "k1")
	if first.code != 200 || in.ran.Load() != 1 {
		t.Fatalf("the first call: %+v, ran %d", first, in.ran.Load())
	}
	for range 3 {
		if got := in.call("retry", retryM1, "k1"); got != first {
			t.Errorf("again: %+v, want %+v", got, first)
		}
	}
	// The same key with another request.
	for why, got := range map[string]answer{
		"another input":   in.call("retry", `{"id":"m2","step":"transcode"}`, "k1"),
		"another command": in.call("retry all", `{}`, "k1"),
		"the same call at another path": in.serve("POST", "/api/manage/query", in.bodyOf("retry", retryM1),
			"Authorization", "Bearer admin", KeyHeader, "k1"),
	} {
		if got.code != 409 || got.what != CodeKeyUsed {
			t.Errorf("%s with the key: %+v", why, got)
		}
	}
	if in.ran.Load() != 1 {
		t.Errorf("carried out %d times", in.ran.Load())
	}
	if n, answered := keyRows(t, st); n != 1 || answered != 1 {
		t.Errorf("%d keys, %d answered", n, answered)
	}
	// Another key is another call.
	if got := in.call("retry", retryM1, "k2"); got.code != 200 || in.ran.Load() != 2 {
		t.Errorf("another key: %+v", got)
	}
}

func TestAnAnswerThatIsAnErrorIsKeptAsItIs(t *testing.T) {
	for _, status := range []int{200, 400, 409, 500, 503} {
		in, _ := setUp(t)
		in.work = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "no: "+time.Now().String())
		}
		first, second := in.call("retry", retryM1, "k1"), in.call("retry", retryM1, "k1")
		if first.code != status || second != first || in.ran.Load() != 1 {
			t.Errorf("%d: %+v then %+v, ran %d", status, first, second, in.ran.Load())
		}
	}
}

func TestManyAtTheSameMomentActOnce(t *testing.T) {
	in, _ := setUp(t)
	entered, release := make(chan struct{}, 64), make(chan struct{})
	in.work = func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, "done")
	}
	// together makes the same call n times at the same moment.
	together := func(n int) <-chan answer {
		out := make(chan answer, n)
		start := make(chan struct{})
		for range n {
			go func() {
				<-start
				out <- in.call("retry", retryM1, "k1")
			}()
		}
		close(start)
		return out
	}
	next := func(answers <-chan answer) answer {
		select {
		case a := <-answers:
			return a
		case <-time.After(30 * time.Second):
			t.Fatal("a call was not answered")
			return answer{}
		}
	}
	answers := together(24)
	<-entered
	// One is at work: every other one is answered while it is.
	for range 23 {
		if a := next(answers); a.code != 409 || a.what != CodeKeyRunning {
			t.Errorf("while the first runs: %+v", a)
		}
	}
	close(release)
	if a := next(answers); a.code != 200 || a.body != "done" {
		t.Errorf("the first: %+v", a)
	}
	answers = together(8)
	for range 8 {
		if a := next(answers); a.code != 200 || a.body != "done" {
			t.Errorf("afterwards: %+v", a)
		}
	}
	if in.ran.Load() != 1 {
		t.Errorf("carried out %d times", in.ran.Load())
	}
}

func TestACallThatRunsOnSaysSoAndIsNotTakenForBrokenOff(t *testing.T) {
	in, _ := setUp(t)
	in.gate.beat, in.gate.stale = 50*time.Millisecond, time.Second
	entered, release := make(chan struct{}), make(chan struct{})
	in.work = func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}
	done := make(chan answer)
	go func() { done <- in.call("retry", retryM1, "k1") }()
	<-entered
	time.Sleep(2 * time.Second)
	if a := in.call("retry", retryM1, "k1"); a.what != CodeKeyRunning {
		t.Errorf("twice as long as a silent call is waited for: %+v", a)
	}
	close(release)
	if a := <-done; a.code != 200 {
		t.Errorf("the first: %+v", a)
	}
}

func TestACallerThatGoesAwayLeavesTheCallToEnd(t *testing.T) {
	in, _ := setUp(t)
	ctx, goAway := context.WithCancel(context.Background())
	in.work = func(w http.ResponseWriter, r *http.Request) {
		goAway()
		if err := r.Context().Err(); err != nil {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, "done")
	}
	r := httptest.NewRequest("POST", "/query", strings.NewReader(in.bodyOf("retry", retryM1))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer admin")
	r.Header.Set(KeyHeader, "k1")
	in.h.ServeHTTP(httptest.NewRecorder(), r)
	if a := in.call("retry", retryM1, "k1"); a.code != 200 || a.body != "done" || in.ran.Load() != 1 {
		t.Errorf("made again: %+v, ran %d", a, in.ran.Load())
	}
}

func TestAKeyIsKeptSevenDays(t *testing.T) {
	in, st := setUp(t)
	first := in.call("retry", retryM1, "k1")
	age := func(d string) {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_commandkeys SET startedat = now() - interval '`+d+`'`)
	}
	age("6 days 23 hours")
	if got := in.call("retry", retryM1, "k1"); got != first || in.ran.Load() != 1 {
		t.Errorf("on the seventh day: %+v, ran %d", got, in.ran.Load())
	}
	age("7 days 1 minute")
	if got := in.call("retry", retryM1, "k1"); got.code != 200 || in.ran.Load() != 2 {
		t.Errorf("after seven days: %+v, ran %d", got, in.ran.Load())
	}
	if n, answered := keyRows(t, st); n != 1 || answered != 1 {
		t.Errorf("%d keys, %d answered", n, answered)
	}
}

// logged collects what is logged while t runs.
func logged(t *testing.T) func() string {
	t.Helper()
	var (
		mu  sync.Mutex
		buf bytes.Buffer
	)
	log.SetOutput(writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(b)
	}))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// endAt has the database end the session, and its transaction with it, at the
// write named: "BEFORE INSERT ON a", "AFTER UPDATE OF status ON b".
func endAt(t *testing.T, st *store.Store, write string) (restore func()) {
	t.Helper()
	at := strings.LastIndex(write, " ON ")
	when, table := write[:at], write[at+4:]
	storetest.Exec(t, st, `CREATE OR REPLACE FUNCTION end_here() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NEW; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER end_here `+when+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION end_here()`)
	return func() { storetest.Exec(t, st, `DROP TRIGGER end_here ON `+table) }
}

// working is work that writes two lines into done in one transaction, so that
// an ending at either write leaves nothing.
func working(st *store.Store) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		err := func() error {
			tx, err := st.Pool().Begin(r.Context())
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			for range 2 {
				if _, err := tx.Exec(r.Context(), `INSERT INTO done (at) VALUES (now())`); err != nil {
					return err
				}
			}
			return tx.Commit(r.Context())
		}()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "the work failed")
			return
		}
		_, _ = io.WriteString(w, "done")
	}
}

// Each of the writes a call makes, ended with its transaction.
func TestACallEndedAtEachWrite(t *testing.T) {
	const keys = "com_nalet_katalog_commandkeys"
	for _, write := range []string{
		"BEFORE INSERT ON " + keys, "AFTER INSERT ON " + keys,
		"BEFORE INSERT ON done", "AFTER INSERT ON done",
		"BEFORE UPDATE OF status ON " + keys, "AFTER UPDATE OF status ON " + keys,
	} {
		t.Run(write, func(t *testing.T) {
			in, st := setUp(t)
			storetest.Exec(t, st, `CREATE TABLE done (at TIMESTAMPTZ)`)
			in.work = working(st)
			lines := func() int { return storetest.Count(t, st, `SELECT count(*) FROM done`) }
			said := logged(t)
			restore := endAt(t, st, write)
			first := in.call("retry", retryM1, "k1")
			restore()

			switch {
			case strings.HasSuffix(write, "INSERT ON "+keys):
				// The key was not written: nothing is done, and it says so.
				if first.code != 503 || first.what != CodeUnavailable || in.ran.Load() != 0 || lines() != 0 {
					t.Fatalf("%+v, ran %d, %d lines", first, in.ran.Load(), lines())
				}
				if n, _ := keyRows(t, st); n != 0 {
					t.Errorf("%d keys are left", n)
				}
				if a := in.call("retry", retryM1, "k1"); a.code != 200 || lines() != 2 {
					t.Errorf("made again: %+v, %d lines", a, lines())
				}
			case strings.HasSuffix(write, "ON done"):
				// The work's transaction ended: none of it is there, the call
				// is answered that it failed, and keeps that answer.
				if first.code != 500 || first.body != "the work failed" || lines() != 0 {
					t.Fatalf("%+v, %d lines", first, lines())
				}
				if a := in.call("retry", retryM1, "k1"); a != first || in.ran.Load() != 1 {
					t.Errorf("made again: %+v, ran %d", a, in.ran.Load())
				}
			default:
				// The work is done and its answer could not be written down.
				if first.code != 200 || first.body != "done" || lines() != 2 {
					t.Fatalf("%+v, %d lines", first, lines())
				}
				if !strings.Contains(said(), "answered, the answer can't be kept") {
					t.Errorf("the log: %s", said())
				}
				if a := in.call("retry", retryM1, "k1"); a.code != 409 || a.what != CodeKeyRunning {
					t.Errorf("made again at once: %+v", a)
				}
				storetest.Exec(t, st, `UPDATE `+keys+` SET seenat = now() - interval '61 seconds'`)
				if a := in.call("retry", retryM1, "k1"); a.code != 500 || a.what != CodeKeyBrokenOff {
					t.Errorf("made again later: %+v", a)
				}
				if in.ran.Load() != 1 || lines() != 2 {
					t.Errorf("ran %d, %d lines", in.ran.Load(), lines())
				}
				if !strings.Contains(said(), "broke off, what it did is not known; not carried out again") {
					t.Errorf("the log: %s", said())
				}
			}
		})
	}
}

func TestAHandlerThatFallsOverIsNotCarriedOutAgain(t *testing.T) {
	in, _ := setUp(t)
	in.work = func(http.ResponseWriter, *http.Request) { panic("boom") }
	said := logged(t)
	if a := in.call("retry", retryM1, "k1"); a.code != 500 || a.what != CodeKeyBrokenOff || in.ran.Load() != 1 {
		t.Errorf("the call: %+v, ran %d", a, in.ran.Load())
	}
	if !strings.Contains(said(), "a call panicked: boom") {
		t.Errorf("the log: %s", said())
	}
	if a := in.call("retry", retryM1, "k1"); a.code != 500 || a.what != CodeKeyBrokenOff || in.ran.Load() != 1 {
		t.Errorf("made again: %+v, ran %d", a, in.ran.Load())
	}
	if !strings.Contains(said(), `key: catalog retry by "person-1": broke off, what it did is not known`) {
		t.Errorf("the log: %s", said())
	}
}

const (
	envDie = "AUTOMATION_TEST_DIE"
	envDB  = "AUTOMATION_TEST_DB"
)

func die() {
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// TestServeAndDie is the service of TestAKilledServiceNeverActsTwice, a
// process of its own that is killed in the middle of a call.
func TestServeAndDie(t *testing.T) {
	where := os.Getenv(envDie)
	if where == "" {
		t.Skip("run by TestAKilledServiceNeverActsTwice")
	}
	st, err := store.New(context.Background(), os.Getenv(envDB), "", "")
	if err != nil {
		t.Fatal(err)
	}
	in := newGated(t, st)
	in.work = func(http.ResponseWriter, *http.Request) {
		ctx := context.Background()
		if where == "before the work" {
			die()
		}
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO done (at) VALUES (now())`); err != nil {
			t.Fatal(err)
		}
		if where == "inside the work" {
			die()
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		die()
	}
	in.call("retry", retryM1, "k1")
	t.Fatal("still there")
}

// A kill before, inside and after the work's own transaction: nobody is told
// that it was done, and it is not done twice.
func TestAKilledServiceNeverActsTwice(t *testing.T) {
	for where, done := range map[string]int{"before the work": 0, "inside the work": 0, "after the work": 1} {
		t.Run(where, func(t *testing.T) {
			in, st := setUp(t)
			storetest.Exec(t, st, `CREATE TABLE done (at TIMESTAMPTZ)`)
			in.work = working(st)
			cmd := exec.Command(os.Args[0], "-test.run=^TestServeAndDie$", "-test.count=1")
			cmd.Env = append(os.Environ(), envDie+"="+where, envDB+"="+st.Pool().Config().ConnString())
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the service was not killed: %v\n%s", err, out)
			}
			lines := func() int { return storetest.Count(t, st, `SELECT count(*) FROM done`) }
			if n, answered := keyRows(t, st); n != 1 || answered != 0 || lines() != done {
				t.Fatalf("%d keys, %d answered, %d lines", n, answered, lines())
			}
			// Started again. Until a silent call is given up, it may still run.
			if a := in.call("retry", retryM1, "k1"); a.code != 409 || a.what != CodeKeyRunning {
				t.Errorf("at once: %+v", a)
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_commandkeys SET seenat = now() - interval '61 seconds'`)
			said := logged(t)
			for range 2 {
				if a := in.call("retry", retryM1, "k1"); a.code != 500 || a.what != CodeKeyBrokenOff ||
					!strings.Contains(a.body, "what it did is not known") {
					t.Errorf("later: %+v", a)
				}
			}
			if in.ran.Load() != 0 || lines() != done {
				t.Errorf("carried out again: ran %d, %d lines", in.ran.Load(), lines())
			}
			if !strings.Contains(said(), "broke off, what it did is not known") {
				t.Errorf("the log: %s", said())
			}
		})
	}
}

func TestWithoutAPlaceForKeysNothingIsDone(t *testing.T) {
	in, st := setUp(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_commandkeys`)
	if a := in.call("retry", retryM1, "k1"); a.code != 503 || a.what != CodeUnavailable || in.ran.Load() != 0 {
		t.Errorf("%+v, ran %d", a, in.ran.Load())
	}
}

func TestWhoseKeyAndWhichCalls(t *testing.T) {
	in, st := setUp(t)
	body := in.bodyOf("retry", retryM1)
	as := func(who, uri, body string, keys ...string) answer {
		headers := []string{"Authorization", "Bearer " + who}
		for _, k := range keys {
			headers = append(headers, KeyHeader, k)
		}
		return in.serve("POST", uri, body, headers...)
	}
	times := func(n int32, what string) {
		t.Helper()
		if got := in.ran.Swap(0); got != n {
			t.Errorf("%s: carried out %d times, want %d", what, got, n)
		}
	}
	as("admin", "/query", body, "k1")
	as("admin2", "/query", body, "k1")
	times(2, "two people's keys of one name")
	for _, uri := range []string{"/graphql", "/api/manage/graphql", "/api/manage/query"} {
		as("admin", uri, body, "k "+uri)
		as("admin", uri, body, "k "+uri)
		times(1, uri)
	}

	// Without a key, or with a call no key is kept for, nothing changes.
	as("admin", "/query", body)
	as("admin", "/query", body)
	times(2, "no key")
	for what, c := range map[string]struct{ who, uri, body string }{
		"a read":                {"admin", "/query", `{"query":"query { libraryCount }"}`},
		"another document":      {"admin", "/query", `{"query":"mutation { a }"}`},
		"no administrator":      {"user", "/query", body},
		"no operation":          {"admin", "/query", `not json`},
		"another of the routes": {"admin", "/api/items", body},
	} {
		as(c.who, c.uri, c.body, "k9")
		as(c.who, c.uri, c.body, "k9")
		times(2, what)
	}
	for what, keys := range map[string][]string{
		"two keys": {"a", "b"}, "an empty key": {""}, "a long key": {strings.Repeat("k", 701)}, "a key with a tab": {"a\tb"},
	} {
		if a := as("admin", "/query", body, keys...); a.code != 400 {
			t.Errorf("%s: %+v", what, a)
		}
		times(0, what)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_commandkeys WHERE caller = 'person:person-1'`); n != 4 {
		t.Errorf("%d keys of the first", n)
	}
}

// Without a key nothing changes: a request reaches the service as it came,
// and is answered as the service answers.
func TestWithoutAKeyNothingChanges(t *testing.T) {
	st := storetest.Open(t)
	in := newGated(t, st)
	type seen struct {
		method, uri, body string
		header            string
		length            int64
		who               string
	}
	var got []seen
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p, _ := auth.PrincipalFrom(r.Context())
		h, _ := json.Marshal(r.Header)
		got = append(got, seen{r.Method, r.RequestURI, string(b), string(h), r.ContentLength, p.Subject})
		w.Header().Set("X-Echo", r.Method)
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write(b)
	})
	without, with := signedIn(echo), in.gate.Authenticate(signedIn)(echo)
	large := strings.Repeat("x", 3<<20)
	for _, c := range []struct {
		method, uri, body string
		headers           []string
	}{
		{"POST", "/query", in.bodyOf("retry", retryM1), []string{"Authorization", "Bearer admin"}},
		{"POST", "/api/manage/query", `{"query":"mutation { a }","operationName":"x","extensions":{}}`, []string{"Authorization", "Bearer admin"}},
		{"POST", "/api/manage/query", large, []string{"Authorization", "Bearer admin"}},
		{"POST", "/query", large, []string{"Authorization", "Bearer admin", KeyHeader, "k"}},
		{"GET", "/query?query=%7Ba%7D", "", []string{"Authorization", "Bearer admin"}},
		{"PUT", "/api/analyze/rules/packager", `{"rules":{}}`, []string{"Authorization", "Bearer admin"}},
		{"POST", "/query", `{}`, []string{"Authorization", "Bearer admin", "Authorization", "Bearer user"}},
		{"POST", "/query", `{}`, nil},
		{"POST", "/query", `{}`, []string{"Authorization", "Bearer nobody"}},
	} {
		var answers [2]*httptest.ResponseRecorder
		got = nil
		for i, h := range []http.Handler{without, with} {
			r := httptest.NewRequest(c.method, c.uri, strings.NewReader(c.body))
			for j := 0; j+1 < len(c.headers); j += 2 {
				r.Header.Add(c.headers[j], c.headers[j+1])
			}
			answers[i] = httptest.NewRecorder()
			h.ServeHTTP(answers[i], r)
		}
		a, b := answers[0], answers[1]
		h1, _ := json.Marshal(a.Header())
		h2, _ := json.Marshal(b.Header())
		if a.Code != b.Code || a.Body.String() != b.Body.String() || string(h1) != string(h2) {
			t.Errorf("%s %s: answered %d %s without the gate and %d %s with it", c.method, c.uri, a.Code, h1, b.Code, h2)
		}
		if len(got) == 1 || (len(got) == 2 && got[0] != got[1]) {
			t.Errorf("%s %s: the service met another request: %.200v", c.method, c.uri, got)
		}
	}
}
