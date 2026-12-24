package rest

import (
	"context"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// stepSays is the film's step, as "status|details", "" when it has none.
func (f *v2Film) stepSays(t *testing.T, step string) string {
	t.Helper()
	var says string
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT COALESCE(max(status || '|' || COALESCE(details, '')), '')
		FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = $2`, filmItem, step).Scan(&says); err != nil {
		t.Fatal(err)
	}
	return says
}

// The step of a title that waits for a subtitle file names the file and what it
// waits for, and says neither once the file is told.
func TestAWaitingStepNamesTheSubtitleFile(t *testing.T) {
	f, sdir, sub := aTakenFilm(t)
	const storage = "waits_for=storage subtitle_file=A Film (2024).de.srt"
	const permission = "waits_for=permission subtitle_file=A Film (2024).de.srt"
	for _, c := range []struct {
		name, steps string
		err         error
		step, want  string
	}{
		{"a package enqueued", "transcode done, package pending", syscall.ESTALE, "package", "pending|" + storage},
		{"a package at work", "transcode done, package in_progress", syscall.EIO, "package", "in_progress|" + storage},
		{"a package not yet reported", "transcode done", syscall.ESTALE, "package", "pending|" + storage},
		{"a take-in", "transcode failed, takein pending", syscall.ESTALE, "takein", "pending|" + storage},
		{"a take-in of a failed package", "transcode done, package failed, takein in_progress", syscall.ESTALE, "takein", "in_progress|" + storage},
		{"a package enqueued again after a take-in", "transcode done, package pending, takein done", syscall.ESTALE, "package", "pending|" + storage},
		{"a file that may not be read", "transcode done, package pending", syscall.EACCES, "package", "pending|" + permission},
		{"a failed package keeps what it says", "transcode done, package failed", syscall.ESTALE, "package", "failed|"},
		{"a take-in that is done makes no package", "transcode done, takein done", syscall.ESTALE, "package", ""},
		{"no package before a transcode ended", "chapter pending", syscall.ESTALE, "package", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			mended := looksFail(t, sub, c.err)
			defer mended()
			f.steps(t, c.steps)
			f.record()
			if got := f.stepSays(t, c.step); got != c.want {
				t.Errorf("the %s step says %q, want %q", c.step, got, c.want)
			}
			mended()
			if code, body := f.record(); code != http.StatusOK {
				t.Fatalf("in reach: %d %s", code, body)
			}
			got := f.stepSays(t, c.step)
			if strings.Contains(got, "waits_for") {
				t.Errorf("in reach, the %s step says %q still", c.step, got)
			}
			// a step the title had stays
			if strings.Contains(c.steps, c.step+" ") && got == "" {
				t.Errorf("in reach, the %s step is gone", c.step)
			}
		})
	}
	// what a worker said of the step is kept
	f.steps(t, "transcode done, package done")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = 'subs=2' WHERE step = 'package'`)
	f.record()
	if got := f.stepSays(t, "package"); got != "done|subs=2" {
		t.Errorf("a done step says %q", got)
	}
	// a record that cannot be read is not called a subtitle file
	must(t, os.Remove(sdir+"/source.json"), os.Mkdir(sdir+"/source.json", 0o755))
	f.steps(t, "transcode done, package pending")
	f.record()
	if got := f.stepSays(t, "package"); got != "pending|waits_for=storage record=source.json" {
		t.Errorf("a record that cannot be read: the step says %q", got)
	}
}

