package library

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// How the contract's deletion check reads the closed captions of a picture:
// the windows of a read, the plan's span they are held to, and the scan of
// every packet, which alone, beside them, tells that there are none.

// The plan's numbers the port reads beside captions.go's
// (TestTheWindowPlanIsOne holds them to the plan's file).
const (
	// soundTailMax is how much before its file a Matroska picture may end
	// (soundTail.maxS), and soundTailSteps how many frame steps its scan's end
	// may lie from its tag's (soundTail.frameSteps).
	soundTailMax   = 10.0
	soundTailSteps = 1
)

// ScanCodecs are the codecs whose caption signatures a scan of every packet
// knows (the plan's scan.codecs).
var ScanCodecs = []string{"h264", "hevc", "av1", "mpeg1video", "mpeg2video"}

// contractWindows are the places of the plan's windows (CAPTION_WINDOWS).
var contractWindows = append([]float64{0}, PlannedWindows...)

// contractWindowOf is one entry of a read's windows as the record logic's
// window_of reads it, with the window as a record keeps it (doc).
type contractWindowOf struct {
	at, start, end float64
	frames         int64
	captions       bool
	whole          bool
	packets        int64
	keyed          bool
	doc            Doc
}

// contractWindow is the record logic's window_of: one entry of a picture's or
// a read's caption windows as every reader reads it, (window, sound).
func contractWindow(w any) (contractWindowOf, bool) {
	d, isDoc := w.(Doc)
	at, okAt := contractNumber(pyGet(d, "at"))
	start, okStart := contractNumber(pyGet(d, "start"))
	end, okEnd := contractNumber(pyGet(d, "end"))
	frames, okFrames := contractCount(pyGet(d, "frames"))
	captions := pyGet(d, "captions")
	given := func(keys ...string) Doc {
		var out Doc
		for _, k := range keys {
			if v, has := d.Get(k); has {
				out = append(out, Field{k, v})
			}
		}
		return out
	}
	counts, whole := given("interlacedFrames", "repeatFrames"), given("whole", "packets", "leading")
	carried, said := captions.(bool)
	sound := isDoc && okAt && 0 <= at && at <= 1 && okStart && okEnd && end >= start && okFrames &&
		((said && !(frames == 0 && carried)) || (captions == nil && frames == 0))
	for _, c := range counts {
		_, ok := contractCountTo(c.Value, frames)
		sound = sound && ok
	}
	if v, has := d.Get("keyframeBefore"); has {
		_, ok := v.(bool)
		sound = sound && ok
	}
	packets, okPackets := contractCount(pyGet(whole, "packets"))
	if len(whole) > 0 {
		sound = sound && pyGet(whole, "whole") == true && at == 0 && okPackets && packets >= frames
		if v, has := whole.Get("leading"); has {
			_, ok := contractCountTo(v, WholeLeadingMax)
			sound = sound && ok
		}
	}
	if !sound {
		a, p := 0.0, 0.0
		if okAt && 0 <= at && at <= 1 {
			a = at
		}
		if okStart {
			p = start
		}
		out := contractWindowOf{at: pyRound3(a), start: pyRound3(p), end: pyRound3(p)}
		out.doc = Doc{{"at", out.at}, {"start", out.start}, {"end", out.end}, {"frames", 0}, {"captions", false}}
		return out, false
	}
	out := contractWindowOf{at: pyRound3(at), start: pyRound3(start), end: pyRound3(end), frames: frames,
		captions: carried, whole: len(whole) > 0, packets: packets, keyed: pyGet(d, "keyframeBefore") == true}
	out.doc = append(append(Doc{{"at", out.at}, {"start", out.start}, {"end", out.end}, {"frames", frames},
		{"captions", carried}}, counts...), whole...)
	if out.keyed {
		out.doc = append(out.doc, Field{"keyframeBefore", true})
	}
	return out, true
}

// contractWindowsShow is the record logic's windows_show: whether a window of
// windows (as given) is one that decoded frames and shows captions.
func contractWindowsShow(windows any) bool {
	for _, w := range pyList(windows) {
		if o, sound := contractWindow(w); sound && o.captions {
			return true
		}
	}
	return false
}

// fileTold is the size and the qh1 of a file as a record or a read names
// it: each missing (hasSize false, qh1 "") where it gives none a file can
// have.
type fileTold struct {
	size    int64
	hasSize bool
	qh1     string
}

