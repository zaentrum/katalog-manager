package library

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// The closed lists of how captions and fields are carried as the contract's
// deletion check reads them, what of its records says there are captions, and
// what holds an original that its essence may not say (contractGateHolds).

// contractCaptionStream is the record logic's caption_stream, of a probe's
// stream.
func contractCaptionStream(s Doc) bool {
	return slices.Contains(CaptionStreamCodecs, pyLower(pyOrText(pyGet(s, "codec_name"), ""))) ||
		slices.Contains(CaptionStreamTags, pyLower(pyOrText(pyGet(s, "codec_tag_string"), "")))
}

// contractChapterStream is the record logic's chapter_stream.
func contractChapterStream(d Doc) bool {
	return pyGet(d, "codec_type") == "data" && pyGet(d, "codec_name") == "bin_data" && pyGet(d, "codec_tag_string") == "text"
}

// contractChapterTrack is the record logic's chapter_track.
func contractChapterTrack(st, probe Doc) bool {
	marks := len(pyList(pyGet(probe, "chapters")))
	n, ok := contractDigits(pyGet(st, "nb_frames"))
	if pyGet(pyDict(pyGet(probe, "format")), "format_name") != CaptionContainers[1] || !contractChapterStream(st) ||
		marks == 0 || !ok || n != int64(marks) {
		return false
	}
	streams := 0
	for _, x := range pyDocs(pyGet(probe, "streams")) {
		if contractChapterStream(x) {
			streams++
		}
	}
	return streams == 1
}

// pyVBI is x in VBI_HEIGHTS: a number equal to one of them.
func pyVBI(v any) bool {
	n, ok := pyExact(v)
	return ok && slices.ContainsFunc(VBIHeights, func(h float64) bool { return n.Cmp(new(big.Rat).SetFloat64(h)) == 0 })
}

// offFilms adds to off what the films of a file, their codecs by codecOf, put
// off the lists, the same of a probe and of a record.
func offFilms(off []string, films []Doc, codecOf func(Doc) any) []string {
	if len(films) > 1 {
		off = append(off, fmt.Sprintf("video-streams:%d", len(films)))
	}
	for _, st := range films {
		codec := codecOf(st)
		if name := "codec:" + pyStr(codec); !pyIn(codec, CaptionCodecs) && !slices.Contains(off, name) {
			off = append(off, name)
		}
	}
	if slices.ContainsFunc(films, func(st Doc) bool { return pyVBI(pyGet(st, "height")) }) {
		off = append(off, "picture:vbi-lines")
	}
	return off
}

// contractOffList is the record logic's off_list of a probe.
func contractOffList(probe Doc) []string {
	var off []string
	var films []Doc
	if name := pyOrText(pyGet(pyDict(pyGet(probe, "format")), "format_name"), "none"); !slices.Contains(CaptionContainers, name) {
		off = append(off, "container:"+name)
	}
	for _, st := range pyDocs(pyGet(probe, "streams")) {
		kind, codec := pyOrText(pyGet(st, "codec_type"), "none"), pyOrText(pyGet(st, "codec_name"), "none")
		tag := pyLower(pyOrText(pyGet(st, "codec_tag_string"), ""))
		if codec == "unknown" {
			codec = "none"
		}
		what := codec
		if codec == "none" && tag != "" && !strings.HasPrefix(tag, "[") {
			what = tag
		}
		switch {
		case slices.Contains(CaptionStreamCodecs, codec) || slices.Contains(CaptionStreamTags, tag):
		case kind == "video":
			if !probeCover(st) {
				films = append(films, st)
			}
		case kind == "audio" || kind == "attachment" || (kind == "subtitle" && slices.Contains(SubtitleCodecs, codec)) ||
			(kind == "data" && (slices.Contains(DataCodecs, codec) || slices.Contains(DataTags, tag) ||
				contractChapterTrack(st, probe))):
		default:
			off = append(off, "stream:"+kind+":"+what)
		}
	}
	return offFilms(off, films, func(st Doc) any { return pyOrText(pyGet(st, "codec_name"), "none") })
}

// wordOrNone is v or "none", of a value as given.
func wordOrNone(v any) any {
	if !truthy(v) {
		return "none"
	}
	return v
}

