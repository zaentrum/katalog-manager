package processing

import "testing"

// The reason of a failed run whose report named no code is read from the text
// the workers and the catalog write of it: a row here is such a text as its
// writer words it.
func TestTheReasonOfAFailedRunIsReadFromItsText(t *testing.T) {
	for _, c := range []struct{ writer, step, text, reason string }{
		// the transcoder
		{"transcoder", "transcode", "source file missing: /media/a.mkv", ReasonFileMissing},
		{"transcoder", "transcode", "source file gone during the encode: /media/a.mkv: No such file or directory", ReasonFileMissing},
		{"transcoder", "transcode", "source file: [Errno 5] Input/output error: '/media/a.mkv'", ReasonFileUnreadable},
		{"transcoder", "transcode", "ffprobe: ffprobe exited 1: Invalid data found when processing input", ReasonFileUnreadable},
		{"transcoder", "transcode", "Dolby Vision profile 5 needs a tone-mapping encode; kept the original", ReasonRefused},
		{"transcoder", "transcode", "Dolby Vision profile 8: 0 of the first 24 decoded frames carry the RPU that libplacebo reshapes them with; kept the original", ReasonRefused},
		{"transcoder", "transcode", "hevc_nvenc made no progress for 600 s and was killed after 700s: (no stderr)", ReasonEncodeFailed},
		{"transcoder", "transcode", "hevc_nvenc exited 187 after 12s: Conversion failed!", ReasonEncodeFailed},
		{"transcoder", "transcode", "ffmpeg exited 1", ReasonEncodeFailed},
		{"transcoder", "transcode", "NVENC: no capable devices found; nothing handed off", ReasonEncodeFailed},
		{"transcoder", "transcode", "handoff: [Errno 28] No space left on device", ReasonOther},
		// the packager
		{"packager", "package", "source file missing: /media/a.mkv", ReasonFileMissing},
		{"packager", "package", "source not found: /media/a.mkv", ReasonFileMissing},
		{"packager", "package", "ffmpeg audio ran over 3600 s and was killed", ReasonTimedOut},
		{"packager", "package", "the subtitles' extraction ran over 600 s: killed", ReasonTimedOut},
		{"packager", "package", "ffmpeg video exited 1: Conversion failed!", ReasonEncodeFailed},
		{"packager", "package", "shaka-packager (video) exited -9: (no stderr)", ReasonEncodeFailed},
		{"packager", "package", "mkvextract exited 2: the file is damaged", ReasonEncodeFailed},
		{"packager", "package", "the package is shorter than its source: audio holds 10.0 s of 7200.0 s", ReasonNotWhole},
		{"packager", "package", "the package has no sound and its source has (1 track): package the title again", ReasonNotWhole},
		{"packager", "package", "the source is cut off: the file ends 1048576 bytes before its last element", ReasonFileUnreadable},
		{"packager", "package", "the staged package is not whole: video/1.m4s is missing", ReasonNotWhole},
		{"packager", "package", "the staged version is not whole: manifest.json is missing", ReasonNotWhole},
		{"packager", "package", "transcoder handoff: the sentinel names another source", ReasonOther},
		// the analyzer
		{"analyzer", "chromaprint", "file missing: [Errno 2] No such file or directory: '/media/a.mkv'", ReasonFileMissing},
		{"analyzer", "chromaprint", "no fingerprint could be made", ReasonOther},
		// katalog-manager
		{"reaper", "transcode", "timed out: no word from its worker for 1h (the step's timeout)", ReasonTimedOut},
		{"reaper", "package", "timed out: its trigger was sent again and no worker started it within 2h (the step's timeout)", ReasonTimedOut},
		{"reaper", "scan", "timed out: no word from its scanner for 30m (the scan's timeout)", ReasonTimedOut},
		{"reaper", "package", "timed out: no packager started on its transcode within 2h (the step's timeout)", ReasonTimedOut},
		{"discimage", "transcode", DiscImageReason, ReasonDiscImage},
		// anything else
		{"lookup", "tmdb", "tmdb: 500 Internal Server Error", ReasonLookupFailed},
		{"lookup", "tidb", "tidb: connection reset by peer", ReasonLookupFailed},
		{"nobody", "retire", "remove /media/a.mkv: permission denied", ReasonOther},
		{"nobody", "subtitle", "", ReasonOther},
		// a file's name says nothing
		{"transcoder", "transcode", "source file missing: media:/.work/incoming/The Film that ran over the Moon.mkv", ReasonFileMissing},
		{"packager", "package", "source file missing: media:/.work/incoming/Nobody exited the Film.mkv", ReasonFileMissing},
		{"packager", "package", "source not found: media:/.work/incoming/The Film ran over it.mkv", ReasonFileMissing},
		{"analyzer", "chromaprint", "file missing: [Errno 2] No such file or directory: 'media:/.work/incoming/The Film ran over it.mkv'", ReasonFileMissing},
		{"transcoder", "transcode", "source file: [Errno 5] Input/output error: 'media:/.work/incoming/The Film ran over it.mkv'", ReasonFileUnreadable},
		{"transcoder", "transcode", "handoff: [Errno 28] No space left on device: 'media:/.work/incoming/Nobody exited the Film.mkv'", ReasonOther},
		{"transcoder", "transcode", "handoff: [Errno 13] Permission denied: '/media/The Film is not whole: part 2.mkv'", ReasonOther},
		{"transcoder", "transcode", "handoff: cannot write /media/The Film made no progress for it.mkv", ReasonOther},
		{"packager", "package", "versions/91ab is there but not a whole version (no .complete): it is left", ReasonNotWhole},
		{"packager", "package", "versions/91ab with its package added is not whole: video/1.m4s", ReasonNotWhole},
	} {
		outcome, reason := EndedStep{Step: c.step, Status: StatusFailed, Error: c.text}.Outcome()
		if outcome != OutcomeFailed || reason != c.reason {
			t.Errorf("%s, %s %q: %s %s, want failed %s", c.writer, c.step, c.text, outcome, reason, c.reason)
		}
	}
}

