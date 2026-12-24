package captions

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// takesNoUnscanned has the deletion check's switch say that it takes no scan
// for what windows can't tell of a picture, for the length of a test; the
// function it answers has it say again what it did.
func takesNoUnscanned(t *testing.T) (back func()) {
	t.Helper()
	was := library.ScanTellsUnscanned
	library.ScanTellsUnscanned = false
	back = func() { library.ScanTellsUnscanned = was }
	t.Cleanup(back)
	return back
}

// gone takes the film's file away from its place; back puts it there again.
func (f *scanFilm) gone(t *testing.T) {
	t.Helper()
	if err := os.Rename(f.media, f.media+".away"); err != nil {
		t.Fatal(err)
	}
}

func (f *scanFilm) back(t *testing.T) {
	t.Helper()
	if err := os.Rename(f.media+".away", f.media); err != nil {
		t.Fatal(err)
	}
}

// Originals that are not at their place hold up no other: more of them than a
// claim looks at have the next one asked for a minute later, and they come
// after those not looked at when their hour is over.
func TestOriginalsAwayHoldUpNoOther(t *testing.T) {
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	var fs []*scanFilm
	for i := range candidates + 1 {
		fs = append(fs, c.film(t, fmt.Sprintf("f%d", i), "h264", true))
	}
	c.readFirst(t, fs...)
	last := fs[candidates]
	for _, f := range fs[:candidates] {
		f.gone(t)
	}
	if cl := c.ask(t); len(cl.Items) != 0 || cl.RetryAfterSeconds != 60 ||
		!strings.Contains(cl.Idle, "none of the originals looked at can be scanned") {
		t.Fatalf("the claim: %+v; want none, and again in a minute", cl)
	}
	c.now = c.now.Add(time.Minute)
	if _, err := last.put(t, c.svc, c.scanJob(t, last).Token, last.with); err != nil {
		t.Fatal(err)
	}
	if cl := c.ask(t); len(cl.Items) != 0 || cl.RetryAfterSeconds != 3600 {
		t.Errorf("the claim with none left to look at: %+v; want none for an hour", cl)
	}
	// their hour is over, and one that was never looked at came meanwhile
	c.now = c.now.Add(2 * time.Hour)
	next := c.film(t, "next", "h264", true)
	c.readFirst(t, next)
	if _, err := next.put(t, c.svc, c.scanJob(t, next).Token, next.with); err != nil {
		t.Fatal(err)
	}
	// of those looked at, the one longest ago comes first, however seldom an
	// analyzer asks
	more := c.film(t, "more", "h264", true)
	c.readFirst(t, more)
	more.gone(t)
	c.noScan(t, "none of the originals looked at can be scanned") // more, and all but one of the others
	c.now = c.now.Add(2 * time.Hour)
	c.noScan(t, "none of the originals looked at can be scanned") // that one, and all but more
	more.back(t)
	c.now = c.now.Add(2 * time.Hour)
	c.scanJob(t, more)
	if r := more.row(t); r.Reason != "" || r.Failures != 0 {
		t.Errorf("handed out: %+v; want it said to wait no more", r)
	}
}

// While the deletion check takes no scan of an HEVC picture, none is asked for
// of its original, by its read's finding or by its records; it is counted on
// its own, and scanned once the check takes the scan, as it does now.
func TestNoScanOfAnOriginalTheCheckKeepsAnyhow(t *testing.T) {
	if !library.ScanTellsUnscanned {
		t.Error("the check takes no scan of an HEVC picture")
	}
	ctx := context.Background()
	for name, kv := range map[string][]any{
		"by its read's finding": nil,
		"by its records":        {"captionsKnown", true, "reason", nil},
	} {
		t.Run(name, func(t *testing.T) {
			takesIt := takesNoUnscanned(t)
			c := newScanCatalog(t)
			c.set(t, SettingScan, "on")
			f, other := c.film(t, "f1", "hevc", true), c.film(t, "f2", "h264", true)
			f.windows = changed(t, f.windows, kv...)
			c.readFirst(t, f, other)
			if p, err := c.svc.Progress(ctx); err != nil || (kv == nil) != (p.ScansHeld == 1) {
				t.Errorf("before a claim looked at it: %+v %v; want it held by its finding", p, err)
			}
			if _, err := other.put(t, c.svc, c.scanJob(t, other).Token, other.with); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				c.noScan(t, "no original waits for a scan now")
				c.now = c.now.Add(2 * time.Hour)
			}
			p, err := c.svc.Progress(ctx)
			if err != nil || p.ScansHeld != 1 || p.AwaitingScan != 0 || p.Scanned != 1 || p.ScansFailed != 0 ||
				p.ScansInconclusive != 0 || len(p.ScanProblems) != 1 || p.ScanProblems[0] != (ScanProblem{"held",
				"codec of the picture: the deletion check takes no scan of it", 1}) {
				t.Errorf("the progress: %+v %v; want one held", p, err)
			}
			if goes(f.kept(t)) {
				t.Error("the original goes")
			}
			takesIt()
			if p, err := c.svc.Progress(ctx); err != nil || p.ScansHeld != 0 || p.AwaitingScan != 1 || len(p.ScanProblems) != 0 {
				t.Errorf("the progress once the check takes the scan: %+v %v; want one waiting", p, err)
			}
			if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, f.with); err != nil {
				t.Fatal(err)
			}
			if r := f.row(t); r.State != library.ScanNone {
				t.Errorf("the scan: %+v", r)
			}
			if g := f.kept(t); !goes(g) {
				t.Errorf("the original is kept: %q %v; want it let go by its scan", g.Unknown, g.Beyond())
			}
		})
	}
}

