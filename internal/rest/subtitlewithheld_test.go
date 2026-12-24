package rest

import (
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// steps puts the film's steps: "step status, step status", each with its times
// as every writer of the service sets them.
func (f *v2Film) steps(t *testing.T, steps string) {
	t.Helper()
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	for _, s := range strings.Split(steps, ", ") {
		if step, status, ok := strings.Cut(s, " "); ok {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status)
				VALUES ($1, now(), now(), $2, $1, $3)`, step, filmItem, status)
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
// no packager's turn while the storage is away; a file the service may not read
// fails their lookup as it does the packager's. Another worker's turn stays
// another's with either.
func TestNoPackagersTurnOnceATitleIsTakenIn(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	const waits, untold, others = "waits", "told of no packager", "another worker's"
	for steps, turn := range map[string]string{
		"": untold,
		"transcode done, package failed, takein done":      untold,
		"transcode skipped, package failed, takein done":   untold,
		"transcode done, package pending, takein done":     waits,
		"transcode done, package in_progress, takein done": waits,
		"transcode done, takein done":                      waits,
		"transcode done, package failed, takein pending":   waits,
		"transcode done, package failed, takein failed":    waits,
		"transcode done, package failed":                   waits,
		"transcode in_progress":                            others,
		"transcode done, package done":                     others,
		"transcode pending, package failed, takein done":   others,
	} {
		for err, status := range map[syscall.Errno]int{syscall.ESTALE: http.StatusServiceUnavailable, syscall.EACCES: http.StatusInternalServerError} {
			mended := looksFail(t, sub, err)
			f.steps(t, steps)
			code, body := f.record()
			mended()
			want := status
			if turn == others || turn == untold && err == syscall.ESTALE {
				want = http.StatusOK
			}
			if code != want || want == http.StatusOK && !strings.Contains(body, `"subtitleFilesWithheld":true`) {
				t.Errorf("%q, %v: %d %s, want %d", steps, err, code, body, want)
			}
		}
	}
}

// Another worker's record leaves what a waiting step says.
func TestAWithheldRecordLeavesWhatAWaitingStepSays(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	looksFail(t, sub, syscall.ESTALE)
	const says = "waits_for=storage subtitle_file=A Film (2024).de.srt"
	f.steps(t, "transcode in_progress, package pending")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = $1 WHERE step = 'package'`, says)
	if code, body := f.record(); code != http.StatusOK {
		t.Fatalf("the transcoder's turn: %d %s", code, body)
	}
	if got := f.stepSays(t, "package"); got != "pending|"+says {
		t.Errorf("after another worker's record the package step says %q", got)
	}
}
