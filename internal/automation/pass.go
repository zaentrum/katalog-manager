package automation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-jose/go-jose/v4"

	"github.com/zaentrum/katalog-manager/internal/auth"
)

// PassType is the typ of an automation's pass. The addons' pass has JWT.
const PassType = "automation+jwt"

const (
	// passAudience is this service in a pass's aud.
	passAudience = "catalog"
	// passLifetime is how long a pass is good for: no longer one is taken.
	passLifetime = 60 * time.Second
	// passLeeway is how far the platform's clock and this one may differ.
	passLeeway = 5 * time.Second
)

var (
	passName = regexp.MustCompile(`^[a-z0-9-]{1,49}\.[a-z0-9-]{1,49}$`)
	passRun  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// pass is what a checked pass says.
type pass struct {
	auth.Automation
	// request is the hash of the one request the pass is for.
	request string
}

// carriesPass reports whether a request carries an automation's pass, in any
// of its Authorization headers. Such a request is the pass's alone: no
// sign-in is looked for beside it.
func carriesPass(r *http.Request) bool {
	for _, h := range r.Header.Values("Authorization") {
		for _, part := range strings.FieldsFunc(h, func(c rune) bool { return c == ' ' || c == '\t' || c == ',' }) {
			head, _, ok := strings.Cut(part, ".")
			if !ok {
				continue
			}
			raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(head, "="))
			if err != nil {
				continue
			}
			var header map[string]any
			if json.Unmarshal(raw, &header) != nil {
				continue
			}
			for k, v := range header {
				s, ok := v.(string)
				if ok && strings.EqualFold(k, "typ") &&
					strings.EqualFold(strings.TrimPrefix(strings.ToLower(s), "application/"), PassType) {
					return true
				}
			}
		}
	}
	return false
}

// checkPass holds raw to what a pass is: signed ES256 by a key of the
// platform's portal-api, of the automation's type, for this service, not yet
// over, and naming what a pass names.
func checkPass(ctx context.Context, keys *Keys, raw string, now time.Time) (pass, error) {
	var out pass
	obj, err := jose.ParseSignedCompact(raw, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return out, fmt.Errorf("no pass: %w", err)
	}
	if len(obj.Signatures) != 1 {
		return out, errors.New("a pass has one signature")
	}
	head := obj.Signatures[0].Protected
	if typ, _ := head.ExtraHeaders[jose.HeaderType].(string); typ != PassType {
		return out, errors.New("not of the type " + PassType)
	}
	if head.KeyID == "" {
		return out, errors.New("a pass names the key it is signed with")
	}
	key, err := keys.key(ctx, head.KeyID)
	if err != nil {
		return out, err
	}
	payload, err := obj.Verify(key)
	if err != nil {
		return out, fmt.Errorf("its signature: %w", err)
	}
	v, err := strictJSON(payload)
	if err != nil {
		return out, fmt.Errorf("its claims: %w", err)
	}
	claims, ok := v.(map[string]any)
	if !ok {
		return out, errors.New("its claims are no object")
	}

	if aud := claims["aud"]; aud != passAudience {
		list, ok := aud.([]any)
		if !ok || len(list) != 1 || list[0] != passAudience {
			return out, errors.New("it is for another service")
		}
	}
	seconds := func(name string) (int64, error) {
		n, ok := claims[name].(json.Number)
		i, err := n.Int64()
		if !ok || err != nil || i <= 0 {
			return 0, fmt.Errorf("it names no %s", name)
		}
		return i, nil
	}
	iat, err := seconds("iat")
	if err != nil {
		return out, err
	}
	exp, err := seconds("exp")
	if err != nil {
		return out, err
	}
	switch {
	case exp <= iat || exp-iat > int64(passLifetime/time.Second):
		return out, errors.New("a pass is good for a minute")
	case !now.Before(time.Unix(exp, 0).Add(passLeeway)):
		return out, errors.New("it is over")
	case now.Add(passLeeway).Before(time.Unix(iat, 0)):
		return out, errors.New("it is not made yet")
	}
	if _, ok := claims["nbf"]; ok {
		nbf, err := seconds("nbf")
		if err != nil {
			return out, err
		}
		if now.Add(passLeeway).Before(time.Unix(nbf, 0)) {
			return out, errors.New("it is not good yet")
		}
	}
	if _, ok := claims["role"]; ok {
		return out, errors.New("it names a role, which an automation's pass does not")
	}

	text := func(name string) string {
		s, _ := claims[name].(string)
		return s
	}
	out.Name, out.Run, out.Step, out.Command, out.request = text("sub"), text("run"), text("step"), text("command"), text("request")
	switch {
	case !passName.MatchString(out.Name):
		return out, errors.New("it names no automation")
	case !passRun.MatchString(out.Run):
		return out, errors.New("it names no run")
	case out.Step == "" || len(out.Step) > 500 || strings.ContainsFunc(out.Step, func(c rune) bool {
		return c > unicode.MaxASCII || !unicode.IsPrint(c) || c == ' '
	}):
		return out, errors.New("it names no step")
	case out.Command == "":
		return out, errors.New("it names no command")
	case out.request == "":
		return out, errors.New("it names no request")
	}
	n, ok := claims["call"].(json.Number)
	if out.Call, err = n.Int64(); !ok || err != nil || out.Call < 1 {
		return out, errors.New("it names no call")
	}
	if v, there := claims["again"]; there {
		if out.Again, _ = v.(string); !passRun.MatchString(out.Again) || out.Again == out.Run {
			return out, errors.New("its again is no other run")
		}
	}
	if v, there := claims["test"]; there {
		if v != true {
			return out, errors.New("its test is not true")
		}
		out.Test = true
	}
	return out, nil
}

