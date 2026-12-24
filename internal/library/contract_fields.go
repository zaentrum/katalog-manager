package library

import (
	"math"
	"math/big"
	"strings"
)

// How the contract's deletion check reads whether a picture is in fields: a
// record, a probe, a read or a package's scan that says so keeps the
// original, and only the read-through of every frame of that very file, all
// its values given and in agreement, proves that it has none.

// The limits a scan's values are held to (FIELDS_PROOF; each one's meaning is
// written in the package schema), and how far two frame rates may lie apart
// and be one (RATE_SLACK).
const (
	proofForm            = 1
	proofCombedFrames    = 2
	proofCombedShare     = 0.002
	proofCombedRun       = 1
	proofRepeatShare     = 0.005
	proofBlindRun        = 49
	proofDeterminedShare = 0.5
	proofWindows         = 5
	proofWindowFrames    = 200
	proofWindowCombed    = 9
	proofWindowEdges     = 2
	rateSlack            = 1e-4
)

// proofFilter is the one filter a picture of whole frames may have gone
// through (FIELDS_FILTERS).
const proofFilter = "setfield=prog"

// proofSaid is what a value of a scan says of whole frames: not given (or of
// another form of the meanings), given and in agreement, or given and saying
// otherwise, or one that can't be read.
type proofSaid int

const (
	proofMissing proofSaid = iota
	proofAgrees
	proofAgainst
)

func proofIs(good bool) proofSaid {
	if good {
		return proofAgrees
	}
	return proofAgainst
}

// proofValue is one of them by its name.
type proofValue struct {
	name string
	said proofSaid
}

// contractFieldOrder is the record logic's field_order_word: as written,
// "unknown" where none is given.
func contractFieldOrder(v any) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return "unknown"
}

// contractReadThrough is the record logic's read_through.
func contractReadThrough(verified any) bool {
	v := pyDict(verified)
	return pyGet(v, "ok") == true && pyGet(v, "complete") == true && contractFramesComplete(v)
}

// contractProofValues is the record logic's proof_values: what the values of
// a scan that found progressive say of whole frames, in its order.
func contractProofValues(scan Doc) []proofValue {
	v := pyDict(pyGet(scan, "verified"))
	var out []proofValue
	put := func(name string, said proofSaid) { out = append(out, proofValue{name, said}) }
	word := func(name string, doc Doc, good any) {
		if x := pyGet(doc, name); x == nil {
			put(name, proofMissing)
		} else {
			put(name, proofIs(pyEqual(x, good)))
		}
	}
	none := func(name string, doc Doc, also ...string) {
		if x, has := doc.Get(name); !has {
			put(name, proofMissing)
		} else {
			put(name, proofIs(x == nil || pyIn(x, also)))
		}
	}
	count := func(name string, good func(n int64) bool) (int64, bool) {
		x, has := v.Get(name)
		n, ok := contractCount(x)
		if !has {
			put(name, proofMissing)
		} else {
			put(name, proofIs(ok && good(n)))
		}
		return n, ok
	}
	zero := func(n int64) bool { return n == 0 }

	word("judgedBy", scan, "pictures")
	word("fieldOrder", scan, NothingFound)
	none("order", scan)
	none("orderBy", scan)
	if x := pyGet(scan, "orderSeen"); x == nil {
		put("orderSeen", proofMissing)
	} else {
		put("orderSeen", proofIs(x == false))
	}
	none("filter", scan, proofFilter)
	if n, ok := contractCount(pyGet(v, "form")); !ok || n != proofForm {
		put("form", proofMissing)
	} else {
		put("form", proofAgrees)
	}
	none("why", v)
	word("sampleFound", v, NothingFound)
	word("sampleDone", v, pyGet(scan, "done"))
	frames := countOr0(pyGet(v, "frames"))
	for _, name := range []string{"chunksInFields", "otherOrder", "matchedUnsure", "droppedDistinct", "uncertainCycles",
		"seen", "interlacedFrames"} {
		count(name, zero)
	}
	count("blindRun", func(n int64) bool { return n <= proofBlindRun })
	repeats, okRepeats := count("repeats", func(n int64) bool { return cmpCount(n, proofRepeatShare*float64(frames)) <= 0 })
	seen, okSeen := count("determined", func(n int64) bool {
		return cmpCount(n, proofDeterminedShare*float64(frames)) >= 0 && n <= frames
	})
	of := frames
	if okSeen {
		of = seen
	}
	few := math.Max(proofCombedFrames, proofCombedShare*float64(of))
	combed, okCombed := count("combedOut", func(n int64) bool { return cmpCount(n, few) <= 0 && n <= frames })
	count("combedOutRun", func(n int64) bool {
		return n <= proofCombedRun && (!okCombed || (n == 0) == (combed == 0))
	})
	if x, has := v.Get("offCadence"); has {
		if _, ok := contractCountTo(x, frames/5); !ok {
			put("offCadence", proofAgainst)
		}
	}
	idet, has := scan.Get("idet")
	i, isDoc := idet.(Doc)
	switch {
	case !has:
		put("idet", proofMissing)
		return out
	case !isDoc:
		put("idet", proofAgainst)
		return out
	}
	put("idet", contractSampleSays(i, sampleLimits{few: few, combed: combed, okCombed: okCombed,
		repeatShare: proofRepeatShare * float64(frames), repeats: repeats, okRepeats: okRepeats}))
	return out
}

