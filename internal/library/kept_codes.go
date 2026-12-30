package library

import (
	"context"
	"log"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Why the gate keeps an original, as the codes a fact tells it by
// (catalog.original.settled, kept): never a sentence of the gate, a path or a
// text of a record.

// The codes of what the gate has a sentence for and no name.
const (
	keptPackage         = "package"               // no package record that can be read, or none that stands
	keptRecords         = "records"               // records that can't be read, have gaps or don't agree
	keptCopied          = "copiedPicture"         // a picture copied, or not known to be encoded
	keptSources         = "sources"               // the originals of the package not known
	keptSurround        = "surround"              // no 5.1 of the original's surround
	keptCaptionsUnknown = "closedCaptionsUnknown" // whether it carries closed captions not known
	keptFieldsUnknown   = "fieldsUnknown"         // a read of it that says nothing of fields
	keptSubtitles       = "subtitlesUnknown"      // what the package carries of its subtitles not known
	keptTracks          = "tracksUnknown"         // of which of its tracks the package's were made
	keptStreams         = "streamsUnknown"        // a stream no read was made for, or no telling which is the picture
	keptNoRecord        = "noRecord"              // no record of it at all
	keptGateFailed      = "gateFailed"            // the gate failed reading its records
)

// keptCodes are all the codes of a kept original, and whether one is of a
// stream or a language, which it may name after a colon. What the gate can keep
// an original for is here, or a test fails: a new name of the gate or of the
// contract's check is added to it.
var keptCodes = map[string]bool{
	// the contract's keys no person's word lets an original go by
	keptPackage: false, keptRecords: false, "duration": false, keptCopied: false, keptSources: false, "soundStart": false,
	"pictures": false, "interlaced": false, "closedCaptions": false,
	// what a package has less of
	keptSurround: false, "maxAudioChannels": false, "losslessAudio": false, "objectAudio": false, "hdr": false,
	"hdr10Metadata": false, "hdr10Plus": false, "dolbyVision": false, "stereo3d": false, "imageSubtitles": false,
	"styledSubtitles": false, "fonts": false, "maxVideoHeight": false, "maxVideoWidth": false, "videoBitDepth": false,
	"videoRange": false, "frameRate": false, "alpha": false, "chroma": false, "pictureMetadata": false, "chapters": false,
	"programs": false, "subtitleTracks": false, "commentaryTracks": false, "commentarySubtitles": false,
	"audioDescriptionTracks": false,
	"audioTrack":             true, "audioChannels": true, "subtitleTrack": true, "styledSubtitle": true, "subtitleCues": true,
	"font": true, "attachment": true, "dataStream": true,
	"audioLanguages": true, "subtitleLanguages": true, "sdhSubtitleLanguages": true, "forcedSubtitleLanguages": true,
	// what isn't known
	keptCaptionsUnknown: false, keptFieldsUnknown: false, keptSubtitles: false, keptTracks: false, keptStreams: false,
	keptNoRecord: false, keptGateFailed: false,
}

// ofStream is what a code may name after its colon: a stream's index or a
// language, after the original's id where the package is made of several. A
// language is two or three letters, then a script of four letters and a region
// of two letters or three digits, each only if there: nothing longer, which a
// name put in a record's language would be.
var ofStream = regexp.MustCompile(`^([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}:)?([0-9]{1,6}|[A-Za-z]{2,3}(-[A-Za-z]{4})?(-([A-Za-z]{2}|[0-9]{3}))?)$`)

// keptCode is the code of the gate's name n. A name put together with a text of
// a record that is neither an index nor a language is cut before its colon;
// what is no name of the gate then is records.
func keptCode(n string) string {
	name, of, colon := strings.Cut(n, ":")
	takes, known := keptCodes[name]
	switch {
	case !known:
		return keptRecords
	case colon && takes && ofStream.MatchString(of):
		return n
	}
	return name
}

// keptCodesOf are the codes of the gate's names, each once, in order; nil of
// none.
func keptCodesOf(names ...string) []string {
	var out []string
	for _, n := range names {
		out = append(out, keptCode(n))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// keepsFor are the codes of everything the gate keeps the original for, nil
// where it lets it go: what isn't known, what the package lacks beyond the
// spec, and what of the contract's check no person's word lets it go by.
func (g Gate) keepsFor() []string {
	if g.Keeps() == "" {
		return nil
	}
	names := g.Beyond()
	if g.Unknown != "" && g.unknownCode != "" {
		names = append(names, g.unknownCode)
	}
	if g.probeUnread {
		names = append(names, keptRecords)
	}
	for k := range g.contract {
		if NeverAccepted(k) {
			names = append(names, k)
		}
	}
	for i, n := range names {
		// carried only where the gate says where: else not known
		if n == "closedCaptions" && g.Captions == "" {
			names[i] = keptCaptionsUnknown
		}
	}
	if len(names) == 0 {
		names = []string{keptRecords} // it is kept, and never without a code
	}
	return keptCodesOf(names...)
}

// execer is what writes: the pool, or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// letGo empties what was told of why the originals ids of table were kept, as
// the gate lets them go: kept again, it is told again. It stops nothing: where
// it can't be written, the log says so.
func letGo(ctx context.Context, q execer, table string, ids ...string) {
	if len(ids) == 0 {
		return
	}
	if _, err := q.Exec(ctx, `UPDATE `+table+` SET keptfor = NULL WHERE id = ANY($1) AND keptfor IS NOT NULL`, ids); err != nil &&
		ctx.Err() == nil {
		log.Printf("library: that the gate lets go of %d originals could not be noted: %v", len(ids), err)
	}
}
