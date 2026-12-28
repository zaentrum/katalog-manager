package querylimit

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"
)

type reportRoot struct{}

func (reportRoot) A() string { return "" }

// Do fails or answers as how says.
func (reportRoot) Do(args struct{ How string }) (*reportDone, error) {
	switch args.How {
	case "coded":
		return nil, coded("refused")
	case "no code":
		return nil, coded("")
	case "marked":
		return nil, marker{errors.New("not that way")}
	case "plain":
		return nil, errors.New("the database is gone")
	case "panic":
		panic("boom")
	}
	return &reportDone{args.How}, nil
}

type reportDone struct{ how string }

func (d *reportDone) Then() (*string, error) {
	if d.how == "then" {
		return nil, coded("refused")
	}
	return &d.how, nil
}

func (d *reportDone) Must() (string, error) {
	if d.how == "must" {
		return "", coded("refused")
	}
	return d.how, nil
}

type coded string

func (c coded) Error() string              { return "refused as " + string(c) }
func (c coded) Extensions() map[string]any { return map[string]any{"code": string(c)} }

type marker struct{ error }

func (marker) NothingDone() bool { return true }

// A watched operation broke off unless every error it answers is a refusal of
// its own field, with a code or marked, and nothing of it is answered.
func TestWhichErrorsSayNothingWasDone(t *testing.T) {
	h := &Handler{Limits: Default, Schema: graphql.MustParseSchema(`schema { query: Query mutation: Mutation }
		type Query { a: String! } type Done { then: String must: String! }
		type Mutation { do(how: String!): Done }`, &reportRoot{})}
	for how, c := range map[string]struct {
		document string
		brokeOff bool
	}{
		"done":    {`mutation { do(how: "done") { then must } }`, false},
		"coded":   {`mutation { do(how: "coded") { then } }`, false},
		"marked":  {`mutation { do(how: "marked") { then } }`, false},
		"no code": {`mutation { do(how: "no code") { then } }`, true},
		"plain":   {`mutation { do(how: "plain") { then } }`, true},
		"panic":   {`mutation { do(how: "panic") { then } }`, true},
		// Refused below the operation's field: it was carried out.
		"then": {`mutation { do(how: "then") { then } }`, true},
		"must": {`mutation { do(how: "must") { must } }`, true},
		// A second field that is refused after a first was done.
		"a part": {`mutation { x: do(how: "done") { then } y: do(how: "coded") { then } }`, true},
		// Nothing runs of an operation that is invalid or over a limit.
		"invalid": {`mutation { do(how: 1) { then } }`, false},
		"deep":    {`mutation { do(how: "plain") { then ` + strings.Repeat("x { ", 30) + strings.Repeat("} ", 30) + `} }`, false},
	} {
		ctx, report := Watched(httptest.NewRequest(http.MethodPost, "/query", nil).Context())
		h.answer(ctx, params{Query: c.document})
		if report.BrokeOff != c.brokeOff {
			t.Errorf("%s: broke off %v, want %v (%q)", how, report.BrokeOff, c.brokeOff, report.Errors)
		}
		if c.brokeOff && len(report.Errors) == 0 {
			t.Errorf("%s: no error for the log", how)
		}
	}
}
