package authtest

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// SignWrong signs r, whose body is body, at the time at as chino-api does with
// the raw streamKey (change K.C52): written out here, so that a test holds the
// service to it.
func SignWrong(t testing.TB, r *http.Request, streamKey []byte, body string, at time.Time) {
	t.Helper()
	key, err := hkdf.Key(sha256.New, streamKey, nil, "zaentrum chino-api to katalog-manager: wrong counts v1", 32)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "v1\n%s\n%s\n%d\n%s", r.Method, r.URL.RequestURI(), at.Unix(), hex.EncodeToString(sum[:]))
	r.Header.Set("Zaentrum-Wrong-Signature", fmt.Sprintf("v1 %d %s", at.Unix(), base64.RawURLEncoding.EncodeToString(mac.Sum(nil))))
}
