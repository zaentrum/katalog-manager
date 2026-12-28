package automation

import (
	"encoding/json"
	"slices"
	"testing"
)

// The call of a command is its own document and variables of its inputs.
func TestACallIsHeldToItsCommand(t *testing.T) {
	c := declared(t)
	doc := func(name string) string { return c.open[name].call.document }
	match := func(name, method, uri, document, variables string) error {
		body, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		req, err := parseRequest([]byte(`{"query": ` + string(body) + `, "variables": ` + variables + `}`))
		if err != nil {
			return err
		}
		_, err = c.match(name, method, uri, req)
		return err
	}
	for _, ok := range []struct{ name, variables string }{
		{"retry", `{"id": "m1", "step": "transcode"}`},
		{"retry all", `{}`},
		{"retry all", `{"step": "transcode"}`},
		{"hold", `{"id": "m1"}`},
		{"rework", `{"items": ["m1", "m2"]}`},
		{"titles", `{"type": "movie", "year": 1999, "descending": false}`},
	} {
		if err := match(ok.name, "POST", "/api/manage/query", doc(ok.name), ok.variables); err != nil {
			t.Errorf("%s %s: %v", ok.name, ok.variables, err)
		}
	}
	for why, bad := range map[string]struct{ name, method, uri, document, variables string }{
		"a variable more":            {"retry", "POST", "/query", doc("retry"), `{"id": "m1", "step": "s", "force": true}`},
		"a required input left out":  {"retry", "POST", "/query", doc("retry"), `{"id": "m1"}`},
		"an empty input":             {"retry", "POST", "/query", doc("retry"), `{"id": "", "step": "s"}`},
		"an empty step is every one": {"retry all", "POST", "/query", doc("retry all"), `{"step": ""}`},
		"a null":                     {"retry all", "POST", "/query", doc("retry all"), `{"step": null}`},
		"an empty list":              {"rework", "POST", "/query", doc("rework"), `{"items": []}`},
		"a text where a list goes":   {"rework", "POST", "/query", doc("rework"), `{"items": "m1"}`},
		"a number where a text goes": {"hold", "POST", "/query", doc("hold"), `{"id": 1}`},
		"a fraction":                 {"titles", "POST", "/query", doc("titles"), `{"year": 1999.5}`},
		"another word":               {"titles", "POST", "/query", doc("titles"), `{"type": "other"}`},
		"another command's document": {"retry", "POST", "/query", doc("retry all"), `{}`},
		"a document with more":       {"hold", "POST", "/query", doc("hold") + " ", `{"id": "m1"}`},
		"a command not open":         {"remove", "POST", "/query", "mutation { a }", `{}`},
		"a query in the URL":         {"hold", "POST", "/query?query=mutation", doc("hold"), `{"id": "m1"}`},
		"another of its paths":       {"hold", "POST", "/graphql", doc("hold"), `{"id": "m1"}`},
		"by GET":                     {"titles", "GET", "/query", doc("titles"), `{}`},
	} {
		if err := match(bad.name, bad.method, bad.uri, bad.document, bad.variables); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	for why, body := range map[string]string{
		"a batch":                   `[{"query": "{ a }"}]`,
		"an operationName":          `{"query": "query A { a } mutation B { b }", "operationName": "B"}`,
		"a name twice":              `{"query": "{ a }", "query": "mutation { b }"}`,
		"a variable twice":          `{"query": "{ a }", "variables": {"id": "a", "id": "b"}}`,
		"a name of another case":    `{"Query": "{ a }"}`,
		"a second value behind it":  `{"query": "{ a }"}{"query": "mutation { b }"}`,
		"extensions":                `{"query": "{ a }", "extensions": {}}`,
		"variables that are a list": `{"query": "{ a }", "variables": []}`,
	} {
		if _, err := parseRequest([]byte(body)); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	if !slices.Contains(endpoints, "/api/manage/query") {
		t.Error("the path under the base is one of the endpoint's")
	}
}
