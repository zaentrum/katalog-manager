package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the test reads of the descriptor.
type declared struct {
	CapabilityVersion int
	Service, Base     string
	Commands          []declaredCommand
}

type declaredParam struct {
	Name, In string
	Values   declaredValues
	Default  any
}

// declaredValues are the words an input takes, each with the value sent: a
// map of them, or a list of words that are sent as they are.
type declaredValues map[string]string

func (v *declaredValues) UnmarshalJSON(b []byte) error {
	var words []string
	if json.Unmarshal(b, &words) == nil {
		*v = declaredValues{}
		for _, w := range words {
			(*v)[w] = w
		}
		return nil
	}
	return json.Unmarshal(b, (*map[string]string)(v))
}

// given are the inputs typed, and the defaults the command declares for
// those that are not: a default counts as given.
func (c declaredCommand) given(typed map[string]any) map[string]any {
	all := map[string]any{}
	for _, p := range c.Params {
		if p.Default != nil {
			all[p.Name] = p.Default
		}
	}
	maps.Copy(all, typed)
	return all
}

type declaredCommand struct {
	Name, Method, Path, Role string
	Params                   []declaredParam
	Body                     *declaredBody
	Confirm                  *struct {
		Plan *struct {
			Body   *declaredBody
			Output *declaredOutput
		}
	}
	Page   *struct{ Size, Offset, Cursor, Next, Total string }
	Output *declaredOutput
}

type declaredBody struct {
	Query     string
	Variables map[string]any
	Result    string
}

type declaredWhen struct{ Path string }

type declaredOutput struct {
	Items   *string
	Columns []struct {
		Heading string
		Path    string
		Values  map[string]string
	}
	Fields   []struct{ Path, Label string }
	Lines    []struct{ Text string }
	Sections []declaredOutput
	When     *declaredWhen
	File     bool
	Follow   *struct {
		Stream string
		Key    []string
	}
}

// member is the value at a dotted path of v, and whether the answer holds it.
func member(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for _, name := range strings.Split(path, ".") {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = obj[name]; !ok {
			return nil, false
		}
	}
	return v, true
}

var sentenceValue = regexp.MustCompile(`\{([^{}|]+)(?:\|[^{}]*)?\}`)

// shows holds an output to the answer: every path it prints is one the
// operation selects, and every table has a row to show it on.
func shows(t *testing.T, name string, o *declaredOutput, v any) {
	t.Helper()
	if o == nil || o.File {
		return
	}
	path := func(on any, p string) {
		t.Helper()
		if _, ok := member(on, p); !ok {
			t.Errorf("%s shows %q, which its answer does not hold: %v", name, p, on)
		}
	}
	if o.When != nil {
		path(v, o.When.Path)
	}
	for _, f := range o.Fields {
		path(v, f.Path)
	}
	for _, l := range o.Lines {
		for _, m := range sentenceValue.FindAllStringSubmatch(l.Text, -1) {
			path(v, m[1])
		}
	}
	if len(o.Columns) > 0 {
		rows := v
		if o.Items != nil {
			rows, _ = member(v, *o.Items)
		}
		list, _ := rows.([]any)
		if len(list) == 0 {
			t.Errorf("%s: no row to hold its columns to: %v", name, v)
		} else {
			for _, c := range o.Columns {
				path(list[0], c.Path)
			}
			if o.Follow != nil {
				for _, k := range o.Follow.Key {
					path(list[0], k)
				}
			}
		}
	}
	for i := range o.Sections {
		shows(t, name, &o.Sections[i], v)
	}
}

