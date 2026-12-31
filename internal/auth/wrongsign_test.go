package auth_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
)

var wrongKey = []byte("0123456789abcdef0123456789abcdef")

const (
	wrongURI  = "/api/library/items/a-title/wrong"
	wrongBody = `{"count":2,"revision":3,"at":null,"seq":4}`
)

func verifier(t *testing.T, key []byte) *auth.WrongVerifier {
	t.Helper()
	v, err := auth.NewWrongVerifier(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// K.C52: the one example chino-api's test holds as well.
func TestKC52TheExampleBothServicesHold(t *testing.T) {
	r := httptest.NewRequest(http.MethodPut, wrongURI, nil)
	r.Header.Set("Zaentrum-Wrong-Signature", "v1 1700000000 WsOHTMBTEYs7z1qIiCiHnEwmfmJiKKND4kiXXXb6rWk")
	if err := verifier(t, wrongKey).Check(r, []byte(wrongBody), time.Unix(1700000000, 0)); err != nil {
		authtest.SignWrong(t, r, wrongKey, wrongBody, time.Unix(1700000000, 0))
		t.Errorf("%v; it is %s", err, r.Header.Get("Zaentrum-Wrong-Signature"))
	}
}

// K.C52: a signature is good for its method, path, body and time, five minutes
// either side, and for nothing else.
func TestKC52TheSignatureCoversTheWholeRequest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	v := verifier(t, wrongKey)
	check := func(change func(r *http.Request) (string, time.Time)) error {
		r := httptest.NewRequest(http.MethodPut, wrongURI, nil)
		authtest.SignWrong(t, r, wrongKey, wrongBody, now)
		body, at := change(r)
		return v.Check(r, []byte(body), at)
	}
	same := func(at time.Time) func(*http.Request) (string, time.Time) {
		return func(*http.Request) (string, time.Time) { return wrongBody, at }
	}
	header := func(set func(string) string) func(*http.Request) (string, time.Time) {
		return func(r *http.Request) (string, time.Time) {
			r.Header.Set(auth.WrongSignatureHeader, set(r.Header.Get(auth.WrongSignatureHeader)))
			return wrongBody, now
		}
	}
	for what, c := range map[string]struct {
		change func(*http.Request) (string, time.Time)
		good   bool
	}{
		"as sent":              {same(now), true},
		"five minutes later":   {same(now.Add(5 * time.Minute)), true},
		"five minutes earlier": {same(now.Add(-5 * time.Minute)), true},
		"a second more":        {same(now.Add(5*time.Minute + time.Second)), false},
		"a second less":        {same(now.Add(-5*time.Minute - time.Second)), false},
		"another body":         {func(*http.Request) (string, time.Time) { return strings.Replace(wrongBody, "2", "3", 1), now }, false},
		"no body":              {func(*http.Request) (string, time.Time) { return "", now }, false},
		"another method":       {func(r *http.Request) (string, time.Time) { r.Method = http.MethodGet; return wrongBody, now }, false},
		"another title": {func(r *http.Request) (string, time.Time) {
			r.URL.Path = strings.Replace(wrongURI, "a-", "b-", 1)
			return wrongBody, now
		}, false},
		"a query":                 {func(r *http.Request) (string, time.Time) { r.URL.RawQuery = "x=1"; return wrongBody, now }, false},
		"another time":            {header(func(h string) string { return strings.Replace(h, "1800000000", "1800000001", 1) }), false},
		"a time with a plus sign": {header(func(h string) string { return strings.Replace(h, "1800000000", "+1800000000", 1) }), false},
		"another version":         {header(func(h string) string { return "v2" + h[2:] }), false},
		"one character less":      {header(func(h string) string { return h[:len(h)-1] }), false},
		"nothing":                 {header(func(string) string { return "" }), false},
		"no signature in it":      {header(func(string) string { return "v1 1800000000 " }), false},
	} {
		if err := check(c.change); (err == nil) != c.good {
			t.Errorf("%s: %v", what, err)
		}
	}
	r := httptest.NewRequest(http.MethodPut, wrongURI, nil)
	authtest.SignWrong(t, r, []byte("another key of thirty-two bytes!"), wrongBody, now)
	if v.Check(r, []byte(wrongBody), now) == nil {
		t.Error("signed with another key it is taken")
	}
}

// K.C52: neither is the other: a stream token, and a request signed with the
// stream key itself, are no signature here, and the signature is no stream token.
func TestKC52NoStreamTokenIsASignatureAndNoSignatureAStreamToken(t *testing.T) {
	now := time.Now()
	v := verifier(t, wrongKey)
	stream, err := auth.NewStreamVerifier(base64.StdEncoding.EncodeToString(wrongKey))
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	raw := func(text string) string {
		mac := hmac.New(sha256.New, wrongKey)
		mac.Write([]byte(text))
		return b64(mac.Sum(nil))
	}
	at := now.Add(time.Hour).Unix()
	itoa := func(n int64) string { return strconv.FormatInt(n, 10) }
	payload := b64([]byte("somebody|" + itoa(at)))
	token := payload + "." + raw(payload)
	if _, ok := stream.Verify(token); !ok {
		t.Fatal("the stream token is none")
	}
	r := httptest.NewRequest(http.MethodPut, wrongURI+"?token="+token, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	for _, h := range []string{token, "v1 " + itoa(now.Unix()) + " " + token, "v1 " + itoa(now.Unix()) + " " + raw(payload)} {
		r.Header.Set(auth.WrongSignatureHeader, h)
		if v.Check(r, []byte(wrongBody), now) == nil {
			t.Errorf("a stream token is taken as %q", h)
		}
	}
	// What is signed, with the stream key instead of the one derived from it.
	r = httptest.NewRequest(http.MethodPut, wrongURI, nil)
	authtest.SignWrong(t, r, wrongKey, wrongBody, now)
	signed := r.Header.Get(auth.WrongSignatureHeader)
	if v.Check(r, []byte(wrongBody), now) != nil {
		t.Fatal("the signature is none")
	}
	mac := signed[strings.LastIndex(signed, " ")+1:]
	for _, tok := range []string{signed, mac, payload + "." + mac, b64([]byte("v1|"+itoa(at))) + "." + mac} {
		if _, ok := stream.Verify(tok); ok {
			t.Errorf("%q is taken as a stream token", tok)
		}
	}
}

// K.C52: without a key nothing is taken, and a key that is none is an error.
func TestKC52WithoutAKeyNothingIsTaken(t *testing.T) {
	v, err := auth.NewWrongVerifier("")
	if err != nil || v != nil {
		t.Fatalf("%v, %v", v, err)
	}
	r := httptest.NewRequest(http.MethodPut, wrongURI, nil)
	authtest.SignWrong(t, r, wrongKey, wrongBody, time.Now())
	if v.Check(r, []byte(wrongBody), time.Now()) == nil {
		t.Error("it takes a signature")
	}
	for _, key := range []string{"no base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if v, err := auth.NewWrongVerifier(key); err == nil || v != nil {
			t.Errorf("%q is a key", key)
		}
	}
}