// whole reports whether it names both.
func (f fileTold) whole() bool { return f.hasSize && f.qh1 != "" }

var sha256Form = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// contractSHA is the record logic's sha256_told: the sha256 a record names by
// key, "" where it gives none that can be one.
func contractSHA(told any, key string) string {
	s, _ := pyGet(pyDict(told), key).(string)
	if !sha256Form.MatchString(s) {
		return ""
	}
	return s
}

// contractFileTold is the record logic's file_told, of a scan or a read
// ({sizeBytes, qh1}).
func contractFileTold(read any) fileTold {
	n, ok := contractCount(pyGet(pyDict(read), "sizeBytes"))
	return fileTold{n, ok, contractSHA(read, "qh1")}
}

// contractFileRecorded is the record logic's file_recorded, of the file block
// of a source record.
func contractFileRecorded(file any) fileTold {
	n, ok := contractCount(pyGet(pyDict(file), "sizeBytes"))
	return fileTold{n, ok, contractSHA(pyGet(pyDict(file), "fixity"), "qh1")}
}

// contractFrameCounts is the record logic's frame_counts reduced to what its
// readers take of it: the most any count of its frames says (0 of none), and
// whether every one it is given can be read.
func contractFrameCounts(st Doc) (most int64, ok bool) {
	ok = true
	add := func(v any) {
		n, read := contractDigits(v)
		most, ok = max(most, n), ok && read
	}
	if v, has := st.Get("nb_frames"); has {
		add(v)
	}
	for _, f := range pyDict(pyGet(st, "tags")) {
		if strings.HasPrefix(pyLower(f.Key), "number_of_frames") {
			add(f.Value)
		}
	}
	return most, ok
}

// contractPlan is what the record logic's plan_of gives of a stored probe's
// picture; nil: no plan.
type contractPlan struct {
	start, end float64
	told       bool // its own tag gave the end (contractPictureEnds)
	step       float64
	codec      any
	index      int64 // its stream's, where hasIndex
	hasIndex   bool
	file       fileTold
	sha256     []any // what the record's fixity gives for one, as given; none: nothing
	pictures   int64 // how many pictures its container says it holds, where picturesOK
	picturesOK bool
}

// contractPlanOf is the record logic's plan_of: the plan's span of the picture
// of a stored probe, as the check knows it without reading.
func contractPlanOf(probe, durationMs, file any) *contractPlan {
	p, ok := probe.(Doc)
	if !ok {
		return nil
	}
	if _, ok := pyGet(p, "streams").([]any); !ok {
		return nil
	}
	format := pyDict(pyGet(p, "format"))
	picture := contractFilmOf(p)
	if picture == nil {
		return nil
	}
	start, okStart := contractSeconds(pyGet(picture, "start_time"))
	if !okStart {
		start, okStart = contractSeconds(pyGet(format, "start_time"))
	}
	length, okLength := contractSeconds(pyGet(picture, "duration"))
	if !okLength || length <= 0 {
		if ms, ok := contractNumber(durationMs); ok && ms > 0 {
			length, okLength = ms/1000, true
		} else {
			length, okLength = contractSeconds(pyGet(format, "duration"))
		}
	}
	step, okStep := frameStepOf(picture)
	if !okStart || !okLength || length <= 0 || !okStep {
		return nil
	}
	plan := &contractPlan{start: start, end: start + length, step: step, codec: pyGet(picture, "codec_name"),
		file: contractFileRecorded(file)}
	if end, ok := contractPictureEnds(p, picture, plan.end, step); ok {
		plan.end, plan.told = end, true
	}
	plan.index, plan.hasIndex = contractCount(pyGet(picture, "index"))
	if v, has := pyDict(pyGet(pyDict(file), "fixity")).Get("sha256"); has {
		plan.sha256 = []any{v}
	}
	plan.pictures, plan.picturesOK = contractFrameCounts(picture)
	return plan
}

// contractPlanOfRecord is plan_of as the check asks it of a source record and
// the probe kept beside it.
func contractPlanOfRecord(record Doc, probe any) *contractPlan {
	return contractPlanOf(probe, pyGet(pyDict(pyGet(record, "container")), "durationMs"), pyGet(record, "file"))
}

var (
	pictureTagTime = regexp.MustCompile(`^([0-9]{1,6}):([0-5][0-9]):([0-5][0-9](?:\.[0-9]{1,12})?)$`)
	soundTagTime   = regexp.MustCompile(`^([0-9]{1,6}):([0-9]{2}):([0-9]{2}(?:\.[0-9]{1,12})?)$`)
)

