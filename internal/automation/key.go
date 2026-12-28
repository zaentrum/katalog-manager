package automation

import (
	"crypto/sha256"
	"encoding/hex"
)

// requestHash is the hash of a request: of the method, the path with the query
// as the service received it, and the body, a line break between them;
// lowercase hex. A key is one request's, and a pass names it in request.
func requestHash(method, uri string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method + "\n" + uri + "\n"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
