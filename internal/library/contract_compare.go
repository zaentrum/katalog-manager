package library

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// What a package has less of than its originals beyond what the essences
// say, as the contract's deletion check compares them: the length, the
// picture, each stream by itself, the chapters, the metadata of its light,
// and whether all that was read is of one file.

// noIndex stands for the index of a stream that gives none.
const noIndex = -1

// indexOf is the index a stream or a rendition gives under key, noIndex
// where it gives none.
func indexOf(x Doc, key string) int64 {
	if i, ok := contractCount(pyGet(x, key)); ok {
		return i
	}
	return noIndex
}

// indexText is an index as a key names it.
func indexText(i int64) string {
	if i == noIndex {
		return "None"
	}
	return strconv.FormatInt(i, 10)
}

// originalLengths is what lengths_of gives of an original, in seconds: its
// picture, each of its sounds by its index, the file, and the tolerance.
type originalLengths struct {
	picture float64
	sounds  map[int64]float64
	whole   float64
	slack   float64
}

// contractLengthsOf is the record logic's lengths_of; nil without a plan.
func contractLengthsOf(record, probe any) *originalLengths {
	plan := contractPlanOfRecord(pyDict(record), probe)
	if plan == nil {
		return nil
	}
	out := &originalLengths{picture: plan.end - plan.start, sounds: map[int64]float64{}, slack: contractTolerance(plan)}
	file, _ := contractSeconds(pyGet(pyDict(pyGet(pyDict(probe), "format")), "duration"))
	out.whole = math.Max(out.picture, file)
	whole := out.whole
	for _, st := range pyDocs(pyGet(pyDict(probe), "streams")) {
		if pyGet(st, "codec_type") != "audio" {
			continue
		}
		n, ok := contractSoundLength(st, plan)
		if !ok || n <= 0 {
			n = whole
		}
		out.sounds[indexOf(st, "index")] = n
	}
	for _, n := range out.sounds {
		out.whole = math.Max(out.whole, n)
	}
	return out
}

// contractRenditionLasts is the record logic's rendition_lasts.
func contractRenditionLasts(rendition Doc, least, most, slack float64) bool {
	ends, ok := contractNumber(pyGet(rendition, "durationMs"))
	return ok && countOr0(pyGet(rendition, "segments")) > 0 && least-slack <= ends/1000 && ends/1000 <= most+slack
}

// topRendition is a package's top video rendition, an empty one where it has
// none.
func topRendition(pkg Doc) Doc { return pyDict(itemAt(renditionsOf(pkg, "video"), 0)) }

// soundRenditions are a package's renditions of a sound, stereo and surround.
func soundRenditions(pkg Doc) []Doc {
	return append(pyDictsOf(any(renditionsOf(pkg, "audio"))), pyDictsOf(any(renditionsOf(pkg, "audioSurround")))...)
}

// contractLengthLost is the record logic's length_lost: why the package of a
// version isn't as long as its originals, "" where it is.
func contractLengthLost(records, probes []any, pkg Doc) string {
	var of []*originalLengths
	for i := range min(len(records), len(probes)) {
		o := contractLengthsOf(records[i], probes[i])
		if o == nil {
			of = nil
			break
		}
		of = append(of, o)
	}
	if len(of) == 0 {
		return "how long the original is can't be told"
	}
	var wholes, slacks []float64
	sounds, before := map[int64]float64{}, 0.0
	for _, o := range of {
		wholes, slacks = append(wholes, o.whole), append(slacks, o.slack)
		for i, n := range o.sounds {
			sounds[i] = before + n
		}
		before += o.whole
	}
	whole, slack, last := contractSum(wholes), contractSum(slacks), of[len(of)-1]
	picture := whole - last.whole + last.picture
	longest := picture
	for _, n := range sounds {
		longest = math.Max(longest, n)
	}
	length, ok := contractNumber(pyGet(pkg, "durationMs"))
	if length /= 1000; !ok || length < picture-slack || length > whole+slack || length < longest-slack {
		return fmt.Sprintf("the package says it is %s ms long, the original is %.3f s", pyRepr(pyGet(pkg, "durationMs")), whole)
	}
	top := topRendition(pkg)
	if !contractRenditionLasts(top, picture, whole, slack) {
		return fmt.Sprintf("its top video rendition does not say that it lasts to the end (%s ms)", pyRepr(pyGet(top, "durationMs")))
	}
	for _, a := range soundRenditions(pkg) {
		i := indexOf(a, "sourceStreamIndex")
		if ends, has := sounds[i]; has && !contractRenditionLasts(a, ends, whole, slack) {
			return fmt.Sprintf("its rendition of sound %s does not say that it lasts to the end (%s ms)", indexText(i),
				pyRepr(pyGet(a, "durationMs")))
		}
	}
	return ""
}

