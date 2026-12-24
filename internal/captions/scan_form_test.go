package captions

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A scan that says more than the deletion check knows, and reads as one
// without it, is of another form: no failure of its original, and no scan is
// asked for until the day is over. It lets no original go.
func TestAScanThatSaysMoreIsOfAnotherForm(t *testing.T) {
	later := []any{map[string]any{"index": 2, "last": 990.5}}
	frame := map[string]any{"primaries": "bt709", "transfer": "bt709", "matrix": "bt709", "sideData": []any{}, "range": "tv"}
	for name, tc := range map[string]struct {
		kv     []any
		reason string
	}{
		"a key of the scan": {[]any{"scan.ends", later, "scanLogic", 21},
			"form of the scan: not the deletion check's (ends)"},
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
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.ends", later,
			"scan.packets", "many")); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.State != library.ScanFailed || r.Failures != 1 {
			t.Errorf("the scan: %+v; want a failure", r)
		}
	})
}

// Originals whose scan a check before this one couldn't read are asked for
// again as soon as this one is there, one at a time and within the day's pace:
// their day, and the pause of the others, was for that check. What they wait
// for since is waited for.
func TestAScanTheCheckBeforeCouldNotReadIsAskedForAgainAtOnce(t *testing.T) {
	// what a check before this one noted of a scan it couldn't read: no record
	// logic, or its own
	const noted = `UPDATE com_nalet_katalog_sourcecaptions c SET scanstate = 'form', scanlogic = $1, scanat = $2, scannextat = $3,
		scanreason = 'form of the scan: not the deletion check''s', scansize = s.sizebytes, scanqh1 = s.qh1
		FROM com_nalet_katalog_itemsources s WHERE s.id = c.source_id AND s.id = $4`
	before := func(t *testing.T, c *scanCatalog, logic any, fs ...*scanFilm) {
		t.Helper()
		for _, f := range fs {
			storetest.Exec(t, c.st, noted, logic, c.now, c.now.Add(24*time.Hour), f.source)
		}
	}
	for name, logic := range map[string]any{"no logic": nil, "the logic before": library.RecordLogic - 1} {
		t.Run(name, func(t *testing.T) {
			c := newScanCatalog(t)
			c.set(t, SettingScan, "on")
			c.set(t, SettingScansPerDay, "2")
			a, b, last := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true), c.film(t, "f3", "hevc", true)
			c.readFirst(t, a, b, last)
			before(t, c, logic, a, b, last)
			c.now = c.now.Add(time.Minute)
			for _, f := range []*scanFilm{a, b} {
				job := c.scanJob(t, f)
				c.noScan(t, "a scan is running")
				if _, err := f.put(t, c.svc, job.Token, f.with); err != nil {
					t.Fatal(err)
				}
				if !goes(f.kept(t)) {
					t.Error("the original is kept by a scan of the form now")
				}
			}
			c.noScan(t, "2 scans were handed out in the last 24 hours")
			c.now = c.now.Add(24*time.Hour + time.Minute)
			c.scanJob(t, last)
		})
	}
	t.Run("given back", func(t *testing.T) {
		c, f := scanned(t, "h264")
		before(t, c, nil, f)
		if _, err := c.svc.Record(t.Context(), f.source, report(t, `{"token": "`+c.scanJob(t, f).Token+
			`", "released": true, "reason": "deadline", "seconds": 0}`)); err != nil {
			t.Fatal(err)
		}
		c.noScan(t, "no original waits for a scan now")
		c.now = c.now.Add(ReleaseWait + time.Second)
		c.scanJob(t, f)
	})
	t.Run("not at its place", func(t *testing.T) {
		c, f := scanned(t, "h264")
		before(t, c, nil, f)
		f.gone(t)
		c.noScan(t, "none of the originals looked at can be scanned")
		c.noScan(t, "no original waits for a scan now")
		f.back(t)
		c.now = c.now.Add(FirstBackoff + time.Second)
		c.scanJob(t, f)
	})
	t.Run("in a form this check doesn't read either", func(t *testing.T) {
		c, f := scanned(t, "h264")
		before(t, c, nil, f)
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.form", library.ScanForm+1)); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.State != library.ScanFormed || r.Logic == nil || *r.Logic != library.RecordLogic {
			t.Errorf("the scan: %+v; want its form noted by this check", r)
		}
		c.now = c.now.Add(23 * time.Hour)
		c.noScan(t, "another form")
	})
}