// A scan its disk ended is no failure, and counts to the day's pace, as it
// read; the others go before it.
func TestAScanItsDiskEnded(t *testing.T) {
	ctx := context.Background()
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	c.set(t, SettingScansPerDay, "3")
	a, b := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, a, b)
	away := func(f *scanFilm) {
		t.Helper()
		job := c.scanJob(t, f)
		if _, err := c.svc.Record(ctx, f.source, report(t, `{"token": "`+job.Token+`", "released": true, "reason": "away"}`)); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.Failures != 0 || r.Overruns != 0 || r.Reason != "storage: away during the scan" {
			t.Errorf("its disk away: %+v", r)
		}
		c.now = c.now.Add(ReleaseWait + time.Second)
	}
	away(a)
	away(b)
	away(a)
	c.noScan(t, "3 scans were handed out in the last 24 hours")
	c.now = c.now.Add(25 * time.Hour)
	c.scanJob(t, b)
	if r := b.row(t); r.Reason != "" {
		t.Errorf("handed out again: %+v; want it said to wait no more", r)
	}
}

// A scan the window's end cut is not begun again in the same window, though
// what is left of it is longer than it had run.
func TestAScanTheWindowCutWaitsForTheNext(t *testing.T) {
	c, f := scanned(t, "h264")
	c.set(t, SettingWindow, "02:00-07:00")
	c.now = time.Date(2026, 11, 17, 2, 30, 0, 0, time.UTC)
	job := c.scanJob(t, f)
	c.now = c.now.Add(30 * time.Minute)
	if _, err := c.svc.Record(context.Background(), f.source, report(t, `{"token": "`+job.Token+
		`", "released": true, "reason": "deadline", "seconds": 1800}`)); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(30 * time.Minute)
	c.noScan(t, "no original waits for a scan now")
	c.now = time.Date(2026, 11, 18, 2, 0, 0, 0, time.UTC)
	c.scanJob(t, f)
}

// Progress names an original not at its place though none was ever claimed for
// a scan.
func TestTheProgressNamesAnOriginalNeverClaimed(t *testing.T) {
	c, f := scanned(t, "h264")
	f.gone(t)
	c.ask(t)
	if p, err := c.svc.Progress(context.Background()); err != nil || p.AwaitingScan != 1 || len(p.ScanProblems) != 1 ||
		p.ScanProblems[0] != (ScanProblem{"waiting", "original: not at its place", 1}) {
		t.Errorf("the progress: %+v %v", p, err)
	}
}

// ScanIdle says when the reads go first: while originals wait for theirs, while
// as many as may are being read, and when the hour's hand-outs were made.
func TestTheProgressSaysThatReadsGoFirst(t *testing.T) {
	c, _ := scanned(t, "h264")
	c.set(t, SettingScan, "off")
	c.ask(t) // (an analyzer that can)
	c.set(t, SettingScan, "on")
	idle := func(want string) {
		t.Helper()
		if p, err := c.svc.Progress(context.Background()); err != nil || p.ScanIdle != want {
			t.Errorf("idle: %q %v; want %q", p.ScanIdle, err, want)
		}
	}
	idle("")
	c.set(t, SettingRate, "1")
	idle("the hour's hand-outs were made (captions.backfill.rate)")
	c.set(t, SettingRate, "600")
	c.set(t, SettingInflight, "1")
	c.film(t, "f2", "h264", true)
	idle("originals wait for their windows to be read, which goes first")
	if cl := c.ask(t); len(cl.Items) != 1 || cl.Items[0].Scan {
		t.Fatalf("the claim: %+v; want the read", cl)
	}
	idle("originals enough are being read (captions.backfill.inflight)")
}

// A scan whose worker is gone runs no more, though the backfill was switched
// off before a claim could take it for lost.
func TestAScanOfAWorkerGoneRunsNoMore(t *testing.T) {
	ctx := context.Background()
	c, f := scanned(t, "h264")
	c.scanJob(t, f)
	c.set(t, SettingBackfill, "off")
	c.now = c.now.Add(9 * time.Minute)
	if p, err := c.svc.Progress(ctx); err != nil || p.Scanning != 1 || p.InFlight != 1 {
		t.Errorf("within its lease: %+v %v; want it running", p, err)
	}
	c.now = c.now.Add(2 * time.Minute)
	c.ask(t)
	if p, err := c.svc.Progress(ctx); err != nil || p.Scanning != 0 || p.InFlight != 0 || p.AwaitingScan != 1 {
		t.Errorf("after its lease: %+v %v; want none running, one waiting", p, err)
	}
}

// A zero byte in what a report says is left out of what is kept of it.
func TestAZeroByteInAScansError(t *testing.T) {
	c, f := scanned(t, "h264")
	if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan", nil, "scanError", "film: a bad \x00byte")); err != nil {
		t.Fatal(err)
	}
	if r := f.row(t); r.State != library.ScanFailed || r.Reason != "film: a bad byte" || r.Failures != 1 || r.Claimed {
		t.Errorf("the scan: %+v", r)
	}
	if n := storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_sourcecaptions WHERE claimedat IS NOT NULL`); n != 0 {
		t.Errorf("%d claims left", n)
	}
}
