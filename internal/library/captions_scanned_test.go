package library

import (
	"encoding/json"
	"strings"
	"testing"
)

// hevcTitle has the whole title's picture be HEVC in every record of it, its
// source record without the picture's signature.
func hevcTitle(t *testing.T, w *wholeTitle) {
	t.Helper()
	w.film(t)["codec"], obj(t, w.Probe, "streams", 0)["codec_name"] = "hevc", "hevc"
	w.scan(t)["codec"], w.verified(t)["codec"] = "hevc", "hevc"
	if scan, ok := w.film(t)["captionScan"].(map[string]any); ok {
		scan["codec"] = "hevc"
	}
	delete(w.film(t), "captionSignature")
}

// The captions of an HEVC picture, which a read of windows can't tell, are told
// by a scan of every packet, its record's or its read's: one that found none
// lets the original go, one that found some keeps it, said as captions that
// are there. No scan, one of another file, of the form before or not to its
// end tells nothing, and nor does any while the check takes none.
func TestAScanTellsTheCaptionsOfAnHEVCPicture(t *testing.T) {
	withTheContract(t)
	carried := func(by string) string { return CaptionsCarried + " (" + by + "); " + captionsCarriedNote }
	for _, c := range []struct {
		name     string
		change   func(w *wholeTitle)
		captions string // what it is said to carry
		unknown  string // how what isn't known begins
	}{
		{name: "the read's scan found none", change: func(w *wholeTitle) { w.unscanned(t) }},
		{name: "the record's scan found none", change: func(w *wholeTitle) { delete(w.Read, "scan") }},
		{name: "no scan", change: func(w *wholeTitle) { w.unscanned(t); delete(w.Read, "scan") }, unknown: CaptionsUnscanned +
			": hevc carries them where a read of windows may not see them, and neither its record (captionSignature) nor " +
			"a scan of every packet of its picture says that it has none"},
		{name: "a scan of the form before", change: func(w *wholeTitle) {
			w.unscanned(t)
			w.scan(t)["form"] = json.Number("4")
			delete(w.scan(t), "subtitles")
			delete(w.scan(t), "starts")
		}, unknown: CaptionsUnscanned},
		{name: "a scan of the form now without its starts", change: func(w *wholeTitle) {
			w.unscanned(t)
			delete(w.scan(t), "starts")
		}, unknown: CaptionsUnscanned},
		{name: "a scan of another file", change: func(w *wholeTitle) {
			w.unscanned(t)
			w.scan(t)["qh1"] = "sha256:" + strings.Repeat("1", 64)
		}, unknown: CaptionsUnscanned},
		{name: "a scan not to the end", change: func(w *wholeTitle) {
			w.unscanned(t)
			w.scan(t)["complete"] = false
		}, unknown: CaptionsUnscanned},
		{name: "the read's scan found them", change: func(w *wholeTitle) {
			w.unscanned(t)
			w.scan(t)["captions"] = true
		}, captions: carried("a scan of every packet of its picture found them")},
		{name: "the record's scan found them", change: func(w *wholeTitle) {
			obj(t, w.film(t), "captionScan")["captions"] = true
			delete(w.Read, "scan")
		}, captions: carried("a scan of every packet of its picture, which its record keeps, found them")},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := wholeTitleIn(t, t.TempDir(), func(w *wholeTitle) { hevcTitle(t, w); c.change(w) })
			g := w.gate(t)
			if g.Captions != c.captions || !strings.HasPrefix(g.Unknown, c.unknown) || (c.unknown == "") != (g.Unknown == "") ||
				goes(g) != (c.captions == "" && c.unknown == "") {
				t.Errorf("captions %q, unknown %q, beyond %v; want %q, %q", g.Captions, g.Unknown, g.Beyond(), c.captions, c.unknown)
			}
		})
	}
	ScanTellsUnscanned = false
	t.Cleanup(func() { ScanTellsUnscanned = true })
	w := wholeTitleIn(t, t.TempDir(), func(w *wholeTitle) { hevcTitle(t, w); w.unscanned(t) })
	if g := w.gate(t); !strings.HasPrefix(g.Unknown, CaptionsUnscanned) {
		t.Errorf("while the check takes no scan of it: %q; want it kept", g.Unknown)
	}
}

// What the check names since it holds a package to its original's numbers has
// words a person reads.
func TestThePackagesNumbersHaveWords(t *testing.T) {
	for key, want := range map[string]string{"chroma": "colour detail beyond 4:2:0", "subtitleCues:3": "lines of subtitle 3"} {
		if got := LossWords(key); got != want || !IsGateName(key) {
			t.Errorf("%s: %q, a name of the gate %v; want %q", key, got, IsGateName(key), want)
		}
	}
	for key, want := range map[string]string{"soundStart": "start of the sound", "pictures": "number of pictures"} {
		if got := contractSaid[key]; !strings.HasPrefix(got, want) || !NeverAccepted(key) {
			t.Errorf("%s: %q, never accepted %v; want %q", key, got, NeverAccepted(key), want)
		}
	}
}
