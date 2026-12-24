package library

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// What an original and a package carry, computed from their own records, as
// the contract's deletion check computes both: a stated essence is trusted
// nowhere, only held to what its record makes of it.

// contractISO639 are the languages a file's three letters stand for.
var contractISO639 = map[string]string{
	"eng": "en", "ger": "de", "deu": "de", "fre": "fr", "fra": "fr", "ita": "it", "spa": "es", "jpn": "ja",
	"chi": "zh", "zho": "zh", "dut": "nl", "nld": "nl", "por": "pt", "rus": "ru", "pol": "pl", "cze": "cs",
	"ces": "cs", "ukr": "uk", "hin": "hi", "kor": "ko", "swe": "sv", "nor": "no", "nob": "nb", "dan": "da",
	"fin": "fi", "tur": "tr", "ara": "ar", "heb": "he", "hun": "hu", "gre": "el", "ell": "el", "rum": "ro",
	"ron": "ro", "tha": "th", "vie": "vi", "ind": "id", "may": "ms", "msa": "ms", "cat": "ca", "hrv": "hr",
	"slv": "sl", "slo": "sk", "slk": "sk", "srp": "sr", "bul": "bg", "est": "et", "lav": "lv", "lit": "lt",
	"ice": "is", "isl": "is", "fil": "fil", "tel": "te", "tam": "ta", "und": "und", "zxx": "zxx", "mul": "mul",
	"baq": "eu", "eus": "eu", "glg": "gl", "kan": "kn", "mal": "ml", "ben": "bn", "mar": "mr", "urd": "ur",
	"per": "fa", "fas": "fa", "wel": "cy", "cym": "cy", "arm": "hy", "hye": "hy", "geo": "ka", "kat": "ka",
	"mac": "mk", "mkd": "mk", "alb": "sq", "sqi": "sq", "tgl": "tl", "lao": "lo", "khm": "km", "bur": "my",
	"mya": "my", "sin": "si", "nep": "ne", "pan": "pa", "guj": "gu", "tib": "bo", "bod": "bo", "mon": "mn",
	"kaz": "kk", "uzb": "uz", "aze": "az", "bel": "be", "bos": "bs", "gle": "ga", "bre": "br", "ltz": "lb",
	"afr": "af", "swa": "sw", "zul": "zu", "xho": "xh", "amh": "am", "som": "so", "hau": "ha", "yor": "yo",
	"ibo": "ig", "epo": "eo", "lat": "la", "yid": "yi", "jav": "jv", "sun": "su", "mao": "mi", "mri": "mi",
	"grn": "gn", "que": "qu", "nno": "nn", "fao": "fo", "kal": "kl", "iku": "iu", "tat": "tt", "kur": "ku",
	"pus": "ps", "tuk": "tk", "kir": "ky", "tgk": "tg", "mlt": "mt", "roh": "rm", "sco": "sco", "haw": "haw",
}

