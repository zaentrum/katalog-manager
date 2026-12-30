package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/automation/passtest"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// automated is the service as run wires it, with a portal-api of the test's
// own for passes.
type automated struct {
	*instance
	portal  *passtest.Portal
	handler http.Handler
	calls   int
}

func wireAutomated(t *testing.T) *automated {
	t.Helper()
	st := storetest.Open(t)
	iss := authtest.NewIssuer(t)
	portal := passtest.New(t)
	dir := t.TempDir()
	for k, v := range map[string]string{
		"OIDC_ISSUER": iss.URL, "AUTH_DISABLED": "false", "STREAM_SIGNING_KEY": base64.StdEncoding.EncodeToString(streamKey),
		"SCANNER_NFS_ROOT": dir + "/media", "PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir + "/library",
		"EXTRAS_ROOT": dir + "/extras", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
		"PORTAL_API_URL": portal.URL,
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc, err := wire(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	srv := httptest.NewServer(svc.handler)
	t.Cleanup(srv.Close)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a-m1', 'm1', '/media/a-film.mkv', true)`)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "e1", "episode", "Pilot", "s1")
	return &automated{instance: &instance{url: srv.URL, iss: iss, st: st, cfg: cfg}, portal: portal, handler: svc.handler}
}

func (in *automated) send(t *testing.T, method, uri, body string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, in.url+uri, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(b)
}

// automation makes the call of command as the runner does, each a call of its
// own, with variables as its body's.
func (in *automated) automation(t *testing.T, command, method, uri, body string) (int, string) {
	t.Helper()
	in.calls++
	claims := passtest.Claims("catalog "+command, method, uri, body)
	claims["call"] = in.calls
	return in.send(t, method, uri, body, "Authorization", "Bearer "+in.portal.Sign(t, claims),
		automation.KeyHeader, "r1/s1/"+strconv.Itoa(in.calls))
}

type declaredCall struct {
	Name   string `json:"name"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   struct {
		Query string `json:"query"`
	} `json:"body"`
}

func declaredCalls(t *testing.T) map[string]declaredCall {
	t.Helper()
	var d struct {
		Commands []declaredCall `json:"commands"`
	}
	if err := json.Unmarshal(capability.Descriptor(), &d); err != nil {
		t.Fatal(err)
	}
	out := map[string]declaredCall{}
	for _, c := range d.Commands {
		out[c.Name] = c
	}
	return out
}

func callBody(t *testing.T, c declaredCall, variables string) string {
	t.Helper()
	q, err := json.Marshal(c.Body.Query)
	if err != nil {
		t.Fatal(err)
	}
	return `{"query":` + string(q) + `,"variables":` + variables + `}`
}

var placeholder = regexp.MustCompile(`\{[^}]*\}`)

// A pass calls each open command, and is refused for every other one.
func TestAPassOpensTheOpenCommandsAndNoOther(t *testing.T) {
	in := wireAutomated(t)
	open := map[string]string{
		"titles": `{}`, "series": `{}`, "episodes": `{"series":"s1"}`, "title": `{"id":"m1"}`, "find": `{"words":"film"}`,
		"failed": `{}`, "processing": `{}`, "activity": `{}`, "reencode-queue": `{}`, "rules": `{}`, "libraries": `{}`,
		"scans": `{}`, "scans files": `{"scan":"scan-1"}`, "collections": `{}`, "collection": `{"id":"c1"}`, "storages": `{}`,
		"files": `{"id":"m1"}`, "extras": `{"id":"m1"}`, "leftovers": `{}`,
		"retry": `{"id":"m1","step":"transcode"}`, "retry all": `{}`, "reencode": `{"id":"m1"}`, "rework": `{"items":["m1"]}`,
		"rework matching": `{"expected":99,"fingerprint":"x"}`, "hold": `{"id":"m1"}`, "unhold": `{"id":"m1"}`,
		"storages move": `{"id":"m1","storage":"media"}`, "storages moves": `{}`, "checks": `{}`,
	}
	all := declaredCalls(t)
	for name := range open {
		if _, ok := all[name]; !ok {
			t.Fatalf("no command %q", name)
		}
	}
	for name, c := range all {
		method, uri := c.Method, "/api/manage"+placeholder.ReplaceAllString(c.Path, "m1")
		body := ""
		variables, isOpen := open[name]
		if c.Body.Query != "" {
			if !isOpen {
				variables = `{}`
			}
			body = callBody(t, c, variables)
		}
		code, answer := in.automation(t, name, method, uri, body)
		switch {
		case isOpen:
			if code != http.StatusOK || strings.Contains(answer, "FORBIDDEN") || strings.Contains(answer, `"refused"`) {
				t.Errorf("%s: %d %.300s", name, code, answer)
			}
		case code != http.StatusForbidden || !strings.Contains(answer, `"refused"`):
			t.Errorf("%s is not open: %d %.300s", name, code, answer)
		}
	}
}

// No route that takes a person's bearer or the addons' pass takes this one: at
// each, a pass is refused, or the route asks nobody who they are.
func TestNoOtherRouteTakesAPass(t *testing.T) {
	in := wireAutomated(t)
	routes, ok := in.handler.(chi.Routes)
	if !ok {
		t.Fatalf("the service's handler is a %T", in.handler)
	}
	var refused, unasked int
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		uri := strings.ReplaceAll(placeholder.ReplaceAllString(route, "m1"), "*", "x")
		if method == http.MethodConnect || method == http.MethodTrace {
			return nil
		}
		body := ""
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			body = `{}`
		}
		code, answer := in.automation(t, "retry", method, uri, body)
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			refused++
			return nil
		}
		// Answered as to nobody at all.
		plain, unsigned := in.send(t, method, uri, body)
		if code != plain || (method != http.MethodHead && answer != unsigned && route != "/readyz") {
			t.Errorf("%s %s: %d with a pass, %d without anything", method, route, code, plain)
		}
		unasked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if refused < 40 || unasked > 8 {
		t.Errorf("%d routes refuse a pass, %d ask nobody", refused, unasked)
	}
}

// A person's hold is not an automation's to release, and holding it makes it
// nobody else's.
func TestAPassLeavesTheHoldOfAnother(t *testing.T) {
	in := wireAutomated(t)
	all := declaredCalls(t)
	admin := in.iss.Admin(t)
	person := func(name string) {
		t.Helper()
		if code, b := in.send(t, "POST", "/api/manage/query", callBody(t, all[name], `{"id":"m1"}`),
			"Authorization", "Bearer "+admin); code != http.StatusOK || strings.Contains(b, `"errors"`) {
			t.Fatalf("a person's %s: %d %s", name, code, b)
		}
	}
	held := func() int {
		t.Helper()
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'm1' AND retirehold
			AND retireholdautomation IS NULL AND retireholdby IS NOT NULL`)
	}
	person("hold")
	for _, name := range []string{"hold", "unhold"} {
		code, b := in.automation(t, name, "POST", "/api/manage/query", callBody(t, all[name], `{"id":"m1"}`))
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, b)
		}
		if refused := strings.Contains(b, `"code":"refused"`); refused != (name == "unhold") {
			t.Errorf("%s: %s", name, b)
		}
		if held() != 1 {
			t.Errorf("after the automation's %s the hold is not the person's", name)
		}
	}
	person("unhold")
	if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold`); n != 0 {
		t.Errorf("a person releases their hold: %d are held", n)
	}
}

// Who did it is the automation and its run, where an administrator's name is.
func TestWhatAnAutomationDoesIsWrittenAsItsOwn(t *testing.T) {
	in := wireAutomated(t)
	all := declaredCalls(t)
	call := func(name, variables string) string {
		t.Helper()
		code, b := in.automation(t, name, "POST", "/api/manage/query", callBody(t, all[name], variables))
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, b)
		}
		return b
	}
	written := func(query string) int { t.Helper(); return storetest.Count(t, in.st, query) }

	if b := call("rework", `{"items":["m1"]}`); !strings.Contains(b, `"queued":1`) {
		t.Fatalf("rework: %s", b)
	}
	if written(`SELECT count(*) FROM com_nalet_katalog_reencodequeue WHERE enqueuedby = 'ops.nightly run r1'`) != 1 {
		t.Error("the queue does not name the automation and its run")
	}
	// A newer run that repeats it says so beside them.
	body := callBody(t, all["hold"], `{"id":"m1"}`)
	claims := passtest.Claims("catalog hold", "POST", "/api/manage/query", body)
	in.calls++
	claims["again"], claims["call"] = "r2", in.calls
	if code, b := in.send(t, "POST", "/api/manage/query", body, "Authorization", "Bearer "+in.portal.Sign(t, claims),
		automation.KeyHeader, "r1/s1/"+strconv.Itoa(in.calls)); code != http.StatusOK || !strings.Contains(b, `"hold":true`) {
		t.Fatalf("hold: %d %s", code, b)
	}
	if written(`SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'm1' AND retireholdby = 'ops.nightly run r1 again r2'
		AND retireholdautomation = 'ops.nightly'`) != 1 {
		t.Error("the hold does not name the automation and its run")
	}
	call("unhold", `{"id":"m1"}`)
	if written(`SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold OR retireholdby IS NOT NULL`) != 0 {
		t.Error("the hold is not released")
	}

	// The titles that matched changed: the automation is refused, so that its
	// step has not done what its plan showed.
	if b := call("rework matching", `{"expected":99,"fingerprint":"x"}`); !strings.Contains(b, `"code":"selection-changed"`) {
		t.Errorf("rework matching: %s", b)
	}
	// A person is answered as before.
	code, b := in.send(t, "POST", "/api/manage/query", callBody(t, all["rework matching"], `{"expected":99,"fingerprint":"x"}`),
		"Authorization", "Bearer "+in.iss.Admin(t))
	if code != http.StatusOK || strings.Contains(b, `"errors"`) || !strings.Contains(b, "Nothing was queued") {
		t.Errorf("rework matching, a person: %d %s", code, b)
	}
}
