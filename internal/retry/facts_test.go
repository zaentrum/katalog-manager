package retry

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// told sends the facts that wait and answers them, "item step outcome
// reason attempt run", sorted.
func told(t *testing.T, st *store.Store) string {
	t.Helper()
	var out []string
	for _, f := range factstest.Send(t, st) {
		out = append(out, strings.Join([]string{f.ItemID, f.Step, f.Outcome, orDash(f.Reason), fmt.Sprint(f.Attempt), orDash(f.RunID)}, " "))
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// asRun is a call an automation makes with its pass, of run.
func asRun(run string) context.Context {
	return auth.WithPrincipal(context.Background(), (&auth.Automation{Name: "ops.nightly", Run: run}).Principal())
}

// ends has item's step end, as its worker reports it.
func ends(t *testing.T, st *store.Store, item, step, status, message string) {
	t.Helper()
	var msg *string
	if message != "" {
		msg = &message
	}
	if err := processing.New(st.Pool()).WithPolicy(testPolicy).Upsert(context.Background(), item, step, status, msg, nil); err != nil {
		t.Fatalf("the %s step of %s ends %s: %v", step, item, status, err)
	}
}

// The reaper's failure of a silent step is its end once no attempt is left;
// a claim for a retry, of the sweep or an admin, is none, nor is a step put
// back because its trigger could not be sent, nor the scan step a claim sets
// done.
func TestOnlyTheReapersLastFailureIsTold(t *testing.T) {
	st := catalog(t)
	b := &bus{}
	s := newService(t, st, b)
	ctx := context.Background()
	const silent = `modifiedat = localtimestamp - interval '3 hours'`
	put(t, st, "m1", "transcode", "in_progress", silent+`, failures = 2, attempts = 3`)
	put(t, st, "m2", "transcode", "in_progress", silent)
	put(t, st, "e1", "scan", "failed", `failures = 1, lasterror = 'file missing'`)
	factstest.On(t, st)

	if reaped, _, err := s.Sweep(ctx); err != nil || reaped != 2 {
		t.Fatalf("Sweep: reaped %d, %v; want both", reaped, err)
	}
	if got := told(t, st); got != "m1 transcode failed timed-out 3 -" {
		t.Errorf("after the reaper:\n%s", got)
	}

	// the retry that is due: claimed, not sent, put back, claimed again, sent
	storetest.Exec(t, st, `UPDATE `+tbl+` SET nextretryat = now() - interval '1 second', factquiet = NULL
		WHERE item_id = 'm2' AND step = 'transcode'`)
	b.refuse = map[string]bool{"m2": true}
	if _, sent, err := s.Sweep(ctx); err != nil || sent != 0 {
		t.Fatalf("the sweep whose event cannot be sent: sent %d, %v", sent, err)
	}
	b.refuse = nil
	storetest.Exec(t, st, `UPDATE `+tbl+` SET nextretryat = now() - interval '1 second' WHERE item_id = 'm2' AND step = 'transcode'`)
	if _, sent, err := s.Sweep(ctx); err != nil || sent != 1 {
		t.Fatalf("the sweep that sends the retry: sent %d, %v", sent, err)
	}
	// an admin's retries: of an exhausted step, one that cannot be sent, and of
	// a failed scan, which the claim sets done
	b.refuse = map[string]bool{"m1": true}
	if res, err := s.RetryStep(ctx, "m1", "transcode"); err != nil || res.Retried {
		t.Fatalf("a retry that cannot be sent: %+v, %v", res, err)
	}
	b.refuse = nil
	if res, err := s.RetryStep(ctx, "m1", "transcode"); err != nil || !res.Retried {
		t.Fatalf("the retry of the exhausted step: %+v, %v", res, err)
	}
	if res, err := s.RetryStep(ctx, "e1", "scan"); err != nil || !res.Retried {
		t.Fatalf("the retry of the scan: %+v, %v", res, err)
	}
	if got := told(t, st); got != "" {
		t.Errorf("claims and steps put back are no ends, yet:\n%s", got)
	}
}

// A step's fact names the run of the automation that asked for the step: an
// automation's retry, retry of all failed, re-encode, queued re-encode and
// retry of the retire keep it in the step's row, the sweep's own retry leaves
// it, and anybody else's takes it away.
func TestAFactNamesTheRunThatAskedForItsStep(t *testing.T) {
	st := catalog(t)
	b := &bus{}
	s := newService(t, st, b)
	files := []string{"m1", "m2"}
	file(t, st, files...)
	put(t, st, "m1", "transcode", "failed", `failures = 3, lasterror = 'x'`)
	put(t, st, "m1", "subtitle", "failed", `failures = 3, lasterror = 'x'`)
	put(t, st, "m2", "transcode", "done", "")
	put(t, st, "m2", "package", "done", "")
	put(t, st, "m1", "retire", "failed", `failures = 1, lasterror = 'x'`)
	factstest.On(t, st)
	expect := func(what, want string) {
		t.Helper()
		if got := told(t, st); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", what, got, want)
		}
	}

	if res, err := s.RetryStep(asRun("run-1"), "m1", "transcode"); err != nil || !res.Retried {
		t.Fatalf("the automation's retry: %+v, %v", res, err)
	}
	// it fails, the sweep retries it by itself, and it is done: the run's still
	ends(t, st, "m1", "transcode", processing.StatusFailed, "ffmpeg exited 1")
	storetest.Exec(t, st, `UPDATE `+tbl+` SET nextretryat = now() - interval '1 second' WHERE item_id = 'm1' AND step = 'transcode'`)
	if _, sent, err := s.Sweep(context.Background()); err != nil || sent != 1 {
		t.Fatalf("the sweep: sent %d, %v", sent, err)
	}
	ends(t, st, "m1", "transcode", processing.StatusDone, "")
	expect("the automation's retry, and the sweep's after it", "m1 transcode done complete 1 run-1")

	// somebody else's retry: nobody's run
	storetest.Exec(t, st, `UPDATE `+tbl+` SET status = 'failed', failures = 3, factquiet = statement_timestamp()
		WHERE item_id = 'm1' AND step = 'transcode'`)
	if res, err := s.RetryStep(context.Background(), "m1", "transcode"); err != nil || !res.Retried {
		t.Fatalf("an admin's retry: %+v, %v", res, err)
	}
	ends(t, st, "m1", "transcode", processing.StatusDone, "")
	expect("an admin's retry after it", "m1 transcode done complete 1 -")

	if res, err := s.RetryFailed(asRun("run-2"), "subtitle"); err != nil || res.Retried != 1 {
		t.Fatalf("the automation's retry of all failed: %+v, %v", res, err)
	}
	ends(t, st, "m1", "subtitle", processing.StatusDone, "")
	expect("a retry of all failed", "m1 subtitle done complete 1 run-2")

	if res, err := s.ReencodeItem(asRun("run-3"), "m2"); err != nil || res.Reencoded != 1 {
		t.Fatalf("the automation's re-encode: %+v, %v", res, err)
	}
	ends(t, st, "m2", "transcode", processing.StatusDone, "")
	ends(t, st, "m2", "package", processing.StatusDone, "")
	expect("a re-encode", "m2 package done complete 1 run-3\nm2 transcode done complete 1 run-3")

	if res, err := s.EnqueueReencode(asRun("run-4"), graph.ReencodeRequest{Items: []string{"m2"}}); err != nil || res.Queued != 1 {
		t.Fatalf("the automation queues a re-encode: %+v, %v", res, err)
	}
	if p, err := s.DrainQueue(context.Background()); err != nil || p.Sent != 1 {
		t.Fatalf("the queue's pass: %+v, %v", p, err)
	}
	ends(t, st, "m2", "transcode", processing.StatusDone, "")
	ends(t, st, "m2", "package", processing.StatusDone, "")
	expect("a queued re-encode", "m2 package done complete 1 run-4\nm2 transcode done complete 1 run-4")

	if res, err := s.RetryStep(asRun("run-5"), "m1", "retire"); err != nil || !res.Retried {
		t.Fatalf("the automation's retry of the retire: %+v, %v", res, err)
	}
	ends(t, st, "m1", "retire", processing.StatusDone, "")
	expect("a retry of the retire", "m1 retire done complete 1 run-5")

	// a set-back that names nobody, a worker's or the pipeline's, takes the run
	// away
	storetest.Exec(t, st, `UPDATE `+tbl+` SET status = 'pending' WHERE item_id = 'm2' AND step = 'package'`)
	ends(t, st, "m2", "package", processing.StatusDone, "")
	expect("a step set back by nobody's run", "m2 package done complete 1 -")

	// and so does the pipeline's reset, of a step whose worker is running too
	storetest.Exec(t, st, `UPDATE `+tbl+` SET status = 'in_progress', runid = 'run-6' WHERE item_id = 'm2' AND step = 'transcode'`)
	if _, err := processing.New(st.Pool()).ResetForItems(context.Background(), []string{"m2"}, []string{"transcode"}); err != nil {
		t.Fatal(err)
	}
	ends(t, st, "m2", "transcode", processing.StatusDone, "")
	if got := told(t, st); strings.Contains(got, "run-") {
		t.Errorf("after the pipeline's reset:\n%s", got)
	}
}