// contractRecordOffList is the record logic's record_off_list.
func contractRecordOffList(record Doc) []string {
	if v, has := record.Get("offList"); has {
		list, ok := v.([]any)
		var out []string
		for _, e := range list {
			s, _ := e.(string)
			ok = ok && s != ""
			out = append(out, s)
		}
		if !ok {
			return []string{"offList:unreadable"}
		}
		return out
	}
	var off []string
	if name := wordOrNone(pyGet(pyDict(pyGet(record, "container")), "format")); !pyIn(name, CaptionContainers) {
		off = append(off, "container:"+pyStr(name))
	}
	var films []Doc
	for _, e := range pyList(pyGet(record, "streams")) {
		x, ok := e.(Doc)
		if !ok {
			off = append(off, "stream:unreadable")
			continue
		}
		kind, codec := wordOrNone(pyGet(x, "type")), wordOrNone(pyGet(x, "codec"))
		if codec == "unknown" {
			codec = "none"
		}
		switch {
		case pyIn(codec, CaptionStreamCodecs) || (pyIn(kind, []string{"subtitle", "data"}) && truthy(pyGet(x, "closedCaptions"))):
		case kind == "video":
			if !contractAttached(x) {
				films = append(films, x)
			}
		case pyIn(kind, []string{"audio", "attachment"}) || (kind == "subtitle" && pyIn(codec, SubtitleCodecs)) ||
			(kind == "data" && pyIn(codec, DataCodecs)):
		default:
			off = append(off, "stream:"+pyStr(kind)+":"+pyStr(codec))
		}
	}
	return offFilms(off, films, func(x Doc) any { return wordOrNone(pyGet(x, "codec")) })
}

// contractProbeShape is the record logic's probe_shape: why the probe kept
// of a source can't be read as one, "" when it can.
func contractProbeShape(probe any) string {
	p, ok := probe.(Doc)
	if !ok {
		return "its probe can't be read"
	}
	_, okFormat := pyGet(p, "format").(Doc)
	list, _ := pyGet(p, "streams").([]any)
	if !okFormat || len(list) == 0 || len(pyDocs(list)) < len(list) {
		return "its probe is no probe: no format, or no list of streams"
	}
	return ""
}

// contractSays is the record logic's says: whether a field that says a thing
// is there says so.
func contractSays(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != "" && x != "0" && x != "false" && x != "False"
	}
	return truthy(v)
}

// contractCaptionsSaid is the record logic's captions_said: where a field of
// the records says there are closed captions, "" where none does.
func contractCaptionsSaid(sources, packages, probes []any) string {
	for _, sv := range sources {
		s := pyDict(sv)
		if contractSays(pyGet(pyDict(pyGet(s, "essence")), "closedCaptions")) {
			return "its record's essence says closed captions"
		}
		for _, x := range pyDictsOf(pyGet(s, "streams")) {
			if contractSays(pyGet(x, "closedCaptions")) || contractSays(pyGet(pyDict(pyGet(x, "dispositions")), "captions")) ||
				contractSays(pyGet(x, "captionSignature")) || contractReadShows(contractCaptionRead(x)) {
				return "a stream of its record says closed captions"
			}
		}
	}
	for _, p := range probes {
		for _, x := range pyDictsOf(pyGet(pyDict(p), "streams")) {
			said := contractSays(pyGet(x, "closed_captions")) || contractSays(pyGet(pyDict(pyGet(x, "disposition")), "captions"))
			for _, d := range pyDictsOf(pyGet(x, "side_data_list")) {
				said = said || strings.Contains(pyLower(pyStr(pyGet(d, "side_data_type"))), "closed captions")
			}
			if said {
				return "a stream of its probe says closed captions"
			}
		}
	}
	for _, kv := range packages {
		k := pyDict(kv)
		said := contractSays(pyGet(pyDict(pyGet(k, "essence")), "closedCaptions"))
		for _, v := range pyDictsOf(pyGet(pyDict(pyGet(k, "renditions")), "video")) {
			said = said || contractSays(pyGet(v, "closedCaptions")) || contractWindowsShow(pyGet(v, "captionWindows"))
		}
		if said {
			return "a package of the title says closed captions"
		}
	}
	return ""
}

