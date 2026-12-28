package automation

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/zaentrum/katalog-manager/internal/automation/passtest"
)

func TestAPassIsWhatItSays(t *testing.T) {
	portal := passtest.New(t)
	keys := NewKeys(portal.URL)
	claims := func(change map[string]any) map[string]any {
		c := passtest.Claims("catalog hold", "POST", "/query", "{}")
		for k, v := range change {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
		return c
	}
	check := func(raw string) (pass, error) { return checkPass(context.Background(), keys, raw, time.Now()) }

	p, err := check(portal.Sign(t, claims(map[string]any{"again": "r2"})))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "ops.nightly" || p.Run != "r1" || p.Step != "s1" || p.Call != 1 || p.Again != "r2" || p.Test ||
		p.Command != "catalog hold" || p.request != passtest.Hash("POST", "/query", "{}") {
		t.Errorf("read %+v", p)
	}
	if p.Actor() != "ops.nightly run r1 again r2" || p.Key() != "r1/s1/1" {
		t.Errorf("actor %q, key %q", p.Actor(), p.Key())
	}
	if p, err := check(portal.Sign(t, claims(map[string]any{"test": true, "aud": []string{"catalog"}}))); err != nil || !p.Test {
		t.Errorf("a test pass: %+v %v", p, err)
	}

	now := time.Now().Unix()
	for why, change := range map[string]map[string]any{
		"another service":          {"aud": "portal"},
		"this service and another": {"aud": []string{"catalog", "portal"}},
		"no service":               {"aud": nil},
		"over":                     {"iat": now - 120, "exp": now - 60},
		"from the future":          {"iat": now + 60, "exp": now + 120},
		"good for too long":        {"exp": now + 3600},
		"no expiry":                {"exp": nil},
		"no time it was made":      {"iat": nil},
		"not good yet":             {"nbf": now + 60},
		"a role":                   {"role": "zaentrum-admin"},
		"no automation":            {"sub": nil},
		"a person for automation":  {"sub": "a person"},
		"no run":                   {"run": nil},
		"a run that is no id":      {"run": "r1/s1"},
		"no step":                  {"step": nil},
		"a step with a space":      {"step": "s 1"},
		"no call":                  {"call": nil},
		"call zero":                {"call": 0},
		"a call that is a text":    {"call": "1"},
		"no command":               {"command": nil},
		"no request":               {"request": nil},
		"again of its own run":     {"again": "r1"},
		"test false":               {"test": false},
		"test a text":              {"test": "true"},
	} {
		if _, err := check(portal.Sign(t, claims(change))); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}

	good := portal.Sign(t, claims(nil))
	parts := strings.Split(good, ".")
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"automation+jwt","kid":"pass-1"}`))
	other := passtest.NewKey(t)
	for why, raw := range map[string]string{
		"no signature, alg none": none + "." + parts[1] + ".",
		"alg none, signed":       none + "." + parts[1] + "." + parts[2],
		"HS256": passtest.SignWith(t, jose.HS256, []byte(strings.Repeat("k", 32)), passtest.KeyID,
			PassType, claims(nil)),
		"another's key":         passtest.SignWith(t, jose.ES256, other, passtest.KeyID, PassType, claims(nil)),
		"a key nobody has":      passtest.SignWith(t, jose.ES256, other, "pass-9", PassType, claims(nil)),
		"the addons' type":      passtest.SignWith(t, jose.ES256, portal.Key(), passtest.KeyID, "JWT", claims(nil)),
		"no type":               passtest.SignWith(t, jose.ES256, portal.Key(), passtest.KeyID, "", claims(nil)),
		"the claims changed":    parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{}`)) + "." + parts[2],
		"two dots and no token": "a.b.c",
		"something behind it":   good + "x.y",
	} {
		if _, err := check(raw); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	// The same pass a minute and more later.
	if _, err := checkPass(context.Background(), keys, good, time.Now().Add(66*time.Second)); err == nil {
		t.Error("a pass is taken after its time")
	}
}