// layoutWaits is how many titles a change of the library's layout waits for.
func (f *v2Film) layoutWaits(t *testing.T) int {
	t.Helper()
	titles, _, err := f.st.LayoutWaits(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return titles
}

// A package step made only to say that the title waits goes once the record is
// handed out with the file, and no layout change waits for it before. One that
// a writer took over stays.
func TestAStepMadeOnlyToSayAWaitGoes(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	const says = "pending|waits_for=storage subtitle_file=A Film (2024).de.srt"
	away := func(want string, waits int) (mended func()) {
		t.Helper()
		mended = looksFail(t, sub, syscall.ESTALE)
		for range 2 {
			if code, body := f.record(); code != http.StatusServiceUnavailable {
				t.Fatalf("out of reach: %d %s", code, body)
			}
		}
		if got, n := f.stepSays(t, "package"), f.layoutWaits(t); got != want || n != waits {
			t.Errorf("out of reach: the package step says %q and the layout waits for %d, want %q and %d", got, n, want, waits)
		}
		return mended
	}
	inReach := func(mended func(), want string, waits int) {
		t.Helper()
		mended()
		if code, body := f.record(); code != http.StatusOK {
			t.Fatalf("in reach: %d %s", code, body)
		}
		if got, n := f.stepSays(t, "package"), f.layoutWaits(t); got != want || n != waits {
			t.Errorf("in reach: the package step says %q and the layout waits for %d, want %q and %d", got, n, want, waits)
		}
	}

	// made, and nobody else's: it goes
	f.steps(t, "transcode skipped")
	inReach(away(says, 0), "", 0)

	// the promotion takes it over
	f.steps(t, "transcode done")
	mended := away(says, 0)
	if w := do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/transcode", `{"status": "done"}`, f.svc); w.Code != http.StatusOK {
		t.Fatalf("the transcode's report: %d %s", w.Code, w.Body)
	}
	if got, n := f.stepSays(t, "package"), f.layoutWaits(t); got != "pending|auto-promoted after transcode=done" || n != 1 {
		t.Errorf("promoted: the package step says %q and the layout waits for %d", got, n)
	}
	mended()
	inReach(away(says, 1), "pending|", 1)

	// a reset takes it over, and leaves what it says
	f.steps(t, "transcode done")
	mended = away(says, 0)
	if n, err := processing.New(f.st.Pool()).ResetForItems(t.Context(), []string{filmItem}, []string{"package"}); err != nil || n != 1 {
		t.Fatalf("the reset: %d, %v", n, err)
	}
	if n := f.layoutWaits(t); n != 1 {
		t.Errorf("reset: the layout waits for %d", n)
	}
	inReach(mended, "pending|", 1)

	// a step written without a time that says nothing is not one of these
	f.steps(t, "transcode done, package pending")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET modifiedat = NULL WHERE step = 'package'`)
	if n := f.layoutWaits(t); n != 1 {
		t.Errorf("a step without a time: the layout waits for %d", n)
	}
	inReach(func() {}, "pending|", 1)

	// nor is a take-in's
	f.steps(t, "takein pending")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET modifiedat = NULL`)
	mended = looksFail(t, sub, syscall.ESTALE)
	f.record()
	mended()
	f.record()
	if got := f.stepSays(t, "takein"); got != "pending|" {
		t.Errorf("a take-in's step without a time says %q, want it kept", got)
	}
}

// No step is made for a title whose removal has not committed.
func TestNoStepIsMadeForATitleBeingRemoved(t *testing.T) {
	f, _, _ := aTakenFilm(t)
	h := &Handlers{d: Deps{Store: f.st}}
	ctx := t.Context()
	tx, err := f.st.Pool().Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var pid int
	must(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	for _, sql := range []string{
		`SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`,
		`DELETE FROM com_nalet_katalog_items WHERE id = $1`,
	} {
		_, err := tx.Exec(ctx, sql, filmItem)
		must(t, err)
	}
	said := make(chan error, 1)
	go func() {
		said <- h.sayWaiting(ctx, filmItem, &outOfReach{"/x/a.de.srt", syscall.ESTALE})
	}()
	// until it waits for the removal, or is through beside it
	through := false
	for end := time.Now().Add(30 * time.Second); !through && storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		select {
		case err = <-said:
			through = true
		default:
		}
		if time.Now().After(end) {
			t.Fatal("it neither waits nor ends")
		}
	}
	must(t, tx.Commit(ctx))
	if !through {
		err = <-said
	}
	must(t, err)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`, filmItem); n != 0 {
		t.Errorf("%d steps of a removed title", n)
	}
}