var (
	langTwo   = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]{2,8})?$`)
	langThree = regexp.MustCompile(`^[a-z]{3}$`)
)

// contractLang is the record logic's lang: the language code, and the code
// the file carried where that was another; nil each where there is none.
func contractLang(raw any) (code, carried any) {
	if !truthy(raw) {
		return nil, nil
	}
	r := pyLower(pyStrip(pyStr(raw)))
	if langTwo.MatchString(r) {
		return r, nil
	}
	if c, ok := contractISO639[r]; ok {
		return c, r
	}
	if langThree.MatchString(r) {
		return r, nil
	}
	return "und", r
}

// The subtitles that are pictures and those that are styled, the sound that
// is lossless and that is known to be lossy, by ffprobe's codec_name (and
// DTS's by its profile), and the forms a package has them in.
var (
	contractImageSubs     = []string{"hdmv_pgs_subtitle", "dvd_subtitle", "dvb_subtitle", "xsub"}
	contractStyledSubs    = []string{"ass", "ssa"}
	contractLossless      = []string{"truehd", "mlp", "flac", "alac", "s302m", "wmalossless", "mp4als", "tak", "wavpack", "ape", "tta"}
	contractLossy         = []string{"aac", "aac_latm", "ac3", "eac3", "ac4", "mp1", "mp2", "mp3", "opus", "vorbis", "speex", "wmav1", "wmav2", "wmapro", "wmavoice", "pcm_alaw", "pcm_mulaw", "amr_nb", "amr_wb", "cook", "ra_144", "ra_288", "qdm2", "nellymoser", "atrac3", "atrac3p"}
	contractLossyDTS      = []string{"DTS", "DTS-ES", "DTS 96/24", "DTS-HD HRA", "DTS Express"}
	contractImageFormats  = []string{"pgs", "sup", "vobsub", "dvb"}
	contractStyledFormats = []string{"ass"}
	fontMIME              = regexp.MustCompile(`(?i)font|opentype|truetype|sfnt`)
	fontFile              = regexp.MustCompile(`(?i)\.(ttf|otf|ttc|woff2?)$`)
)

// contractFontNamed is the record logic's font_named.
func contractFontNamed(mime, filename any) bool {
	return (truthy(mime) && fontMIME.MatchString(pyStr(mime))) ||
		(truthy(filename) && fontFile.MatchString(pyStrip(pyStr(filename))))
}

// contractSoundKind is the record logic's sound_kind: whether a sound is
// lossless, and what object sound it has.
func contractSoundKind(codec, profile any) (lossless bool, object string) {
	c, p := pyLower(pyOrText(codec, "")), pyOrText(profile, "")
	lossless = slices.Contains(contractLossless, c) || (strings.HasPrefix(c, "pcm_") && !slices.Contains(contractLossy, c)) ||
		(c == "dts" && strings.Contains(p, "MA"))
	switch low := pyLower(p); {
	case strings.Contains(low, "atmos"):
		return lossless, "atmos"
	case strings.Contains(low, "dts:x"):
		return lossless, "dts-x"
	}
	return lossless, "none"
}

// contractSoundTold is the record logic's sound_told: whether it is known of
// a sound stream that it is lossless, or that it is not.
func contractSoundTold(codec, profile any) bool {
	lossless, _ := contractSoundKind(codec, profile)
	c := pyLower(pyOrText(codec, ""))
	return lossless || slices.Contains(contractLossy, c) || strings.HasPrefix(c, "adpcm_") ||
		(c == "dts" && pyIn(profile, contractLossyDTS))
}

// contractSubtitleForm is the record logic's subtitle_form.
func contractSubtitleForm(codec any) string {
	if slices.Contains(contractImageSubs, pyLower(pyOrText(codec, ""))) {
		return "image"
	}
	return "text"
}

var pixelDepth = regexp.MustCompile(`(9|1[0246]|48|64)(?:le|be)\n?$`)

// contractBitDepth is the record logic's bit_depth, nil untold.
func contractBitDepth(st Doc) any {
	if n, ok := contractDigits(pyGet(st, "bits_per_raw_sample")); ok && n > 0 {
		return n
	}
	pixels, _ := pyGet(st, "pix_fmt").(string)
	if m := pixelDepth.FindStringSubmatch(pixels); m != nil {
		n, _ := strconv.Atoi(m[1])
		return int64(min(16, n))
	}
	if pixels != "" && !strings.HasSuffix(pixels, "le") && !strings.HasSuffix(pixels, "be") {
		return int64(8)
	}
	return nil
}

// sideDataOf is one entry of a stream's side data: its type, and the entry.
type sideDataOf struct {
	kind  string
	entry Doc
}

// contractSideData is the record logic's side_data.
func contractSideData(st Doc) []sideDataOf {
	var out []sideDataOf
	for _, x := range pyDictsOf(pyGet(st, "side_data_list")) {
		out = append(out, sideDataOf{pyOrText(pyGet(x, "side_data_type"), ""), x})
	}
	return out
}

// sideSays reports whether a kind of the stream's side data has one of words
// in it.
func sideSays(st Doc, words ...string) bool {
	return slices.ContainsFunc(contractSideData(st), func(s sideDataOf) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s.kind, w) })
	})
}

// contractDolbyVisionTags are the codec tags that say Dolby Vision.
var contractDolbyVisionTags = []string{"dvh1", "dvhe", "dva1", "dvav", "dav1", "dvc1", "dvi1", "dovi"}

// contractDolbyVision is the record logic's dolby_vision.
func contractDolbyVision(st Doc) bool {
	for _, s := range contractSideData(st) {
		if k := pyLower(s.kind); strings.Contains(k, "dovi") || strings.Contains(k, "dolby vision") {
			return true
		}
	}
	return slices.Contains(contractDolbyVisionTags, pyLower(pyStrip(pyStr(pyGet(st, "codec_tag_string")))))
}

// contractTagsOf is the record logic's tags_of.
func contractTagsOf(st Doc, name string) []string {
	var out []string
	for _, f := range pyDict(pyGet(st, "tags")) {
		if pyLower(f.Key) == name && f.Value != nil && f.Value != "" {
			out = append(out, pyLower(pyStrip(pyStr(f.Value))))
		}
	}
	return out
}

var digitRuns = regexp.MustCompile(`[0-9]+`)

// contractStereo3D is the record logic's stereo3d: how a stream holds two
// views, nil for one.
func contractStereo3D(st Doc) any {
	var said []string
	for _, s := range contractSideData(st) {
		if strings.Contains(pyLower(s.kind), "stereo 3d") {
			said = append(said, pyLower(pyOrText(pyGet(s.entry, "type"), "unknown")))
		}
	}
	said = append(said, contractTagsOf(st, "stereo_mode")...)
	if len(digitRuns.FindAllString(pyStr(pyGet(st, "view_ids_available")), -1)) > 1 {
		said = append(said, "multiview")
	}
	for _, x := range said {
		if x != "mono" && x != "2d" {
			return x
		}
	}
	return nil
}

// The side data that says nothing a package loses, or that is compared by its
// own name, of a probe's picture and of its first frame; and the pixel
// formats of a picture that has no transparency.
var (
	contractPictureSide = []string{"Mastering display metadata", "Content light level metadata", "DOVI configuration record",
		"Stereo 3D", "HDR10+ Dynamic Metadata (SMPTE 2094-40)", "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "CPB properties",
		"Display Matrix"}
	contractFrameSide = []string{"Mastering display metadata", "Content light level metadata", "Dolby Vision RPU Data",
		"Dolby Vision Metadata", "Stereo 3D", "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "3x3 displaymatrix", "AVPanScan",
		"GOP timecode", "SMPTE 12-1 timecode", "Film grain parameters", "H.26[45] User Data Unregistered SEI message"}
	contractOpaque = regexp.MustCompile(`^(?:(yuvj?4(00|10|11|20|22|40|44)p|yuyv422|uyvy422|gray|gbrp|nv(12|16|20|21|24)|p[024]1[026]|x2(rgb|bgr)10|(rgb|bgr)(24|48))(9|1[0246])?(le|be)?)$`)
	// the pixel formats whose colour detail 4:2:0 holds whole (CHROMA_HELD)
	contractChromaHeld = regexp.MustCompile(`^(?:(yuv[aj]?420p|nv(12|21)|p01[026]|gray|ya)(8|9|1[0246])?(le|be)?)$`)
)

// sideBeyond are the kinds of a stream's side data that are not on the list
// known.
func sideBeyond(st Doc, known []string) []string {
	var out []string
	for _, s := range contractSideData(st) {
		if s.kind == "" {
			out = append(out, "without a name")
		} else if !slices.Contains(known, s.kind) {
			out = append(out, s.kind)
		}
	}
	return out
}

// contractPictureUnseen is the record logic's picture_unseen.
func contractPictureUnseen(film Doc) heldWhy {
	out := heldWhy{}
	var other []string
	if side, has := film.Get("side_data_list"); has {
		if _, ok := side.([]any); !ok {
			other = []string{"what can't be read"}
		} else {
			other = sideBeyond(film, contractPictureSide)
		}
	}
	if len(other) > 0 {
		out["pictureMetadata"] = "its probe lists beside its picture what no package keeps: " + strings.Join(other, ", ")
	}
	pixels := pyStr(pyGet(film, "pix_fmt"))
	if !contractOpaque.MatchString(pixels) ||
		slices.ContainsFunc(contractTagsOf(film, "alpha_mode"), func(x string) bool { return x != "0" }) {
		out["alpha"] = fmt.Sprintf("its picture is transparent, or may be (%s), and no package's is", pixels)
	}
	if !contractChromaHeld.MatchString(pixels) {
		out["chroma"] = fmt.Sprintf("its picture has more colour detail than 4:2:0, or may have (%s), and every encode is 4:2:0", pixels)
	}
	return out
}

// orFalse is v, false where there is none.
func orFalse(v any, has bool) any {
	if !has {
		return false
	}
	return v
}

// contractProbeFacts is the record logic's probe_facts: what a probe says of
// a stream that its record has to repeat.
func contractProbeFacts(st Doc) Doc {
	kind, codec := pyGet(st, "codec_type"), pyGet(st, "codec_name")
	tags := pyDict(pyGet(st, "tags"))
	code, carried := contractLang(pyGet(tags, "language"))
	out := Doc{{"kind", kind}, {"codec", codec}, {"language", []any{code, carried}}}
	switch kind {
	case "video":
		hdr10 := slices.ContainsFunc(contractSideData(st), func(s sideDataOf) bool {
			return (strings.Contains(s.kind, "Mastering display") || strings.Contains(s.kind, "Content light")) &&
				pyHas(s.entry, "side_data_type") && len(s.entry) > 1
		})
		out = append(out, Doc{{"cover", probeCover(st)}, {"width", pyGet(st, "width")}, {"height", pyGet(st, "height")},
			{"bitDepth", contractBitDepth(st)}, {"dolbyVision", contractDolbyVision(st)}, {"stereo3d", contractStereo3D(st)},
			{"hdr10Metadata", hdr10}}...)
	case "audio":
		channels, _ := contractDigits(pyGet(st, "channels"))
		lossless, object := contractSoundKind(codec, pyGet(st, "profile"))
		out = append(out, Doc{{"channels", max(channels, 1)}, {"sound", []any{lossless, object}}}...)
	case "subtitle":
		out = append(out, Doc{{"form", contractSubtitleForm(codec)},
			{"styled", slices.Contains(contractStyledSubs, pyLower(pyOrText(codec, "")))}}...)
	case "attachment":
		out = append(out, Field{"font", contractFontNamed(pyGet(tags, "mimetype"), pyGet(tags, "filename"))})
	}
	return out
}

// contractRecordFacts is the record logic's record_facts: the same of a
// stream of a source record.
func contractRecordFacts(x Doc) Doc {
	kind := pyGet(x, "type")
	out := Doc{{"kind", kind}, {"codec", pyGet(x, "codec")}, {"language", []any{pyGet(x, "language"), pyGet(x, "languageRaw")}}}
	switch kind {
	case "video":
		hdr := pyDict(pyGet(x, "hdr"))
		out = append(out, Doc{{"cover", orFalse(pyDict(pyGet(x, "dispositions")).Get("attachedPic"))},
			{"width", pyGet(x, "width")}, {"height", pyGet(x, "height")}, {"bitDepth", pyGet(x, "bitDepth")},
			{"dolbyVision", pyGet(hdr, "format") == "dolby-vision"}, {"stereo3d", pyGet(x, "stereo3d")},
			{"hdr10Metadata", saysHDR10Metadata(hdr)}}...)
	case "audio":
		out = append(out, Doc{{"channels", pyGet(x, "channels")}, {"sound", []any{pyGet(x, "lossless"), pyGet(x, "objectAudio")}}}...)
	case "subtitle":
		out = append(out, Doc{{"form", pyGet(x, "form")}, {"styled", pyGet(x, "styled")}}...)
	case "attachment":
		out = append(out, Field{"font", pyGet(x, "role") == "font" && !truthy(pyGet(x, "signature"))})
	}
	return out
}

// saysHDR10Metadata is whether a record's hdr has HDR10 metadata.
func saysHDR10Metadata(hdr Doc) bool {
	return truthy(pyGet(hdr, "masteringDisplay")) || truthy(pyGet(hdr, "contentLightLevel"))
}

// streamsByIndex are the streams of a record or a probe by their index, and
// whether each is an object that has one of its own.
func streamsByIndex(list []any) (by map[int64]Doc, readable, own bool) {
	by, readable, own = map[int64]Doc{}, true, true
	for _, e := range list {
		x, ok := e.(Doc)
		i, okIndex := contractCount(pyGet(x, "index"))
		_, twice := by[i]
		readable, own = readable && ok, own && okIndex && !twice
		by[i] = x
	}
	return by, readable, own
}

// contractRecordAgainstProbe is the record logic's record_against_probe: why
// a source record is not the one of the probe kept beside it, "" where it is.
func contractRecordAgainstProbe(record, probe any) string {
	streams, ok1 := pyGet(pyDict(record), "streams").([]any)
	of, ok2 := pyGet(pyDict(probe), "streams").([]any)
	mine, read1, own1 := streamsByIndex(streams)
	theirs, read2, own2 := streamsByIndex(of)
	if !ok1 || !ok2 || !read1 || !read2 {
		return "the streams of its record, or of its probe, can't be read"
	}
	if !own1 || !own2 {
		return "a stream of its record, or of its probe, has no index of its own"
	}
	var apart []int64
	for i := range mine {
		if _, has := theirs[i]; !has {
			apart = append(apart, i)
		}
	}
	for i := range theirs {
		if _, has := mine[i]; !has {
			apart = append(apart, i)
		}
	}
	if len(apart) > 0 {
		slices.Sort(apart)
		said := make([]string, len(apart))
		for n, i := range apart {
			said[n] = strconv.FormatInt(i, 10)
		}
		return "its record and its probe do not list the same streams: " + strings.Join(said, ", ")
	}
	for _, st := range pyDocs(of) {
		i, _ := contractCount(pyGet(st, "index"))
		facts, told := contractProbeFacts(st), contractRecordFacts(mine[i])
		if !pyEqual(pyGet(told, "kind"), pyGet(facts, "kind")) {
			return fmt.Sprintf("stream %d is %s by its probe, %s by its record", i, pyFormat(pyGet(facts, "kind")),
				pyFormat(pyGet(told, "kind")))
		}
		var other []string
		for _, f := range facts {
			if !contractSame(f.Value, pyGet(told, f.Key)) {
				other = append(other, f.Key)
			}
		}
		if len(other) > 0 {
			return fmt.Sprintf("its record says otherwise than its probe of stream %d: %s", i, strings.Join(other, ", "))
		}
	}
	return ""
}

// ffprobeLeast is the lowest release of ffprobe a probe is taken from
// (FFPROBE_LEAST).
var ffprobeLeast = [2]int{7, 1}

var ffprobeRelease = regexp.MustCompile(`^ffprobe version n?([0-9]{1,3})\.([0-9]{1,3})(?:[^0-9]|$)`)

// contractProbeUnsure is the record logic's probe_unsure: why the probe kept
// beside a source record may not say all that its file holds, "" where it
// does.
func contractProbeUnsure(record, probe Doc) string {
	listed := len(pyList(pyGet(probe, "streams")))
	many, ok := contractDigits(pyGet(pyDict(pyGet(probe, "format")), "nb_streams"))
	if pyHas(probe, "error") {
		return "its probe holds an error: it was not read to its end"
	}
	if !ok || many != int64(listed) {
		counts := "none"
		if ok {
			counts = strconv.FormatInt(many, 10)
		}
		return fmt.Sprintf("its probe lists %d streams, and counts %s", listed, counts)
	}
	version := pyGet(pyDict(pyGet(record, "probe")), "version")
	text, _ := version.(string)
	if m := ffprobeRelease.FindStringSubmatch(text); m != nil {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		if major > ffprobeLeast[0] || (major == ffprobeLeast[0] && minor >= ffprobeLeast[1]) {
			return ""
		}
	}
	return fmt.Sprintf("its probe is not known to be of an ffprobe of %d.%d or later (%s)", ffprobeLeast[0], ffprobeLeast[1],
		pyRepr(version))
}

// sortedSet are the values of items, each once, in order.
func sortedSet(items []string) []any {
	sort.Strings(items)
	out := []any{}
	for i, s := range items {
		if i == 0 || s != items[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// langsOf are the languages of the items that have one and that keep takes.
func langsOf(items []Doc, keep func(Doc) bool) []any {
	var out []string
	for _, x := range items {
		if v := pyGet(x, "language"); truthy(v) && keep(x) {
			code, _ := contractLang(v)
			out = append(out, code.(string))
		}
	}
	return sortedSet(out)
}

func anyItem(Doc) bool { return true }

// purposeIs takes the items of one of purposes.
func purposeIs(purposes ...string) func(Doc) bool {
	return func(x Doc) bool { return pyIn(pyGet(x, "purpose"), purposes) }
}

// howMany is how many of items keep takes.
func howMany(items []Doc, keep func(Doc) bool) int64 {
	n := int64(0)
	for _, x := range items {
		if keep(x) {
			n++
		}
	}
	return n
}

// contractTrackEssence is the record logic's track_essence.
func contractTrackEssence(audio, subs []Doc, closedCaptions bool) Doc {
	return Doc{{"commentarySubtitles", howMany(subs, purposeIs("commentary"))},
		{"audioDescriptionTracks", howMany(audio, purposeIs("description"))},
		{"sdhSubtitleLanguages", langsOf(subs, purposeIs("sdh"))},
		{"forcedSubtitleLanguages", langsOf(subs, purposeIs("forced", "signs-songs"))},
		{"closedCaptions", closedCaptions}}
}

// contractMostChannels is the record logic's most_channels: 0 of no track,
// none where a track doesn't say how many it has.
func contractMostChannels(tracks []Doc) (int64, bool) {
	most, ok := int64(0), true
	for _, x := range tracks {
		n, read := contractCount(pyGet(x, "channels"))
		most, ok = max(most, n), ok && read
	}
	return most, ok
}

// channelFacts are maxAudioChannels and surround of the most channels of the
// tracks, null each where that isn't told.
func channelFacts(tracks []Doc) Doc {
	most, ok := contractMostChannels(tracks)
	if !ok {
		return Doc{{"maxAudioChannels", nil}, {"surround", nil}}
	}
	return Doc{{"maxAudioChannels", most}, {"surround", most > 2}}
}

// contractSourceEssence is the record logic's source_essence: what a file
// carries, of its record's streams and its probe's chapters.
func contractSourceEssence(streamsV, chapters any, off []string, plan *contractPlan) Doc {
	streams := pyDocs(streamsV)
	of := func(kind string) (out []Doc) {
		for _, x := range streams {
			if pyGet(x, "type") == kind {
				out = append(out, x)
			}
		}
		return out
	}
	a, sub, attachments := of("audio"), of("subtitle"), of("attachment")
	v0 := contractPictureOf(streamsV)
	hdr := pyDict(pyGet(v0, "hdr"))
	words := func(items []Doc) []any {
		var out []string
		for _, x := range items {
			if s, _ := pyGet(x, "language").(string); s != "" {
				out = append(out, s)
			}
		}
		return sortedSet(out)
	}
	any1 := func(items []Doc, is func(Doc) bool) bool { return slices.ContainsFunc(items, is) }
	has := func(key string) func(Doc) bool { return func(x Doc) bool { return truthy(pyGet(x, key)) } }
	order := pyGet(v0, "fieldOrder")
	windows, hasWindows := v0.Get("captionWindows")
	out := append(channelFacts(a), Doc{
		{"losslessAudio", any1(a, has("lossless"))},
		{"objectAudio", any1(a, func(x Doc) bool { return pyIn(pyGet(x, "objectAudio"), []string{"atmos", "dts-x"}) })},
		{"maxVideoHeight", pyGet(v0, "height")}, {"videoBitDepth", pyGet(v0, "bitDepth")},
		{"hdr10Metadata", saysHDR10Metadata(hdr)},
		{"dolbyVision", pyGet(hdr, "format") == "dolby-vision"}, {"stereo3d", truthy(pyGet(v0, "stereo3d"))},
		{"interlaced", (truthy(order) && !pyIn(order, []string{"progressive", "unknown"})) ||
			(hasWindows && contractCountsFields(windows))},
		{"audioLanguages", words(a)}, {"subtitleLanguages", words(sub)},
		{"subtitleTracks", int64(len(sub))},
		{"imageSubtitles", any1(sub, func(x Doc) bool { return pyGet(x, "form") == "image" })},
		{"styledSubtitles", any1(sub, has("styled"))},
		{"fonts", any1(attachments, func(x Doc) bool { return pyGet(x, "role") == "font" })},
		{"chapters", truthy(chapters)},
		{"commentaryTracks", howMany(a, purposeIs("commentary"))}}...)
	captions := has("closedCaptions")
	out = append(out, contractTrackEssence(a, sub, captions(v0) || any1(sub, captions) || any1(of("data"), captions))...)
	if contractCaptionsKnown(streamsV, off, plan) {
		out = append(out, Field{"closedCaptionsKnown", true})
	}
	return out
}

// renditionsOf are the renditions a package lists under key.
func renditionsOf(pkg Doc, key string) []any {
	return pyList(pyGet(pyDict(pyGet(pkg, "renditions")), key))
}

// contractSaysHDR10 is the record logic's says_hdr10: whether the top one of a
// package's video renditions is in PQ, and every one of them in PQ says that
// it carries the original's HDR10 metadata.
func contractSaysHDR10(videos []Doc) bool {
	if len(videos) == 0 || pyGet(videos[0], "videoRange") != "PQ" {
		return false
	}
	return !slices.ContainsFunc(videos, func(x Doc) bool {
		return pyGet(x, "videoRange") == "PQ" && pyGet(x, "hdr10Metadata") != true
	})
}

// hasPath reports whether a file a package lists has a path.
func hasPath(x Doc) bool {
	p, _ := pyGet(x, "path").(string)
	return pyStrip(p) != ""
}

// contractPackageEssence is the record logic's package_essence: what a
// package carries, of its renditions, subtitles and fonts, for the original
// of the essence source, whose record's streams are streams (nil: none
// given).
func contractPackageEssence(man any, source Doc, streams any) Doc {
	pkg := pyDict(man)
	vids, auds, more := pyDocs(renditionsOf(pkg, "video")), pyDocs(renditionsOf(pkg, "audio")), pyDocs(renditionsOf(pkg, "audioSurround"))
	subs, files := pyDocs(pyGet(pkg, "subtitles")), pyDocs(pyGet(pkg, "fonts"))
	every := append(slices.Clone(auds), more...)
	var v0 Doc
	if len(vids) > 0 {
		v0 = vids[0]
	}
	codec, _ := pyGet(v0, "codec").(string)
	copiedPQ := pyGet(v0, "encoder") == "copy" && pyGet(v0, "videoRange") == "PQ"
	// which streams of the source its styled originals and its fonts were
	// taken from; -1: one that names none
	taken := func(items []Doc, is func(Doc) bool) map[int64]bool {
		out := map[int64]bool{}
		for _, x := range items {
			if is(x) {
				i, ok := contractCount(pyGet(x, "sourceStreamIndex"))
				if !ok {
					i = -1
				}
				out[i] = true
			}
		}
		return out
	}
	carried := func(taken map[int64]bool, has func(Doc) bool) bool {
		if len(taken) == 0 {
			return false
		}
		return !slices.ContainsFunc(pyDocs(streams), func(x Doc) bool {
			i, ok := contractCount(pyGet(x, "index"))
			return has(x) && (!ok || !taken[i])
		})
	}
	styled := taken(subs, func(x Doc) bool {
		s := pyDict(pyGet(x, "styled"))
		return hasPath(s) && pyIn(pyGet(s, "format"), contractStyledFormats)
	})
	fonts := taken(files, hasPath)
	tracks := make([]Doc, len(every))
	for i, x := range every {
		channels := pyGet(x, "channels")
		if !truthy(channels) {
			channels = int64(0)
		}
		tracks[i] = Doc{{"channels", channels}}
	}
	var depth any
	switch {
	case strings.HasPrefix(codec, "hev1.2") || strings.HasPrefix(codec, "hvc1.2"):
		depth = int64(10)
	case codec != "":
		depth = int64(8)
	}
	out := append(channelFacts(tracks), Doc{
		{"losslessAudio", false}, {"objectAudio", false}, {"maxVideoHeight", pyGet(v0, "height")}, {"videoBitDepth", depth},
		{"hdr10Metadata", (copiedPQ || contractSaysHDR10(vids)) && truthy(pyGet(source, "hdr10Metadata"))},
		{"dolbyVision", false}, {"stereo3d", false}, {"interlaced", false},
		{"audioLanguages", langsOf(every, anyItem)}, {"subtitleLanguages", langsOf(subs, anyItem)},
		{"subtitleTracks", int64(len(subs))},
		{"imageSubtitles", slices.ContainsFunc(subs, func(x Doc) bool { return pyIn(pyGet(x, "format"), contractImageFormats) })},
		{"styledSubtitles", carried(styled, func(x Doc) bool { return pyGet(x, "type") == "subtitle" && truthy(pyGet(x, "styled")) })},
		{"fonts", carried(fonts, func(x Doc) bool { return pyGet(x, "type") == "attachment" && pyGet(x, "role") == "font" })},
		{"chapters", false},
		{"commentaryTracks", howMany(auds, purposeIs("commentary"))}}...)
	out = append(out, contractTrackEssence(auds, subs, pyGet(v0, "closedCaptions") == true)...)
	if done, _ := pyGet(pyDict(pyGet(pkg, "scan")), "done").(string); pyStrip(done) != "" {
		out = append(out, Field{"scan", pyStrip(done)})
	}
	return out
}

// contractEssenceAgainst is the record logic's essence_against: which keys of
// an essence as a record states it are not what its own record makes of it,
// but for the keys skip. A key of no name is one like any other.
func contractEssenceAgainst(stated any, computed Doc, skip ...string) []string {
	said := pyDict(stated)
	var out []string
	for _, f := range computed {
		v, has := said.Get(f.Key)
		if !slices.Contains(skip, f.Key) && !(has && contractSame(v, f.Value)) {
			out = append(out, f.Key)
		}
	}
	for _, f := range said {
		if !slices.Contains(skip, f.Key) && !pyHas(computed, f.Key) {
			out = append(out, f.Key)
		}
	}
	sort.Strings(out)
	return out
}

// contractSourceAgainst is the record logic's source_against: why what a
// source record says its original carries can't be relied on, "" where it can.
func contractSourceAgainst(recordV, probeV any) string {
	record, ok := recordV.(Doc)
	if !ok {
		return "a source record of it can't be read"
	}
	if why := contractRecordAgainstProbe(record, probeV); why != "" {
		return why
	}
	probe := pyDict(probeV)
	if why := contractProbeUnsure(record, probe); why != "" {
		return why
	}
	computed := contractSourceEssence(pyGet(record, "streams"), pyGet(probe, "chapters"), nil, nil)
	if other := contractEssenceAgainst(pyGet(record, "essence"), computed, "closedCaptionsKnown"); len(other) > 0 {
		return "the essence its record states is not what its streams and its probe say: " + strings.Join(other, ", ")
	}
	return ""
}

// contractPackageAgainst is the record logic's package_against: why what a
// package record says it carries can't be relied on, "" where it can.
func contractPackageAgainst(pkg, essence Doc, streams any) string {
	if other := contractEssenceAgainst(pyGet(pkg, "essence"), contractPackageEssence(pkg, essence, streams)); len(other) > 0 {
		return "the essence its package states is not what its renditions, subtitles and fonts say: " + strings.Join(other, ", ")
	}
	return ""
}

// PackageStanding is the record logic's package_standing: why the package of
// a version does not stand for an original, "" where it does: its record pkg
// is there and complete, finished (marker, the text of its .complete, nil:
// none, names the record's sha256, recordSHA), and its checksums are filled
// and are the file beside it (sumsSHA, nil: none).
func PackageStanding(pkgV any, marker *string, recordSHA string, sumsSHA *string) string {
	pkg, ok := pkgV.(Doc)
	if !ok {
		return "it has no package, or one that can't be read"
	}
	if marker == nil || pyStrip(*marker) != recordSHA {
		return "its package is not finished: no .complete beside it that names its record"
	}
	if state := pyGet(pkg, "state"); state != "complete" {
		return "its package is " + pyRepr(state) + ", not complete"
	}
	sums := pyDict(pyGet(pkg, "checksums"))
	sha, isText := pyGet(sums, "sha256").(string)
	if pyHas(sums, "pending") || !isText {
		return "the checksums of its package are pending"
	}
	if sumsSHA == nil || sha != *sumsSHA {
		return "the checksums file of its package is not there, or not the one its record names"
	}
	return ""
}

// The range a picture's light is coded in, by ffprobe's words.
var (
	contractPQ           = []string{"smpte2084"}
	contractHLG          = []string{"arib-std-b67"}
	contractSDR          = []string{"bt709", "smpte170m", "smpte240m", "bt470m", "bt470bg", "bt1361e", "iec61966-2-1", "iec61966-2-4", "bt2020-10", "bt2020-12"}
	contractSDRPrimaries = []string{"unknown", "bt709", "bt470m", "bt470bg", "smpte170m", "smpte240m", "film"}
	contractSDRMatrices  = []string{"unknown", "bt709", "fcc", "bt470bg", "smpte170m", "smpte240m", "gbr"}
)

// contractLit is the record logic's lit: whether a stream or a frame lists
// HDR10 metadata.
func contractLit(st Doc) bool { return sideSays(st, "Mastering display", "Content light") }

// contractHDR10Plus is the record logic's probe_hdr10plus.
func contractHDR10Plus(st Doc) bool { return sideSays(st, "2094-40") }

// contractFramesTold is the record logic's frames_told: what the first frame
// of a picture says by each of the scans, in the words of a probe's stream;
// nil of a scan that doesn't say it.
func contractFramesTold(scans []Doc) []Doc {
	out := make([]Doc, len(scans))
	for i, scan := range scans {
		x := pyDict(pyGet(scan, "firstFrame"))
		if len(x) == 0 {
			continue
		}
		side := []any{}
		for _, kind := range pyList(pyGet(x, "sideData")) {
			side = append(side, Doc{{"side_data_type", kind}})
		}
		out[i] = Doc{{"color_primaries", pyGet(x, "primaries")}, {"color_transfer", pyGet(x, "transfer")},
			{"color_space", pyGet(x, "matrix")}, {"side_data_list", side}}
	}
	return out
}

// contractVideoRange is the record logic's video_range: PQ, HLG or SDR, ""
// where that isn't told, of a probe's picture stream and its first frames.
func contractVideoRange(film Doc, frames []Doc) string {
	pq, hlg, untold := false, false, false
	for _, x := range append([]Doc{film}, frames...) {
		transfer := pyGet(x, "color_transfer")
		primaries, matrix := pyGet(x, "color_primaries"), pyGet(x, "color_space")
		switch {
		case pyIn(transfer, contractPQ):
			pq = true
		case pyIn(transfer, contractHLG):
			hlg = true
		case pyIn(transfer, contractSDR):
		case transfer != nil && transfer != "unknown":
			return ""
		default:
			untold = untold || (primaries != nil && !pyIn(primaries, contractSDRPrimaries)) ||
				(matrix != nil && !pyIn(matrix, contractSDRMatrices)) || contractDolbyVision(x) || contractLit(x)
		}
	}
	switch {
	case pq && hlg, untold && !pq && !hlg:
		return ""
	case pq:
		return "PQ"
	case hlg:
		return "HLG"
	}
	return "SDR"
}

// noRatio is what says no ratio of a picture's samples (NO_RATIO).
func noRatio(v any) bool { return v == nil || v == "0:1" || v == "N/A" }

var ratioForm = regexp.MustCompile(`^([0-9]{1,9}):([0-9]{1,9})$`)

// contractShownWidth is the record logic's shown_width, nil where it can't be
// told.
func contractShownWidth(widthV, ratio any) *pyNum {
	width, ok := contractCount(widthV)
	if !ok {
		return nil
	}
	if noRatio(ratio) {
		return pyWhole(width)
	}
	text, _ := ratio.(string)
	m := ratioForm.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	num, _ := strconv.ParseInt(m[1], 10, 64)
	den, _ := strconv.ParseInt(m[2], 10, 64)
	if num == 0 || den == 0 {
		return nil
	}
	// an int divided by an int: the float nearest the exact quotient
	wide := pyWhole(width).times(*pyWhole(num)).exact()
	f, _ := wide.Quo(wide, pyWhole(den).exact()).Float64()
	return &pyNum{f: f}
}

// contractSquare is the record logic's square, of a ratio contractShownWidth
// could read.
func contractSquare(ratio any) bool {
	text, _ := ratio.(string)
	a, b, _ := strings.Cut(text, ":")
	return noRatio(ratio) || a == b
}

var rateForm = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,9})?$`)

// contractRateOf is the record logic's rate_of: frames a second as a package
// gives them.
func contractRateOf(value any) (float64, bool) {
	if step, ok := frameStepOf(Doc{{"avg_frame_rate", value}}); ok {
		return 1 / step, true
	}
	text, _ := value.(string)
	if !rateForm.MatchString(text) {
		return 0, false
	}
	f, err := strconv.ParseFloat(text, 64)
	return f, err == nil && f > 0
}

// contractSoundLength is the record logic's sound_length: how far after the
// start of the picture a sound of a probe ends.
func contractSoundLength(st Doc, plan *contractPlan) (float64, bool) {
	if length, ok := contractSeconds(pyGet(st, "duration")); ok && length > 0 {
		start, ok := contractSeconds(pyGet(st, "start_time"))
		if !ok {
			start = plan.start
		}
		return start + length - plan.start, true
	}
	most := 0.0
	for _, f := range pyDict(pyGet(st, "tags")) {
		if strings.HasPrefix(pyLower(f.Key), "duration") {
			if t, ok := tagTime(soundTagTime, f.Value); ok {
				most = math.Max(most, t)
			}
		}
	}
	return most, most > 0
}
