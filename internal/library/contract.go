package library

import (
	"slices"
	"strings"
)

// The contract's deletion check: the block "the deletion gate, shared" of the
// schemas' tools/libv2_records.py (record logic RecordLogic, sha256 pinned in
// testdata/contract/SHA256SUMS), function for function and under its names,
// which the contract's validator and rebuild run as the same text. It says
// whether the originals of a version may be deleted, and what that gives up:
// VersionGate is its one answer, and the gate (ReadGateWith) keeps every
// original it keeps, beside rules of its own.
//
//	contract_values.go    how a value of a record is read
//	contract_captions.go  the windows of a read, the plan's span, the scan of every packet
//	contract_fields.go    whether a picture is in fields, and what proves that it isn't
//	contract_lists.go     the closed lists, and what a record says that its essence doesn't
//	contract_essence.go   what an original and a package carry, of their own records
//	contract_compare.go   what a package has less of: length, picture, streams, chapters
//	contract_counts.go    its own numbers: where its sounds start, its pictures, the lines of its subtitles
//	contract.go           the check itself, and the read an event carries
//
// Following the contract: a condition it adds lands in the function of the
// same name; RecordLogic and ScanForm move with it, and the vendored files
// and their sums. TestThePortIsTheContracts and the differential
// (TestThePortAnswersAsTheContract) fail until all of them do.
//
// A value the contract's Python raises at, or one this can't read as it does
// (raised), keeps the original.

const (
	// RecordLogic is the record logic the port is of (LIBV2_RECORDS). What an
	// older one let go is asked again: RecordLogic is part of what a verdict
	// is kept under.
	RecordLogic = 20
	// ScanForm is the one form of a scan of every packet the check takes a
	// none from (the plan's scan.form): the first that counts the lines of
	// each subtitle (subtitles) and says when the picture and the sounds
	// start (starts).
	ScanForm = 5
)

// contractCarried are the two keys an original's records hold it by, and
// contractNever every key no person's word lets an original go by (the record
// logic's CARRIED_KEYS and NEVER_ACCEPTED): its captions, its fields, a
// package that doesn't stand for it, records that don't agree, a length, a
// copied picture, originals that aren't told, a sound that is not known to
// start where it did, and a picture that is not known to have every picture.
// Every other key is a loss that may be accepted by its name.
var (
	contractCarried = []string{"closedCaptions", "interlaced"}
	contractNever   = append(slices.Clone(contractCarried), "package", "records", "duration", "copiedPicture", "sources",
		"soundStart", "pictures")
)

// NeverAccepted reports whether the key of a deletion check is one no
// person's word lets an original go by.
func NeverAccepted(key string) bool { return slices.Contains(contractNever, key) }

// VersionGateOf is what the deletion check is asked with: the version's
// record (nil: none that can be read), the source record of each original it
// names (nil of one that can't be read), the probe kept of each and the reads
// of it, both in their order, the version's own package record (nil: none),
// what PackageStanding says of it, and the package records of every version
// of the title.
type VersionGateOf struct {
	Version  any
	Sources  []any
	Package  any
	Standing string
	Packages []any
	Probes   []any
	Reads    [][]any // none at all: no read of any
}

// VersionGate is the record logic's version_gate: what deleting the originals
// of a version costs, {key: why}, "" where the key says it itself; empty:
// nothing. It computes both sides itself, and reads no file: whether the
// original's file is still the one that was read, and the package's files
// still there, is asked right before it goes.
func VersionGate(of VersionGateOf) (lost map[string]string) {
	defer func() {
		if r := recover(); r != nil {
			x, ok := r.(raised)
			if !ok {
				panic(r)
			}
			held := heldWhy{}
			held.carried("a record can't be read: " + x.why)
			lost = held
		}
	}()
	return contractVersionGate(of)
}