// tagTime is a tag's time h:mm:ss.f by the form form, in seconds.
func tagTime(form *regexp.Regexp, v any) (float64, bool) {
	s, _ := v.(string)
	m := form.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mm, _ := strconv.Atoi(m[2])
	sec, _ := strconv.ParseFloat(m[3], 64)
	return float64(h*3600+mm*60) + sec, true
}

// contractTagEnd is the record logic's tag_end: the end Matroska's tags give
// a stream of a probe, the longest of its tags that start DURATION; none
// where it has none, or one that is no such time.
func contractTagEnd(st Doc) (float64, bool) {
	end, any := 0.0, false
	for _, f := range pyDict(pyGet(st, "tags")) {
		if !strings.HasPrefix(strings.ToUpper(f.Key), "DURATION") {
			continue
		}
		t, ok := tagTime(pictureTagTime, f.Value)
		if !ok {
			return 0, false
		}
		end, any = max(end, t), true
	}
	return end, any
}

// contractPictureEnds is the record logic's picture_ends: where the picture of
// a Matroska file ends whose sound runs on after it, by its own tag; none
// where that isn't told, and the picture ends where the file does. What it
// says counts only beside a scan of every packet that ends there too
// (contractScanTellsNone): every use of a plan that lets an original go asks
// that scan as well.
func contractPictureEnds(probe, picture Doc, end, step float64) (float64, bool) {
	if pyGet(pyDict(pyGet(probe, "format")), "format_name") != CaptionContainers[0] {
		return 0, false
	}
	if _, has := contractSeconds(pyGet(picture, "duration")); has {
		return 0, false
	}
	told, ok := contractTagEnd(picture)
	slack := contractTolerance(&contractPlan{step: step})
	if !ok || told <= 0 || !(slack < end-told && end-told <= soundTailMax) {
		return 0, false
	}
	for _, x := range pyDocs(pyGet(probe, "streams")) {
		if pyGet(x, "codec_type") != "audio" {
			continue
		}
		if t, ok := contractTagEnd(x); ok && math.Abs(t-end) <= slack {
			return told, true
		}
	}
	return 0, false
}

// contractFilmOf is the record logic's film_of: the probe's one video stream
// that is no cover by the closed lists' rule, nil where there is none or two
// could each be it.
func contractFilmOf(probe any) Doc {
	if films := probeFilms(pyList(pyGet(pyDict(probe), "streams"))); len(films) == 1 {
		return films[0]
	}
	return nil
}

// contractTolerance is the record logic's caption_tolerance.
func contractTolerance(plan *contractPlan) float64 { return 1*plan.step + SpanSlack }

// contractLands is the record logic's window_lands.
func contractLands(start, place, gop float64, plan *contractPlan, keyed bool) bool {
	if gop == 0 {
		return math.Abs(start-place) <= contractTolerance(plan)
	}
	return math.Abs(start-place) <= math.Max(WindowPlaceSlack, gop+WindowGopPlus) ||
		(keyed && place-WindowKeyframeSlack <= start && start <= place)
}

// contractPlaces is the record logic's plan_places.
func contractPlaces(plan *contractPlan) []float64 {
	out := make([]float64, 0, len(contractWindows))
	for _, at := range contractWindows {
		if at == 0 {
			out = append(out, plan.start)
			continue
		}
		// the product rounded before it is added, as Python adds it (no fused
		// multiply-add: shortReach)
		out = append(out, math.Max(plan.start, math.Min(plan.start+float64(at*(plan.end-plan.start)), plan.end-WindowTail)))
	}
	return out
}

// contractReach is how far a window reaches in the record logic's
// plan_short: its packets at the frame step, the gop and 0.5 s, the product
// rounded before it is added (no fused multiply-add: shortReach).
func contractReach(plan *contractPlan, gop float64) float64 {
	return float64(float64(WindowPackets)*plan.step) + gop + ShortReachSlack
}

// contractShort is the record logic's plan_short.
func contractShort(plan *contractPlan, gop float64) bool {
	reach := contractReach(plan, gop)
	places := contractPlaces(plan)
	sort.Float64s(places)
	for i := 1; i < len(places); i++ {
		if places[i]-places[i-1] < reach {
			return true
		}
	}
	return false
}