func TestKeysThatCannotBeReadRefuseNobodyForGood(t *testing.T) {
	portal := passtest.New(t)
	portal.Down.Store(true)
	keys := NewKeys(portal.URL)
	raw := portal.Sign(t, passtest.Claims("catalog hold", "POST", "/query", "{}"))
	if _, err := checkPass(context.Background(), keys, raw, time.Now()); !errors.Is(err, errKeysUnread) {
		t.Fatalf("with portal-api away: %v", err)
	}
	// Not asked again for every pass.
	_, _ = checkPass(context.Background(), keys, raw, time.Now())
	if n := portal.Reads.Load(); n != 1 {
		t.Errorf("%d reads of the keys", n)
	}
	portal.Down.Store(false)
	keys.now = func() time.Time { return time.Now().Add(keysRefetch) }
	if _, err := checkPass(context.Background(), keys, raw, time.Now()); err != nil {
		t.Errorf("once it answers: %v", err)
	}
}

// A key that is not held is one portal-api doesn't have only once a read of
// its keys made since the pass came lacks it: until then the pass is refused
// for now, not for good.
func TestAKeyIsUnknownOnlyOnceTheKeysWereReadSinceThePassCame(t *testing.T) {
	portal := passtest.New(t)
	keys := NewKeys(portal.URL)
	at := time.Now()
	keys.now = func() time.Time { return at }
	claims := passtest.Claims("catalog hold", "POST", "/query", "{}")
	if _, err := checkPass(context.Background(), keys, portal.Sign(t, claims), time.Now()); err != nil {
		t.Fatal(err)
	}
	other := passtest.SignWith(t, jose.ES256, passtest.NewKey(t), "pass-2", PassType, claims)
	for _, step := range []struct {
		what  string
		later time.Duration
		down  bool
		want  error
		reads int32
	}{
		{"within 10 s of the read", time.Second, false, errKeysUnread, 1},
		{"portal-api away", keysRefetch, true, errKeysUnread, 2},
		{"again within 10 s", time.Second, false, errKeysUnread, 2},
		{"read anew", keysRefetch, false, errUnknownKey, 3},
		{"within 10 s of that read, a pass that came after it", time.Second, false, errKeysUnread, 3},
		{"the held keys past their 5 minutes, portal-api away", keysAge, true, errKeysUnread, 4},
	} {
		at = at.Add(step.later)
		portal.Down.Store(step.down)
		if _, err := checkPass(context.Background(), keys, other, time.Now()); !errors.Is(err, step.want) {
			t.Errorf("%s: %v, want %v", step.what, err, step.want)
		}
		if n := portal.Reads.Load(); n != step.reads {
			t.Errorf("%s: %d reads of the keys, want %d", step.what, n, step.reads)
		}
	}
}

func TestARequestWithAPassIsThePassesAlone(t *testing.T) {
	portal := passtest.New(t)
	raw := portal.Sign(t, passtest.Claims("catalog hold", "POST", "/query", "{}"))
	person := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.e30.x"
	for _, c := range []struct {
		headers []string
		carries bool
	}{
		{[]string{"Bearer " + raw}, true},
		{[]string{"bearer " + raw}, true},
		{[]string{"Bearer " + person, "Bearer " + raw}, true},
		{[]string{"Bearer " + raw, "Bearer " + person}, true},
		{[]string{"Bearer " + person + ", Bearer " + raw}, true},
		{[]string{raw}, true},
		{[]string{"Bearer " + person}, false},
		{[]string{"Basic abc"}, false},
		{nil, false},
	} {
		r := httptest.NewRequest(http.MethodPost, "/query", nil)
		for _, h := range c.headers {
			r.Header.Add("Authorization", h)
		}
		if got := carriesPass(r); got != c.carries {
			t.Errorf("%.40q: carries %v", c.headers, got)
		}
	}
}
