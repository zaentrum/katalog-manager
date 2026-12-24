package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/querylimit"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// limited is a request's status, and the limit its answer names ("" for one
// that names none), with the answer's errors.
func (in *instance) limited(t *testing.T, path, token, query string, vars map[string]any) (int, string, []string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, in.url+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	in.record(string(raw))
	var a struct {
		Errors []struct {
			Message    string
			Extensions struct{ Code, Limit string }
		}
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatalf("%.100s: %.200s is not a GraphQL answer", query, raw)
	}
	var limit string
	var errs []string
	for _, e := range a.Errors {
		errs = append(errs, e.Message)
		if e.Extensions.Code == querylimit.Code {
			limit = e.Extensions.Limit
		}
	}
	return resp.StatusCode, limit, errs
}

// A mutation just over a limit changes nothing, and the same mutation just
// under it does what it asks: the service's limits, at each of its paths.
func TestAMutationOverALimitChangesNothing(t *testing.T) {
	in := newInstance(t)
	admin := in.iss.Admin(t)
	l := querylimit.Default
	settings := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_settings WHERE key LIKE 'limit.%'`)
	}
	made := 0
	key := func() string { made++; return fmt.Sprintf("limit.%d", made) }
	create := func(key, selection string) string {
		return fmt.Sprintf(`mutation { createSetting(key: %q, valueText: "v") { %s } }`, key, selection)
	}
	// many creates a setting and reads its id n-1 times over, under as many
	// names: n selections.
	many := func(n int) string {
		var b strings.Builder
		for i := range n - 1 {
			fmt.Fprintf(&b, " a%d:id", i)
		}
		return create(key(), b.String())
	}
	// deep creates a title and reads n fields deep under it.
	deep := func(n int) string {
		return `mutation { createItem(input: {type: "movie", title: "A Deep One"}) { ` +
			strings.Repeat("children { ", n-2) + "id" + strings.Repeat(" }", n-2) + " } }"
	}
	items := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title = 'A Deep One'`)
	}
	padded := func(query string, to int) string { return query + strings.Repeat(" ", to-len(query)) }
	// sized is a request whose body is size bytes, long in a variable.
	sized := func(size int) (string, map[string]any) {
		q := create(key(), "id")
		b, _ := json.Marshal(map[string]any{"query": q, "variables": map[string]any{"pad": ""}})
		return q, map[string]any{"pad": strings.Repeat("x", size-len(b))}
	}

	for _, path := range []string{"/query", "/graphql", "/api/manage/query", "/api/manage/graphql"} {
		for _, c := range []struct {
			limit        string
			under, over  func() (string, map[string]any)
			status       int // of a refusal
			does, counts func() int
		}{
			{limit: "request size", status: http.StatusRequestEntityTooLarge,
				under: func() (string, map[string]any) { return sized(int(l.Body)) },
				over:  func() (string, map[string]any) { return sized(int(l.Body) + 1) },
				does:  func() int { return 1 }, counts: settings},
			{limit: "query length",
				under: func() (string, map[string]any) { return padded(create(key(), "id"), l.Query), nil },
				over:  func() (string, map[string]any) { return padded(create(key(), "id"), l.Query+1), nil },
				does:  func() int { return 1 }, counts: settings},
			{limit: "depth",
				under: func() (string, map[string]any) { return deep(l.Depth), nil },
				over:  func() (string, map[string]any) { return deep(l.Depth + 1), nil },
				does:  func() int { return 1 }, counts: items},
			{limit: "selections",
				under: func() (string, map[string]any) { return many(l.Selections), nil },
				over:  func() (string, map[string]any) { return many(l.Selections + 1), nil },
				does:  func() int { return 1 }, counts: settings},
			// 141 of one field are 9870 pairs, 142 are 10011
			{limit: "overlapping fields",
				under: func() (string, map[string]any) { return create(key(), strings.Repeat("id ", 141)), nil },
				over:  func() (string, map[string]any) { return create(key(), strings.Repeat("id ", 142)), nil },
				does:  func() int { return 1 }, counts: settings},
		} {
			status := c.status
			if status == 0 {
				status = http.StatusOK
			}
			before := c.counts()
			q, vars := c.over()
			code, limit, errs := in.limited(t, path, admin, q, vars)
			if code != status || limit != c.limit {
				t.Errorf("%s, over %s: %d, limit %q (%.3v), want %d and the limit named", path, c.limit, code, limit, errs, status)
			}
			if n := c.counts() - before; n != 0 {
				t.Errorf("%s, over %s: %d rows were made, want none", path, c.limit, n)
			}
			q, vars = c.under()
			code, limit, errs = in.limited(t, path, admin, q, vars)
			if code != http.StatusOK || len(errs) > 0 {
				t.Errorf("%s, under %s: %d, %q %.150v, want it done", path, c.limit, code, limit, errs)
			}
			if n := c.counts() - before; n != c.does() {
				t.Errorf("%s, under %s: %d rows were made, want %d", path, c.limit, n, c.does())
			}
		}
	}

	// The longest list a caller sends, ten thousand ids, is a quarter of the
	// size's limit at most.
	ids := make([]string, 10_000)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	list := `mutation($items: [ID!]!) { queueRework(items: $items) { queued } }`
	if b, _ := json.Marshal(map[string]any{"query": list, "variables": map[string]any{"items": ids}}); int64(len(b)) > l.Body/4 {
		t.Errorf("ten thousand ids are %d bytes, over a quarter of %d", len(b), l.Body)
	}
	if code, limit, errs := in.limited(t, "/api/manage/query", admin, list, map[string]any{"items": ids}); code != http.StatusOK || len(errs) > 0 {
		t.Errorf("ten thousand ids: %d, %q %.3v", code, limit, errs)
	}
	in.f.take()

	// The limits are the GraphQL endpoint's: a REST route takes a larger body.
	req, err := http.NewRequest(http.MethodPost, in.url+"/api/ingest",
		strings.NewReader(strings.Repeat(" ", int(l.Body)+1)+"{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		t.Errorf("a REST route refused a body over the GraphQL endpoint's limit: %d", resp.StatusCode)
	}
}