// Keys are the keys portal-api signs passes with, read from the portal-api of
// this platform (GET /api/portal/pass/keys): read again when a pass names one
// not held, and at the latest five minutes after they were read, keeping
// exactly what that read answered.
type Keys struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu   sync.Mutex
	keys jose.JSONWebKeySet
	// fetched is when keys were read and answered, tried when they were last
	// asked for.
	fetched, tried time.Time
}

const (
	passKeysPath = "/api/portal/pass/keys"
	// keysAge is how long a read of the keys is trusted, keysRefetch how soon
	// after asking they are asked for again, keysTimeout how long one read
	// may take.
	keysAge     = 5 * time.Minute
	keysRefetch = 10 * time.Second
	keysTimeout = 5 * time.Second
)

var (
	errUnknownKey = errors.New("the pass names a key portal-api doesn't publish")
	// errKeysUnread says nothing about the pass: the call may be made again.
	errKeysUnread = errors.New("portal-api's keys can't be read")
)

// NewKeys reads the keys at portal, portal-api's address inside the platform.
func NewKeys(portal string) *Keys {
	return &Keys{url: strings.TrimRight(portal, "/") + passKeysPath, now: time.Now,
		client: &http.Client{Timeout: keysTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// key is the key of the id kid. A key is unknown only where keys read since
// the pass came here don't have it: until then nothing is said of the pass,
// which was made before it came.
func (k *Keys) key(ctx context.Context, kid string) (jose.JSONWebKey, error) {
	came := k.now()
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	if !k.fetched.IsZero() && now.Sub(k.fetched) < keysAge {
		if found := k.keys.Key(kid); len(found) > 0 {
			return found[0], nil
		}
	}
	if !k.tried.IsZero() && now.Sub(k.tried) < keysRefetch {
		if !k.fetched.IsZero() && !k.fetched.Before(came) {
			return jose.JSONWebKey{}, errUnknownKey
		}
		return jose.JSONWebKey{}, errKeysUnread
	}
	k.tried = now
	keys, err := k.fetch(context.WithoutCancel(ctx))
	if err != nil {
		return jose.JSONWebKey{}, fmt.Errorf("%w: %v", errKeysUnread, err)
	}
	k.keys, k.fetched = keys, now
	if found := k.keys.Key(kid); len(found) > 0 {
		return found[0], nil
	}
	return jose.JSONWebKey{}, errUnknownKey
}

func (k *Keys) fetch(ctx context.Context) (jose.JSONWebKeySet, error) {
	ctx, cancel := context.WithTimeout(ctx, keysTimeout)
	defer cancel()
	var out jose.JSONWebKeySet
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return out, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("answered %d", resp.StatusCode)
	}
	var all jose.JSONWebKeySet
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&all); err != nil {
		return out, err
	}
	for _, key := range all.Keys {
		if key.IsPublic() && key.Algorithm == string(jose.ES256) && key.KeyID != "" {
			out.Keys = append(out.Keys, key)
		}
	}
	return out, nil
}
