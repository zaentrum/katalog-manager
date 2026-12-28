package querylimit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	graphql "github.com/graph-gophers/graphql-go"
)

const testSDL = `
schema { query: Query mutation: Mutation }
type Query { node: Node! wait: String! }
type Node { child: Node! id: String! tag(v: String): String! }
type Mutation {
	touch(v: [String!]): Boolean! slow: Boolean! paint(c: [Colour!]): Boolean!
	weigh(bytes: Float, count: Int): String!
}
enum Colour { RED }
`

type root struct {
	calls atomic.Int32  // root fields that ran
	slow  time.Duration // how long the mutation slow takes
}

type node struct{}

func (node) Child() node                         { return node{} }
func (node) ID() string                          { return "n" }
func (node) Tag(struct{ V *string }) string      { return "t" }
func (r *root) Node() node                       { r.calls.Add(1); return node{} }
func (r *root) Touch(struct{ V *[]string }) bool { r.calls.Add(1); return true }

func (r *root) Paint(struct{ C *[]string }) bool { r.calls.Add(1); return true }

func (r *root) Weigh(args struct {
	Bytes *float64
	Count *int32
}) string {
	r.calls.Add(1)
	if args.Bytes != nil {
		return fmt.Sprintf("%.0f", *args.Bytes)
	}
	return fmt.Sprint(*args.Count)
}

// Wait ends only with its context.
func (r *root) Wait(ctx context.Context) (string, error) {
	r.calls.Add(1)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(10 * time.Second):
		return "waited", nil
	}
}

// Slow stops half way, and says so, when its context ends.
func (r *root) Slow(ctx context.Context) (bool, error) {
	r.calls.Add(1)
	select {
	case <-ctx.Done():
		return false, fmt.Errorf("stopped half way")
	case <-time.After(r.slow):
		return true, nil
	}
}

// open is limits nothing in a test meets unless it sets one of them low.
var open = Limits{Body: 1 << 20, Query: 1 << 16, Depth: 50, Selections: 5000, Pairs: 100_000, QueryTime: time.Minute}

func handler(l Limits) (*Handler, *root) {
	r := &root{slow: time.Millisecond}
	return &Handler{Schema: graphql.MustParseSchema(testSDL, r, l.Options()...), Limits: l}, r
}

type answer struct {
	status int
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	} `json:"errors"`
}

// limit is the limit a refusal names, "" for an answer that is none.
func (a answer) limit() string {
	if len(a.Errors) == 0 || a.Errors[0].Extensions["code"] != Code {
		return ""
	}
	s, _ := a.Errors[0].Extensions["limit"].(string)
	return s
}

func serve(t *testing.T, h http.Handler, req *http.Request) answer {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	a := answer{status: w.Code}
	if strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatalf("%v: %s", err, w.Body)
		}
	}
	return a
}

func body(t *testing.T, query string, vars map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ask(t *testing.T, h http.Handler, query string) answer {
	t.Helper()
	return serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body(t, query, nil))))
}

func ran(t *testing.T, a answer, r *root, calls int32) {
	t.Helper()
	if a.status != http.StatusOK || len(a.Errors) > 0 {
		t.Errorf("just below the limit: %d, %v, want it answered", a.status, a.Errors)
	}
	if n := r.calls.Swap(0); n != calls {
		t.Errorf("just below the limit %d root fields ran, want %d", n, calls)
	}
}

func refusedFor(t *testing.T, a answer, r *root, limit string) {
	t.Helper()
	if a.limit() != limit {
		t.Errorf("over the limit: limit %q (%v), want %q", a.limit(), a.Errors, limit)
	}
	if len(a.Data) > 0 {
		t.Errorf("over the limit: data %s", a.Data)
	}
	if n := r.calls.Swap(0); n != 0 {
		t.Errorf("over the limit %d root fields ran, want none", n)
	}
}

type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("a body that says it is too large was read")
	return 0, io.EOF
}

