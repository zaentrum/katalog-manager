package rest

import (
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// steps puts the film's steps: "step status, step status".
func (f *v2Film) steps(t *testing.T, steps string) {
	t.Helper()
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	for _, s := range strings.Split(steps, ", ") {
		if step, status, ok := strings.Cut(s, " "); ok {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ($1, $2, $1, $3)`,
				step, filmItem, status)
		}
	}
}

// A record handed out without its subtitle files, to a worker that reads none,
// says so: a packager that reads it, its step changed between its two readings,
// waits and reads again. No other record says it.
func TestARecordWithoutItsSubtitleFilesSaysSo(t *testing.T) {
	f, sdir, sub := aTakenFilm(t)
	const says = `"subtitleFilesWithheld":true`
	mended := looksFail(t, sub, syscall.ESTALE)
	f.steps(t, "transcode in_progress")
	if code, body := f.record(); code != http.StatusOK || !strings.Contains(body, says) || strings.Contains(body, `"subtitleFiles":`) {
		t.Errorf("out of reach, the transcoder's turn: %d %s, want the record to say its files are withheld", code, body)
	}
	mended()
	if code, body := f.record(); code != http.StatusOK || strings.Contains(body, "Withheld") || !strings.Contains(body, sdir+"/subtitle-1.de.srt") {
		t.Errorf("in reach: %d %s, want the copy, and nothing withheld", code, body)
	}
	// one gone for good is left out, not withheld
	must(t, os.Remove(sub))
	if code, body := f.record(); code != http.StatusOK || strings.Contains(body, "Withheld") {
		t.Errorf("removed: %d %s, want nothing withheld", code, body)
	}
}

// A title taken in because its package failed, and one without step rows, are
// no packager's turn.
func TestNoPackagersTurnOnceATitleIsTakenIn(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	looksFail(t, sub, syscall.ESTALE)
	for steps, waits := range map[string]bool{
		"": false,
		"transcode done, package failed, takein done":      false,
		"transcode skipped, package failed, takein done":   false,
		"transcode done, package pending, takein done":     true,
		"transcode done, package in_progress, takein done": true,
		"transcode done, takein done":                      true,
		"transcode done, package failed, takein pending":   true,
		"transcode done, package failed, takein failed":    true,
		"transcode done, package failed":                   true,
	} {
		f.steps(t, steps)
		code, body := f.record()
		if waits != (code == http.StatusServiceUnavailable) ||
			!waits && (code != http.StatusOK || !strings.Contains(body, `"subtitleFilesWithheld":true`)) {
			t.Errorf("%q: %d %s, want that it waits: %v", steps, code, body, waits)
		}
	}
}
