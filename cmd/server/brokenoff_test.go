package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// keyedCommand makes the declared command's call as an administrator with a
// key, and answers the status and the body.
func keyedCommand(t *testing.T, in *instance, command, key, variables string) (int, string) {
	t.Helper()
	var declared struct {
		Commands []struct {
			Name string `json:"name"`
			Body struct {
				Query string `json:"query"`
			} `json:"body"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(capability.Descriptor(), &declared); err != nil {
		t.Fatal(err)
	}
	var document string
	for _, c := range declared.Commands {
		if c.Name == command {
			document = c.Body.Query
		}
	}
	quoted, err := json.Marshal(document)
	if err != nil || document == "" {
		t.Fatalf("no document of %s: %v", command, err)
	}
	req, err := http.NewRequest(http.MethodPost, in.url+"/api/manage/query",
		strings.NewReader(`{"query":`+string(quoted)+`,"variables":`+variables+`}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+in.iss.Admin(t))
	req.Header.Set(automation.KeyHeader, key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// brokeOff holds a call and each repeat of its key to the answer of a call
// that broke off.
func brokeOff(t *testing.T, in *instance, command, key, variables string) {
	t.Helper()
	for _, made := range []string{"the call", "made again", "and again"} {
		code, body := keyedCommand(t, in, command, key, variables)
		if code != http.StatusInternalServerError || !strings.Contains(body, `"code":"`+automation.CodeKeyBrokenOff+`"`) {
			t.Errorf("%s of %s: %d %s", made, command, code, body)
		}
	}
}

// breaking fails every change of the title's steps.
func breaking(t *testing.T, st *store.Store, item string) {
	t.Helper()
	storetest.Exec(t, st, `CREATE FUNCTION breaks() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'the disk of the database is full'; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER breaks BEFORE UPDATE ON com_nalet_katalog_itemprocessingsteps
		FOR EACH ROW WHEN (NEW.item_id = '`+item+`') EXECUTE FUNCTION breaks()`)
}

// panicking is a pipeline whose retry of one step panics.
type panicking struct {
	graph.Pipeline
	calls *int
}

func (p panicking) RetryStep(context.Context, string, string) (graph.RetryStepResult, error) {
	*p.calls++
	panic("a nil map in the retry of " + "a step")
}

// A call whose resolver panics is one that broke off: said at once and at
// every repeat of its key, and never made again.
func TestAKeyedCallThatPanicsBrokeOff(t *testing.T) {
	calls := 0
	in := newInstanceWired(t, wiring{gate: true,
		pipeline: func(*store.Store) graph.Pipeline { return panicking{calls: &calls} }})
	brokeOff(t, in, "retry", "k1", `{"id":"m1","step":"transcode"}`)
	if calls != 1 {
		t.Errorf("made %d times", calls)
	}
}

// seriesWhoseSecondEpisodeFails adds a series of two episodes, the second of
// whose steps can't be changed.
func seriesWhoseSecondEpisodeFails(t *testing.T, in *instance) {
	t.Helper()
	storetest.AddItem(t, in.st, "s1", "series", "A Series", "")
	for i, id := range []string{"e1", "e2"} {
		storetest.AddItem(t, in.st, id, "episode", "An Episode", "s1")
		storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_items SET episodenumber = $2 WHERE id = $1`, id, i+1)
		storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1, $1, '/media/' || $1 || '.mkv', true)`, id)
		storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps
			(id, createdat, modifiedat, item_id, step, status, attempts)
			VALUES ('st-' || $1, now(), now(), $1, 'transcode', 'done', 1)`, id)
	}
	breaking(t, in.st, "e2")
}

// stepsWhoseSecondBatchFails makes, with m1's, 201 failed steps: a batch of
// 200, and one more, the last by the steps' ids, which can't be changed.
func stepsWhoseSecondBatchFails(t *testing.T, in *instance) {
	t.Helper()
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'x' || to_char(n, 'FM000'), 'movie', 'A Film', now(), now() FROM generate_series(1, 200) n`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps
		(id, createdat, modifiedat, item_id, step, status, attempts, failures)
		SELECT 'z' || to_char(n, 'FM000'), now(), now(), 'x' || to_char(n, 'FM000'), 'transcode', 'failed', 1, 1
		FROM generate_series(1, 200) n`)
	breaking(t, in.st, "x200")
}

// A call that fails after a part of it was done broke off: a re-encode of a
// series whose second episode fails, and a retry of every failed step whose
// second batch fails.
func TestAKeyedCallThatFailsAfterAPartBrokeOff(t *testing.T) {
	setup := func(t *testing.T) (*instance, *recordingBus) {
		b := &recordingBus{}
		return newInstanceWired(t, wiring{gate: true, pipeline: func(st *store.Store) graph.Pipeline {
			return retry.New(st, processing.DefaultPolicy(), b, time.Minute)
		}}), b
	}
	t.Run("a series", func(t *testing.T) {
		in, b := setup(t)
		seriesWhoseSecondEpisodeFails(t, in)
		brokeOff(t, in, "reencode", "k1", `{"id":"s1"}`)
		if sent := b.take(); strings.Count(sent, "e1") != 1 || strings.Contains(sent, "e2") {
			t.Errorf("sent %q, want the first episode's once", sent)
		}
	})
	t.Run("a second batch", func(t *testing.T) {
		in, b := setup(t)
		stepsWhoseSecondBatchFails(t, in)
		brokeOff(t, in, "retry all", "k1", `{}`)
		if sent := b.take(); strings.Count(sent, "; ")+1 != 200 {
			t.Errorf("sent %d events, want the first batch's once", strings.Count(sent, "; ")+1)
		}
	})
}

// A refusal given before anything was written stays an answer that says
// failed, the same at every repeat of its key: one that carries a code, and
// one of the command's own that carries none.
func TestAKeyedCallRefusedBeforeItDidAnything(t *testing.T) {
	in := newInstanceWired(t, wiring{gate: true, compliance: true, pipeline: func(st *store.Store) graph.Pipeline {
		return retry.New(st, processing.DefaultPolicy(), &recordingBus{}, time.Minute)
	}})
	for i, c := range []struct{ command, variables, says string }{
		{"retry", `{"id":"m1","step":"nope"}`, "unknown step"},
		{"retry all", `{"step":"nope"}`, "unknown step"},
		{"reencode", `{"id":"nobody"}`, "unknown item: nobody"},
		{"rework matching", `{"rules":["nope"],"expected":0,"fingerprint":""}`, "ComplianceRule"},
		{"reencode", `{}`, "id"},
	} {
		key := "k" + string(rune('a'+i))
		code, body := keyedCommand(t, in, c.command, key, c.variables)
		if code != http.StatusOK || !strings.Contains(body, c.says) {
			t.Errorf("%s %s: %d %s", c.command, c.variables, code, body)
		}
		if code, again := keyedCommand(t, in, c.command, key, c.variables); code != http.StatusOK || again != body {
			t.Errorf("%s %s made again: %d %s", c.command, c.variables, code, again)
		}
	}
}