func TestTheRequestsSize(t *testing.T) {
	const query = `mutation($v: [String!]) { touch(v: $v) }`
	of := func(size int) string {
		b := body(t, query, map[string]any{"v": []string{""}})
		return body(t, query, map[string]any{"v": []string{strings.Repeat("x", size-len(b))}})
	}
	l := open
	l.Body = 1000
	h, r := handler(l)
	ran(t, serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(of(1000)))), r, 1)
	a := serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(of(1001))))
	refusedFor(t, a, r, "request size")
	if a.status != http.StatusRequestEntityTooLarge {
		t.Errorf("over the size: %d, want 413", a.status)
	}

	// no length given: read no further than the limit
	req := httptest.NewRequest(http.MethodPost, "/query", io.MultiReader(strings.NewReader(of(1001))))
	req.ContentLength = -1
	a = serve(t, h, req)
	refusedFor(t, a, r, "request size")
	if a.status != http.StatusRequestEntityTooLarge {
		t.Errorf("over the size, no length given: %d, want 413", a.status)
	}
	// what follows the request's value counts too
	req = httptest.NewRequest(http.MethodPost, "/query", io.MultiReader(strings.NewReader(of(900)+strings.Repeat(" ", 101))))
	req.ContentLength = -1
	refusedFor(t, serve(t, h, req), r, "request size")

	// a length over the limit: not read at all
	req = httptest.NewRequest(http.MethodPost, "/query", unread{t})
	req.ContentLength = 1001
	a = serve(t, h, req)
	refusedFor(t, a, r, "request size")
	if a.status != http.StatusRequestEntityTooLarge {
		t.Errorf("a length over the size: %d, want 413", a.status)
	}
}

func TestTheQuerysLength(t *testing.T) {
	const query = `mutation { touch }`
	l := open
	l.Query = 100
	h, r := handler(l)
	ran(t, ask(t, h, query+strings.Repeat(" ", 100-len(query))), r, 1)
	refusedFor(t, ask(t, h, query+strings.Repeat(" ", 101-len(query))), r, "query length")
}

// deep is a query n fields deep.
func deep(n int) string {
	return "{ node { " + strings.Repeat("child { ", n-2) + "id" + strings.Repeat(" }", n-2) + " } }"
}

func TestTheDepth(t *testing.T) {
	l := open
	l.Depth = 6
	h, r := handler(l)
	ran(t, ask(t, h, deep(6)), r, 1)
	refusedFor(t, ask(t, h, deep(7)), r, "depth")

	// A fragment counts at every place it is spread: here first high up, then
	// three fields further down.
	spread := func(under int) string {
		return "{ a: node { ...F } b: node { " + strings.Repeat("child { ", under) + "...F" +
			strings.Repeat(" }", under) + " } } fragment F on Node { child { child { id } } }"
	}
	ran(t, ask(t, h, spread(2)), r, 2)
	refusedFor(t, ask(t, h, spread(3)), r, "depth")
}

func TestTheSelections(t *testing.T) {
	l := open
	l.Selections = 20
	h, r := handler(l)
	// a mutation and n of its fields: n selections
	many := func(n int) string {
		q := "mutation {"
		for i := range n {
			q += fmt.Sprintf(" t%d: touch", i)
		}
		return q + " }"
	}
	ran(t, ask(t, h, many(20)), r, 20)
	refusedFor(t, ask(t, h, many(21)), r, "selections")

	// 1 + (1 + n) once the fragment is spread
	spread := func(n int) string {
		return "{ node { ...F } } fragment F on Node {" + strings.Repeat(" id", n) + " }"
	}
	ran(t, ask(t, h, spread(18)), r, 1)
	refusedFor(t, ask(t, h, spread(19)), r, "selections")

	// the same fragment counts at every place it is spread
	twice := "{ node { ...F ...F } } fragment F on Node {" + strings.Repeat(" id", 9) + " }"
	refusedFor(t, ask(t, h, twice), r, "selections")

	// a fragment nothing spreads is checked by the library all the same
	unused := "{ node { id } } fragment F on Node {" + strings.Repeat(" id", 19) + " }"
	refusedFor(t, ask(t, h, unused), r, "selections")
}

