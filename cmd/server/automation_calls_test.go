package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/automation/passtest"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// automatedWith is an instance wired as w says behind the gate, with a
// portal-api of the test's own for passes.
func automatedWith(t *testing.T, w wiring) *automated {
	t.Helper()
	portal := passtest.New(t)
	w.gate, w.portal = true, portal.URL
	return &automated{instance: newInstanceWired(t, w), portal: portal}
}

// call makes one call of command with a pass and answers it, and again, which
// sends the same call with the same key.
func (in *automated) call(t *testing.T, command, variables string) (code int, answer string, again func() (int, string)) {
	t.Helper()
	body := callBody(t, declaredCalls(t)[command], variables)
	in.calls++
	claims := passtest.Claims("catalog "+command, "POST", "/api/manage/query", body)
	claims["call"] = in.calls
	headers := []string{"Authorization", "Bearer " + in.portal.Sign(t, claims),
		automation.KeyHeader, "r1/s1/" + strconv.Itoa(in.calls)}
	again = func() (int, string) { return in.send(t, "POST", "/api/manage/query", body, headers...) }
	code, answer = again()
	return code, answer, again
}

// automationBrokeOff holds a call and each repeat of its key to the answer of
// a call that broke off.
func automationBrokeOff(t *testing.T, in *automated, command, variables string) {
	t.Helper()
	code, answer, again := in.call(t, command, variables)
	for _, made := range []string{"the call", "made again", "and again"} {
		if code != http.StatusInternalServerError || !strings.Contains(answer, `"code":"`+automation.CodeKeyBrokenOff+`"`) {
			t.Errorf("%s of %s: %d %s", made, command, code, answer)
		}
		code, answer = again()
	}
}

// retrying wires the service's own retries with a bus that keeps what it is
// sent.
func retrying(b *recordingBus) wiring {
	return wiring{pipeline: func(st *store.Store) graph.Pipeline {
		return retry.New(st, processing.DefaultPolicy(), b, time.Minute)
	}}
}

// An automation retires by one command alone: a retry, of one title or of
// every failed step, refuses it where the step is retire, and nothing is
// written. An administrator retries it as before.
func TestAnAutomationDoesNotRetryRetire(t *testing.T) {
	in := wireAutomated(t)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step,
		status, attempts, failures, error) VALUES ('st-r', now(), now(), 'm1', 'retire', 'failed', 1, 1, 'held back')`)
	failed := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
			WHERE id = 'st-r' AND status = 'failed' AND error = 'held back'`)
	}
	for command, variables := range map[string]string{"retry": `{"id":"m1","step":"retire"}`, "retry all": `{"step":"retire"}`} {
		code, answer, again := in.call(t, command, variables)
		if code != http.StatusOK || !strings.Contains(answer, `"code":"refused"`) {
			t.Errorf("%s: %d %s", command, code, answer)
		}
		if code, b := again(); code != http.StatusOK || b != answer {
			t.Errorf("%s made again: %d %s", command, code, b)
		}
		if failed() != 1 {
			t.Fatalf("%s reset the retire step", command)
		}
	}
	code, b := keyedCommand(t, in.instance, "retry", "a-person", `{"id":"m1","step":"retire"}`)
	if code != http.StatusOK || !strings.Contains(b, `"retried":true`) || failed() != 0 {
		t.Errorf("an administrator's retry: %d %s", code, b)
	}
}

// Through the pass as for a person: a resolver that panics, a series of which
// the second episode fails and a retry of every failed step whose second batch
// fails are calls that broke off.
func TestAnAutomationsCallThatBrokeOff(t *testing.T) {
	t.Run("a panic", func(t *testing.T) {
		calls := 0
		in := automatedWith(t, wiring{pipeline: func(*store.Store) graph.Pipeline { return panicking{calls: &calls} }})
		automationBrokeOff(t, in, "retry", `{"id":"m1","step":"transcode"}`)
		if calls != 1 {
			t.Errorf("made %d times", calls)
		}
	})
	t.Run("a series", func(t *testing.T) {
		b := &recordingBus{}
		in := automatedWith(t, retrying(b))
		seriesWhoseSecondEpisodeFails(t, in.instance)
		automationBrokeOff(t, in, "reencode", `{"id":"s1"}`)
		if sent := b.take(); strings.Count(sent, "e1") != 1 || strings.Contains(sent, "e2") {
			t.Errorf("sent %q, want the first episode's once", sent)
		}
	})
	t.Run("a second batch", func(t *testing.T) {
		b := &recordingBus{}
		in := automatedWith(t, retrying(b))
		stepsWhoseSecondBatchFails(t, in.instance)
		automationBrokeOff(t, in, "retry all", `{}`)
		if sent := b.take(); strings.Count(sent, "; ")+1 != 200 {
			t.Errorf("sent %d events, want the first batch's once", strings.Count(sent, "; ")+1)
		}
	})
}

