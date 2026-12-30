// Package capability is what katalog-manager declares of itself to the CLI:
// its capability descriptor of version 2, the service `catalog`, whose
// commands `zae` runs as GraphQL operations and routes of this service at
// /api/manage (catalog.json). portal-api reads it for the discovery document.
// It names the facts the service sends too (facts), each with where its schema
// is served.
package capability

import (
	_ "embed"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/facts/schema"
)

// Path is where a descriptor of version 2 is served: portal-api reads it in
// the cluster, without a sign-in. No descriptor of version 1 is served.
const Path = "/.well-known/zaentrum-capability-v2.json"

// FactPath is where a fact's schema is served, <name>.json under it, as open as
// the descriptor. The route takes the whole file name: a fact's name has dots.
const FactPath = "/.well-known/zaentrum-facts/{file}"

// FactSchema serves the JSON Schema of a fact in one piece.
func FactSchema(w http.ResponseWriter, r *http.Request) {
	name, isJSON := strings.CutSuffix(chi.URLParam(r, "file"), ".json")
	b, ok := schema.Whole(name)
	if !isJSON || !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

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