// contractFramesComplete is the record logic's frames_complete: whether a
// read that decoded frames of a stream's packets decoded all of it, but at
// most its leading pictures.
func contractFramesComplete(read Doc) bool {
	frames, ok1 := contractCount(pyGet(read, "frames"))
	packets, ok2 := contractCount(pyGet(read, "packets"))
	leading, ok3 := contractCountTo(pyGet(read, "leading"), WholeLeadingMax)
	return ok1 && ok2 && ok3 && frames > 0 && packets-leading <= frames && frames <= packets
}

// contractCaptionRead is the record logic's caption_read_of: a record's
// picture's caption read.
func contractCaptionRead(picture Doc) Doc {
	return Doc{{"windows", pyGet(picture, "captionWindows")}, {"span", pyGet(picture, "captionSpan")},
		{"gop", pyGet(picture, "captionGop")}, {"sizeBytes", pyGet(picture, "captionSizeBytes")},
		{"qh1", pyGet(picture, "captionQh1")}, {"scan", pyGet(picture, "captionScan")}}
}

// contractWindowsTellNone is the record logic's windows_tell_none: whether
// the windows of a read show no closed captions, all of them read, by the
// plan over its span; not enough alone (contractReadTellsNone).
func contractWindowsTellNone(read any, plan *contractPlan) bool {
	r, ok := read.(Doc)
	list := pyList(pyGet(r, "windows"))
	if plan == nil || !ok || len(list) == 0 {
		return false
	}
	ws := make([]contractWindowOf, 0, len(list))
	for _, w := range list {
		o, sound := contractWindow(w)
		if !sound || o.captions {
			return false
		}
		ws = append(ws, o)
	}
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].at < ws[j].at })
	tol := contractTolerance(plan)
	span := pyDict(pyGet(r, "span"))
	first, okF := contractNumber(pyGet(span, "start"))
	last, okL := contractNumber(pyGet(span, "end"))
	if !okF || !okL || math.Abs(first-plan.start) > tol || math.Abs(last-plan.end) > tol {
		return false
	}
	gop := 0.0
	if g := pyGet(r, "gop"); g != nil {
		if gop, ok = contractNumber(g); !ok {
			return false
		}
	}
	if gop < 0 || gop > float64(GopPackets)*plan.step {
		return false
	}
	if slices.ContainsFunc(ws, func(w contractWindowOf) bool { return w.whole }) {
		w := ws[0]
		return len(ws) == 1 && contractFramesComplete(w.doc) &&
			float64(w.packets)*plan.step >= plan.end-plan.start-tol &&
			math.Abs(w.start-plan.start) <= tol && math.Abs(w.end-plan.end) <= tol
	}
	if contractShort(plan, gop) || len(ws) != len(contractWindows) {
		return false
	}
	places := contractPlaces(plan)
	for i, w := range ws {
		if math.Abs(w.at-contractWindows[i]) > 1e-3 || w.frames < MinWindowFrames ||
			!contractLands(w.start, places[i], gop, plan, w.keyed) {
			return false
		}
		if i > 0 && !(w.start >= ws[i-1].end && w.start > ws[i-1].start) {
			return false
		}
	}
	return true
}

// contractWindowsTell is the record logic's windows_tell: whether the windows
// of a read count for the check: they tell none, name the record's own file
// by its size and its qh1, and count the interlaced frames of each.
func contractWindowsTell(read any, plan *contractPlan) bool {
	if !contractWindowsTellNone(read, plan) || !plan.file.whole() || contractFileTold(read) != plan.file {
		return false
	}
	for _, w := range pyList(pyGet(pyDict(read), "windows")) {
		if !pyHas(pyDict(w), "interlacedFrames") {
			return false
		}
	}
	return true
}

// contractScanKeys are what a scan of every packet says, and nothing else
// (SCAN_KEYS), and contractFrameWords what its first frame does (FRAME_WORDS)
// beside its side data.
var (
	contractScanKeys = []string{"form", "codec", "complete", "packets", "span", "captions", "hdr10plus", "sizeBytes",
		"qh1", "sha256", "endsAt", "chapters", "firstFrame", "subtitles", "starts"}
	contractFrameWords = []string{"primaries", "transfer", "matrix"}
)

