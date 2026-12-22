package auth

import (
	"bytes"
	"encoding/base64"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// seen says which libraries p sees, and its cap when it has one.
func seen(p *Principal) string {
	out := "every library"
	if ids, limited := p.Libraries(); limited {
		out = "[" + strings.Join(ids, " ") + "]"
	}
	if age, capped := p.MaxRating(); capped {
		out += " at " + strconv.Itoa(age)
	}
	return out
}

// A bearer's libraries claim limits its caller to the libraries it lists;
// without it the caller sees every library, and with an empty list, or a claim
// that is no list of library ids, none, said once.
func TestLibrariesOfABearer(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	malformedLibraries = sync.Once{}

	for raw, want := range map[string]string{
		`{"sub": "a"}`:                                          "every library",
		`{"sub": "a", "libraries": ["movies"]}`:                 "[movies]",
		`{"sub": "a", "libraries": ["movies", "kids-2"]}`:       "[movies kids-2]",
		`{"sub": "a", "libraries": ["kids"], "max_rating": 12}`: "[kids] at 12",
		// none
		`{"sub": "a", "libraries": []}`:               "[]",
		`{"sub": "a", "libraries": null}`:             "[]",
		`{"sub": "a", "libraries": "movies"}`:         "[]",
		`{"sub": "a", "libraries": {"movies": true}}`: "[]",
		`{"sub": "a", "libraries": ["movies", 1]}`:    "[]",
		`{"sub": "a", "libraries": ["movies", ""]}`:   "[]",
		`{"sub": "a", "libraries": ["Movies"]}`:       "[]",
		`{"sub": "a", "libraries": ["movies,kids"]}`:  "[]",
		`{"sub": "a", "libraries": true}`:             "[]",
	} {
		if got := seen(&Principal{Subject: "a", Claims: claims(t, raw)}); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	if n := strings.Count(logged.String(), "no list of library ids"); n != 1 {
		t.Errorf("malformed claims said %d times, want once:\n%s", n, logged.String())
	}
	for _, p := range []*Principal{nil, {Subject: "anonymous", Unrestricted: true}, {Subject: "admin", Claims: map[string]any{}}} {
		if _, limited := p.Libraries(); limited {
			t.Errorf("%+v is limited", p)
		}
	}
}

// A stream token carries the libraries of the person it was minted for, beside
// its other marks; one without them sees every library, and one whose mark is
// no list of library ids none.
func TestLibrariesOfAStreamToken(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	v, err := NewStreamVerifier(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).Unix()
	for user, want := range map[string]string{
		"u":                                "u every library",
		"u;libraries=movies,kids":          "u [movies kids]",
		"u;libraries=movies;max_rating=12": "u [movies] at 12",
		"u;libraries=movies,kids;max_height=1080;max_rating=12":  "u [movies kids] at 12",
		"u;libraries=movies;max_height=1080":                     "u [movies]",
		"u;cast=1;item=m1;libraries=kids":                        "u;cast=1;item=m1 [kids]",
		"u;max_rating=12":                                        "u every library at 12",
		"u;max_rating=12;libraries=kids":                         "u [kids] at 0", // out of its place: the strictest cap
		"u;libraries=":                                           "u []",
		"u;libraries=;max_rating=12":                             "u [] at 12",
		"u;libraries=movies,":                                    "u []",
		"u;libraries=Movies":                                     "u []",
		"u;libraries=movies kids":                                "u []",
		"u;libraries=movies;libraries=kids":                      "u []",
		"u;libraries=movies;max_height=1080;libraries=kids,more": "u []",
	} {
		p, ok := v.Principal(mint(key, user, exp))
		if !ok || !p.Stream {
			t.Errorf("%s: refused", user)
			continue
		}
		if got := p.Subject + " " + seen(p); got != want {
			t.Errorf("%s: %s, want %s", user, got, want)
		}
	}
	// The libraries are signed with the rest: changed, the token is refused.
	tok := mint(key, "u;libraries=kids", exp)
	payload, sig, _ := strings.Cut(tok, ".")
	body, _ := base64.RawURLEncoding.DecodeString(payload)
	forged := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(body), "=kids", "=more", 1))) + "." + sig
	if _, ok := v.Principal(forged); ok {
		t.Error("a token whose libraries were changed was taken")
	}
	if _, ok := v.Principal(mint(key, "u;libraries=kids", time.Now().Add(-time.Minute).Unix())); ok {
		t.Error("an expired token was taken")
	}
}