// contractOfOriginal is the record logic's of_original: whether a rendition, a
// script or a font of a package is of the original source; several: the
// package is made of more originals, and one that names none is of none.
func contractOfOriginal(x Doc, source any, several bool) bool {
	named, has := x.Get("sourceIds")
	return pyInList(source, pyList(named)) || (!several && !has)
}

// contractRenditionsOf is the record logic's renditions_of: the renditions a
// package has of a sound or a subtitle st of the original source, and those of
// them in its language, any where it tells none. A subtitle made from a file
// beside the original is of no stream.
func contractRenditionsOf(st, pkg Doc, source any, several bool) (of, same []Doc) {
	i := indexOf(st, "index")
	told, _ := contractLang(pyGet(pyDict(pyGet(st, "tags")), "language"))
	tracks := soundRenditions(pkg)
	if pyGet(st, "codec_type") != "audio" {
		tracks = slices.DeleteFunc(pyDictsOf(pyGet(pkg, "subtitles")), func(x Doc) bool { return pyHas(x, "fromSidecar") })
	}
	for _, x := range tracks {
		if i == noIndex || indexOf(x, "sourceStreamIndex") != i || !contractOfOriginal(x, source, several) {
			continue
		}
		of = append(of, x)
		if code, _ := contractLang(pyGet(x, "language")); told == nil || told == "und" || code == told {
			same = append(same, x)
		}
	}
	return of, same
}

// contractScriptsOf is the record logic's scripts_of: the scripts the
// subtitles entries of a package keep beside them of the original source.
func contractScriptsOf(entries []Doc, source any, several bool) []Doc {
	var out []Doc
	for _, y := range entries {
		x := pyDict(pyGet(y, "styled"))
		if hasPath(x) && pyIn(pyGet(x, "format"), contractStyledFormats) && contractOfOriginal(x, source, several) {
			out = append(out, x)
		}
	}
	return out
}

// contractAsForm is the record logic's as_form: whether a subtitle of a
// package is one of pictures, where pictures says so, or one of text.
func contractAsForm(x Doc, pictures bool) bool {
	format, isText := pyGet(x, "format").(string)
	return isText && slices.Contains(contractImageFormats, format) == pictures
}

// contractTracksLost is the record logic's tracks_lost: the streams of an
// original its package has none of, {key: why}, each by its index in the
// probe; several: the package is made of more originals than source, and the
// key names it too.
func contractTracksLost(probeV any, pkg Doc, source any, several bool) heldWhy {
	probe, out := pyDict(probeV), heldWhy{}
	for _, st := range pyDictsOf(pyGet(probe, "streams")) {
		i, kind, codec := indexOf(st, "index"), pyGet(st, "codec_type"), pyFormat(pyGet(st, "codec_name"))
		index := indexText(i)
		lost := func(key, format string, args ...any) {
			name := key + ":" + index
			if several {
				name = key + ":" + pyFormat(source) + ":" + index
			}
			out[name] = fmt.Sprintf(format, args...)
		}
		told, _ := contractLang(pyGet(pyDict(pyGet(st, "tags")), "language"))
		of, same := contractRenditionsOf(st, pkg, source, several)
		switch {
		case kind == "audio":
			most, okMost := contractMostChannels(same)
			had, _ := contractDigits(pyGet(st, "channels"))
			if len(same) == 0 {
				lost("audioTrack", "no rendition is of sound %s (%s, %s)", index, codec, pyFormat(told))
			} else if had == 0 || !okMost || most < had {
				hadText, mostText := "an untold number of", "None"
				if had > 0 {
					hadText = strconv.FormatInt(had, 10)
				}
				if okMost {
					mostText = strconv.FormatInt(most, 10)
				}
				lost("audioChannels", "sound %s has %s channels, its renditions %s at most", index, hadText, mostText)
			}
		case kind == "subtitle":
			pictures, form := contractSubtitleForm(pyGet(st, "codec_name")) == "image", "text"
			if pictures {
				form = "pictures"
			}
			if !slices.ContainsFunc(same, func(x Doc) bool { return contractAsForm(x, pictures) }) {
				lost("subtitleTrack", "no subtitle is of stream %s (%s, %s), as %s", index, codec, pyFormat(told), form)
			}
			if pyGet(contractProbeFacts(st), "styled") == true && len(contractScriptsOf(of, source, several)) == 0 {
				lost("styledSubtitle", "no subtitle keeps the script of the styled stream %s (%s, %s)", index, codec, pyFormat(told))
			}
		case kind == "attachment" && pyGet(contractProbeFacts(st), "font") == true:
			if i == noIndex || !slices.ContainsFunc(pyDictsOf(pyGet(pkg, "fonts")), func(x Doc) bool {
				return indexOf(x, "sourceStreamIndex") == i && hasPath(x) && contractOfOriginal(x, source, several)
			}) {
				lost("font", "no font file is of attachment %s (%s)", index, codec)
			}
		case kind == "attachment" || (kind == "video" && probeCover(st)):
			lost("attachment", "attachment %s (%s) is no font, and in no package", index, codec)
		case kind != "video" && !contractChapterTrack(st, probe):
			lost("dataStream", "stream %s (%s, %s) is in no package", index, pyFormat(kind), codec)
		}
	}
	return out
}

