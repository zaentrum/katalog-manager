package library

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// wholeTitle is a title whose original the contract's check lets go
// (librarytest.Whole). A test changes a value and says what is kept for it.
type wholeTitle struct{ *librarytest.Whole }

const (
	wholeSource  = librarytest.WholeSource
	wholeVersion = librarytest.WholeVersion
)

// wholeRecords are the records of the whole title of the file of size, qh1
// and sha256 (0 and "": those the contract's tests name), under the id
// sourceID.
func wholeRecords(t *testing.T, sourceID string, size int64, qh1, sha256 string) *wholeTitle {
	t.Helper()
	return &wholeTitle{librarytest.WholeOf(t, sourceID, size, qh1, sha256)}
}

// wholeTitleIn writes the whole title, as change leaves it, into the item
// folder itemDir.
func wholeTitleIn(t *testing.T, itemDir string, change func(w *wholeTitle)) *wholeTitle {
	t.Helper()
	w := wholeRecords(t, wholeSource, 0, "", "")
	if change != nil {
		change(w)
	}
	w.Write(t, itemDir, librarytest.WholePackage, nil)
	return w
}

// obj is the object or the list's object at path in v, by keys and indexes.
func obj(t *testing.T, v any, path ...any) map[string]any {
	t.Helper()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			v = v.(map[string]any)[k]
		case int:
			v = v.([]any)[k]
		}
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%v is no object", path)
	}
	return m
}

// film is the source record's picture, scan the scan of the read, verified
// the read-through of the package, and top its first video rendition.
func (w *wholeTitle) film(t *testing.T) map[string]any { return obj(t, w.Source, "streams", 0) }
func (w *wholeTitle) scan(t *testing.T) map[string]any { return obj(t, w.Read, "scan") }
func (w *wholeTitle) verified(t *testing.T) map[string]any {
	return obj(t, w.Package, "scan", "verified")
}
func (w *wholeTitle) top(t *testing.T) map[string]any {
	return obj(t, w.Package, "renditions", "video", 0)
}

// unscanned takes from the source record the scan it holds, and what it
// knows by it, as an original is recorded that no scan has read yet.
func (w *wholeTitle) unscanned(t *testing.T) {
	delete(w.film(t), "captionScan")
	delete(w.film(t), "captionSignature")
	delete(obj(t, w.Source, "essence"), "closedCaptionsKnown")
}

// facts are what the catalog knows of the title's read.
func (w *wholeTitle) facts(t *testing.T) GateFacts {
	t.Helper()
	report := librarytest.JSON(t, w.Read)
	r := &CaptionsRead{Report: report, FFprobe: "7.1.1"}
	windows, err := json.Marshal(w.Read["captionWindows"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(windows, &r.Windows); err != nil {
		t.Fatal(err)
	}
	if n, ok := toFloat(w.Read["duration"]); ok {
		r.Duration = &n
	}
	if n, ok := toFloat(w.Read["gop"]); ok {
		r.Gop = &n
	}
	if span, ok := w.Read["span"].(map[string]any); ok {
		start, _ := toFloat(span["start"])
		end, _ := toFloat(span["end"])
		r.Span = &Span{Start: start, End: end}
	}
	return GateFacts{Captions: r}
}

// gate is the gate of the title's version for its original.
func (w *wholeTitle) gate(t *testing.T) Gate {
	t.Helper()
	g, err := ReadGateWith(w.ItemDir, w.VersionID, w.facts(t), w.SourceID)
	if err != nil {
		return Gate{Unknown: err.Error()}
	}
	return g
}

// goes reports whether the gate lets the original go but for what the spec
// drops by design.
func goes(g Gate) bool { return g.Unknown == "" && len(g.Beyond()) == 0 }

// newWholeFixture is the retire job's fixture with a whole title for its
// movie, as change leaves it, asked of the contract's own check as the
// service asks it.
func newWholeFixture(t *testing.T, change func(w *wholeTitle)) (*retireFixture, *wholeTitle) {
	t.Helper()
	withTheContract(t)
	keep := sourceRecordCheck
	sourceRecordCheck = sourceRecordRefused
	t.Cleanup(func() { sourceRecordCheck = keep })
	f := newRetireFixtureOf(t, sameEssence, sameEssence)
	return f, f.whole(t, change)
}

// whole gives the fixture's movie the records of a whole title of its
// original, as change leaves them, and the catalog the read of it.
func (f *retireFixture) whole(t *testing.T, change func(w *wholeTitle)) *wholeTitle {
	t.Helper()
	b, err := os.ReadFile(f.original)
	if err != nil {
		t.Fatal(err)
	}
	size, qh1, err := QH1(f.original)
	if err != nil {
		t.Fatal(err)
	}
	w := wholeRecords(t, rtSource, size, qh1, "sha256:"+SHA256(b))
	w.VersionID = rtVersion
	obj(t, w.Source, "file")["name"] = filepath.Base(f.original)
	copies, listed := map[string]string{}, []any{}
	for _, path := range []string{f.de, f.en, f.nfo} {
		name := filepath.Base(path)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		copies[name] = string(b)
		kind := "subtitle"
		if strings.HasSuffix(name, ".nfo") {
			kind = "nfo"
		}
		listed = append(listed, map[string]any{"file": "sources/" + rtSource + "/" + name, "originalName": name, "kind": kind})
	}
	w.Source["sidecars"] = listed
	if change != nil {
		change(w)
	}
	w.Write(t, f.itemDir, rtPackage, copies)
	f.readOf(t, w)
	return w
}

// readOf has the catalog keep the read of w of its original.
func (f *retireFixture) readOf(t *testing.T, w *wholeTitle) {
	t.Helper()
	r := w.facts(t).Captions
	windows, err := json.Marshal(r.Windows)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_sourcecaptions SET state = 'read', captionwindows = $2::jsonb, captions = false,
			duration = $3, readspanstart = $4, readspanend = $5, readgop = $6, readreport = $7, readat = now() - interval '1 minute'
		WHERE source_id = $1`, w.SourceID, string(windows), r.Duration, r.Span.Start, r.Span.End, r.Gop, string(r.Report))
}

// The service asks the contract's check of every original: it is what the
// gate has where no test leaves it out.
func TestTheServiceAsksTheContractsCheck(t *testing.T) {
	withTheContract(t)
	w := wholeTitleIn(t, t.TempDir(), nil)
	if g := w.gate(t); !goes(g) || len(g.contract) > 0 {
		t.Fatalf("a whole title: lost %v, unknown %q, scan %q (%s); want it let go", g.Lost, g.Unknown, g.Scan, g.Reasons())
	}
	// a key nobody but the contract's check names
	w = wholeTitleIn(t, t.TempDir(), func(w *wholeTitle) { obj(t, w.Probe, "format")["nb_programs"] = json.Number("2") })
	if g := w.gate(t); goes(g) || !strings.Contains(g.Reasons(), "programs") {
		t.Errorf("a file of two programmes: %+v; want it kept for them", g)
	}
	// and of a deletion
	f, _ := newWholeFixture(t, nil)
	f.deletedBy(t, "a whole title")
}
