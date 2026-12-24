package library

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// A read lets an original go by its scan of every packet only where the scan
// is one the report vouches for: one that ran to its end, of the file the
// stored probe describes. The record of the title here holds no scan, so that
// the read's is all there is.
func TestAReadsScanCountsOnlyOfTheFileTheProbeDescribes(t *testing.T) {
	const captions = "closedCaptions"
	for _, c := range []struct {
		name   string
		change func(read map[string]any)
		key    string // what it is kept for, "": it goes
	}{
		{"a scan of the file", nil, ""},
		{"a scan its report calls failed", func(r map[string]any) { r["scanError"] = "exit status 1" }, captions},
		{"a scan its report calls failed without a word", func(r map[string]any) { r["scanError"] = nil }, captions},
		{"a scan of a file of more streams", func(r map[string]any) {
			obj(t, r, "scanOf")["streams"] = json.Number("4")
		}, captions},
		{"a scan of a file of fewer streams", func(r map[string]any) {
			obj(t, r, "scanOf")["streams"] = json.Number("2")
		}, captions},
		{"a scan that doesn't count its file's streams", func(r map[string]any) {
			delete(obj(t, r, "scanOf"), "streams")
		}, captions},
		{"a scan of another stream", func(r map[string]any) {
			obj(t, r, "scanOf")["stream"] = json.Number("1")
		}, captions},
		{"a scan of another container", func(r map[string]any) {
			obj(t, r, "scanOf")["container"] = "mpegts"
		}, captions},
		{"a scan that names no file", func(r map[string]any) { delete(r, "scanOf") }, captions},
	} {
		w := wholeTitleIn(t, t.TempDir(), func(w *wholeTitle) {
			w.unscanned(t)
			if c.change != nil {
				c.change(w.Read)
			}
		})
		keptFor(t, c.name, contractAsked(w.ItemDir, w.VersionID, []string{w.SourceID}, w.facts(t)), c.key)
	}
}

// keptFor holds that the check keeps an original for key, "" that it goes.
func keptFor(t *testing.T, name string, held map[string]string, key string) {
	t.Helper()
	if key == "" && len(held) > 0 {
		t.Errorf("%s: kept for %v; want it let go", name, held)
	} else if _, has := held[key]; key != "" && !has {
		t.Errorf("%s: kept for %v; want it kept for %s", name, held, key)
	}
}

// What the check is asked with is what the records themselves name: a probe
// that isn't the one the source record was written of says nothing of the
// original, one the version's record doesn't name is no original of the
// version, and a package of the title that can't be read keeps them all.
func TestTheCheckIsAskedOfTheRecordsThatNameEachOther(t *testing.T) {
	const other = "6c1f5a1f-9e1c-4b64-8b5f-8a4a1e4b2d22"
	for _, c := range []struct {
		name   string
		change func(w *wholeTitle)
		of     string
		key    string // what it is kept for, "": it goes
	}{
		{"the records of a whole title", nil, wholeSource, ""},
		{"a probe with other bytes than its record names", func(w *wholeTitle) {
			librarytest.Write(t, filepath.Join(SourceDir(w.ItemDir, w.SourceID), ProbeFile), append(librarytest.JSON(t, w.Probe), '\n'))
		}, wholeSource, "records"},
		{"an original its version's record doesn't name", func(w *wholeTitle) {
			// as whole a record as the one the version was made of
			o := wholeRecords(t, other, 0, "", "")
			o.VersionID = "7d2a6b2a-0f2d-4c75-9c6a-9b5b2f5c3e33"
			o.Write(t, w.ItemDir, librarytest.WholePackage, nil)
		}, other, "sources"},
		{"a package of another version that can't be read", func(w *wholeTitle) {
			librarytest.Write(t, filepath.Join(VersionDir(w.ItemDir, "7d2a6b2a-0f2d-4c75-9c6a-9b5b2f5c3e33"), PackageFile), []byte(`{"state": "comp`))
		}, wholeSource, "interlaced"},
	} {
		w := wholeTitleIn(t, t.TempDir(), nil)
		if c.change != nil {
			c.change(w)
		}
		keptFor(t, c.name, contractAsked(w.ItemDir, w.VersionID, []string{c.of}, w.facts(t)), c.key)
	}
}