// contractFrameLost is the record logic's frame_lost.
func contractFrameLost(frame Doc) heldWhy {
	out := heldWhy{}
	if contractDolbyVision(frame) {
		out["dolbyVision"] = "its first frame has Dolby Vision, which no package does"
	}
	if contractStereo3D(frame) != nil {
		out["stereo3d"] = "its first frame has a word of two views, which no package does"
	}
	if contractHDR10Plus(frame) {
		out["hdr10Plus"] = "its first frame has HDR10+, which no package does"
	}
	if other := sideBeyond(frame, contractFrameSide); len(other) > 0 {
		out["pictureMetadata"] = "its first frame has what no package keeps: " + strings.Join(other, ", ")
	}
	return out
}

// widthSlack is how far a width may lie under the original's and be the same
// (WIDTH_SLACK).
const widthSlack = 2

// contractShapeLost is why a package's picture is not as wide as its
// original's is shown, or of another shape, "" where it is (picture_lost's
// maxVideoWidth).
func contractShapeLost(film, top Doc) string {
	told, ratio, shown := pyGet(film, "sample_aspect_ratio"), pyGet(top, "sampleAspectRatio"), pyGet(film, "display_aspect_ratio")
	had, has := contractShownWidth(pyGet(film, "width"), told), contractShownWidth(pyGet(top, "width"), ratio)
	if had == nil || has == nil || had.over(has.plus(widthSlack)) {
		return fmt.Sprintf("the original is shown %s wide, its package %s", had.text(), has.text())
	}
	count := func(v any) (pyNum, int64, string) {
		n, ok := contractCount(v)
		if !ok {
			return *pyWhole(0), 0, "None"
		}
		return *pyWhole(n), n, strconv.FormatInt(n, 10)
	}
	high, highN, highText := count(pyGet(film, "height"))
	less, lessN, lessText := count(pyGet(top, "height"))
	untold := highN == 0 || lessN == 0
	switch {
	case !contractSquare(told) && (noRatio(ratio) || untold || has.times(high).over(had.plus(widthSlack).times(less))):
		return fmt.Sprintf("the original's samples are %s, %s x %s as shown, its package's %s, %s x %s", pyFormat(told), had.text(),
			highText, pyRepr(ratio), has.text(), lessText)
	case untold || has.times(high).over(had.plus(widthSlack).times(less.plus(widthSlack))) ||
		had.times(less).over(has.plus(widthSlack).times(high.plus(widthSlack))):
		return fmt.Sprintf("the original is shown %s x %s, its package %s x %s: another shape", had.text(), highText, has.text(), lessText)
	case !noRatio(shown):
		wide := contractShownWidth(pyGet(film, "height"), shown)
		if wide == nil {
			wide = pyWhole(0)
		}
		if math.Abs(wide.minus(*had).float()) > widthSlack {
			return fmt.Sprintf("the original's samples are %s, %s x %s as shown, and its probe says it is shown %s", pyFormat(told),
				had.text(), highText, pyFormat(shown))
		}
	}
	return ""
}