// sampleLimits is what the read-through of every frame says, that a sample
// of them is held to.
type sampleLimits struct {
	few         float64
	combed      int64
	okCombed    bool
	repeatShare float64
	repeats     int64
	okRepeats   bool
}

// contractSampleSays is what a scan's sample (idet) says of whole frames, the
// second half of proof_values.
func contractSampleSays(i Doc, l sampleLimits) proofSaid {
	windowsV, hasWindows := i.Get("windows")
	windows, okWindows := windowsV.(Doc)
	if hasWindows && !okWindows {
		return proofAgainst
	}
	all, unread := true, false
	read := func(doc Doc, name string) int64 {
		x, has := doc.Get(name)
		n, ok := contractCount(x)
		all, unread = all && ok, unread || (has && !ok)
		return n
	}
	told, kinds := map[string]int64{}, map[string]int64{}
	for _, k := range []string{"frames", "tff", "bff", "progressive", "undetermined", "repeatedTop", "repeatedBottom",
		"matchedCombed"} {
		told[k] = read(i, k)
	}
	for _, k := range []string{"film", "video", "whole", "unsure", "detail"} {
		kinds[k] = read(windows, k)
	}
	for _, k := range []string{"matchedDetermined", "matchedRun", "cadenceBlocks", "otherBlocks", "blindBlocks"} {
		if x, has := i.Get(k); has {
			if _, ok := contractCount(x); !ok {
				unread = true
			}
		}
	}
	if unread || kinds["film"] > 0 || kinds["video"] > 0 || kinds["unsure"] > 0 || kinds["detail"] > 0 {
		return proofAgainst
	}
	const limit = proofWindows * proofWindowCombed
	edges := float64(proofWindowEdges) * float64(kinds["whole"])
	fields, again := uint64(told["tff"])+uint64(told["bff"]), uint64(told["repeatedTop"])+uint64(told["repeatedBottom"])
	most := l.few
	if l.okCombed {
		most = float64(l.combed)
	}
	mostAgain := l.repeatShare
	if l.okRepeats {
		mostAgain = float64(l.repeats)
	}
	more := float64(fields) > math.Min(limit, most+edges) || float64(again) > math.Min(limit, mostAgain+edges) ||
		told["matchedCombed"] > limit || uint64(countOr0(pyGet(i, "cadenceBlocks"))) > again ||
		told["frames"] > proofWindows*proofWindowFrames || kinds["whole"] > proofWindows
	switch {
	case more:
		return proofAgainst
	case !all:
		return proofMissing
	}
	sum := new(big.Int).SetUint64(fields)
	sum.Add(sum, big.NewInt(told["progressive"])).Add(sum, big.NewInt(told["undetermined"]))
	return proofIs(kinds["whole"] > 0 && told["frames"] > 0 && sum.Cmp(big.NewInt(told["frames"])) == 0)
}

// contractScanHolds is the record logic's scan_holds: why the scan of the
// package record pkg keeps its title's originals in fields, "" when it says
// nothing or lets them go.
func contractScanHolds(pkg any) string {
	p, ok := pkg.(Doc)
	if !ok {
		return "a package record of the title can't be read"
	}
	scanV := pyGet(p, "scan")
	if scanV == nil {
		return ""
	}
	scan, ok := scanV.(Doc)
	if !ok {
		return "the scan of a package of the title is no object"
	}
	found, done, verified := pyGet(scan, "found"), pyGet(scan, "done"), pyGet(scan, "verified")
	if found != NothingFound {
		return "the scan of a package of the title found " + pyRepr(found)
	}
	if !contractReadThrough(verified) {
		return "the scan of a package of the title found progressive without its whole title read through"
	}
	if !pyIn(done, ScanDone) {
		return "the scan of a package of the title says " + pyRepr(done) + " was done"
	}
	if chunks, has := verified.(Doc).Get("chunksInFields"); has {
		if n, ok := contractCount(chunks); !ok || n > 0 {
			return "the scan of a package of the title found progressive, but its read-through counted chunks in fields"
		}
	}
	if idet := pyGet(scan, "idet"); idet != nil {
		id, ok := idet.(Doc)
		var counts [3]uint64
		for i, k := range []string{"tff", "bff", "progressive"} {
			if x, has := id.Get(k); has {
				n, okCount := contractCount(x)
				counts[i], ok = uint64(n), ok && okCount
			}
		}
		if !ok || counts[0]+counts[1] > counts[2] {
			return "the scan of a package of the title found progressive, but its examination counted more fields " +
				"than frames"
		}
	}
	return ""
}

