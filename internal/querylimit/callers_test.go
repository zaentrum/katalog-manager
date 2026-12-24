package querylimit_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/querylimit"
)

// documents are every document zae sends (the service's own descriptor), and
// the console's two largest as of this limit (testdata).
func documents(t *testing.T) map[string]string {
	t.Helper()
	docs := map[string]string{}
	for _, f := range []string{"console-rules.graphql", "console-item.graphql"} {
		raw, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		docs[f] = string(raw)
	}
	raw, err := os.ReadFile("../capability/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var descriptor any
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatal(err)
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if body, ok := v["body"].(map[string]any); ok {
				if q, ok := body["query"].(string); ok {
					docs[q] = q
				}
			}
			for _, under := range v {
				walk(under)
			}
		case []any:
			for _, under := range v {
				walk(under)
			}
		}
	}
	walk(descriptor)
	if len(docs) < 50 {
		t.Fatalf("%d documents: the descriptor was not read", len(docs))
	}
	return docs
}

// The console's and zae's documents pass with room: each is a document of the
// schema, and at most a quarter of every limit of it.
func TestTheCallersDocumentsStandFarBelowTheLimits(t *testing.T) {
	l := querylimit.Default
	l.Query, l.Depth, l.Selections, l.Pairs = l.Query/4, l.Depth/4, l.Selections/4, l.Pairs/4
	schema := graph.MustSchema(&graph.Resolver{})
	for name, q := range documents(t) {
		for _, e := range schema.Validate(q) {
			// without the request's variables, those it requires are missing
			if e.Rule != "VariablesOfCorrectType" {
				t.Errorf("%.60s: %v", name, e)
			}
		}
		selections, depth := querylimit.Extent(q)
		if len(q) > l.Query || depth > l.Depth || selections > l.Selections || strings.TrimSpace(q) == "" {
			t.Errorf("%.60s: %d bytes, %d deep, %d selections: within a quarter of %d, %d, %d is wanted",
				name, len(q), depth, selections, l.Query, l.Depth, l.Selections)
		}
	}
}
