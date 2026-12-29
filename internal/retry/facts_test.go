package retry

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// noRetries is a service that retries nothing by itself.
func noRetries(st *store.Store, b *bus) *Service {
	policy := testPolicy
	policy.MaxAttempts = 1
	return New(st, policy, b, 30*time.Second)
}

const (
	retryInAnHour = `failures = 1, error = 'x exited 1', lasterror = 'x exited 1', nextretryat = now() + interval '1 hour'`
	silentRun     = `modifiedat = localtimestamp - interval '3 hours'`
	silentSend    = `modifiedat = localtimestamp - interval '3 hours', dispatchedat = now() - interval '3 hours'`
	forGood       = `failures = 3, error = 'x exited 1', lasterror = 'x exited 1'`
)

// A step that had not ended has not ended because an admin's retry of it could
// not be sent: it keeps the retry it had, one that was silent is retried a
// backoff later, and the sweep sends it; nothing is told. Where nothing is
// retried by itself it ends there, and that is told. One that had failed for
// good stays so, told before.
func TestAStepPutBackEndsOnlyWhereNothingRetriesIt(t *testing.T) {
	for _, c := range []struct {
		name, status, set string
		wait              float64 // the retry left, in seconds, with retries on; 0 none
		says              string
		ends              bool // told where nothing retries by itself
	}{
		{"failed, to be retried in an hour", "failed", retryInAnHour, 3600, "transcode is failed as it was", true},
		{"in progress, silent", "in_progress", silentRun, 60, "transcode is failed now, and is retried by itself later", true},
		{"waiting, silent", "pending", silentSend, 60, "transcode is failed now, and is retried by itself later", true},
		{"failed for good", "failed", forGood, 0, "transcode is failed as it was", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := catalog(t)
			b := &bus{refuse: map[string]bool{"m1": true}}
			s := newService(t, st, b)
			ctx := context.Background()
			put(t, st, "m1", "transcode", c.status, c.set)
			factstest.On(t, st)

			res, err := s.RetryStep(ctx, "m1", "transcode")
			if err != nil || res.Retried || !strings.HasSuffix(res.Message, c.says) {
				t.Fatalf("RetryStep: %+v, %v; want it to say %q", res, err, c.says)
			}
			if c.wait == 0 {
				if got := state(t, st, "m1", "transcode"); !strings.HasPrefix(got, "failed ") || !strings.HasSuffix(got, "retry=false sent=false") {
					t.Errorf("put back: %s", got)
				}
			} else if in := retryIn(t, st, "m1", "transcode"); in > c.wait || in < c.wait-30 {
				t.Errorf("retried in %.0f s, want %.0f", in, c.wait)
			}
			if got := told(t, st); got != "" {
				t.Errorf("nothing ended, yet:\n%s", got)
			}

			// the bus is back and the retry's time comes
			b.refuse = nil
			storetest.Exec(t, st, `UPDATE `+tbl+` SET nextretryat = nextretryat - interval '2 hours' WHERE item_id = 'm1'`)
			want := 0
			if c.wait > 0 {
				want = 1
			}
			if _, sent, err := s.Sweep(ctx); err != nil || sent != want {
				t.Errorf("the sweep after it: sent %d, %v; want %d", sent, err, want)
			}
		})
		t.Run(c.name+", nothing retried by itself", func(t *testing.T) {
			st := catalog(t)
			b := &bus{refuse: map[string]bool{"m1": true}}
			s := noRetries(st, b)
			put(t, st, "m1", "transcode", c.status, c.set)
			factstest.On(t, st)

			res, err := s.RetryStep(context.Background(), "m1", "transcode")
			if err != nil || res.Retried || strings.Contains(res.Message, "by itself") {
				t.Fatalf("RetryStep: %+v, %v", res, err)
			}
			if got := state(t, st, "m1", "transcode"); !strings.HasPrefix(got, "failed ") || !strings.HasSuffix(got, "retry=false sent=false") {
				t.Errorf("put back: %s", got)
			}
			want := ""
			if c.ends {
				want = "m1 transcode failed other 1 -"
			}
			if got := told(t, st); got != want {
				t.Errorf("told:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// Every other send that fails keeps to the same: a step that had ended stays as
// it was told, one that had not ends only where nothing retries it.
func TestEverySendThatFailsKeepsToWhatHadEnded(t *testing.T) {
	ctx := context.Background()
	refused := func() *bus { return &bus{refuse: map[string]bool{"m1": true, "m2": true}} }
	expect := func(t *testing.T, st *store.Store, want string) {
		t.Helper()
		if got := told(t, st); got != want {
			t.Errorf("told:\n%s\nwant:\n%s", got, want)
		}
	}
	keeps := func(t *testing.T, st *store.Store, item, step string) {
		t.Helper()
		if in := retryIn(t, st, item, step); in > 3600 || in < 3570 {
			t.Errorf("%s of %s is retried in %.0f s, want the hour it had", step, item, in)
		}
	}

	t.Run("a retry of all failed", func(t *testing.T) {
		st := catalog(t)
		s := newService(t, st, refused())
		put(t, st, "m1", "transcode", "failed", retryInAnHour)
		put(t, st, "m2", "subtitle", "failed", forGood)
		factstest.On(t, st)
		if res, err := s.RetryFailed(ctx, ""); err != nil || res.NotSent != 2 {
			t.Fatalf("RetryFailed: %+v, %v", res, err)
		}
		keeps(t, st, "m1", "transcode")
		expect(t, st, "")
	})
	t.Run("a retry of all failed, nothing retried by itself", func(t *testing.T) {
		st := catalog(t)
		s := noRetries(st, refused())
		put(t, st, "m1", "transcode", "failed", retryInAnHour)
		put(t, st, "m2", "subtitle", "failed", forGood)
		factstest.On(t, st)
		if res, err := s.RetryFailed(ctx, ""); err != nil || res.NotSent != 2 {
			t.Fatalf("RetryFailed: %+v, %v", res, err)
		}
		expect(t, st, "m1 transcode failed other 1 -")
	})
	// encode asks for m1 and m2 to be encoded again, neither of which is sent
	for name, encode := range map[string]func(t *testing.T, s *Service){
		"a re-encode": func(t *testing.T, s *Service) {
			for _, item := range []string{"m1", "m2"} {
				if res, err := s.ReencodeItem(ctx, item); err != nil || res.NotSent != 1 {
					t.Fatalf("ReencodeItem: %+v, %v", res, err)
				}
			}
		},
		"a queued re-encode": func(t *testing.T, s *Service) {
			if _, err := s.EnqueueReencode(ctx, graph.ReencodeRequest{Items: []string{"m1", "m2"}}); err != nil {
				t.Fatal(err)
			}
			if p, err := s.DrainQueue(ctx); err != nil || p.NotSent != 2 {
				t.Fatalf("DrainQueue: %+v, %v", p, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := catalog(t)
			s := newService(t, st, refused())
			file(t, st, "m1", "m2")
			put(t, st, "m1", "transcode", "failed", retryInAnHour)
			put(t, st, "m2", "transcode", "done", "")
			factstest.On(t, st)
			encode(t, s)
			keeps(t, st, "m1", "transcode")
			expect(t, st, "")
		})
		t.Run(name+", nothing retried by itself", func(t *testing.T) {
			st := catalog(t)
			s := noRetries(st, refused())
			file(t, st, "m1", "m2")
			put(t, st, "m1", "transcode", "pending", silentSend)
			put(t, st, "m2", "transcode", "done", "")
			factstest.On(t, st)
			encode(t, s)
			expect(t, st, "m1 transcode failed other 1 -")
		})
	}
	t.Run("the transcode that waited for the analyzer, nothing retried by itself", func(t *testing.T) {
		st := catalog(t)
		s := noRetries(st, refused())
		put(t, st, "m1", "transcode", "pending", "")
		factstest.On(t, st)
		if sent, err := s.SendWaitingTranscode(ctx, "m1"); !sent || err == nil {
			t.Fatalf("SendWaitingTranscode: %v, %v; want the refusal", sent, err)
		}
		expect(t, st, "m1 transcode failed other 1 -")
	})
	t.Run("the analysis of a new file, nothing retried by itself", func(t *testing.T) {
		st := catalog(t)
		s := noRetries(st, refused())
		put(t, st, "m1", "chapter", "done", "")
		put(t, st, "m1", "tidb", "pending", "")
		factstest.On(t, st)
		if _, _, err := s.AnalyzeReplaced(ctx, "m1", false); err != nil {
			t.Fatal(err)
		}
		expect(t, st, "m1 tidb failed lookup-failed 1 -")
	})
	for _, c := range []struct {
		name, says, want string
		service          func(st *store.Store, b *bus) *Service
	}{
		{"a take-in", "its step takein is failed: it is retried by itself later", "",
			func(st *store.Store, b *bus) *Service { return New(st, testPolicy, b, 30*time.Second) }},
		{"a take-in, nothing retried by itself", "its step takein is failed: retry it", "m1 takein failed other 0 -", noRetries},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := catalog(t)
			withOriginal(t, st, "m1", "m2")
			s := c.service(st, refused())
			// m2 was taken in once, of a file before this one
			put(t, st, "m2", "takein", "done", "")
			factstest.On(t, st)
			res, err := s.TakeInItem(ctx, "m1")
			if err != nil || res.Sent || !strings.HasSuffix(res.Message, c.says) {
				t.Fatalf("TakeInItem of m1: %+v, %v; want it to say %q", res, err, c.says)
			}
			res, err = s.TakeInItem(ctx, "m2")
			if err != nil || res.Sent || !strings.HasSuffix(res.Message, "its step takein is failed: retry it") {
				t.Fatalf("TakeInItem of m2: %+v, %v", res, err)
			}
			expect(t, st, c.want)
		})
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
