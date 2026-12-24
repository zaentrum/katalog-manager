package rest

import (
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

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
			if got := f.stepSays(t, c.step); strings.Contains(got, "waits_for") {
				t.Errorf("in reach, the %s step says %q still", c.step, got)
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
