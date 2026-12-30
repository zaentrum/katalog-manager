package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// retry and retry all name the values of their answers, so that an automation
// can use them, and ask for each.
func TestTheRetryCommandsNameTheirValues(t *testing.T) {
	var d struct {
		Commands []struct {
			Name   string
			Body   struct{ Query string }
			Output json.RawMessage
		}
	}
	if err := json.Unmarshal(capability.Descriptor(), &d); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{ query, output string }{
		"retry": {"{ step retried status message }", `{"sections":[{"fields":[{"label":"step","path":"step"},` +
			`{"label":"retried","path":"retried","values":{"false":"no","true":"yes"}},` +
			`{"label":"state","path":"status","when":{"path":"status","set":true}}]},` +
			`{"lines":[{"text":"{message}"}],"when":{"path":"retried","set":false}}]}`},
		"retry all": {"{ retried items notSent message }", `{"sections":[{"fields":[{"label":"retried","path":"retried"},` +
			`{"label":"titles","path":"items"},` +
			`{"label":"not sent","path":"notSent","when":{"path":"notSent","set":true}}]},` +
			`{"lines":[{"text":"{message}"}],"when":{"path":"notSent","set":true}}]}`},
	}
	for _, c := range d.Commands {
		w, ok := want[c.Name]
		if !ok {
			continue
		}
		delete(want, c.Name)
		var o any
		if err := json.Unmarshal(c.Output, &o); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(o); string(got) != w.output {
			t.Errorf("%s shows %s, want %s", c.Name, got, w.output)
		}
		if !strings.Contains(c.Body.Query, w.query) {
			t.Errorf("%s asks %s, want %s", c.Name, c.Body.Query, w.query)
		}
	}
	if len(want) != 0 {
		t.Errorf("not declared: %v", want)
	}
}

// retry refuses an id that is no title's as the other mutations do; a title
// without the step is answered as before.
func TestRetryRefusesATitleThatIsNotThere(t *testing.T) {
	in := newInstanceWired(t, wiring{pipeline: func(st *store.Store) graph.Pipeline {
		return retry.New(st, processing.DefaultPolicy(), &markingBus{}, time.Minute)
	}})
	admin := in.iss.Admin(t)
	ask := func(id, step string) string {
		vars, _ := json.Marshal(map[string]string{"id": id, "step": step})
		_, body := in.post(t, "/query", admin, `{"query":"mutation($id: ID!, $step: String!) `+
			`{ retryStep(itemId: $id, step: $step) { retried status message } }","variables":`+string(vars)+`}`)
		return body
	}
	for _, step := range []string{"transcode", "retire"} {
		for _, id := range []string{"nothing", "", "a\x00b"} {
			got := ask(id, step)
			said, _ := json.Marshal("unknown item: " + id)
			if !strings.Contains(got, `"code":"NOT_FOUND"`) || !strings.Contains(got, string(said)) {
				t.Errorf("retry %q %s: %s", id, step, got)
			}
		}
	}
	if got := ask("m1", "chapter"); !strings.Contains(got, `"retried":false`) || !strings.Contains(got, "nothing to retry") {
		t.Errorf("a title without the step: %s", got)
	}
}