// contractProbeOfAnother is the record logic's probe_of_another: why the
// probe kept beside a source record is not of the file the record describes,
// "" where nothing says so.
func contractProbeOfAnother(recordV, probe any) string {
	format, record := pyDict(pyGet(pyDict(probe), "format")), pyDict(recordV)
	if v, has := format.Get("size"); has {
		size, ok := contractDigits(v)
		if of := contractFileRecorded(pyGet(record, "file")); !ok || !of.hasSize || size != of.size {
			return "its probe is of a file of another size than its record's"
		}
	}
	box, hasBox := pyDict(pyGet(record, "container")).Get("format")
	name, hasName := format.Get("format_name")
	if hasBox && hasName && !pyEqual(box, name) {
		return "its probe is of a file of another container than its record's"
	}
	return ""
}

// contractWindowsOfAnother is the record logic's windows_of_another: why the
// caption windows of a source record's picture are not of the file the record
// describes, "" where they name none.
func contractWindowsOfAnother(recordV any) string {
	record := pyDict(recordV)
	picture := contractPictureOf(pyGet(record, "streams"))
	if (pyHas(picture, "captionSizeBytes") || pyHas(picture, "captionQh1")) &&
		contractFileTold(contractCaptionRead(picture)) != contractFileRecorded(pyGet(record, "file")) {
		return "the caption windows of its record's picture were read of another file than its record's"
	}
	return ""
}

// heldWhy is what a check holds, {key: why}: the first why of a key stays.
type heldWhy map[string]string

func (h heldWhy) add(key, why string) {
	if _, has := h[key]; !has {
		h[key] = why
	}
}

// carried adds why to both keys that no person's word lets go.
func (h heldWhy) carried(why string) {
	for _, k := range contractCarried {
		h.add(k, why)
	}
}

// addAll adds each of other that h has none of.
func (h heldWhy) addAll(other heldWhy) {
	for k, why := range other {
		h.add(k, why)
	}
}

// itemAt is the item i of list, nil past its end.
func itemAt(list []any, i int) any {
	if i < len(list) {
		return list[i]
	}
	return nil
}

// contractHeldSince is the record logic's held_since.
func contractHeldSince(sources, packages, probes []any) heldWhy {
	out := heldWhy{}
	for _, k := range packages {
		if why := contractScanAgainst(k); why != "" {
			out.add("interlaced", why)
			break
		}
	}
	for i, s := range sources {
		probe := itemAt(probes, i)
		why := contractProbeOfAnother(s, probe)
		if why == "" {
			why = contractWindowsOfAnother(s)
		}
		if why != "" {
			out.carried(why)
		}
		plan := contractPlanOfRecord(pyDict(s), probe)
		if !slices.ContainsFunc(packages, func(k any) bool { return contractFramesProven(k, plan) }) {
			out.add("interlaced", "no scan of a package of the title read every frame of this very file and found it progressive")
		}
	}
	if why := contractCaptionsSaid(sources, packages, probes); why != "" {
		out.add("closedCaptions", why)
	}
	return out
}

// contractGateHolds is the record logic's gate_holds: what the check keeps the
// originals of a version for that their essences may not say, {key: why}, of
// closedCaptions and interlaced.
func contractGateHolds(sources, packages, probes, reads []any) heldWhy {
	out := heldWhy{}
	if len(sources) == 0 {
		out.carried("no source of it is known")
	}
	var good, probeDocs []any
	for _, s := range sources {
		if _, ok := s.(Doc); ok {
			good = append(good, s)
		} else {
			out.carried("a source record of it can't be read")
		}
	}
	for _, p := range probes {
		if _, ok := p.(Doc); ok {
			probeDocs = append(probeDocs, p)
		}
	}
	if why := contractInFields(good, packages, probeDocs, reads); why != "" {
		out.add("interlaced", why)
	}
	for i, sv := range sources {
		if s, ok := sv.(Doc); ok {
			contractSourceHolds(out, s, itemAt(probes, i), len(sources) == 1, reads)
		}
	}
	for _, p := range probes {
		if why := contractProbeShape(p); why != "" {
			out.carried(why)
			continue
		}
		if slices.ContainsFunc(pyDocs(pyGet(p.(Doc), "streams")), contractCaptionStream) {
			out.add("closedCaptions", "a stream of its probe is closed captions of its own")
		}
		if off := contractOffList(p.(Doc)); len(off) > 0 {
			out.carried("off the closed lists: " + strings.Join(off, ", "))
		}
	}
	for _, rv := range reads {
		r, _ := rv.(Doc)
		if _, isList := pyGet(r, "windows").([]any); !isList {
			out.carried("the read its deletion carries can't be read")
		} else if scan, has := r.Get("scan"); has && contractScanOf(scan) == nil {
			out.add("closedCaptions", "the scan of the read its deletion carries can't be read")
		}
	}
	out.addAll(contractHeldSince(sources, packages, probes))
	return out
}