// saidOrUntold is a range as a reason names it.
func saidOrUntold(v any) string {
	if !truthy(v) {
		return "not told"
	}
	return pyFormat(v)
}

// contractTopStep is the record logic's top_step_of: one over the frame rate
// the top rendition of a package is held to, and whether the probe of the
// original (film, its picture, in the container container) tells one. An
// r_frame_rate above the average is the one; below it, the average is where it
// has no more than one picture more than r_frame_rate holds in the stream's
// length. MPEG-1 alone has twice its rate there, in a transport or a program
// stream.
func contractTopStep(film Doc, container any) (float64, bool) {
	step, ok := frameStepOf(film)
	fastest, okFastest := frameStepOf(Doc{{"avg_frame_rate", pyGet(film, "r_frame_rate")}})
	if !ok || !okFastest {
		return 0, false
	}
	streamed := pyGet(film, "codec_name") == "mpeg1video" && pyIn(container, CaptionContainers[2:4])
	switch {
	case streamed && math.Abs(step/fastest-2) <= 2*rateSlack:
		return step, true
	case step > fastest*(1+rateSlack):
		return fastest, true
	case fastest > step*(1+rateSlack):
		seconds, told := contractSeconds(pyGet(film, "duration"))
		if !told || seconds <= 0 || seconds*(1/step-1/fastest) > 1+rateSlack {
			return 0, false
		}
	}
	return step, true
}

// contractPictureLost is the record logic's picture_lost: what the top video
// rendition of a package doesn't have as the original's picture does.
func contractPictureLost(probe any, pkg Doc, frames []Doc) heldWhy {
	film, out := contractFilmOf(probe), heldWhy{}
	if film == nil {
		return out
	}
	top := topRendition(pkg)
	step, okStep := contractTopStep(film, pyGet(pyDict(pyGet(pyDict(probe), "format")), "format_name"))
	rate, okRate := contractRateOf(pyGet(top, "frameRate"))
	if share := rate * step; !okStep || !okRate || share < 1-rateSlack || share > 1+rateSlack {
		out["frameRate"] = fmt.Sprintf("the original has %s frames a second, its r_frame_rate is %s, its package has %s",
			pyFormat(pyGet(film, "avg_frame_rate")), pyFormat(pyGet(film, "r_frame_rate")), pyRepr(pyGet(top, "frameRate")))
	}
	if why := contractShapeLost(film, top); why != "" {
		out["maxVideoWidth"] = why
	}
	var seen []Doc
	for _, x := range frames {
		if len(x) > 0 {
			seen = append(seen, x)
		}
	}
	light := contractVideoRange(film, seen)
	if light == "" || pyGet(top, "videoRange") != light {
		out["videoRange"] = fmt.Sprintf("the original's range is %s, its package's %s", saidOrUntold(light),
			saidOrUntold(pyGet(top, "videoRange")))
	} else if len(seen) < len(frames) {
		out["videoRange"] = "whether its first frame is of the range its probe says is not known: the scan of its packets doesn't say it"
	}
	videos := pyDocs(renditionsOf(pkg, "video"))
	if slices.ContainsFunc(seen, contractLit) && !contractSaysHDR10(videos) {
		out["hdr10Metadata"] = "its first frame has HDR10 metadata, and its package doesn't say that it has it"
	} else if light == "PQ" && pyGet(contractProbeFacts(film), "hdr10Metadata") != true && !contractSaysHDR10(videos) {
		out["hdr10Metadata"] = "whether its picture has HDR10 metadata is not known: its probe lists none, which may lie in the stream alone"
	}
	for k, why := range contractPictureUnseen(film) {
		out[k] = why
	}
	for _, frame := range seen {
		out.addAll(contractFrameLost(frame))
	}
	return out
}

// contractPictureOfAnother is the record logic's picture_of_another.
func contractPictureOfAnother(probes []any, pkg Doc) string {
	made := pyGet(topRendition(pkg), "sourceStreamIndex")
	i, ok := contractCount(made)
	for _, p := range probes {
		film := contractFilmOf(p)
		if film == nil {
			continue
		}
		if of, okOf := contractCount(pyGet(film, "index")); !ok || !okOf || i != of {
			return fmt.Sprintf("its top video rendition is made of stream %s, and the original's film is stream %s", pyRepr(made),
				pyRepr(pyGet(film, "index")))
		}
	}
	return ""
}