// contractFrameTold is the record logic's frame_told: whether what a scan
// says of its first frame can be read.
func contractFrameTold(frame any) bool {
	d, ok := frame.(Doc)
	if !ok || len(d) != len(contractFrameWords)+1 {
		return false
	}
	for _, k := range contractFrameWords {
		v, has := d.Get(k)
		if _, isText := v.(string); !has || (v != nil && !isText) {
			return false
		}
	}
	side, ok := pyGet(d, "sideData").([]any)
	return ok && !slices.ContainsFunc(side, func(x any) bool { _, isText := x.(string); return !isText })
}

// contractStreamsTold reports whether v is a list a scan says of the streams
// of its file: an object of index and keys alone for each, each stream once,
// and each value under one of keys as sound says, or null.
func contractStreamsTold(v any, keys []string, sound func(key string, v any) bool) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	once := map[int64]bool{}
	for _, e := range list {
		x := pyDict(e)
		index, okIndex := contractCount(pyGet(x, "index"))
		if !okIndex || once[index] || len(x) != len(keys)+1 {
			return false
		}
		once[index] = true
		for _, k := range keys {
			if v, has := x.Get(k); !has || (v != nil && !sound(k, v)) {
				return false
			}
		}
	}
	return true
}

// contractEventsTold is the record logic's events_told: whether what a scan
// says of the subtitle streams of its file can be read.
func contractEventsTold(v any) bool {
	return contractStreamsTold(v, []string{"events"}, func(_ string, v any) bool { _, ok := contractCount(v); return ok })
}

// contractTimesTold is the record logic's times_told: whether what a scan says
// of when the streams of its file start can be read.
func contractTimesTold(v any) bool {
	return contractStreamsTold(v, []string{"at", "priming"}, func(key string, v any) bool {
		n, ok := contractNumber(v)
		return ok && (key != "priming" || n >= 0)
	})
}

// contractScanOf is the record logic's scan_of: a scan of every packet of a
// picture where it can be read as one, nil else.
func contractScanOf(v any) Doc {
	scan, ok := v.(Doc)
	if !ok {
		return nil
	}
	form, _ := contractCount(pyGet(scan, "form"))
	_, okCodec := pyGet(scan, "codec").(string)
	complete, okComplete := pyGet(scan, "complete").(bool)
	_, okCaptions := pyGet(scan, "captions").(bool)
	if form < 1 || !okCodec || !okComplete || !okCaptions {
		return nil
	}
	for _, f := range scan {
		if !slices.Contains(contractScanKeys, f.Key) {
			return nil
		}
		if _, isCount := contractCount(f.Value); !isCount && (f.Key == "endsAt" || f.Key == "chapters") {
			return nil
		}
		if (f.Key == "firstFrame" && !contractFrameTold(f.Value)) || (f.Key == "subtitles" && !contractEventsTold(f.Value)) ||
			(f.Key == "starts" && !contractTimesTold(f.Value)) {
			return nil
		}
	}
	if complete {
		span := pyDict(pyGet(scan, "span"))
		start, okS := contractNumber(pyGet(span, "start"))
		end, okE := contractNumber(pyGet(span, "end"))
		if _, ok := contractCount(pyGet(scan, "packets")); !ok || !okS || !okE || end < start || !contractFileTold(scan).whole() {
			return nil
		}
		if _, isBool := pyGet(scan, "hdr10plus").(bool); form >= 2 && !(isBool && contractSHA(scan, "sha256") != "") {
			return nil
		}
		if form >= 5 && !(pyHas(scan, "subtitles") && pyHas(scan, "starts")) {
			return nil
		}
	}
	return scan
}

// contractScanShows is the record logic's scan_shows.
func contractScanShows(scan any) bool { return pyGet(pyDict(scan), "captions") == true }

