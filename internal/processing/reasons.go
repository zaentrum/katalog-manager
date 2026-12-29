package processing

import (
	"slices"
	"strings"
)

// How a step ended (the outcome of its fact) and why (its reason code): the
// codes the pipeline knows, what a worker's report may name of them
// (reasonCode), and what is read of a step whose report named none.

// The outcomes of a step that ended.
const (
	OutcomeDone    = "done"
	OutcomeSkipped = "skipped"
	OutcomeFailed  = "failed"
)

// The reason codes. A reader takes one it does not know as other.
const (
	ReasonComplete       = "complete"
	ReasonCopied         = "copied"
	ReasonNoMatch        = "no-match"
	ReasonNoKey          = "no-key"
	ReasonNothingFound   = "nothing-found"
	ReasonNoSiblings     = "no-siblings"
	ReasonNotVideo       = "not-video"
	ReasonSwitchedOff    = "switched-off"
	ReasonFileMissing    = "file-missing"
	ReasonFileUnreadable = "file-unreadable"
	ReasonDiscImage      = "disc-image"
	ReasonRefused        = "refused"
	ReasonEncodeFailed   = "encode-failed"
	ReasonNotWhole       = "not-whole"
	ReasonTimedOut       = "timed-out"
	ReasonLookupFailed   = "lookup-failed"
	ReasonOther          = "other"
)

// The codes of each outcome.
var (
	doneReasons    = []string{ReasonComplete, ReasonCopied}
	skippedReasons = []string{ReasonNoMatch, ReasonNoKey, ReasonNothingFound, ReasonNoSiblings, ReasonNotVideo,
		ReasonSwitchedOff, ReasonOther}
	failedReasons = []string{ReasonFileMissing, ReasonFileUnreadable, ReasonDiscImage, ReasonRefused,
		ReasonEncodeFailed, ReasonNotWhole, ReasonTimedOut, ReasonLookupFailed, ReasonOther}
)

// ReportedReason is the reason code of a worker's report as the catalog keeps
// it: none where it names none, the code where it is one the pipeline knows,
// other for any else.
func ReportedReason(code string) string {
	switch code = strings.TrimSpace(code); {
	case code == "":
		return ""
	case slices.Contains(doneReasons, code), slices.Contains(skippedReasons, code), slices.Contains(failedReasons, code):
		return code
	}
	return ReasonOther
}

// NoKeyMessage is what the step tmdb says when there is no key to look a
// title up with.
const NoKeyMessage = "TMDB API key not configured"

// NoSiblingsDetails is what the analyzer says of a fingerprint pass of a title
// with no other episode to hold it against.
const NoSiblingsDetails = "no sibling episodes to fingerprint against"

// EndedStep is a step that ended, as the catalog keeps it.
type EndedStep struct {
	Step, Status   string
	Code           string // the reason code its report named; "" for none
	Error, Details string
}

// Outcome is how e ended and why. The status says the outcome: a video that
// was copied (not_applicable) is done. The reason is its report's code where
// the outcome has it; where the report named none it is read from the step,
// the status and the text, and what matches nothing is other.
func (e EndedStep) Outcome() (outcome, reason string) {
	switch e.Status {
	case StatusFailed:
		switch {
		case e.Code == "":
			return OutcomeFailed, failureReason(e.Step, e.Error)
		case slices.Contains(failedReasons, e.Code):
			return OutcomeFailed, e.Code
		}
		return OutcomeFailed, ReasonOther
	case StatusSkipped:
		switch {
		case e.Code == "":
			return OutcomeSkipped, e.skipReason()
		case slices.Contains(skippedReasons, e.Code):
			return OutcomeSkipped, e.Code
		}
		return OutcomeSkipped, ReasonOther
	}
	if e.Status == StatusNotApplicable || e.Code == ReasonCopied {
		return OutcomeDone, ReasonCopied
	}
	return OutcomeDone, ReasonComplete
}

// skipReason is why a step was skipped whose report named no code.
func (e EndedStep) skipReason() string {
	switch e.Step {
	case "tmdb":
		switch {
		case e.Error == NoKeyMessage:
			return ReasonNoKey
		case e.Error == "": // the reference database holds no such title
			return ReasonNoMatch
		}
	case "chromaprint":
		if e.Details == NoSiblingsDetails {
			return ReasonNoSiblings
		}
		return ReasonNothingFound
	case "tidb", "chapter", "blackframe", "silence", "subtitle":
		return ReasonNothingFound
	}
	return ReasonOther
}

// The texts the workers and katalog-manager write of a failed run, by the
// reason each one says: at the start of the error, at its end, or in the words
// before the first path it names. A text is read in that order: every reason's
// starts, then every reason's ends, then what stands in it.
var failureTexts = []struct {
	reason           string
	starts, ends, in []string
}{
	{reason: ReasonTimedOut, starts: []string{"timed out: "}, in: []string{" ran over "}},
	{reason: ReasonDiscImage, starts: []string{DiscImageReason}},
	{reason: ReasonRefused, ends: []string{"; kept the original"}},
	{reason: ReasonFileMissing, starts: []string{"source file missing: ", "source file gone during the encode: ",
		"source not found: ", "file missing: "}},
	{reason: ReasonFileUnreadable, starts: []string{"source file: ", "ffprobe: ", "the source is cut off: "}},
	{reason: ReasonNotWhole, starts: []string{"the package is shorter than its source", "the package has no sound and its source has"},
		in: []string{"is not whole: ", "not a whole version"}},
	{reason: ReasonEncodeFailed, ends: []string{"; nothing handed off"}, in: []string{" exited ", " made no progress for "}},
}

// failureReason is why a run of step failed, read from its error. A file's
// name does not decide it: an error names its files by their paths, and what
// follows the first one is not looked through.
func failureReason(step, msg string) string {
	for _, t := range failureTexts {
		for _, s := range t.starts {
			if strings.HasPrefix(msg, s) {
				return t.reason
			}
		}
	}
	for _, t := range failureTexts {
		for _, s := range t.ends {
			if strings.HasSuffix(msg, s) {
				return t.reason
			}
		}
	}
	words := beforePath(msg)
	for _, t := range failureTexts {
		for _, s := range t.in {
			if strings.Contains(words, s) {
				return t.reason
			}
		}
	}
	if step == "tmdb" || step == "tidb" {
		return ReasonLookupFailed
	}
	return ReasonOther
}

// beforePath is msg up to the first path it names: a slash that begins a word,
// or follows a storage's name (media:/…). A slash inside a word is none
// (versions/<id>).
func beforePath(msg string) string {
	for i := range len(msg) {
		if msg[i] == '/' && (i == 0 || strings.IndexByte(" '\"(=:", msg[i-1]) >= 0) {
			return msg[:i]
		}
	}
	return msg
}
