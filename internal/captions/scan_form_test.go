package captions

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// A scan that says more than the deletion check knows, and reads as one
// without it, is of another form: no failure of its original, and no scan is
// asked for until the day is over. It lets no original go.
func TestAScanThatSaysMoreIsOfAnotherForm(t *testing.T) {
	events := []any{map[string]any{"index": 2, "events": 900}}
	frame := map[string]any{"primaries": "bt709", "transfer": "bt709", "matrix": "bt709", "sideData": []any{}, "range": "tv"}
	for name, tc := range map[string]struct {
		kv     []any
		reason string
	}{
		"a key of the scan": {[]any{"scan.subtitles", events, "scanLogic", 20},
			"form of the scan: not the deletion check's (subtitles)"},
		"a key of its first frame": {[]any{"scan.firstFrame", frame},
			"form of the scan: not the deletion check's (firstFrame.range)"},
	} {
		t.Run(name, func(t *testing.T) {
			c, f := scanned(t, "h264")
			for range MaxScanFailures + 1 {
				if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, tc.kv...)); err != nil {
					t.Fatal(err)
				}
				if r := f.row(t); r.State != library.ScanFormed || r.Reason != tc.reason || r.Failures != 0 {
					t.Errorf("the scan: %+v; want %s, %q, no failure", r, library.ScanFormed, tc.reason)
				}
				if goes(f.kept(t)) {
					t.Error("the original goes")
				}
				c.now = c.now.Add(23 * time.Hour)
				c.noScan(t, "another form")
				c.now = c.now.Add(2 * time.Hour)
			}
		})
	}
	t.Run("a key too many of what is no scan", func(t *testing.T) {
		c, f := scanned(t, "h264")
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.subtitles", events,
			"scan.packets", "many")); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.State != library.ScanFailed || r.Failures != 1 {
			t.Errorf("the scan: %+v; want a failure", r)
		}
	})
}