// unreadableEvents adds a film whose folder of events can't be read, as on a
// storage that answers an error.
func unreadableEvents(t *testing.T, in *instance) (id, dir string) {
	t.Helper()
	id = "7f0c2a4e-9a1b-4c3d-8e5f-0a1b2c3d4e5f"
	storetest.AddItem(t, in.st, id, "movie", "Another Film", "")
	pl, err := library.PlaceOf(context.Background(), in.st.Pool(), id)
	if err != nil {
		t.Fatal(err)
	}
	dir = library.PathsOf(in.cfg).ItemDir(pl)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("events", filepath.Join(dir, "events")); err != nil {
		t.Fatal(err)
	}
	return id, dir
}

// A hold and a release are answered as done where they were, whatever can be
// read of the title's folder afterwards.
func TestAHoldIsAnsweredFromItsOwnWrite(t *testing.T) {
	in := wireAutomated(t)
	id, _ := unreadableEvents(t, in.instance)
	held := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = '`+id+`' AND retirehold`)
	}
	for i, name := range []string{"hold", "unhold"} {
		want := 1 - i
		code, answer, again := in.call(t, name, `{"id":"`+id+`"}`)
		if code != http.StatusOK || strings.Contains(answer, `"errors"`) ||
			!strings.Contains(answer, `"hold":`+strconv.FormatBool(want == 1)) || held() != want {
			t.Errorf("%s: %d %s, held %d", name, code, answer, held())
		}
		if code, b := again(); code != http.StatusOK || b != answer {
			t.Errorf("%s made again: %d %s", name, code, b)
		}
	}
}

// What the service makes of an error without a code of its own stays in its
// log: an automation is told that the call failed, and nothing else. An
// administrator is told what went wrong, as before.
func TestAnAutomationIsToldNothingOfTheInside(t *testing.T) {
	in := automatedWith(t, retrying(&recordingBus{}))
	id, dir := unreadableEvents(t, in.instance)
	body := callBody(t, declaredCalls(t)["files"], `{"id":"`+id+`"}`)
	said := &syncLog{}
	log.SetOutput(said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	code, answer := in.automation(t, "files", "POST", "/api/manage/query", body)
	if code != http.StatusOK || !strings.Contains(answer, `"message":"failed"`) || !strings.Contains(answer, `"code":"failed"`) ||
		strings.Contains(answer, "events") || strings.Contains(answer, filepath.Base(dir)+"/") {
		t.Errorf("an automation: %d %s", code, answer)
	}
	if lines := said.String(); !strings.Contains(lines, "ops.nightly run r1 step s1 call 1: catalog files") ||
		!strings.Contains(lines, "the events of ") {
		t.Errorf("the log: %s", lines)
	}
	code, answer = in.send(t, "POST", "/api/manage/query", body, "Authorization", "Bearer "+in.iss.Admin(t))
	if code != http.StatusOK || !strings.Contains(answer, "the events of ") {
		t.Errorf("an administrator: %d %s", code, answer)
	}
	// A change that fails before it does anything is told the same way.
	code, answer, _ = in.call(t, "reencode", `{"id":"nothing-there"}`)
	if code != http.StatusOK || !strings.Contains(answer, `"message":"failed"`) || strings.Contains(answer, "unknown item") {
		t.Errorf("an automation's change: %d %s", code, answer)
	}
	if lines := said.String(); !strings.Contains(lines, "unknown item: nothing-there") {
		t.Errorf("the log: %s", lines)
	}
}

// Without migration 082 no hold says who set it, and an automation holds
// nothing.
func TestWithoutHoldOwnersAnAutomationHoldsNothing(t *testing.T) {
	in := wireAutomated(t)
	storetest.Exec(t, in.st, `DROP TRIGGER hold_released ON com_nalet_katalog_items`)
	storetest.Exec(t, in.st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN retireholdby, DROP COLUMN retireholdautomation`)
	for _, name := range []string{"hold", "unhold"} {
		code, answer, _ := in.call(t, name, `{"id":"m1"}`)
		if code != http.StatusOK || !strings.Contains(answer, `"code":"UNAVAILABLE"`) {
			t.Errorf("%s: %d %s", name, code, answer)
		}
		if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold`); n != 0 {
			t.Errorf("%s: %d titles are held", name, n)
		}
	}
}

// A person who holds what an automation holds takes the hold over: the
// automation releases it no more, neither the series nor an episode of it.
func TestAPersonTakesAnAutomationsHoldOver(t *testing.T) {
	in := wireAutomated(t)
	held := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id IN ('s1', 'e1') AND retirehold`)
	}
	if code, answer, _ := in.call(t, "hold", `{"id":"s1"}`); code != http.StatusOK || strings.Contains(answer, `"errors"`) {
		t.Fatalf("the automation's hold: %d %s", code, answer)
	}
	if code, b := keyedCommand(t, in.instance, "hold", "a-person", `{"id":"s1"}`); code != http.StatusOK ||
		strings.Contains(b, `"errors"`) {
		t.Fatalf("a person's hold: %d %s", code, b)
	}
	for _, id := range []string{"s1", "e1"} {
		code, answer, _ := in.call(t, "unhold", `{"id":"`+id+`"}`)
		if code != http.StatusOK || !strings.Contains(answer, `"code":"refused"`) || held() != 2 {
			t.Errorf("the automation's release of %s: %d %s, held %d", id, code, answer, held())
		}
	}
}