// doubling is a query of fragments that each spread the next twice: a few
// hundred bytes that ask for 2 to the n selections.
func doubling(n int, last string) string {
	q := "{ node { ...F0 } }"
	for i := range n {
		q += fmt.Sprintf(" fragment F%d on Node { ...F%d ...F%d }", i, i+1, i+1)
	}
	return q + fmt.Sprintf(" fragment F%d on Node {%s }", n, last)
}

func TestManyRepeatedFieldsAreRefusedAtOnce(t *testing.T) {
	h, r := handler(Default)
	for name, query := range map[string]string{
		"one field over and over":   "{ node {" + strings.Repeat(" id", (Default.Query-20)/3) + " } }",
		"one field with arguments":  "{ node {" + strings.Repeat(` tag(v:"x")`, 1200) + " } }",
		"doubling fragments":        doubling(60, " id"),
		"doubling empty fragments":  doubling(60, ""),
		"root fields under aliases": "{" + strings.Repeat(" node { id }", 1200) + " }",
	} {
		if len(query) > Default.Query {
			t.Fatalf("%s: %d bytes, the length would refuse it", name, len(query))
		}
		start := time.Now()
		a := ask(t, h, query)
		took := time.Since(start)
		refusedFor(t, a, r, "selections")
		if took > 100*time.Millisecond {
			t.Errorf("%s: refused after %s, want under 100ms", name, took)
		}
	}
}

func TestTheOverlappingFields(t *testing.T) {
	l := open
	l.Pairs = 45 // the pairs of ten
	h, r := handler(l)
	of := func(n int) string { return "{ node {" + strings.Repeat(" id", n) + " } }" }
	ran(t, ask(t, h, of(10)), r, 1)
	a := ask(t, h, of(11))
	refusedFor(t, a, r, "overlapping fields")
	if a.Errors[0].Extensions["max"] != float64(45) {
		t.Errorf("max %v, want 45", a.Errors[0].Extensions["max"])
	}
}

func TestAnAnswerSaysAHundredErrorsAtMost(t *testing.T) {
	h, r := handler(open)
	// n values that are no colour: an error each
	bad := func(n int) answer {
		return serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body(t,
			`mutation($c: [Colour!]) { paint(c: $c) }`, map[string]any{"c": slices.Repeat([]string{"x"}, n)}))))
	}
	const more = "there are more errors"
	for _, c := range []struct {
		values, errors int
		more           bool
	}{{100, 100, false}, {101, 100, true}, {100_000, 100, true}} {
		a := bad(c.values)
		if len(a.Errors) != c.errors || r.calls.Load() != 0 {
			t.Fatalf("%d bad values: %d errors, %d ran, want %d and nothing", c.values, len(a.Errors), r.calls.Load(), c.errors)
		}
		if got := strings.Contains(a.Errors[c.errors-1].Message, more); got != c.more {
			t.Errorf("%d bad values: the last error is %q, more said: %v", c.values, a.Errors[c.errors-1].Message, got)
		}
		if strings.Contains(a.Errors[0].Message, more) {
			t.Errorf("%d bad values: the first error says there are more", c.values)
		}
	}

	// The refusal of too many comparisons stands alone, not behind what the
	// comparisons found until then.
	l := open
	l.Pairs = 500
	h, r = handler(l)
	a := ask(t, h, "{ node {"+strings.Repeat(` x: id x: tag`, 40)+" } }")
	refusedFor(t, a, r, "overlapping fields")
	if len(a.Errors) != 1 {
		t.Errorf("%d errors, want the refusal alone", len(a.Errors))
	}
}