// contractScanAgainst is the record logic's scan_against: why the scan of a
// package record that lets its title's originals go by contractScanHolds keeps
// them all the same, "" where none of its values says otherwise.
func contractScanAgainst(pkg any) string {
	scan, ok := pyGet(pyDict(pkg), "scan").(Doc)
	if !ok || contractScanHolds(pkg) != "" {
		return ""
	}
	var against []string
	for _, v := range contractProofValues(scan) {
		if v.said == proofAgainst {
			against = append(against, v.name)
		}
	}
	if len(against) == 0 {
		return ""
	}
	return "the scan of a package of the title found progressive, and says otherwise itself: " + strings.Join(against, ", ")
}

// contractInFields is the record logic's in_fields: why the originals are in
// fields as the deletion check reads it, "" where nothing says so.
func contractInFields(sources, packages, probes, reads []any) string {
	for _, sv := range sources {
		s, ok := sv.(Doc)
		if !ok {
			return "a source record of it can't be read"
		}
		if pyGet(pyDict(pyGet(s, "essence")), "interlaced") == true {
			return "its record is marked interlaced"
		}
		for _, x := range pyDocs(pyGet(s, "streams")) {
			if pyGet(x, "type") != "video" || contractAttached(x) {
				continue
			}
			if o := contractFieldOrder(pyGet(x, "fieldOrder")); o != NothingFound {
				return "its record's field order is " + pyRepr(o)
			}
			if windows, has := x.Get("captionWindows"); has && contractCountsFields(windows) {
				return "a caption window of its picture counted interlaced frames, or a count it can't be read for"
			}
		}
	}
	for _, p := range probes {
		for _, x := range pyDocs(pyGet(pyDict(p), "streams")) {
			if pyGet(x, "codec_type") == "video" && !probeCover(x) {
				if o := contractFieldOrder(pyGet(x, "field_order")); o != NothingFound {
					return "its probe's field order is " + pyRepr(o)
				}
			}
		}
	}
	for _, r := range reads {
		if d, ok := r.(Doc); !ok || contractCountsFields(pyGet(d, "windows")) {
			return "the read its deletion carries counted interlaced frames, or can't be read"
		}
	}
	for _, pkg := range packages {
		if why := contractScanHolds(pkg); why != "" {
			return why
		}
	}
	return ""
}

// contractFramesProven is the record logic's frames_proven: whether the
// package record pkg proves that the picture of an original has no fields:
// its scan says so, every value of it is given and agrees, and its
// read-through was of the very original and its picture, all of it, at its
// frame rate.
func contractFramesProven(pkg any, plan *contractPlan) bool {
	if plan == nil || !plan.file.whole() || !plan.picturesOK || !plan.hasIndex || contractScanHolds(pkg) != "" {
		return false
	}
	scan := pyDict(pyGet(pyDict(pkg), "scan"))
	verified := pyDict(pyGet(scan, "verified"))
	for _, v := range contractProofValues(scan) {
		if v.said != proofAgrees {
			return false
		}
	}
	sha := contractSHA(verified, "sha256")
	if contractFileTold(verified) != plan.file || sha == "" {
		return false
	}
	for _, x := range plan.sha256 {
		if x != sha {
			return false
		}
	}
	codec, okCodec := plan.codec.(string)
	index, okIndex := contractCount(pyGet(verified, "streamIndex"))
	step, okStep := frameStepOf(Doc{{"avg_frame_rate", pyGet(scan, "frameRate")}})
	packets, okPackets := contractCount(pyGet(verified, "packets"))
	return okIndex && index == plan.index && okCodec && pyGet(verified, "codec") == codec &&
		okStep && math.Abs(step-plan.step) <= rateSlack*plan.step && okPackets && packets >= plan.pictures &&
		math.Abs(float64(float64(packets)*plan.step)-(plan.end-plan.start)) <= contractTolerance(plan)
}
