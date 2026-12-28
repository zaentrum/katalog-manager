package automation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/automation/passtest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// run is a gate that checks passes of a portal of the test's own.
type run struct {
	*gated
	portal *passtest.Portal
}

func setUpRun(t *testing.T) (run, *store.Store) {
	t.Helper()
	in, st := setUp(t)
	portal := passtest.New(t)
	in.gate.keys = NewKeys(portal.URL)
	return run{in, portal}, st
}

// callOf is the body zae sends for an open command.
func (in run) callOf(command, variables string) string {
	doc, err := json.Marshal(in.gate.commands.open[command].call.document)
	if err != nil {
		in.t.Fatal(err)
	}
	return `{"query":` + string(doc) + `,"variables":` + variables + `}`
}

// pass is the header of a pass for one call, change put into its claims.
func (in run) pass(command, method, uri, body string, change map[string]any) string {
	claims := passtest.Claims("catalog "+command, method, uri, body)
	for k, v := range change {
		claims[k] = v
	}
	return "Bearer " + in.portal.Sign(in.t, claims)
}

// run is one call of command with a pass, as the runner makes it, with the
// key given.
func (in run) run(command, variables, key string, change map[string]any) answer {
	body := in.callOf(command, variables)
	return in.serve("POST", "/query", body,
		"Authorization", in.pass(command, "POST", "/query", body, change), KeyHeader, key)
}

func TestAnAutomationsCallActsOnce(t *testing.T) {
	in, st := setUpRun(t)
	said := logged(t)
	first := in.run("retry", retryM1, "r1/s1/1", nil)
	if first.code != 200 || in.ran.Load() != 1 {
		t.Fatalf("the first call: %+v, ran %d", first, in.ran.Load())
	}
	// Again, with a new pass of the same run, step and call; a runner of a
	// newer run that repeats it says again.
	for _, change := range []map[string]any{nil, {"again": "r2"}} {
		if got := in.run("retry", retryM1, "r1/s1/1", change); got != first {
			t.Errorf("again: %+v, want %+v", got, first)
		}
	}
	for why, got := range map[string]answer{
		"another input":      in.run("retry", `{"id":"m2","step":"transcode"}`, "r1/s1/1", nil),
		"another command":    in.run("retry all", `{}`, "r1/s1/1", nil),
		"another automation": in.run("retry", retryM1, "r1/s1/1", map[string]any{"sub": "ops.other"}),
	} {
		if got.code != 409 || got.what != CodeKeyUsed {
			t.Errorf("%s with the key: %+v", why, got)
		}
	}
	// A person's key of the same name is their own.
	if got := in.call("retry", retryM1, "r1/s1/1"); got.code != 200 || in.ran.Load() != 2 {
		t.Errorf("a person's: %+v", got)
	}
	if got := in.run("retry", retryM1, "r1/s1/2", map[string]any{"call": 2}); got.code != 200 || in.ran.Load() != 3 {
		t.Errorf("the next call: %+v", got)
	}
	if n, answered := keyRows(t, st); n != 3 || answered != 3 {
		t.Errorf("%d keys, %d answered", n, answered)
	}
	for _, line := range []string{
		"automation: ops.nightly run r1 step s1 call 1: catalog retry: carried out, answered 200",
		"automation: ops.nightly run r1 again r2 step s1 call 1: catalog retry: answered with the first call's answer",
	} {
		if !strings.Contains(said(), line) {
			t.Errorf("the log misses %q: %s", line, said())
		}
	}
}