func TestAQuerysTime(t *testing.T) {
	l := open
	l.QueryTime = 50 * time.Millisecond
	h, r := handler(l)
	for _, query := range []string{`{ wait }`, `query A { wait } mutation B { touch }`} {
		req := body(t, query, nil)
		if strings.Contains(query, "mutation") {
			req = strings.Replace(req, `{`, `{"operationName":"A",`, 1)
		}
		start := time.Now()
		a := serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(req)))
		if a.limit() != "query time" || len(a.Data) > 0 || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %v %s after %s, want the query's time", query, a.Errors, a.Data, time.Since(start))
		}
		r.calls.Store(0)
	}

	// The caller's own end is no limit of this service's.
	h, _ = handler(open)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	a := serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body(t, `{ wait }`, nil))).WithContext(ctx))
	if a.limit() != "" || len(a.Errors) == 0 || time.Since(start) > 5*time.Second {
		t.Errorf("the caller gone: %v after %s, want the query ended and no limit named", a.Errors, time.Since(start))
	}
}

func TestAMutationHasNoLimitOfTime(t *testing.T) {
	l := open
	l.QueryTime = 20 * time.Millisecond
	h, r := handler(l)
	r.slow = 100 * time.Millisecond
	for _, req := range []string{
		body(t, `mutation { slow }`, nil),
		body(t, `mutation { a: slow b: slow }`, nil),
		body(t, "# a query it is not\nmutation M($v: [String!]) { slow touch(v: $v) @include(if: true) }", nil),
		`{"operationName":"B","query":"query A { node { id } } mutation B { slow }"}`,
	} {
		a := serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(req)))
		if len(a.Errors) > 0 {
			t.Errorf("%s: %v %s, want it done", req, a.Errors, a.Data)
		}
	}
}

func TestAGetAndABatch(t *testing.T) {
	l := open
	l.Selections = 3
	h, r := handler(l)
	// A query in the URL is not read at all.
	a := serve(t, h, httptest.NewRequest(http.MethodGet, "/query?query=mutation%7Btouch%7D", nil))
	if a.status != http.StatusBadRequest || r.calls.Load() != 0 {
		t.Errorf("a GET with its query in the URL: %d, %d ran, want 400 and nothing", a.status, r.calls.Load())
	}
	// A GET with a body is a request like any other, limits and all.
	refusedFor(t, serve(t, h, httptest.NewRequest(http.MethodGet, "/query",
		strings.NewReader(body(t, `mutation { a: touch b: touch c: touch d: touch }`, nil)))), r, "selections")
	// The endpoint takes no batch.
	a = serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(`[{"query":"mutation { touch }"}]`)))
	if a.status != http.StatusBadRequest || r.calls.Load() != 0 {
		t.Errorf("a batch: %d, %d ran, want 400 and nothing", a.status, r.calls.Load())
	}
}

// What the library reads is counted as it reads it: comments, strings that
// hold brackets, commas, and the block string it takes before a variable's
// name. A count that lost its place in one of these would let the rest by.
func TestTheDocumentIsReadAsTheLibraryReadsIt(t *testing.T) {
	l := open
	l.Selections = 4
	h, r := handler(l)
	over := " a: touch b: touch c: touch d: touch e: touch"
	for name, query := range map[string]string{
		"a comment holding a brace":     "mutation { # }\n" + over + " }",
		"a comment with nothing":        "mutation { #\n" + over + " }",
		"commas":                        "mutation ,,, {,a: touch,b: touch,c: touch,d: touch,e: touch,}",
		"brackets in a string":          `mutation { x: touch(v: ["}) {"])` + over + " }",
		"a block string before a name":  `mutation($ """ a " ) { """ v: [String!]) { x: touch(v: $v)` + over + " }",
		"no block string as a value":    `mutation { x: touch(v: ["""}"])` + over + ` y: touch(v: ["{"""]) }`,
		"a directive with arguments":    `mutation { x: touch @include(if: true)` + over + " }",
		"inline fragments":              "mutation { ... { ... on Mutation {" + over + " } } }",
		"fields after a spread's close": "mutation { ...F" + over + " } fragment F on Mutation { touch }",
	} {
		if errs := h.Schema.ValidateWithVariables(query, nil); len(errs) > 0 {
			t.Errorf("%s: not a document the library takes: %v", name, errs)
			continue
		}
		// refused for what it was counted to ask, not for being unreadable
		if a := ask(t, h, query); a.limit() != "selections" || r.calls.Swap(0) != 0 ||
			!strings.Contains(a.Errors[0].Message, "asks for more than") {
			t.Errorf("%s: %v, want it refused for its selections", name, a.Errors)
		}
	}
	// What is no document is answered as the library answers it.
	for _, query := range []string{"{", "{ node { id }", "fragment", `{ node { tag(v: "x) } }`, "{ node { id } } nonsense", ""} {
		a := ask(t, h, query)
		if a.limit() != "" || len(a.Errors) == 0 || r.calls.Load() != 0 {
			t.Errorf("%q: %v, want the library's own error", query, a.Errors)
		}
	}
}

