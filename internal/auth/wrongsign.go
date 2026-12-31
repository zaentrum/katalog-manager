package auth

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// chino-api signs the one request it makes for itself, how many people say that a
// title is the wrong one (change K.C52), instead of signing in: the platform's
// service account would open the workers' protocol to it.
//
// The key is derived from STREAM_SIGNING_KEY, which both services have, with a
// label of its own: a stream token is no such signature, and such a signature no
// stream token. chino-stream has STREAM_SIGNING_KEY as well.
//
// The header WrongSignatureHeader is "v1 <seconds since 1970> <signature>", the
// signature the unpadded base64url of the HMAC-SHA256 of
//
//	v1\n<method>\n<path and query as sent>\n<seconds>\n<the body's SHA-256 in hex>
//
// chino-api has the same (internal/auth/wrongsign.go), and both hold one example
// in their tests.

const (
	// WrongSignatureHeader carries the signature.
	WrongSignatureHeader = "Zaentrum-Wrong-Signature"
	wrongSignLabel       = "zaentrum chino-api to katalog-manager: wrong counts v1"
	wrongSignVersion     = "v1"
	// wrongSignFor is how far its time may be from now, either side.
	wrongSignFor = 5 * time.Minute
)

// WrongVerifier checks those signatures. The nil one, of a service without a key,
// takes none.
type WrongVerifier struct{ key []byte }

// NewWrongVerifier derives the key from STREAM_SIGNING_KEY; nil without one.
func NewWrongVerifier(streamKeyB64 string) (*WrongVerifier, error) {
	stream, err := NewStreamVerifier(streamKeyB64)
	if err != nil || !stream.Configured() {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, stream.key, nil, wrongSignLabel, sha256.Size)
	if err != nil {
		return nil, err
	}
	return &WrongVerifier{key: key}, nil
}

var errWrongSignature = errors.New("the request is not signed by chino-api, or not now")

// Check is nil where r, whose whole body is body, is signed at most wrongSignFor
// from now. Nothing else r brings counts, a bearer neither.
func (v *WrongVerifier) Check(r *http.Request, body []byte, now time.Time) error {
	if v == nil {
		return errWrongSignature
	}
	part := strings.Split(r.Header.Get(WrongSignatureHeader), " ")
	if len(part) != 3 || part[0] != wrongSignVersion {
		return errWrongSignature
	}
	at, err := strconv.ParseInt(part[1], 10, 64)
	if err != nil || strconv.FormatInt(at, 10) != part[1] {
		return errWrongSignature
	}
	got, err := base64.RawURLEncoding.DecodeString(part[2])
	if err != nil || !hmac.Equal(got, wrongSignature(v.key, r.Method, r.URL.RequestURI(), part[1], body)) {
		return errWrongSignature
	}
	if off := now.Unix() - at; off > int64(wrongSignFor/time.Second) || off < -int64(wrongSignFor/time.Second) {
		return errWrongSignature
	}
	return nil
}

func wrongSignature(key []byte, method, uri, at string, body []byte) []byte {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{wrongSignVersion, method, uri, at, hex.EncodeToString(sum[:])}, "\n")))
	return mac.Sum(nil)
}
