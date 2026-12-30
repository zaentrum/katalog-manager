package graph

import (
	"context"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// What the library holds of a title in the words of the catalog console's tab
// files (the specification, "The catalog console", section files): an
// original's and a version's state with the line under it, and the sentence
// shown in place of the two tables. zae prints what an answer holds and works
// out none of these.

// The sentences in place of the originals and the versions.
const (
	seriesHasNoFile = "A series has no file of its own. Its episodes have theirs."
	noRecord        = "The library keeps no record of this title's versions."
)

// seasonNotHeld refuses a season's hold. The unhold command's plan says it too.
const seasonNotHeld = "A season cannot be held: it has no original of its own. Hold its series, or its episodes one by one."

// retriesFailed reports whether something reads a version whose check failed
// again: the verifier, of new versions or of those checked a while ago.
func retriesFailed(set library.Settings) bool {
	return set.V2() && (set.VerifyNew || set.VerifyAgain > 0)
}

// retriesOriginals reports whether something reads an original whose check
// failed again: the reading of those checked a while ago.
func retriesOriginals(set library.Settings) bool { return set.V2() && set.VerifyAgain > 0 }

// howWords says a failed check's kind of the file it names.
var howWords = map[string]string{
	library.HowHash:     "doesn't match its hash",
	library.HowMissing:  "is missing",
	library.HowUnlisted: "isn't in its list",
	library.HowUnread:   "can't be read",
}

// failureLine is the line under a failed check: the file and what it is, or
// the whole sentence where it names none, and, where it is read again, when.
func failureLine(file, how, sentence *string, again *time.Time, now time.Time) string {
	line := ""
	switch {
	case file != nil && how != nil && howWords[*how] != "":
		line = path.Base(*file) + " " + howWords[*how]
	case sentence != nil:
		line = *sentence
	}
	if again == nil {
		return line
	}
	left := again.Sub(now)
	var in string
	switch {
	case left > 48*time.Hour:
		in = strconv.Itoa(int(math.Ceil(left.Hours()/24))) + " d"
	case left >= time.Hour:
		in = strconv.Itoa(int(math.Ceil(left.Hours()))) + " h"
	default:
		in = strconv.Itoa(max(1, int(math.Ceil(left.Minutes())))) + " min"
	}
	return line + " · again in " + in
}

// shownDay is a moment's day as the console writes it, in UTC.
func shownDay(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2 Jan 2006")
}

// Note is the sentence shown in place of the title's originals and versions:
// null where there is a table to show.
func (r *itemLibraryResolver) Note() *string {
	var s string
	switch {
	case r.itemType == "series":
		s = seriesHasNoFile
	case len(r.versions) == 0 && len(r.sources) == 0:
		s = noRecord
	default:
		return nil
	}
	return &s
}

// shown is the original's state, and the line under it ("" for none): of one
// whose last check failed, what did not hold.
func (r *librarySourceResolver) shown() (state, line string) {
	state, line = r.told()
	switch r.m.State {
	case library.SourcePresent, library.SourceSuperseded, library.SourceRetiring:
		if r.m.FailedAt != nil {
			var again *time.Time
			if r.readAgain() {
				again = r.m.RetryAt
			}
			line = failureLine(r.m.ArrivalPath, r.m.FailedHow, r.m.Failure, again, time.Now())
		}
	}
	return state, line
}

// readAgain reports whether the reading reads the original again, whose last
// check failed: not one being deleted, which its retirement reads.
func (r *librarySourceResolver) readAgain() bool {
	return r.retries && r.m.State != library.SourceRetiring
}

// told is the original's state, and the line under it as long as no check of it
// failed.
func (r *librarySourceResolver) told() (state, line string) {
	switch r.m.State {
	case library.SourceRetiring:
		return "being deleted", ""
	case library.SourceRemoved:
		return "removed", ""
	case library.SourceSuperseded:
		if r.x != nil && r.x.Hold != nil {
			return "waits for an admin", *r.x.Hold
		}
		if r.x != nil && r.x.At != nil {
			return "replaced", "Another file took its place on " + shownDay(r.x.At) + "."
		}
		return "replaced", ""
	case library.SourceDeleted:
		line = shownDay(r.m.DeletedAt)
		if lost := r.Lost(); len(lost) > 0 {
			line = strings.TrimPrefix(line+" · not in the package: "+library.LossesWords(lost), " · ")
		}
		if r.m.Error != nil {
			line = strings.TrimPrefix(line+" · "+*r.m.Error, " · ")
		}
		return "deleted", line
	case library.SourcePresent:
		switch {
		case r.m.Error != nil:
			return "couldn't be deleted", *r.m.Error
		case r.held:
			return "held", "Not deleted while the hold is on."
		}
		return "kept", ""
	}
	return r.m.State, ""
}

func (r *librarySourceResolver) StateName() string {
	state, _ := r.shown()
	return state
}

func (r *librarySourceResolver) StateLine() *string {
	_, line := r.shown()
	return sentenceOf(r.cfg, nonEmpty(line))
}

// shown is the version's state, and the line under it ("" for none).
func (r *libraryVersionResolver) shown() (state, line string) {
	switch r.m.State {
	case library.VersionBuilding:
		return "being made", ""
	case library.VersionTaken:
		return "original only", "No package. It plays from the original."
	case library.VersionComplete:
		if r.m.FailedAt != nil {
			var again *time.Time
			if r.retries {
				again = r.m.RetryAt
			}
			return "verification failed", failureLine(r.m.FailedFile, r.m.FailedHow, r.m.Failure, again, time.Now())
		}
		if r.m.VerifiedAt == nil {
			return "not verified yet", ""
		}
		how := ""
		if r.m.VerifiedLevel != nil {
			how = map[string]string{"full": " · every file", "chain": " · the records only"}[*r.m.VerifiedLevel]
		}
		return "verified", shownDay(r.m.VerifiedAt) + how
	case library.VersionSuperseded:
		return "replaced", shownDay(r.m.SupersededAt)
	case library.VersionRemoved:
		return "removed", shownDay(r.m.RemovedAt)
	}
	return r.m.State, ""
}

func (r *libraryVersionResolver) StateName() string {
	state, _ := r.shown()
	return state
}

func (r *libraryVersionResolver) StateLine() *string {
	_, line := r.shown()
	return sentenceOf(r.cfg, nonEmpty(line))
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Extra is the extra of an id that is not removed, nil where there is none.
func (r *Resolver) Extra(ctx context.Context, args struct{ ID graphql.ID }) (*extraResolver, error) {
	if err := r.allow(ctx, "Query.extra"); err != nil {
		return nil, err
	}
	x, err := r.store.GetExtra(ctx, string(args.ID))
	if err != nil || x == nil || x.RemovedAt != nil {
		return nil, err
	}
	return &extraResolver{m: x, cfg: r.cfg}, nil
}
