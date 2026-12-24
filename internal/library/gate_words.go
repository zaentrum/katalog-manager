package library

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// What the gate says to a person: an attribute, and its value. The contract's
// own reasons name fields of its records and stay in the service's log.

// ClosedCaptionsUntold begins why the gate keeps an original of whose closed
// captions its reads don't say that there are none: a read of every packet of
// its picture may let it go.
const ClosedCaptionsUntold = "closed captions: not known"

// FieldsUntold is why the gate keeps an original no read of every frame of
// which says that its picture holds no fields.
const FieldsUntold = "fields: not ruled out by a read of every frame"

// contractSaid is what a key no person's word lets go says to one, but the
// two an original's own records hold it by.
var contractSaid = map[string]string{
	"package":       "package: not complete as recorded",
	"records":       "records: incomplete, or they don't agree",
	"duration":      "length: not the original's, or not known",
	"copiedPicture": "picture: not known to be re-encoded",
	"sources":       "originals of the package: not known",
	"soundStart":    "start of the sound: not the original's, or not known",
	"pictures":      "number of pictures: not the original's, or not known",
}

// contractKept says why the contract's check held keeps an original whatever
// a person says of it, closed captions first (a read may let go of them), ""
// when it doesn't.
func contractKept(held map[string]string, captionsAsked bool) string {
	var out []string
	if _, ok := held["closedCaptions"]; ok && captionsAsked {
		out = append(out, ClosedCaptionsUntold)
	}
	for _, k := range contractNever {
		if _, ok := held[k]; ok && contractSaid[k] != "" {
			out = append(out, contractSaid[k])
		}
	}
	return strings.Join(out, "; ")
}

// contractReasons are the reasons of the contract's check held in its own
// words, for the service's log: each key, and why.
func contractReasons(held map[string]string) string {
	keys := make([]string, 0, len(held))
	for k := range held {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		if held[k] != "" {
			keys[i] = k + " (" + held[k] + ")"
		}
	}
	return strings.Join(keys, ", ")
}

// lossWords name what a package doesn't carry, by the names of the gate.
var lossWords = map[string]string{
	"maxAudioChannels": "more audio channels", "surround": "surround", "losslessAudio": "lossless audio",
	"objectAudio": "object audio", "hdr10Metadata": "HDR10 metadata", "dolbyVision": "Dolby Vision", "stereo3d": "3D",
	"imageSubtitles": "picture subtitles", "styledSubtitles": "styled subtitles", "fonts": "fonts",
	"closedCaptions": "closed captions", "maxVideoHeight": "picture height", "videoBitDepth": "bit depth",
	"subtitleTracks": "subtitle tracks", "commentaryTracks": "commentary tracks",
	"commentarySubtitles": "commentary subtitles", "audioDescriptionTracks": "audio description tracks",
	"interlaced": "fields", "hdr": "HDR", "frameRate": "frame rate", "maxVideoWidth": "picture width or shape",
	"videoRange": "picture range (SDR, HDR)", "hdr10Plus": "HDR10+ metadata", "chapters": "chapters",
	"pictureMetadata": "picture metadata, such as a crop", "alpha": "transparency", "chroma": "colour detail beyond 4:2:0",
	"programs": "more than one programme",
}

// streamWords name a stream of an original a package has less of, by the
// name of the gate before its index.
var streamWords = map[string]string{
	"audioTrack": "audio track", "audioChannels": "channels of audio track", "subtitleTrack": "subtitle",
	"styledSubtitle": "style of subtitle", "subtitleCues": "lines of subtitle", "font": "font", "attachment": "attached file",
	"dataStream": "data track",
}

// languageWords name the lists of languages of the gate.
var languageWords = map[string]string{
	"audioLanguages": "audio", "subtitleLanguages": "subtitles", "sdhSubtitleLanguages": "SDH subtitles",
	"forcedSubtitleLanguages": "forced subtitles",
}

// LossWords is the name n of the gate as a person reads it: "picture width or
// shape", "subtitle 4", "subtitles (de)"; n itself where it is none of the
// gate's.
func LossWords(n string) string {
	if w, ok := lossWords[n]; ok {
		return w
	}
	kind, of, ok := strings.Cut(n, ":")
	if w, known := streamWords[kind]; ok && known {
		// of a version of several originals the name says which, before the
		// index
		if i := strings.LastIndex(of, ":"); i >= 0 {
			return fmt.Sprintf("%s %s of original %s", w, of[i+1:], of[:i])
		}
		return w + " " + of
	}
	if w, known := languageWords[kind]; ok && known {
		return fmt.Sprintf("%s (%s)", w, of)
	}
	return n
}

// LossesWords are the names of the gate as a person reads them.
func LossesWords(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = LossWords(n)
	}
	return strings.Join(out, ", ")
}

// IsGateName reports whether n is a name the deletion gate gives: a flag or a
// count it compares, one it names of a whole picture or file, or, after a
// colon, a stream's index ("audioTrack:2", of a version of several originals
// with the original before it) or a language of a list ("subtitleLanguages:de").
func IsGateName(n string) bool {
	parts := strings.Split(n, ":")
	if len(parts) == 1 {
		_, ok := lossWords[n]
		return ok || slices.Contains(GateFlags, n)
	}
	for _, p := range parts[1:] {
		if !gateLanguage.MatchString(p) {
			return false
		}
	}
	_, stream := streamWords[parts[0]]
	return stream && len(parts) <= 3 || slices.Contains(lossLanguages, parts[0]) && len(parts) == 2
}