// variables are an operation's variables as zae fills them: "{name}" is the
// input's value, "{plan.<path>}" the plan's, at any depth, what else is
// written is sent as it is, and an input that is not given leaves what names
// it.
func variables(b *declaredBody, given map[string]any, plan any) map[string]any {
	var fill func(v any) (any, bool)
	fill = func(v any) (any, bool) {
		switch x := v.(type) {
		case string:
			if !strings.HasPrefix(x, "{") || !strings.HasSuffix(x, "}") {
				return x, true
			}
			placeholder := strings.Trim(x, "{}")
			if p, ok := strings.CutPrefix(placeholder, "plan."); ok {
				value, _ := member(plan, p)
				return value, true
			}
			value, ok := given[placeholder]
			return value, ok
		case map[string]any:
			out := map[string]any{}
			for k, e := range x {
				if value, keep := fill(e); keep {
					out[k] = value
				}
			}
			return out, true
		}
		return v, true
	}
	vars, _ := fill(map[string]any(b.Variables))
	out, _ := vars.(map[string]any)
	return out
}

// run makes a declared GraphQL operation as zae makes it: the variable of an
// input that is not given leaves the operation. It answers what is at the
// operation's result.
func (in *instance) run(t *testing.T, base, token string, b *declaredBody, given map[string]any, plan any) any {
	t.Helper()
	vars := variables(b, given, plan)
	body, _ := json.Marshal(map[string]any{"query": b.Query, "variables": vars})
	req, err := http.NewRequest(http.MethodPost, in.url+base+"/query", strings.NewReader(string(body)))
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
	var a struct {
		Data   any
		Errors []struct{ Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != http.StatusOK || len(a.Errors) > 0 {
		t.Fatalf("%s %v: %d %v %v", b.Query, vars, resp.StatusCode, a.Errors, err)
	}
	v, ok := member(a.Data, b.Result)
	if !ok {
		t.Fatalf("%s: no %q in %v", b.Query, b.Result, a.Data)
	}
	return v
}

// K.C29: katalog-manager declares the commands of rules, processing and
// activity in its descriptor of version 2, served without a sign-in, and each
// one runs against the service as wired: its GraphQL operation against the
// schema, with and without its inputs, its routes on the router, and what it
// prints is in what it is answered.
func TestTheCatalogsCommandsForRulesProcessingAndActivity_K_C29(t *testing.T) {
	bus := &markingBus{}
	in := newInstanceWired(t, wiring{pipeline: func(st *store.Store) graph.Pipeline {
		return retry.New(st, processing.DefaultPolicy(), bus, time.Minute)
	}, compliance: true})
	admin := in.iss.Admin(t)

	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d declared
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	if d.CapabilityVersion != 2 || d.Service != "catalog" || d.Base != "/api/manage" {
		t.Errorf("version %d, service %q, base %q", d.CapabilityVersion, d.Service, d.Base)
	}
	commands := map[string]declaredCommand{}
	var names []string
	for _, c := range d.Commands {
		commands[c.Name], names = c, append(names, c.Name)
		if c.Role != "admin" {
			t.Errorf("%s is %q's, want admin's", c.Name, c.Role)
		}
	}
	// these three change something and ask first; the others don't ask
	for _, n := range []string{"rules", "rules check", "rules csv", "rework", "rework matching", "reencode-queue",
		"processing", "failed", "retry", "retry all", "activity"} {
		c := commands[n]
		asks := c.Name == "rework" || c.Name == "rework matching" || c.Name == "retry all"
		if (c.Confirm != nil) != asks {
			t.Errorf("%s asks before it runs: %v, want %v", c.Name, c.Confirm != nil, asks)
		}
	}
	// A step is printed by the name the step inputs take.
	for _, n := range []string{"processing", "failed", "activity"} {
		out := commands[n].Output
		if out == nil {
			continue
		}
		for _, part := range append([]declaredOutput{*out}, out.Sections...) {
			for _, col := range part.Columns {
				if col.Path == "step" && col.Values != nil {
					t.Errorf("%s renames a step: %v", n, col.Values)
				}
			}
		}
	}
	want := []string{"rules", "rules check", "rules csv", "rework", "rework matching", "reencode-queue", "processing",
		"failed", "retry", "retry all", "activity"}
	for _, n := range want {
		if _, ok := commands[n]; !ok {
			t.Fatalf("zae catalog %s is not declared: %v", n, names)
		}
	}

	// A film whose transcode failed (m1, of the instance), a series with an
	// episode never packaged.
	storetest.AddItem(t, in.st, "s1", "series", "A Coastal Show", "")
	storetest.AddItem(t, in.st, "e1", "episode", "An Episode", "s1")
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, sizebytes)
		VALUES ('src-e1', 'e1', '/media/an-episode.mkv', true, 2000000000)`)
	if _, err := in.check.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Every input of the filters: each word is one the schema takes.
	rules := commands["rules"]
	words := map[string]declaredValues{}
	for _, p := range rules.Params {
		words[p.Name] = p.Values
	}
	var every []string
	for _, v := range words["rule"] {
		every = append(every, v)
	}
	for _, sorting := range words["sort"] {
		for _, kind := range words["kind"] {
			in.run(t, d.Base, admin, rules.Body, map[string]any{"search": "a", "kind": kind, "rule": every,
				"sort": sorting, "descending": false, "first": 1}, nil)
		}
	}
	report := in.run(t, d.Base, admin, rules.Body, rules.given(map[string]any{"first": 100}), nil)
	shows(t, "rules", rules.Output, report)
	rulesColumn(t, rules.Output, report)
	if _, ok := member(report, rules.Page.Next); !ok {
		t.Errorf("rules names %q as its next cursor: %v", rules.Page.Next, report)
	}
	first := in.run(t, d.Base, admin, rules.Body, rules.given(map[string]any{"first": 1}), nil)
	next, _ := member(first, rules.Page.Next)
	second := in.run(t, d.Base, admin, rules.Body, rules.given(map[string]any{"first": 1, "after": next}), nil)
	a, _ := member(first, "rows")
	b, _ := member(second, "rows")
	if len(a.([]any)) != 1 || len(b.([]any)) != 1 || a.([]any)[0].(map[string]any)["itemId"] == b.([]any)[0].(map[string]any)["itemId"] {
		t.Errorf("the second page after %v: %v then %v", next, a, b)
	}

	check := commands["rules check"]
	for _, given := range []map[string]any{{}, {"kind": "EPISODE"}} {
		if v := in.run(t, d.Base, admin, check.Body, given, nil); v != true {
			t.Errorf("rules check %v: %v", given, v)
		}
	}

	csv := commands["rules csv"]
	if csv.Method != http.MethodGet || !csv.Output.File {
		t.Errorf("rules csv: %s, a file %v", csv.Method, csv.Output.File)
	}
	// its inputs are the report's filters, by their names in the query
	download := func(q url.Values) string {
		t.Helper()
		for name := range q {
			if !slices.ContainsFunc(csv.Params, func(p declaredParam) bool { return p.Name == name && p.In == "query" }) {
				t.Errorf("rules csv declares no input %q in the query", name)
			}
		}
		code, body := in.get(t, d.Base+csv.Path+"?"+q.Encode(), admin)
		if code != http.StatusOK {
			t.Fatalf("rules csv %v: %d %s", q, code, body)
		}
		return body
	}
	if all := download(url.Values{}); !strings.Contains(all, "An Episode") || !strings.Contains(all, "A Film") {
		t.Errorf("the whole report: %s", all)
	}
	for q, want := range map[string][]string{
		"rule=PACKAGING_FAILED": {"A Film"},
		"rule=NOT_PACKAGED":     {"An Episode"},
		// the flag given once for each rule
		"rule=PACKAGING_FAILED&rule=NOT_PACKAGED": {"A Film", "An Episode"},
		"kind=EPISODE":   {"An Episode"},
		"search=coastal": {"An Episode"},
	} {
		values, _ := url.ParseQuery(q)
		got := download(values)
		for _, title := range []string{"A Film", "An Episode"} {
			if strings.Contains(got, title) != slices.Contains(want, title) {
				t.Errorf("rules csv %s: %s", q, got)
			}
		}
	}

	rework := commands["rework"]
	queued := in.run(t, d.Base, admin, rework.Body, map[string]any{"items": []string{"m1", "no-such-title"}}, nil)
	shows(t, "rework", rework.Output, queued)

	matching := commands["rework matching"]
	plan := in.run(t, d.Base, admin, matching.Confirm.Plan.Body, map[string]any{}, nil)
	shows(t, "the plan of rework matching", matching.Confirm.Plan.Output, plan)
	said, _ := json.Marshal(matching.Confirm.Plan.Output)
	for _, w := range []string{"{processing.inflight|count} at a time", "processing.window", "packages after ≈"} {
		if !strings.Contains(string(said), w) {
			t.Errorf("the plan of rework matching says no %q", w)
		}
	}
	done := in.run(t, d.Base, admin, matching.Body, map[string]any{}, plan)
	if n, _ := member(done, "queued"); n != float64(1) {
		t.Errorf("rework matching, with the plan's count and fingerprint: %v", done)
	}

	for _, name := range []string{"reencode-queue", "processing"} {
		shows(t, name, commands[name].Output, in.run(t, d.Base, admin, commands[name].Body, map[string]any{}, nil))
	}

	failed := commands["failed"]
	in.run(t, d.Base, admin, failed.Body, map[string]any{"limit": 50, "offset": 0}, nil)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status,
		attempts, failures, lasterror) VALUES ('st-e1', now(), now(), 'e1', 'package', 'failed', 1, 1, 'no space')`)
	list := in.run(t, d.Base, admin, failed.Body, map[string]any{"step": "package", "limit": 1, "offset": 0}, nil)
	shows(t, "failed", failed.Output, list)
	if n, _ := member(list, failed.Page.Total); n != float64(1) {
		t.Errorf("failed --step package counts %v", n)
	}

	activity := commands["activity"]
	shows(t, "activity", activity.Output, in.run(t, d.Base, admin, activity.Body, map[string]any{}, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, in.url+d.Base+activity.Output.Follow.Stream, nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if kind := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || kind != "text/event-stream" {
		t.Errorf("activity --follow: %d %s", resp.StatusCode, kind)
	}
	_, _ = io.ReadFull(resp.Body, make([]byte, 1))
	resp.Body.Close()

	for name, given := range map[string]map[string]any{"retry": {"id": "m1", "step": "transcode"}, "retry all": {"step": "package"}} {
		c := commands[name]
		shows(t, name, c.Output, in.run(t, d.Base, admin, c.Body, given, nil))
	}
	all := commands["retry all"]
	shows(t, "retry all", all.Output, in.run(t, d.Base, admin, all.Body, map[string]any{}, nil))
}

// rulesColumn holds the titles' table of rules to a column of the rules each
// title breaks, as a list of texts, which zae prints in one cell: the names
// the count by rule writes them as.
func rulesColumn(t *testing.T, o *declaredOutput, report any) {
	t.Helper()
	var named map[string]string
	at := ""
	for _, part := range o.Sections {
		if part.Items == nil {
			continue
		}
		for _, c := range part.Columns {
			if *part.Items == "summary" && c.Path == "rule" {
				named = c.Values
			}
			if *part.Items == "rows" && c.Heading == "rules" {
				at = c.Path
			}
		}
	}
	if at == "" {
		t.Fatal("zae catalog rules shows no column of the rules each title breaks")
	}
	rows, _ := member(report, "rows")
	broken := 0
	for _, row := range rows.([]any) {
		cell, _ := member(row, at)
		tags, ok := cell.([]any)
		if !ok {
			t.Fatalf("the column rules is %v, want a list of texts", cell)
		}
		findings, _ := member(row, "findings")
		var want []string
		for _, f := range findings.([]any) {
			rule, _ := member(f, "rule")
			want = append(want, named[rule.(string)])
		}
		var got []string
		for _, tag := range tags {
			text, _ := tag.(string)
			got = append(got, text)
		}
		slices.Sort(want)
		slices.Sort(got)
		if len(got) == 0 || !slices.Equal(got, slices.Compact(want)) {
			t.Errorf("the column rules of %v: %q, want %q", row, got, want)
		}
		broken++
	}
	if broken < 2 {
		t.Errorf("%d titles to hold the column rules to", broken)
	}
}
