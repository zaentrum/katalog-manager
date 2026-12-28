// Package capability is what katalog-manager declares of itself to the CLI:
// its capability descriptor of version 2, the service `catalog`, whose
// commands `zae` runs as GraphQL operations and routes of this service at
// /api/manage (catalog.json). portal-api reads it for the discovery document.
package capability

import (
	_ "embed"
	"net/http"
)

// Path is where a descriptor of version 2 is served: portal-api reads it in
// the cluster, without a sign-in. No descriptor of version 1 is served.
const Path = "/.well-known/zaentrum-capability-v2.json"

//go:embed catalog.json
var descriptor []byte

// Descriptor is the descriptor as it is served. The service itself holds an
// automation's call to what it declares (package automation).
func Descriptor() []byte { return descriptor }

// Handler serves the descriptor.
func Handler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(descriptor)
}