func TestAnAutomationsCallThatBrokeOffIsNotCarriedOutAgain(t *testing.T) {
	in, st := setUpRun(t)
	said := logged(t)
	storetest.Exec(t, st, `CREATE TABLE done (at TIMESTAMPTZ)`)
	in.work = working(st)
	restore := endAt(t, st, "BEFORE UPDATE OF status ON com_nalet_katalog_commandkeys")
	if a := in.run("retry", retryM1, "r1/s1/1", nil); a.code != 200 {
		t.Fatalf("the call: %+v", a)
	}
	restore()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_commandkeys SET seenat = now() - interval '61 seconds'`)
	if a := in.run("retry", retryM1, "r1/s1/1", nil); a.code != 500 || a.what != CodeKeyBrokenOff || in.ran.Load() != 1 {
		t.Errorf("made again: %+v, ran %d", a, in.ran.Load())
	}
	want := "automation: ops.nightly run r1 step s1 call 1: catalog retry: the first call with this key broke off, what it did is not known"
	if !strings.Contains(said(), want) {
		t.Errorf("the log: %s", said())
	}
}

// What a pass is refused for, at the gate: nothing is carried out.
func TestWhatAPassIsRefusedFor(t *testing.T) {
	in, st := setUpRun(t)
	body := in.callOf("retry", retryM1)
	good := in.pass("retry", "POST", "/query", body, nil)
	spaced := strings.Replace(body, `"variables":`, `"variables": `, 1)
	other := in.callOf("retry", `{"id":"m2","step":"transcode"}`)
	two := `{"query":"query A { titles { total } } mutation B { retryFailed { message } }","operationName":"A"}`
	read := in.callOf("processing", `{}`)
	hidden := `{"query":"mutation { retryFailed { message } }","variables":{}}`
	batch := "[" + body + "]"
	asked := "/query?query=" + "mutation%20%7B%20a%20%7D"
	large := body + strings.Repeat(" ", 3<<20)
	now := time.Now().Unix()
	key := []string{KeyHeader, "r1/s1/1"}
	with := func(headers ...string) []string { return append(headers, key...) }
	auth := func(command, method, uri, body string, change map[string]any) string {
		return in.pass(command, method, uri, body, change)
	}
	for what, c := range map[string]struct {
		method, uri, body string
		headers           []string
		code              int
	}{
		"a second Authorization header": {"POST", "/query", body, with("Authorization", good, "Authorization", "Bearer admin"), 403},
		"a person's first":              {"POST", "/query", body, with("Authorization", "Bearer admin", "Authorization", good), 403},
		"two in one header":             {"POST", "/query", body, with("Authorization", good+", Bearer admin"), 401},
		"other white space":             {"POST", "/query", spaced, with("Authorization", good), 403},
		"another input":                 {"POST", "/query", other, with("Authorization", good), 403},
		"another path":                  {"POST", "/api/manage/query", body, with("Authorization", good), 403},
		"two operations":                {"POST", "/query", two, []string{"Authorization", auth("titles", "POST", "/query", two, nil)}, 403},
		"a mutation for a read":         {"POST", "/query", hidden, with("Authorization", auth("processing", "POST", "/query", hidden, nil)), 403},
		"a batch":                       {"POST", "/query", batch, with("Authorization", auth("retry", "POST", "/query", batch, nil)), 403},
		"a query in the URL of a GET":   {"GET", asked, "", []string{"Authorization", auth("processing", "GET", asked, "", nil)}, 403},
		"a query in the URL of a POST":  {"POST", asked, read, []string{"Authorization", auth("processing", "POST", asked, read, nil)}, 403},
		"another command":               {"POST", "/query", body, with("Authorization", auth("retry all", "POST", "/query", body, nil)), 403},
		"a command not open":            {"POST", "/query", body, with("Authorization", auth("remove", "POST", "/query", body, nil)), 403},
		"the other service's pass":      {"POST", "/query", body, with("Authorization", auth("retry", "POST", "/query", body, map[string]any{"aud": "portal"})), 401},
		"a command of another service":  {"POST", "/query", body, with("Authorization", auth("retry", "POST", "/query", body, map[string]any{"command": "portal retry"})), 403},
		"an older one":                  {"POST", "/query", body, with("Authorization", auth("retry", "POST", "/query", body, map[string]any{"iat": now - 70, "exp": now - 10})), 401},
		"a test that changes":           {"POST", "/query", body, with("Authorization", auth("retry", "POST", "/query", body, map[string]any{"test": true})), 403},
		"a change without its key":      {"POST", "/query", body, []string{"Authorization", good}, 403},
		"another key":                   {"POST", "/query", body, []string{"Authorization", good, KeyHeader, "r1/s1/2"}, 403},
		"two keys":                      {"POST", "/query", body, with("Authorization", good, KeyHeader, "r1/s1/1"), 403},
		"a read with another key":       {"POST", "/query", read, []string{"Authorization", auth("processing", "POST", "/query", read, nil), KeyHeader, "x"}, 403},
		"too large":                     {"POST", "/query", large, with("Authorization", auth("retry", "POST", "/query", large, nil)), 413},
	} {
		if a := in.serve(c.method, c.uri, c.body, c.headers...); a.code != c.code || a.what != CodeRefused {
			t.Errorf("%s: %+v, want %d", what, a, c.code)
		}
	}
	if in.ran.Load() != 0 {
		t.Errorf("carried out %d times", in.ran.Load())
	}
	if n, _ := keyRows(t, st); n != 0 {
		t.Errorf("%d keys written", n)
	}

	// A test reads.
	if a := in.serve("POST", "/query", read, "Authorization",
		in.pass("processing", "POST", "/query", read, map[string]any{"test": true})); a.code != 200 || in.ran.Load() != 1 {
		t.Errorf("a test that reads: %+v", a)
	}
	// And keys that can't be read say nothing about the pass.
	in.portal.Down.Store(true)
	in.gate.keys = NewKeys(in.portal.URL)
	if a := in.serve("POST", "/query", body, "Authorization", good, KeyHeader, "r1/s1/1"); a.code != 503 ||
		a.what != CodeUnavailable || in.ran.Load() != 1 {
		t.Errorf("portal-api's keys away: %+v", a)
	}
}