// contractScanTellsNone is the record logic's scan_tells_none: whether a scan
// tells that no packet of its picture carries a caption signature, by the
// plan over its span. A scan that is complete and shows none is not enough:
// it is of this form, read the record's very file to its end, as the
// picture's codec, with as many packets as the file holds pictures and its
// span is long.
func contractScanTellsNone(v any, plan *contractPlan) bool {
	scan := contractScanOf(v)
	if plan == nil || scan == nil || pyGet(scan, "complete") != true || pyGet(scan, "captions") != false {
		return false
	}
	form, _ := contractCount(pyGet(scan, "form"))
	if form != ScanForm || !pyIn(pyGet(scan, "codec"), ScanCodecs) || !pyEqual(pyGet(scan, "codec"), plan.codec) ||
		!plan.file.whole() || contractFileTold(scan) != plan.file {
		return false
	}
	sha := contractSHA(scan, "sha256")
	for _, x := range plan.sha256 {
		if x != sha {
			return false
		}
	}
	packets, _ := contractCount(pyGet(scan, "packets"))
	if ends, ok := contractCount(pyGet(scan, "endsAt")); !ok || ends != plan.file.size || !plan.picturesOK ||
		packets < plan.pictures {
		return false
	}
	tol := contractTolerance(plan)
	atEnd := tol
	if plan.told {
		atEnd = float64(soundTailSteps*plan.step) + 0.001
	}
	span := pyDict(pyGet(scan, "span"))
	start, _ := contractNumber(pyGet(span, "start"))
	end, _ := contractNumber(pyGet(span, "end"))
	return float64(packets)*plan.step >= plan.end-plan.start-tol &&
		math.Abs(start-plan.start) <= tol && math.Abs(end-plan.end) <= atEnd
}

// contractScanOutdated is the record logic's scan_outdated: whether a scan is
// one of an older form that found none, which counts as no scan.
func contractScanOutdated(v any) bool {
	scan := contractScanOf(v)
	form, _ := contractCount(pyGet(scan, "form"))
	return scan != nil && form < ScanForm && pyGet(scan, "captions") == false
}

// contractReadShows is the record logic's read_shows: whether a read shows
// closed captions, in a window or by its scan.
func contractReadShows(read any) bool {
	r := pyDict(read)
	return contractWindowsShow(pyGet(r, "windows")) || contractScanShows(pyGet(r, "scan"))
}

// contractReadTellsNone is the record logic's read_tells_none, the one answer
// by which the check may let an original go: its windows tell none of the
// record's own file AND a scan of every packet of the picture tells none.
func contractReadTellsNone(read any, plan *contractPlan) bool {
	return contractWindowsTell(read, plan) && contractScanTellsNone(pyGet(pyDict(read), "scan"), plan)
}

// contractReadUnclear is the record logic's read_unclear.
func contractReadUnclear(read any, plan *contractPlan) bool {
	r, ok := read.(Doc)
	if !ok || !contractWindowsTell(r, plan) {
		return true
	}
	scan, has := r.Get("scan")
	return has && !contractScanOutdated(scan) && !contractScanTellsNone(scan, plan)
}

// contractCountsFields is the record logic's windows_count_fields: whether
// windows (as given) put their picture in fields.
func contractCountsFields(windows any) bool {
	list, ok := windows.([]any)
	if !ok {
		return true
	}
	for _, w := range pyDocs(list) {
		top, ok := contractCount(pyGet(w, "frames"))
		if !ok {
			// gate_count(v, None) of frames that are none: no top
			top = math.MaxInt64
		}
		for _, k := range []string{"interlacedFrames", "repeatFrames"} {
			if v, has := w.Get(k); has {
				if n, ok := contractCountTo(v, top); !ok || (k == "interlacedFrames" && n > 0) {
					return true
				}
			}
		}
	}
	return false
}

// contractAttached is x.dispositions.attachedPic of a record's stream, as the
// record logic takes it for a cover's mark.
func contractAttached(x Doc) bool {
	return truthy(pyGet(pyDict(pyGet(x, "dispositions")), "attachedPic"))
}

// contractPictureOf is the record logic's picture_of: the first video stream
// of a record's streams no dispositions mark attachedPic; nil: none.
func contractPictureOf(streams any) Doc {
	for _, d := range pyDocs(streams) {
		if pyGet(d, "type") == "video" && !contractAttached(d) {
			return d
		}
	}
	return nil
}

// contractCaptionsKnown is the record logic's captions_known: whether a
// source's essence knows its closed captions.
func contractCaptionsKnown(streams any, off []string, plan *contractPlan) bool {
	picture := contractPictureOf(streams)
	for _, x := range pyDocs(streams) {
		if pyIn(pyGet(x, "type"), []string{"subtitle", "data"}) && pyGet(x, "closedCaptions") == true {
			return true
		}
	}
	signature, signed := picture.Get("captionSignature")
	read := contractCaptionRead(picture)
	if signature == true || contractReadShows(read) {
		return true
	}
	return contractReadTellsNone(read, plan) && len(off) == 0 && pyEqual(pyGet(picture, "codec"), plan.codec) &&
		(!signed || signature == false)
}