// A report's own code goes before what its text says, where its outcome has
// it; one the outcome has not, or nobody knows, is other, but for a step done,
// which is complete or copied.
func TestAReportsReasonCode(t *testing.T) {
	for _, c := range []struct {
		step, status, code, error, details string
		outcome, reason                    string
	}{
		{"transcode", StatusDone, "", "", "", OutcomeDone, ReasonComplete},
		{"transcode", StatusDone, "copied", "", "", OutcomeDone, ReasonCopied},
		{"transcode", StatusDone, "brand-new", "", "", OutcomeDone, ReasonComplete},
		{"transcode", StatusNotApplicable, "", "", "", OutcomeDone, ReasonCopied},
		{"transcode", StatusFailed, "refused", "ffmpeg exited 1", "", OutcomeFailed, ReasonRefused},
		{"transcode", StatusFailed, "switched-off", "ffmpeg exited 1", "", OutcomeFailed, ReasonOther},
		{"transcode", StatusFailed, "brand-new", "ffmpeg exited 1", "", OutcomeFailed, ReasonOther},
		{"transcode", StatusSkipped, "not-video", "", "", OutcomeSkipped, ReasonNotVideo},
		{"subtitle", StatusSkipped, "switched-off", "", "", OutcomeSkipped, ReasonSwitchedOff},
		{"subtitle", StatusSkipped, "timed-out", "", "", OutcomeSkipped, ReasonOther},
		{"tmdb", StatusSkipped, "", NoKeyMessage, "", OutcomeSkipped, ReasonNoKey},
		{"tmdb", StatusSkipped, "", "", "", OutcomeSkipped, ReasonNoMatch},
		{"tmdb", StatusSkipped, "", "something else", "", OutcomeSkipped, ReasonOther},
		{"chromaprint", StatusSkipped, "", "", NoSiblingsDetails, OutcomeSkipped, ReasonNoSiblings},
		{"chromaprint", StatusSkipped, "", "", "", OutcomeSkipped, ReasonNothingFound},
		{"silence", StatusSkipped, "", "", "", OutcomeSkipped, ReasonNothingFound},
		{"package", StatusSkipped, "", "", "", OutcomeSkipped, ReasonOther},
	} {
		outcome, reason := EndedStep{Step: c.step, Status: c.status, Code: c.code, Error: c.error, Details: c.details}.Outcome()
		if outcome != c.outcome || reason != c.reason {
			t.Errorf("%s %s with code %q, error %q, details %q: %s %s, want %s %s", c.step, c.status, c.code, c.error, c.details,
				outcome, reason, c.outcome, c.reason)
		}
	}
	for code, want := range map[string]string{"": "", " ": "", "copied": "copied", " not-whole ": "not-whole", "brand-new": "other"} {
		if got := ReportedReason(code); got != want {
			t.Errorf("ReportedReason(%q) = %q, want %q", code, got, want)
		}
	}
}