func contractVersionGate(of VersionGateOf) map[string]string {
	sources, probes := of.Sources, slices.Clone(of.Probes)
	for len(probes) < len(sources) {
		probes = append(probes, nil)
	}
	reads := of.Reads
	if len(reads) == 0 {
		reads = make([][]any, len(sources))
	}
	held := contractGateHolds(sources, of.Packages, probes, slices.Concat(reads...))
	if len(probes) != len(sources) || len(reads) != len(sources) {
		held["records"] = "its probes, or the reads of its deletions, are not one for each of its originals"
	}
	var essences []Doc
	var chapters []string
	var scanned scansTold
	for i := range min(len(sources), len(probes), len(reads)) {
		probe := probes[i]
		if why := contractSourceAgainst(sources[i], probe); why != "" {
			held.add("records", why)
		}
		s := pyDict(sources[i])
		streams, plan := pyGet(s, "streams"), contractPlanOfRecord(s, probe)
		carries := contractSourceEssence(streams, pyGet(pyDict(probe), "chapters"), contractRecordOffList(s), plan)
		if pyGet(carries, "closedCaptionsKnown") == true && pyGet(pyDict(pyGet(s, "essence")), "closedCaptionsKnown") != true {
			held.add("records", "the essence its record states does not know its closed captions, where its streams do")
		}
		essences = append(essences, contractEssenceAsRead(carries, reads[i], plan))
		scans := []any{pyGet(contractPictureOf(streams), "captionScan")}
		for _, r := range reads[i] {
			if scan, has := pyDict(r).Get("scan"); has {
				scans = append(scans, scan)
			}
		}
		var told []Doc
		for _, x := range scans {
			if contractScanTellsNone(x, plan) {
				told = append(told, x.(Doc))
			}
		}
		if why := contractChaptersHidden(probe, told); why != "" {
			chapters = append(chapters, why)
		}
		scanned.frames = append(scanned.frames, contractFramesTold(told))
		scanned.lines = append(scanned.lines, contractLinesTold(told))
		scanned.starts = append(scanned.starts, contractStartsTold(told))
		if why := contractBytesDiffer(plan, scans, of.Packages); why != "" {
			held.carried(why)
		}
		if why := contractLightLost(s, probe, plan, scans); why != "" {
			held.add("hdr10Plus", why)
		}
	}
	if why := contractSourcesUnnamed(of.Version, sources, of.Package); why != "" {
		held.add("sources", why)
	}
	if why := contractChaptersLost(of.Version, probes); why != "" {
		chapters = append([]string{why}, chapters...)
	}
	if len(chapters) > 0 {
		held.add("chapters", strings.Join(chapters, "; "))
	}
	var alone Doc
	var streams any
	if len(essences) == 1 {
		alone = essences[0]
	}
	if len(sources) == 1 {
		streams = pyGet(pyDict(sources[0]), "streams")
	}
	if of.Standing != "" {
		held.add("package", of.Standing)
	}
	if pkg, ok := of.Package.(Doc); ok {
		if why := contractPackageAgainst(pkg, alone, streams); why != "" {
			held.add("records", why)
		}
	}
	held.addAll(contractCompared(sources, probes, of.Package, of.Packages, scanned))
	captions := "its closed captions are not known"
	if slices.ContainsFunc(essences, func(e Doc) bool { return pyGet(e, "closedCaptions") == true }) {
		captions = "its closed captions are carried"
	}
	said := map[string]string{"closedCaptions": captions, "interlaced": "it is marked as fields"}
	out := map[string]string{}
	for k := range contractDeletionGate(essences, contractPackageEssence(of.Package, alone, streams), held) {
		if out[k] = held[k]; out[k] == "" {
			out[k] = said[k]
		}
	}
	return out
}

// contractDeletionGate is the record logic's deletion_gate: what the essences
// of a version's sources have that its package's has not, and every key held
// holds.
func contractDeletionGate(sources []Doc, pkg Doc, held heldWhy) map[string]bool {
	lost := map[string]bool{}
	if len(sources) == 0 {
		lost["closedCaptions"], lost["interlaced"] = true, true
	}
	for _, key := range lossFlags {
		had := slices.ContainsFunc(sources, func(s Doc) bool { return pyGet(s, key) != false })
		if had && pyGet(pkg, key) != true {
			lost[key] = true
		}
	}
	for _, s := range sources {
		if pyGet(s, "closedCaptions") != false || pyGet(s, "closedCaptionsKnown") != true {
			lost["closedCaptions"] = true
		}
		if pyGet(s, "interlaced") != false {
			lost["interlaced"] = true
		}
	}
	for _, key := range lossCounts {
		kept, ok := contractNumber(pyGet(pkg, key))
		for _, s := range sources {
			if had, told := contractNumber(pyGet(s, key)); !ok || !told || kept < had {
				lost[key] = true
			}
		}
	}
	for _, key := range lossLanguages {
		kept := pyList(pyGet(pkg, key))
		for _, s := range sources {
			list, isList := pyGet(s, key).([]any)
			if !isList {
				lost[key+":unreadable"] = true
			}
			for _, x := range list {
				if !pyInList(x, kept) {
					lost[key+":"+pyFormat(x)] = true
				}
			}
		}
	}
	for k := range held {
		lost[k] = true
	}
	return lost
}

