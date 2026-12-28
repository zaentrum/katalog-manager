package library

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The scan of every packet of an original's picture, as its reader reports it
// (the caption-window plan's scan): what the captions backfill keeps of it. It
// decides nothing of a deletion. The deletion check reads the report itself,
// and JudgeScan asks the check's own functions what it will make of it.

// The states of a scan.
const (
	ScanNone     = "none"     // complete, and with its windows it tells that there are no captions
	ScanCaptions = "captions" // it found captions, however far it came
	ScanUntold   = "untold"   // complete, and it tells nothing: another scan of the file tells no more
	ScanFailed   = "failed"   // none that counts
	ScanFormed   = "form"     // of another form than the check reads (ScanForm)
	ScanHeld     = "held"     // none is made: the check keeps the original whatever one finds (ScanHeldBy)
)

// ScanTellsUnscanned says whether the deletion check takes a scan of every
// packet for what a read of windows can't tell of a picture (unscanned: HEVC).
// It does (scanTellsNone), and the captions backfill asks for the scans of
// those originals, the ones it had set aside too. This is the one place to
// switch: false has the check ask the source record alone, for the picture's
// captionSignature, and none of those scans is made.
var ScanTellsUnscanned = true

// ScanHeldWhy is why no scan is made of an original the deletion check keeps
// whatever a scan finds.
const ScanHeldWhy = "codec of the picture: the deletion check takes no scan of it"

// ScanHeldBy reports whether the deletion check keeps the original of the
// source folder dir whatever a scan of it finds, by the check's own rule
// (unscanned): of none while it takes the scan (ScanTellsUnscanned). An error
// is of records that can't be read now.
func ScanHeldBy(dir string) (bool, error) {
	if ScanTellsUnscanned {
		return false, nil
	}
	rec, err := readWritten(filepath.Join(dir, "source.json"), false)
	if err != nil {
		return false, err
	}
	probe, err := readWritten(filepath.Join(dir, ProbeFile), false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return unscanned([]Doc{rec}, []Doc{probe}) != "", nil
}

// ScanVerdict is what a report says by its scan: its state ("": it has none,
// nor why), why it tells nothing or failed, its form, and the record logic
// its reader names beside it (nil: none).
type ScanVerdict struct {
	State, Why string
	Form       int64
	Logic      *int64
}

// Kept reports whether the report of the scan is one to keep: a complete scan,
// or one that found captions.
func (v ScanVerdict) Kept() bool {
	return v.State == ScanNone || v.State == ScanCaptions || v.State == ScanUntold
}

// JudgeScan is what the report of a read (its "original", as sent) says by its
// scan of the original sid, whose records lie in the source folder dir. A scan
// is held to the stored probe (scanOf), to the file its record names (its
// size, its qh1, its sha256) and to the plan's form, by the deletion check's
// own functions.
func JudgeScan(dir, sid string, report []byte) (v ScanVerdict) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(raised); !ok {
				panic(r)
			}
			v = ScanVerdict{State: ScanFailed, Why: "record: not readable"}
		}
	}()
	orig, err := LoadRecord(report)
	if err != nil {
		return ScanVerdict{State: ScanFailed, Why: "report: not readable"}
	}
	if n, ok := contractCount(pyGet(orig, "scanLogic")); ok {
		v.Logic = &n
	}
	given, has := orig.Get("scan")
	v.Form, _ = contractCount(pyGet(pyDict(given), "form"))
	if contractScanShows(given) {
		v.State = ScanCaptions
		return v
	}
	if pyHas(orig, "scanError") {
		v.State, v.Why = ScanFailed, "scan: failed"
		if said, _ := pyGet(orig, "scanError").(string); strings.TrimSpace(said) != "" {
			v.Why = strings.TrimSpace(said)
		}
		return v
	}
	if !has {
		return v
	}
	of := contractRecords(filepath.Dir(filepath.Dir(filepath.Clean(dir))), sid)
	plan := contractPlanOfRecord(pyDict(of.record), of.probe)
	scan := contractScanOf(given)
	switch {
	case v.Form >= 1 && v.Form != ScanForm:
		v.State, v.Why = ScanFormed, scanOtherForm
	case scan == nil && scanSaysMore(given) != nil:
		// a newer reader's, which says more than this check knows
		v.State, v.Why = ScanFormed, scanOtherForm+" ("+strings.Join(scanSaysMore(given), ", ")+")"
	case scan == nil:
		v.State, v.Why = ScanFailed, "scan: not as the plan describes one"
	case pyGet(scan, "complete") != true:
		v.State, v.Why = ScanFailed, "scan: not complete"
	case plan == nil:
		v.State, v.Why = ScanUntold, scanNoPlan
	case !plan.file.whole() || contractFileTold(scan) != plan.file || contractFileTold(orig) != plan.file:
		v.State, v.Why = ScanFailed, "file read: not the one its record names"
	default:
		v.State, v.Why = ScanNone, ""
		if !contractReadTellsNone(contractRead(report, of.probe), plan) {
			v.State, v.Why = ScanUntold, scanUntoldWhy(orig, scan, of.probe, plan)
		}
	}
	return v
}