// A whole number over 2147483647 is a Float's, written into the query as well as
// in a variable; for an Int it is refused in words.
func TestAWholeNumberNoIntHolds_L_C21(t *testing.T) {
	h, r := handler(open)
	for query, want := range map[string]string{
		"mutation { weigh(bytes: 3221225472) }":                                    "3221225472",
		"mutation { weigh(bytes: -3221225472) }":                                   "-3221225472",
		"mutation { weigh(bytes: 2147483647) }":                                    "2147483647",
		"mutation { weigh(bytes: 8589934592.0) }":                                  "8589934592",
		"mutation { weigh(count: -2147483648) }":                                   "-2147483648",
		"mutation W($n: Float = 3221225472) { weigh(bytes: $n) }":                  "3221225472",
		"mutation { a: touch(v: [\"9999999999\"]) weigh(bytes: 5000000000,) }":     "5000000000",
		"mutation { # 9999999999 é\n weigh(bytes: 5000000000) b: weigh(count: 1)}": "5000000000",
	} {
		a := ask(t, h, query)
		var got struct{ Weigh string }
		if err := json.Unmarshal(a.Data, &got); err != nil || got.Weigh != want || len(a.Errors) > 0 {
			t.Errorf("%s: %s %v, want %s", query, a.Data, a.Errors, want)
		}
	}
	in := `{"query": "mutation W($n: Float!) { weigh(bytes: $n) }", "variables": {"n": 3221225472}}`
	if a := serve(t, h, httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(in))); string(a.Data) != `{"weigh":"3221225472"}` {
		t.Errorf("in a variable: %s %v", a.Data, a.Errors)
	}
	r.calls.Store(0)
	for _, query := range []string{"mutation { weigh(count: 3221225472) }", "mutation { weigh(bytes: 0x10) }"} {
		a := ask(t, h, query)
		if len(a.Errors) != 1 || strings.Contains(a.Errors[0].Message, "panic") || r.calls.Load() != 0 {
			t.Errorf("%s: %s %v, want it refused", query, a.Data, a.Errors)
		}
	}
}

// What stands in a block string is text, also a number, and also after three
// quotes that are escaped in it. A number behind it is one.
func TestL_C22_ANumberInABlockStringStaysAsItIs(t *testing.T) {
	for _, text := range []string{
		`"""5000000000 copies"""`,
		`"""say "5000000000" now"""`,
		`"""a 12" record, 5000000000 copies, "x"""`,
		`"""a \""" 5000000000 "b" 5000000000 """`,
		`"""a \""" "5000000000" """`,
		`"""a \""""""`,
		`""""""`,
		`"say \"5000000000\" now"`,
	} {
		query := `mutation { touch(v: [` + text + `]) weigh(bytes: 5000000000) }`
		if got, want := Floats(query), strings.Replace(query, "bytes: 5000000000", "bytes: 5000000000.0", 1); got != want {
			t.Errorf("%s\nis given on as\n%s", query, got)
		}
	}
}

// A fragment that spreads itself is the library's to refuse.
func TestAFragmentCycle(t *testing.T) {
	h, r := handler(Default)
	a := ask(t, h, "{ node { ...A } } fragment A on Node { child { ...B } } fragment B on Node { ...A }")
	if a.limit() != "" || len(a.Errors) == 0 || r.calls.Load() != 0 {
		t.Errorf("%v, want the library's refusal of the cycle", a.Errors)
	}
}