// contractSourceHolds adds to out what gate_holds reads of the source record
// s and the probe kept beside it; alone: it is the version's only one.
func contractSourceHolds(out heldWhy, s Doc, probe any, alone bool, reads []any) {
	streams, ok := pyGet(s, "streams").([]any)
	if !ok {
		out.carried("its record's streams can't be read")
	}
	for _, x := range pyDocs(streams) {
		if pyIn(pyGet(x, "type"), []string{"subtitle", "data"}) && (truthy(pyGet(x, "closedCaptions")) ||
			slices.Contains(CaptionStreamCodecs, pyLower(pyOrText(pyGet(x, "codec"), "")))) {
			out.add("closedCaptions", "a stream of its record is closed captions of its own")
		}
	}
	picture := contractPictureOf(streams)
	signature, signed := picture.Get("captionSignature")
	if _, isBool := signature.(bool); signed && !isBool {
		out.add("closedCaptions", "its record's captionSignature of its picture is no boolean")
	}
	scan, scanned := picture.Get("captionScan")
	if scanned && contractScanOf(scan) == nil {
		out.add("closedCaptions", "its record's scan of its picture's packets can't be read")
	}
	if signature == true || contractReadShows(contractCaptionRead(picture)) {
		out.add("closedCaptions", "its record's picture carries closed captions")
	}
	off := contractRecordOffList(s)
	if len(off) > 0 {
		out.carried("off the closed lists: " + strings.Join(off, ", "))
	}
	if contractProbeShape(probe) == "" {
		film := contractFilmOf(probe)
		switch {
		case film == nil:
			out.carried("its probe gives no one film: none, or two streams that could each be it")
		case len(picture) == 0 || !pyEqual(pyGet(picture, "index"), pyGet(film, "index")):
			out.carried("its record's picture is not its probe's film")
		case !pyEqual(pyGet(picture, "codec"), pyGet(film, "codec_name")):
			out.add("closedCaptions", "its record's picture is "+pyFormat(pyGet(picture, "codec"))+", where its probe's film is "+
				pyFormat(pyGet(film, "codec_name")))
		}
	}
	plan := contractPlanOfRecord(s, probe)
	// the scan its record lacks, and the file its windows don't name, may be
	// a read's: of the only source, every read telling none
	byReads := alone && len(reads) > 0 && contractWindowsTellNone(contractCaptionRead(picture), plan) &&
		!slices.ContainsFunc(reads, func(r any) bool { return !contractReadTellsNone(r, plan) })
	if pyGet(pyDict(pyGet(s, "essence")), "closedCaptionsKnown") == true && !contractCaptionsKnown(streams, off, plan) && !byReads {
		out.add("closedCaptions", "its essence says it knows its closed captions, which its record's streams don't bear out")
	}
	if scanned && !contractScanOutdated(scan) && !contractScanTellsNone(scan, plan) {
		out.add("closedCaptions", "its record's scan of its picture's packets does not tell that there are no closed "+
			"captions, whatever another read says")
	}
}

// contractEssenceAsRead is the record logic's essence_as_read: the essence of
// a source as the reads tell it over the plan's span, the worst deciding.
func contractEssenceAsRead(essence Doc, reads []any, plan *contractPlan) Doc {
	if len(reads) == 0 {
		return essence
	}
	shows, all, unclear, fields := false, true, false, false
	for _, r := range reads {
		shows = shows || contractReadShows(r)
		all = all && contractReadTellsNone(r, plan)
		unclear = unclear || contractReadUnclear(r, plan)
		fields = fields || contractCountsFields(pyGet(pyDict(r), "windows"))
	}
	out := append(Doc(nil), essence...)
	switch {
	case shows:
		out = out.With("closedCaptions", true).With("closedCaptionsKnown", true)
	case all:
		out = out.With("closedCaptions", pyGet(essence, "closedCaptions") != false).With("closedCaptionsKnown", true)
	case unclear:
		out = out.Without("closedCaptionsKnown")
	}
	if fields {
		out = out.With("interlaced", true)
	}
	return out
}