// scanSaysMore are the keys of a scan, as given, that the check doesn't know
// (contractScanKeys, and those of its first frame), where it reads as a scan
// without them; nil where it has none, or is no scan without them either.
func scanSaysMore(given any) (more []string) {
	var known Doc
	for _, f := range pyDict(given) {
		if !slices.Contains(contractScanKeys, f.Key) {
			more = append(more, f.Key)
			continue
		}
		if frame, ok := f.Value.(Doc); ok && f.Key == "firstFrame" {
			var told Doc
			for _, w := range frame {
				if w.Key == "sideData" || slices.Contains(contractFrameWords, w.Key) {
					told = append(told, w)
				} else {
					more = append(more, "firstFrame."+w.Key)
				}
			}
			f.Value = told
		}
		known = append(known, f)
	}
	if contractScanOf(known) == nil {
		return nil
	}
	return more
}

const (
	scanOtherForm = "form of the scan: not the deletion check's"

	scanNoPlan   = "plan of the picture: none by its records"
	scanNoCodec  = "codec of the picture: none a scan reads"
	scanUncount  = "pictures the container counts: not readable"
	scanNoRecord = "size and qh1 in its record: missing"
)

// scanUntoldWhy says why a complete scan of the record's file, by its size and
// its qh1, tells nothing (contractReadTellsNone).
func scanUntoldWhy(orig, scan Doc, probe any, plan *contractPlan) string {
	ends, told := contractCount(pyGet(scan, "endsAt"))
	packets, _ := contractCount(pyGet(scan, "packets"))
	switch {
	case !contractScanIsOf(pyGet(orig, "scanOf"), probe):
		return "file read: not as its stored probe describes it"
	case !pyIn(pyGet(scan, "codec"), ScanCodecs):
		return scanNoCodec
	case !pyEqual(pyGet(scan, "codec"), plan.codec):
		return "codec of the picture: not its stored probe's"
	case len(plan.sha256) > 0 && plan.sha256[0] != contractSHA(scan, "sha256"):
		return "sha256 of the file: not its record's"
	case !told:
		return "end of the film in the file: not told"
	case ends != plan.file.size:
		return "end of the film in the file: not the file's end"
	case !plan.picturesOK:
		return scanUncount
	case packets < plan.pictures:
		return "packets read: fewer than the pictures the container counts"
	case !contractScanTellsNone(scan, plan):
		return "span of the packets read: not the picture's by its records"
	}
	return "windows of the read: they tell nothing by the plan"
}

// ScanCantTell says why no scan of the original sid, whose records lie in the
// source folder dir, could tell that it has no captions, whatever it finds: by
// its records alone, so that its file is not read for nothing. "": one may.
// An error is of records that can't be opened now.
func ScanCantTell(dir, sid string) (why string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(raised); !ok {
				panic(r)
			}
			why = scanNoPlan
		}
	}()
	for _, name := range []string{"source.json", ProbeFile} {
		f, err := storage.Open(filepath.Join(dir, name))
		if err == nil {
			_ = f.Close()
		} else if name == "source.json" || !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	of := contractRecords(filepath.Dir(filepath.Dir(filepath.Clean(dir))), sid)
	plan := contractPlanOfRecord(pyDict(of.record), of.probe)
	switch {
	case plan == nil:
		return scanNoPlan, nil
	case !plan.file.whole():
		return scanNoRecord, nil
	case !pyIn(plan.codec, ScanCodecs):
		return scanNoCodec, nil
	case !plan.picturesOK:
		return scanUncount, nil
	}
	return "", nil
}
