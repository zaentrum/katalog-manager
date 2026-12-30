package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// toldOf sends the facts that wait and answers those of steps, "item step
// outcome reason".
func toldOf(t *testing.T, st *store.Store) string {
	t.Helper()
	var out []string
	for _, f := range factstest.Of(factstest.StepEnded, factstest.Send(t, st)) {
		out = append(out, strings.Join([]string{f.ItemID, f.Step, f.Outcome, f.Reason}, " "))
	}
	return strings.Join(out, "\n")
}

// The retire step's ends are told: the original deleted, and the failure after
// which no try is left. A failure with a try left is none, and neither is an
// original the deletion gate keeps.
func TestTheRetireJobsEndsAreTold(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		f := newRetireFixture(t)
		factstest.On(t, f.st)
		f.pass(t)
		if got, want := toldOf(t, f.st), rtFilm+" retire done complete"; got != want {
			t.Errorf("told:\n%s\nwant: %s", got, want)
		}
	})
	t.Run("kept", func(t *testing.T) {
		f := newRetireFixtureOf(t, fiveOne, stereo)
		factstest.On(t, f.st)
		if rep := f.pass(t); rep.Held != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		if got := toldOf(t, f.st); got != "" {
			t.Errorf("an original kept is no end of the step, told:\n%s", got)
		}
		if !strings.HasPrefix(f.step(t, rtFilm), "failed 1 ") {
			t.Errorf("the retire step: %s", f.step(t, rtFilm))
		}
	})
	t.Run("failed", func(t *testing.T) {
		f := newRetireFixture(t)
		factstest.On(t, f.st)
		if err := os.Remove(filepath.Join(f.versionDir, "hls/a0/seg0.m4s")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.r.Pass(context.Background()); err == nil {
			t.Fatal("a pass over a version with a file missing: no error")
		}
		if got := toldOf(t, f.st); got != "" {
			t.Errorf("a failure with a try left is no end, told:\n%s", got)
		}
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET failures = 2,
			nextretryat = now() - interval '1 second' WHERE step = 'retire'`)
		if _, err := f.r.Pass(context.Background()); err == nil {
			t.Fatal("the last try: no error")
		}
		if got, want := toldOf(t, f.st), rtFilm+" retire failed other"; got != want {
			t.Errorf("told:\n%s\nwant: %s", got, want)
		}
	})
}

// blockedBy waits until a session waits for a lock the transaction tx holds.
func blockedBy(t *testing.T, st *store.Store, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) > 0 {
			return
		}
	}
	t.Fatal("nobody waits for the transaction's lock")
}

// Covering an episode takes its row before its steps, as completing a version
// of it does (its package step is locked then, migration 088): the two wait for
// each other in one order, and neither is given up as a deadlock.
func TestCoveringTakesTheTitlesRowBeforeItsSteps(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, cvSeries, "series", "Show", "")
	for _, id := range []string{cvE15, cvE16} {
		storetest.AddItem(t, st, id, "episode", "E", cvSeries)
	}
	if err := processing.New(st.Pool()).Upsert(ctx, cvE16, "package", processing.StatusInProgress, nil, nil); err != nil {
		t.Fatal(err)
	}
	factstest.On(t, st)

	tx, err := storetest.OneConn(t, st).Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockTitleRow(ctx, tx, cvE16); err != nil {
		t.Fatal(err)
	}
	linked := make(chan error, 1)
	go func() {
		linked <- pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
			_, err := Link(ctx, tx, cvE15, cvE16)
			return err
		})
	}()
	blockedBy(t, st, tx)
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = 'x' WHERE item_id = $1 AND step = 'package'`,
		cvE16); err != nil {
		t.Errorf("the step of a title whose row is held: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Error(err)
	}
	if err := <-linked; err != nil {
		t.Errorf("Link: %v", err)
	}
}

// An episode another's file covers has no steps of a file of its own: that
// they do not apply is no end of any, nor is it when the cover is taken away.
func TestCoveringAnEpisodeIsNoEndOfItsSteps(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, cvSeries, "series", "Show", "")
	for _, id := range []string{cvE15, cvE16} {
		storetest.AddItem(t, st, id, "episode", "E", cvSeries)
	}
	steps := processing.New(st.Pool())
	for _, step := range []string{"transcode", "package", "subtitle"} {
		if err := steps.Upsert(ctx, cvE16, step, processing.StatusPending, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	factstest.On(t, st)
	if linked, err := Link(ctx, st.Pool(), cvE15, cvE16); err != nil || !linked {
		t.Fatalf("Link: %v, %v", linked, err)
	}
	if gone, err := Unlink(ctx, st.Pool(), []string{cvE16}, "that covered it was removed"); err != nil || len(gone) != 1 {
		t.Fatalf("Unlink: %v, %v", gone, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND status = 'not_applicable'`, cvE16); n < 3 {
		t.Fatalf("%d of the covered episode's steps do not apply", n)
	}
	if got := toldOf(t, st); got != "" {
		t.Errorf("told:\n%s", got)
	}
}
