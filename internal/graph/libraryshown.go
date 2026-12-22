package graph

import (
	"context"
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

// lossNames are the names of what a package doesn't carry; a loss not named
// here, such as a language's, is written as it is.
var lossNames = map[string]string{
	"maxAudioChannels": "more audio channels", "surround": "surround", "losslessAudio": "lossless audio",
	"objectAudio": "object audio", "hdr10Metadata": "HDR10 metadata", "dolbyVision": "Dolby Vision", "stereo3d": "3D",
	"imageSubtitles": "picture subtitles", "styledSubtitles": "styled subtitles", "fonts": "fonts",
	"closedCaptions": "closed captions", "maxVideoHeight": "picture height", "videoBitDepth": "bit depth",
	"subtitleTracks": "subtitle tracks", "commentaryTracks": "commentary tracks",
	"commentarySubtitles": "commentary subtitles", "audioDescriptionTracks": "audio description tracks",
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

// shown is the original's state, and the line under it ("" for none).
func (r *librarySourceResolver) shown() (state, line string) {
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
		var lost []string
		for _, l := range r.Lost() {
			if name, ok := lossNames[l]; ok {
				l = name
			}
			lost = append(lost, l)
		}
		if len(lost) > 0 {
			line = strings.TrimPrefix(line+" · not in the package: "+strings.Join(lost, ", "), " · ")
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
	return nonEmpty(line)
}

// shown is the version's state, and the line under it ("" for none).
func (r *libraryVersionResolver) shown() (state, line string) {
	switch r.m.State {
	case library.VersionBuilding:
		return "being made", ""
	case library.VersionTaken:
		return "original only", "No package. It plays from the original."
	case library.VersionComplete:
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
	return nonEmpty(line)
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
	return &extraResolver{m: x}, nil
}
