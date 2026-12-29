package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// toldOf sends the facts that wait and answers them, "item step outcome
// reason".
func toldOf(t *testing.T, st *store.Store) string {
	t.Helper()
	var out []string
	for _, f := range factstest.Send(t, st) {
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
