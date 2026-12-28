// Package querylimit holds the limits of the GraphQL endpoint: how large a
// request may be, what its document may ask for, and how long a query may
// take. A request over a limit is told which one, and none of it is carried
// out.
//
// The limits stand well above the largest request of each caller (the console,
// zae, the portal, the chart's scan job). callers_test.go holds that for every
// document zae sends, read from the service's descriptor, and for the
// console's two largest, kept in testdata (console-rules.graphql,
// console-item.graphql).
package querylimit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	graphql "github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"
)

// Limits is what one request to the GraphQL endpoint may be.
type Limits struct {
	Body       int64         // bytes of the request's body, variables and all
	Query      int           // bytes of its document
	Depth      int           // fields within fields
	Selections int           // fields and spreads the document asks for, every fragment spread where it is named
	Pairs      int           // pairs of overlapping selections the library compares
	QueryTime  time.Duration // a query's; a mutation has no limit of time (see Handler)
}

// Default is the service's limits.
var Default = Limits{
	Body:       2 << 20,
	Query:      16 << 10,
	Depth:      20,
	Selections: 1000,
	Pairs:      10_000,
	QueryTime:  5 * time.Minute,
}

// Options are the limits the query library keeps itself, for every schema,
// whoever executes it.
func (l Limits) Options() []graphql.SchemaOpt {
	return []graphql.SchemaOpt{
		graphql.MaxQueryLength(l.Query),
		graphql.MaxDepth(l.Depth),
		graphql.OverlapValidationLimit(l.Pairs),
	}
}

// Code is what a refusal's extensions.code holds; extensions.limit names the
// limit that was met, and extensions.max what it is.
const Code = "LIMIT_EXCEEDED"

// The library's rule for a document that asks it to compare too many pairs.
const overlapRule = "OverlapValidationLimitExceeded"

func refusal(limit string, max any, format string, args ...any) *gqlerrors.QueryError {
	return &gqlerrors.QueryError{
		Message:    fmt.Sprintf(format, args...),
		Extensions: map[string]any{"code": Code, "limit": limit, "max": max},
	}
}

// Handler serves a schema as the library's relay.Handler does, within Limits.
//
// The limit of time is a query's alone. It ends the request's context, and
// much of what a mutation does stops where it is when that happens: between
// one title and the next, or between what it did on disk and what it keeps of
// it. So a mutation is given no limit of time, and ends as it did before: when
// it is done, or when its caller goes.
type Handler struct {
	Schema *graphql.Schema
	Limits Limits
	// Said is how the message of an error leaves towards whoever asked; nil:
	// as it is.
	Said func(string) string
}

type params struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tooLarge := func() {
		write(w, http.StatusRequestEntityTooLarge, &graphql.Response{Errors: []*gqlerrors.QueryError{
			refusal("request size", h.Limits.Body, "the request is larger than the limit of %d bytes", h.Limits.Body)}})
	}
	// A request that says it is too large is not read at all, and one that
	// does not say is read no further than the limit.
	if r.ContentLength > h.Limits.Body {
		tooLarge()
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.Limits.Body))
	if err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			tooLarge()
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var p params
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&p); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res := brief(h.answer(r.Context(), p))
	if h.Said != nil {
		for _, e := range res.Errors {
			e.Message = h.Said(e.Message)
		}
	}
	write(w, http.StatusOK, res)
}

// MaxErrors is how many errors an answer says at most: a list of bad values
// gets one error each, which would answer a request of a size with many times
// that.
const MaxErrors = 100

// brief keeps the first MaxErrors errors of an answer, and says in the last of
// them that there are more.
func brief(res *graphql.Response) *graphql.Response {
	if len(res.Errors) > MaxErrors {
		res.Errors = res.Errors[:MaxErrors]
		last := *res.Errors[MaxErrors-1]
		last.Message += " (there are more errors, not shown)"
		res.Errors[MaxErrors-1] = &last
	}
	return res
}

func (h *Handler) answer(ctx context.Context, p params) *graphql.Response {
	refused := func(e ...*gqlerrors.QueryError) *graphql.Response { return &graphql.Response{Errors: e} }
	if n := len(p.Query); n > h.Limits.Query {
		return refused(refusal("query length", h.Limits.Query,
			"the query is %d bytes, over the limit of %d bytes", n, h.Limits.Query))
	}
	doc, err := parse(p.Query)
	if err != nil {
		// The library says what is wrong with it. What it would take all the
		// same could not be held to the limits, and is not run.
		if errs := h.Schema.ValidateWithVariables(p.Query, p.Variables); len(errs) > 0 {
			return refused(marked(errs, h.Limits)...)
		}
		return refused(refusal("selections", h.Limits.Selections, "the query could not be read to hold it to the limits"))
	}
	e := doc.measure(max(h.Limits.Selections, h.Limits.Depth))
	if e.depth > h.Limits.Depth {
		return refused(refusal("depth", h.Limits.Depth,
			"the query is deeper than the limit of %d fields", h.Limits.Depth))
	}
	if e.selections > h.Limits.Selections {
		return refused(refusal("selections", h.Limits.Selections,
			"the query asks for more than the limit of %d selections, its fragments spread", h.Limits.Selections))
	}

	run := ctx
	if op := doc.selected(p.OperationName); op == nil || op.kind != "mutation" {
		var cancel context.CancelFunc
		run, cancel = context.WithTimeout(ctx, h.Limits.QueryTime)
		defer cancel()
	}
	// An operation that is watched and runs is judged: one that is refused as
	// invalid runs nothing.
	report := reportOf(ctx)
	if report != nil && len(h.Schema.ValidateWithVariables(p.Query, p.Variables)) > 0 {
		report = nil
	}
	res := h.Schema.Exec(run, doc.floats(p.Query), p.OperationName, p.Variables)
	if report != nil {
		report.judge(res)
		report.withhold(res)
	}
	// Ran out of time: the library drops what it had and says only that the
	// context ended.
	if ctx.Err() == nil && errors.Is(run.Err(), context.DeadlineExceeded) && len(res.Data) == 0 {
		return refused(refusal("query time", h.Limits.QueryTime.String(),
			"the query took longer than the limit of %s", h.Limits.QueryTime))
	}
	res.Errors = marked(res.Errors, h.Limits)
	return res
}

// marked names the limit in the library's refusal of too many comparisons,
// whose message says it in words, and answers it alone, as every refusal for a
// limit: it comes after whatever the comparisons found until then.
func marked(errs []*gqlerrors.QueryError, l Limits) []*gqlerrors.QueryError {
	for _, e := range errs {
		if e.Rule == overlapRule {
			e.Extensions = map[string]any{"code": Code, "limit": "overlapping fields", "max": l.Pairs}
			return []*gqlerrors.QueryError{e}
		}
	}
	return errs
}

func write(w http.ResponseWriter, status int, res *graphql.Response) {
	out, err := json.Marshal(res)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}