// contractRead is the read of a report (the "original" the analyzer sent) as
// the record logic takes a deletion's captionsRead, loaded as the schemas'
// loaders load a record (LoadRecord); nil of one that can't be read: its
// windows, and its span, its gop, the file it names (sizeBytes, qh1) and its
// scan of every packet, each as the report gives it and where it does -
// nothing is filled in from the record or the claim, which would make a read
// of any file one of this.
//
// A scan the report says failed (scanError), or whose file it doesn't
// describe as the stored probe does (scanOf: contractScanIsOf), is one that
// can't be read, but for one that shows captions, which is enough however far
// it came.
func contractRead(report []byte, probe any) any {
	if report == nil {
		return nil
	}
	orig, err := LoadRecord(report)
	if err != nil {
		return nil
	}
	r := Doc{{"windows", pyGet(orig, "captionWindows")}}
	for _, k := range []string{"span", "gop", "sizeBytes", "qh1"} {
		if v, has := orig.Get(k); has {
			r = append(r, Field{k, v})
		}
	}
	if scan, has := orig.Get("scan"); has {
		if !contractScanShows(scan) && (pyHas(orig, "scanError") || !contractScanIsOf(pyGet(orig, "scanOf"), probe)) {
			scan = nil
		}
		r = append(r, Field{"scan", scan})
	}
	return r
}

// contractScanIsOf reports whether what a scan's report says of the file it
// read (scanOf: {container, stream, streams}, of a probe of its own) is what
// the stored probe says: where the scan's endsAt lies was told by it.
func contractScanIsOf(of, probe any) bool {
	d, p := pyDict(of), pyDict(probe)
	film := contractFilmOf(p)
	stream, ok1 := contractCount(pyGet(d, "stream"))
	streams, ok2 := contractCount(pyGet(d, "streams"))
	index, ok3 := contractCount(pyGet(film, "index"))
	container, _ := pyGet(d, "container").(string)
	return film != nil && ok1 && ok2 && ok3 && container != "" &&
		pyGet(pyDict(pyGet(p, "format")), "format_name") == container && stream == index &&
		streams == int64(len(pyList(pyGet(p, "streams"))))
}

// CaptionsReadOf is the read r of an original's frames, the one the gate
// decided on, as an original-deleted event carries it (captionsRead, the
// contract's): its windows as the record logic keeps them (window_of), the
// span and the gop it reported where it gives them as numbers, the file it
// names and its scan of every packet as it reported them, the release of the
// ffprobe that read it, and when it was read; nil of none, of one whose
// report the catalog doesn't keep, or one with no windows or no moment.
func CaptionsReadOf(r *CaptionsRead) Doc {
	if r == nil || r.ReadAt == nil {
		return nil
	}
	orig, err := LoadRecord(r.Report)
	if err != nil {
		return nil
	}
	list := pyList(pyGet(orig, "captionWindows"))
	if len(list) == 0 {
		return nil
	}
	ws := make([]any, 0, len(list))
	for _, w := range list {
		o, _ := contractWindow(w)
		ws = append(ws, o.doc)
	}
	out := Doc{{"windows", ws}}
	if sp, ok := pyGet(orig, "span").(Doc); ok {
		start, okS := contractNumber(pyGet(sp, "start"))
		end, okE := contractNumber(pyGet(sp, "end"))
		if okS && okE {
			out = append(out, Field{"span", Doc{{"start", start}, {"end", end}}})
		}
	}
	if g, ok := contractNumber(pyGet(orig, "gop")); ok && g >= 0 {
		out = append(out, Field{"gop", g})
	}
	if file := contractFileTold(orig); file.whole() {
		out = append(out, Field{"sizeBytes", file.size}, Field{"qh1", file.qh1})
	}
	if scan := contractScanOf(pyGet(orig, "scan")); scan != nil && !pyHas(orig, "scanError") {
		out = append(out, Field{"scan", scan})
	}
	if v := strings.TrimSpace(r.FFprobe); v != "" {
		out = append(out, Field{"ffprobe", v})
	}
	return append(out, Field{"at", Timestamp(*r.ReadAt)})
}