// contractCopiedPicture is the record logic's copied_picture.
func contractCopiedPicture(pkg Doc) string {
	encoder := pyGet(topRendition(pkg), "encoder")
	if pyIn(encoder, TranscoderEncoders) {
		return ""
	}
	return "its top video rendition is not known to be encoded (encoder " + pyRepr(encoder) + "): nothing proves a copy whole"
}

// contractSourcesUnnamed is the record logic's sources_unnamed: why the
// originals of a version are not known to be the ones its package was made
// of, "" where they are.
func contractSourcesUnnamed(version any, records []any, pkgV any) string {
	ids := pyList(pyGet(pyDict(version), "sourceIds"))
	seen := map[string]bool{}
	for _, v := range ids {
		if id, _ := v.(string); id != "" {
			seen[id] = true
		}
	}
	if len(ids) == 0 || len(seen) < len(ids) {
		return "the originals its version was made from can't be read"
	}
	of := make([]any, len(records))
	files := make([]fileTold, len(records))
	for i, r := range records {
		of[i], files[i] = pyGet(pyDict(r), "sourceId"), contractFileRecorded(pyGet(pyDict(r), "file"))
	}
	if !pyEqual(of, ids) {
		return "the source records are not those its version names"
	}
	pkg, isPkg := pkgV.(Doc)
	named, names := pkg.Get("sourceIds")
	if isPkg && (len(ids) > 1 || names) && !pyEqual(named, ids) {
		return fmt.Sprintf("the version is made of %d originals, and its package does not say that it is made of them", len(ids))
	}
	read := pyDict(pyGet(pyDict(pyGet(pkg, "scan")), "verified"))
	file := contractFileTold(read)
	if (pyHas(read, "qh1") || pyHas(read, "sizeBytes")) && !slices.Contains(files, file) {
		return "the file its package's scan read is none of the version's originals"
	}
	if isPkg && !names && !file.whole() {
		return "its package does not say what it was made of: neither its sources nor the file its scan read"
	}
	return ""
}

// contractChaptersLost is the record logic's chapters_lost.
func contractChaptersLost(version any, probes []any) string {
	had := 0
	for _, p := range probes {
		times := map[string]bool{}
		for n, c := range pyDictsOf(pyGet(pyDict(p), "chapters")) {
			if t, has := c.Get("start_time"); has {
				times[pyStr(t)] = true
			} else {
				times[fmt.Sprintf("no time %d", n)] = true
			}
		}
		had += len(times)
	}
	kept := map[int64]bool{}
	for _, c := range pyDictsOf(pyGet(pyDict(version), "chapters")) {
		if ms, ok := contractCount(pyGet(c, "startMs")); ok {
			kept[ms] = true
		}
	}
	if len(kept) < had {
		return fmt.Sprintf("the originals have %d chapters, the version keeps %d", had, len(kept))
	}
	return ""
}

// contractChaptersHidden is the record logic's chapters_hidden: why the probe
// of an original is not known to list all chapters of its file, of the scans
// of its packets that tell none.
func contractChaptersHidden(probeV any, scans []Doc) string {
	probe := pyDict(probeV)
	if pyGet(pyDict(pyGet(probe, "format")), "format_name") != CaptionContainers[0] {
		return ""
	}
	listed := int64(len(pyList(pyGet(probe, "chapters"))))
	for _, x := range scans {
		held, ok := contractCount(pyGet(x, "chapters"))
		if !ok {
			return "how many chapters its file holds is not told by the scan of its packets"
		}
		if held != listed {
			return fmt.Sprintf("its file holds %d chapters and its probe lists %d: it has more than one edition of them, chapters "+
				"in a chapter, two at one time or some no probe reads", held, listed)
		}
	}
	return ""
}

// contractLightLost is the record logic's light_lost: why the HDR10+ of an
// original's picture is lost, "" where it has none.
func contractLightLost(record Doc, probe any, plan *contractPlan, scans []any) string {
	film := contractFilmOf(probe)
	if film == nil {
		return ""
	}
	has := contractHDR10Plus(film) ||
		pyGet(pyDict(pyGet(contractPictureOf(pyGet(record, "streams")), "hdr")), "format") == "hdr10plus"
	none := false
	for _, x := range scans {
		said, given := pyDict(x).Get("hdr10plus")
		has = has || (given && said != false)
		none = none || contractScanTellsNone(x, plan)
	}
	if has {
		return "its picture carries HDR10+, which no package does"
	}
	if r := contractVideoRange(film, nil); r == "SDR" || r == "HLG" || none {
		return ""
	}
	return "whether its picture carries HDR10+ is not known: no scan of its packets looked for it"
}

