// Package passtest is portal-api as far as an automation's pass goes, for
// tests: its pass keys, and passes signed with them as the specification
// writes them down. It shares nothing with what checks a pass.
package passtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Portal serves the pass keys at URL, as portal-api does at
// GET /api/portal/pass/keys, and signs passes with them.
type Portal struct {
	URL string
	// Reads counts how often the keys were asked for; Down has the keys
	// answer 503.
	Reads atomic.Int32
	Down  atomic.Bool
	key   *ecdsa.PrivateKey
}

// KeyID is the id of the portal's key.
const KeyID = "pass-1"

// New starts a portal that serves until t ends.
func New(t testing.TB) *Portal {
	t.Helper()
	p := &Portal{key: NewKey(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/portal/pass/keys" {
			http.NotFound(w, r)
			return
		}
		p.Reads.Add(1)
		if p.Down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &p.key.PublicKey, KeyID: KeyID, Algorithm: "ES256", Use: "sig"}}})
	}))
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

// NewKey is a key a pass may be signed with.
func NewKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Hash is the hash of a request a pass names.
func Hash(method, uri, body string) string {
	sum := sha256.Sum256([]byte(method + "\n" + uri + "\n" + body))
	return hex.EncodeToString(sum[:])
}

// Claims are the claims of a pass for one call of command with the request
// given: of the automation ops.nightly, run r1, step s1, call 1, good for a
// minute from now.
func Claims(command, method, uri, body string) map[string]any {
	now := time.Now().Unix()
	return map[string]any{
		"iss": "https://platform.example", "iat": now, "exp": now + 60, "aud": "catalog",
		"sub": "ops.nightly", "run": "r1", "step": "s1", "call": 1,
		"command": command, "request": Hash(method, uri, body),
	}
}

// Key is the portal's private key.
func (p *Portal) Key() *ecdsa.PrivateKey { return p.key }

// Sign signs claims as a pass.
func (p *Portal) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	return SignWith(t, jose.ES256, p.key, KeyID, "automation+jwt", claims)
}

// SignWith signs claims with any key, under any type.
func SignWith(t testing.TB, alg jose.SignatureAlgorithm, key any, kid, typ string, claims map[string]any) string {
	t.Helper()
	opts := (&jose.SignerOptions{}).WithHeader("kid", kid)
	if typ != "" {
		opts = opts.WithType(jose.ContentType(typ))
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key}, opts)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := obj.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}