// contractBytesDiffer is the record logic's bytes_differ: why the scan of an
// original's packets and the read-through of its frames are not known to be
// of the same bytes.
func contractBytesDiffer(plan *contractPlan, scans, packages []any) string {
	seen, read, both := map[string]bool{}, map[string]bool{}, false
	for _, x := range scans {
		if contractScanTellsNone(x, plan) {
			seen[contractSHA(x, "sha256")] = true
		}
	}
	for _, k := range packages {
		if contractFramesProven(k, plan) {
			read[contractSHA(pyGet(pyDict(pyGet(pyDict(k), "scan")), "verified"), "sha256")] = true
		}
	}
	for sha := range seen {
		both = both || read[sha]
	}
	if len(seen) > 1 || (len(seen) > 0 && len(read) > 0 && !both) {
		return "its caption scan and the read-through of its frames read other bytes: their sha256 differ"
	}
	return ""
}

// contractFileUnseen is the record logic's file_unseen: what the probe of an
// original says of its file that can't be held to a package.
func contractFileUnseen(probeV any) heldWhy {
	probe, out := pyDict(probeV), heldWhy{}
	for _, st := range pyDictsOf(pyGet(probe, "streams")) {
		if codec, profile := pyGet(st, "codec_name"), pyGet(st, "profile"); pyGet(st, "codec_type") == "audio" &&
			!contractSoundTold(codec, profile) {
			out["losslessAudio"] = fmt.Sprintf("whether sound %s (%s, %s) is lossless is not known", pyFormat(pyGet(st, "index")),
				pyFormat(codec), pyFormat(profile))
		}
	}
	many, ok := contractDigits(pyGet(pyDict(pyGet(probe, "format")), "nb_programs"))
	many = max(many, int64(len(pyList(pyGet(probe, "programs")))))
	if !ok {
		out["programs"] = "the file has an untold number of programmes, and a package is of one"
	} else if many > 1 {
		out["programs"] = fmt.Sprintf("the file has %d programmes, and a package is of one", many)
	}
	return out
}

// scansTold is what the scans of each original's packets that tell none say
// of it: its first frame by each of them (contractFramesTold), the lines of
// its subtitles (contractLinesTold) and where its streams start
// (contractStartsTold).
type scansTold struct {
	frames [][]Doc
	lines  []linesTold
	starts [][]map[int64]startTold
}

// contractCompared is the record logic's compared: what a version's package
// has less of than its originals beyond what the essences say. packages are
// the package records of every version of the title, told what the scans of
// the originals say.
func contractCompared(records, probes []any, pkgV any, packages []any, told scansTold) heldWhy {
	out := heldWhy{}
	pkg, ok := pkgV.(Doc)
	if !ok {
		return out
	}
	var starts []map[int64]startTold
	if len(told.starts) > 0 {
		starts = told.starts[0]
	}
	for key, why := range map[string]string{"duration": contractLengthLost(records, probes, pkg),
		"copiedPicture": contractCopiedPicture(pkg), "sources": contractPictureOfAnother(probes, pkg),
		"soundStart": contractSoundShifted(probes[:min(len(records), len(probes))], pkg, starts),
		"pictures":   contractPicturesLost(records, probes, pkg, packages)} {
		if why != "" {
			out[key] = why
		}
	}
	ids := make([]any, len(records))
	for n, r := range records {
		ids[n] = pyGet(pyDict(r), "sourceId")
	}
	out.addAll(contractCuesLost(ids, probes, pkg, told.lines))
	for n := range min(len(records), len(probes)) {
		var seen []Doc
		if n < len(told.frames) {
			seen = told.frames[n]
		}
		out.addAll(contractPictureLost(probes[n], pkg, seen))
		out.addAll(contractFileUnseen(probes[n]))
		out.addAll(contractTracksLost(probes[n], pkg, pyGet(pyDict(records[n]), "sourceId"), len(records) > 1))
	}
	return out
}
