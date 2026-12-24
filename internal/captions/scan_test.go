package captions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An original whose windows show no captions is kept until a scan of every
// packet finds none; the catalog asks for that scan, keeps it as it was sent,
// and the original goes.
func TestAScanThatFindsNoCaptionsLetsTheOriginalGo(t *testing.T) {
	c, f := scanned(t, "h264")
	if g := f.kept(t); goes(g) {
		t.Fatal("the original goes by its windows alone")
	}
	job := c.scanJob(t, f)
	if raw, err := json.Marshal(job); err != nil || !strings.Contains(string(raw), `"scan":true`) {
		t.Errorf("the job on the wire: %s %v; want scan true", raw, err)
	}
	if _, err := f.put(t, c.svc, job.Token, f.with); err != nil {
		t.Fatal(err)
	}
	r := f.row(t)
	if r.State != library.ScanNone || r.Reason != "" || r.Claimed || r.Logic == nil || *r.Logic != 20 {
		t.Errorf("the scan kept: %+v; want none, of logic 20", r)
	}
	if want := strings.TrimSpace(string(librarytest.JSON(t, f.with))); r.Report != want {
		t.Errorf("the report kept:\n%s\nwant it as sent:\n%s", r.Report, want)
	}
	var kept struct{ Scan map[string]any }
	if err := json.Unmarshal([]byte(r.Report), &kept); err != nil || kept.Scan["scanLogic"] != nil {
		t.Errorf("scanLogic inside the scan: %v %v", kept.Scan, err)
	}
	if g := f.kept(t); !goes(g) {
		t.Errorf("the original is kept: %q %v", g.Unknown, g.Beyond())
	}
	c.noScan(t, "no original waits for a scan")
}

// An HEVC original, whose windows alone tell nothing, waits for its scan, and
// goes by one that found no captions, its source record without the picture's
// signature; while the deletion check takes no scan of it, it stays.
func TestAScanOfAnHEVCPictureCounts(t *testing.T) {
	c, f := scanned(t, "hevc")
	if g := f.kept(t); !strings.HasPrefix(g.Unknown, library.CaptionsUnscanned) {
		t.Fatalf("by its windows alone: %q; want it kept for what windows can't tell", g.Unknown)
	}
	job := c.scanJob(t, f)
	r, err := f.put(t, c.svc, job.Token, f.with)
	if err != nil || r.State != StateRead || r.Finding != nil {
		t.Fatalf("the read: %+v %v; want it read, no finding", r, err)
	}
	if row := f.row(t); row.State != library.ScanNone || !strings.Contains(row.Report, `"scan":`) {
		t.Errorf("the scan kept: %+v", row)
	}
	if g := f.kept(t); !goes(g) {
		t.Errorf("the original is kept: %q %v; want it let go by its scan", g.Unknown, g.Beyond())
	}
	c.noScan(t, "no original waits for a scan")
	takesNoUnscanned(t)
	if g := f.kept(t); !strings.HasPrefix(g.Unknown, library.CaptionsUnscanned) {
		t.Errorf("while the check takes no scan of it: %q; want it kept", g.Unknown)
	}
}

// An HEVC original in which a scan found captions is kept for them, and its
// reason says that they are there, not that they aren't known.
func TestCaptionsAScanFoundInAnHEVCPictureAreSaid(t *testing.T) {
	c, f := scanned(t, "hevc")
	if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.captions", true)); err != nil {
		t.Fatal(err)
	}
	g := f.kept(t)
	if want := library.CaptionsCarried + " (a scan of every packet of its picture found them)"; !strings.HasPrefix(g.Captions, want) ||
		g.Unknown != "" || goes(g) {
		t.Errorf("the original: %q, unknown %q, beyond %v; want it kept, %q", g.Captions, g.Unknown, g.Beyond(), want)
	}
	c.noScan(t, "no original waits for a scan")
}

// A scan of the form before lets no original go, of any codec, and stops the
// scans: the analyzer that makes it is an older one.
func TestAScanOfTheFormBeforeLetsNoOriginalGo(t *testing.T) {
	for _, codec := range []string{"h264", "hevc"} {
		c, f := scanned(t, codec)
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.form", library.ScanForm-1, "scan.subtitles", nil,
			"scan.starts", nil)); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.State != library.ScanFormed || r.Failures != 0 {
			t.Errorf("%s: the scan: %+v; want one of another form, no failure", codec, r)
		}
		if goes(f.kept(t)) {
			t.Errorf("%s: the original goes", codec)
		}
	}
}

// A scan the catalog keeps of an older form is asked for again only once a
// deletion of its original was looked at and waits for its captions: a new
// form alone has no title read whole again. One in a form to come is none.
func TestAScanOfAnOlderFormIsAskedForAgainOnlyForADeletion(t *testing.T) {
	const (
		sources  = `UPDATE com_nalet_katalog_itemsources SET `
		captions = `UPDATE com_nalet_katalog_sourcecaptions SET `
		run      = `INSERT INTO com_nalet_katalog_retireruns (id, state, dryrun, requestedby) VALUES ('run', 'done', true, 'tests')`
		listed   = `INSERT INTO com_nalet_katalog_retirerunitems (run_id, position, item_id, source_id, result, reason)
			SELECT 'run', 1, item_id, id, `
	)
	// what the catalog keeps of a scan the check before this one took
	older := func(t *testing.T, codec, state string) (*scanCatalog, *scanFilm) {
		t.Helper()
		c, f := scanned(t, codec)
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, f.with); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, c.st, captions+`scanform = $1, scanstate = $2, readreport = regexp_replace(readreport, '"form": ?5', '"form": 4')`,
			library.ScanForm-1, state)
		return c, f
	}
	for name, tc := range map[string]struct {
		sql   []string
		again bool
	}{
		"nobody asks":             {nil, false},
		"held for something else": {[]string{sources + `error = 'picture: not known to be re-encoded'`}, false},
		"held for its captions": {[]string{sources + `error = '` + library.ClosedCaptionsUntold +
			`; length: not the original''s, or not known'`}, true},
		"held for what windows can't tell": {[]string{sources + `error = '` +
			strings.ReplaceAll(library.CaptionsUnscanned, "'", "''") + `: hevc'`}, true},
		"superseded, held for its captions": {[]string{sources + `state = 'superseded', supersededhold = 'kept: ` +
			library.ClosedCaptionsUntold + `; no admin''s word lets it go'`}, true},
		"superseded, held for something else": {[]string{sources + `state = 'superseded', supersededhold = 'kept: fields'`}, false},
		"waited for by its retirement":        {[]string{captions + `retirewaitingsince = now()`}, true},
		"left out of a list for its captions": {[]string{run, listed + `'skipped', '` + library.ClosedCaptionsUntold +
			`' FROM com_nalet_katalog_itemsources`}, true},
		"left out of a list for something else": {[]string{run, listed + `'skipped', 'fields' FROM com_nalet_katalog_itemsources`}, false},
	} {
		for _, state := range []string{library.ScanNone, library.ScanUntold} {
			t.Run(name+", "+state, func(t *testing.T) {
				c, f := older(t, "h264", state)
				for _, q := range tc.sql {
					storetest.Exec(t, c.st, q)
				}
				if goes(f.kept(t)) {
					t.Error("the original goes by a scan of the form before")
				}
				if !tc.again {
					c.noScan(t, "no original waits for a scan")
					return
				}
				if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, f.with); err != nil {
					t.Fatal(err)
				}
				if !goes(f.kept(t)) {
					t.Error("the original is kept by the scan of the form now")
				}
				c.noScan(t, "no original waits for a scan")
			})
		}
	}
	t.Run("captions it found, whoever asks", func(t *testing.T) {
		c, _ := older(t, "h264", library.ScanCaptions)
		storetest.Exec(t, c.st, sources+`error = '`+library.ClosedCaptionsUntold+`'`)
		c.noScan(t, "no original waits for a scan")
	})
	t.Run("a form to come", func(t *testing.T) {
		c, f := older(t, "h264", library.ScanNone)
		storetest.Exec(t, c.st, captions+`scanform = $1`, library.ScanForm+1)
		c.scanJob(t, f)
	})
}

// No scan is asked for: where the setting is not on (its default), of a worker
// that doesn't say it can, of a title without a complete version, and where
// the windows found what keeps the original already.
func TestAScanIsAskedForOnlyWhereItIsNeeded(t *testing.T) {
	t.Run("the default", func(t *testing.T) {
		c := newScanCatalog(t)
		f := c.film(t, "f1", "h264", true)
		c.readFirst(t, f)
		const as = "every original on disk has its closed captions read, or waits its backoff"
		if cl := c.ask(t); len(cl.Items) != 0 || cl.Idle != as {
			t.Errorf("the claim: %+v; want none, saying what it said before", cl)
		}
	})
	t.Run("no setting that can be read", func(t *testing.T) {
		c, _ := scanned(t, "h264")
		c.set(t, SettingScan, "yes please")
		if cl := c.ask(t); len(cl.Items) != 0 {
			t.Errorf("the claim: %+v; want none", cl)
		}
		if set, err := ReadSettings(context.Background(), c.st.Pool()); err != nil || set.Scan || len(set.Problems) != 1 {
			t.Errorf("the settings: %+v %v; want the scans off, said", set, err)
		}
	})
	t.Run("a worker that can't", func(t *testing.T) {
		c, _ := scanned(t, "h264")
		if cl, err := c.svc.Claim(context.Background(), "analyzer-0", 1); err != nil || len(cl.Items) != 0 {
			t.Errorf("the claim: %+v %v; want none", cl, err)
		}
	})
	t.Run("no complete version", func(t *testing.T) {
		c := newScanCatalog(t)
		c.set(t, SettingScan, "on")
		c.readFirst(t, c.film(t, "f1", "h264", false))
		c.noScan(t, "no original waits for a scan")
	})
	for name, found := range map[string][2]any{"captions": {"captions", true}, "fields": {"interlacedFrames", 3}} {
		t.Run("windows that show "+name, func(t *testing.T) {
			c := newScanCatalog(t)
			c.set(t, SettingScan, "on")
			f := c.film(t, "f1", "h264", true)
			f.windows["captionWindows"].([]any)[2].(map[string]any)[found[0].(string)] = found[1]
			c.readFirst(t, f)
			c.noScan(t, "no original waits for a scan")
		})
	}
}

// One scan runs in the whole installation, whoever asks, and the reads go
// before it and beside it: a scan never takes the last place of theirs.
func TestOneScanRunsAndTheReadsGoOn(t *testing.T) {
	ctx := context.Background()
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	c.set(t, SettingInflight, "1")
	a, b := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, a, b)
	late := c.film(t, "f3", "h264", true)
	if cl := c.ask(t); len(cl.Items) != 1 || cl.Items[0].Scan || cl.Items[0].SourceID != late.source {
		t.Fatalf("the claim: %+v; want the read of f3 before any scan", cl)
	} else if _, err := late.put(t, c.svc, cl.Items[0].Token, late.windows); err != nil {
		t.Fatal(err)
	}
	c.scanJob(t, a)
	if cl, err := c.svc.Ask(ctx, Asker{Worker: "analyzer-1", Limit: 4, Scan: true}); err != nil || len(cl.Items) != 0 ||
		!strings.Contains(cl.Idle, "a scan is running") {
		t.Errorf("a second scan: %+v %v; want none while one runs", cl, err)
	}
	more := c.film(t, "f4", "h264", true)
	if cl, err := c.svc.Claim(ctx, "analyzer-1", 4); err != nil || len(cl.Items) != 1 || cl.Items[0].SourceID != more.source {
		t.Errorf("a read beside the scan: %+v %v; want f4", cl, err)
	}
	c.film(t, "f5", "h264", true)
	if cl, err := c.svc.Claim(ctx, "analyzer-1", 4); err != nil || len(cl.Items) != 0 {
		t.Errorf("reads over the limit: %+v %v; want none", cl, err)
	}
}

// The day's pace: no more scans in 24 hours than captions.scan.perday.
func TestTheDaysPaceOfTheScans(t *testing.T) {
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	c.set(t, SettingScansPerDay, "1")
	a, b := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, a, b)
	if _, err := a.put(t, c.svc, c.scanJob(t, a).Token, a.with); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(23 * time.Hour)
	c.noScan(t, "1 scans were handed out in the last 24 hours")
	c.now = c.now.Add(2 * time.Hour)
	c.scanJob(t, b)
	c.set(t, SettingScansPerDay, "0")
	c.now = c.now.Add(48 * time.Hour)
	c.noScan(t, SettingScansPerDay+" is 0")
}

// A scan is asked for inside the backfill's window, its end the deadline (none
// without a window), and only where enough of it is left.
func TestAScanKeepsToTheWindow(t *testing.T) {
	c, f := scanned(t, "h264")
	c.set(t, SettingWindow, "02:00-07:00")
	c.noScan(t, "outside "+SettingWindow)
	c.now = time.Date(2026, 11, 17, 6, 51, 0, 0, time.UTC)
	c.noScan(t, "no original waits for a scan now")
	c.now = time.Date(2026, 11, 17, 6, 49, 0, 0, time.UTC)
	cl := c.ask(t)
	if len(cl.Items) != 1 || cl.Deadline == nil || !cl.Deadline.Equal(time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)) {
		t.Errorf("the claim: %+v; want the window's end for its deadline", cl)
	}
	// 200 GB: 12000 s of reads at 50 MB/s
	c, f = scanned(t, "h264")
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = 200000000000`)
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_sourcecaptions SET sourcesize = 200000000000`)
	c.set(t, SettingWindow, "02:00-07:00")
	c.now = time.Date(2026, 11, 17, 3, 41, 0, 0, time.UTC)
	c.noScan(t, "no original waits for a scan now")
	c.now = time.Date(2026, 11, 17, 3, 39, 0, 0, time.UTC)
	c.scanJob(t, f)
	c, f = scanned(t, "h264")
	if cl := c.ask(t); len(cl.Items) != 1 || cl.Deadline != nil {
		t.Errorf("the claim at any time: %+v; want no deadline", cl)
	}
}

// A scan that failed is asked for again after a backoff, three times at most;
// an admin has it asked for again, and so has another file at its place.
func TestAScanThatFailsEnds(t *testing.T) {
	c, f := scanned(t, "h264")
	for i, wait := range []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour} {
		job := c.scanJob(t, f)
		if _, err := f.put(t, c.svc, job.Token, changed(t, f.with, "scan", nil, "scanError", "film: a packet can't be read")); err != nil {
			t.Fatal(err)
		}
		r := f.row(t)
		if r.State != library.ScanFailed || r.Reason != "film: a packet can't be read" || r.Failures != i+1 {
			t.Fatalf("after failure %d: %+v", i+1, r)
		}
		if goes(f.kept(t)) {
			t.Fatal("the original goes by a scan that failed")
		}
		c.now = c.now.Add(wait - time.Minute)
		c.noScan(t, "no original waits for a scan now")
		c.now = c.now.Add(2 * time.Minute)
	}
	c.now = c.now.Add(30 * 24 * time.Hour)
	c.noScan(t, "no original waits for a scan now")
	if n, err := c.svc.RetryScans(context.Background()); err != nil || n != 1 {
		t.Errorf("retried: %d %v; want 1", n, err)
	}
	c.scanJob(t, f)
}

// Every ending of a scan that is no complete scan of the original handed out
// counts as a failure, keeps the read before it, and never lets the original
// go.
func TestAReportThatIsNoScanOfTheOriginal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kv     []any
		state  string
		reason string
	}{
		{"none in the report", []any{"scan", nil, "scanOf", nil}, library.ScanFailed, "scan: none in the report"},
		{"not complete", []any{"scan.complete", false}, library.ScanFailed, "scan: not complete"},
		{"no scan the plan describes", []any{"scan.packets", "many"}, library.ScanFailed, "scan: not as the plan describes one"},
		{"another quick hash in the scan", []any{"scan.qh1", "sha256:" + strings.Repeat("1", 64)}, library.ScanFailed,
			"file read: not the one its record names"},
		{"another quick hash beside it", []any{"qh1", "sha256:" + strings.Repeat("1", 64)}, library.ScanFailed,
			"file read: not the one its record names"},
		{"another size", []any{"sizeBytes", 7}, library.ScanFailed, "file read: not the one"},
		{"captions in another file", []any{"sizeBytes", 7, "scan.captions", true}, library.ScanFailed,
			"file read: not the one handed out"},
		{"another size in the scan", []any{"scan.sizeBytes", 7, "scan.endsAt", 7}, library.ScanFailed,
			"file read: not the one its record names"},
		{"a window that failed", []any{"captionWindows", nil, "error", "a window can't be read"}, library.ScanFailed,
			"windows of the read: a window can't be read"},
		{"a stream's start without its priming", []any{"scan.starts", []any{map[string]any{"index": 0, "at": 0}}}, library.ScanFailed,
			"scan: not as the plan describes one"},
		{"no lines of its subtitles", []any{"scan.subtitles", nil}, library.ScanFailed, "scan: not as the plan describes one"},
		{"no starts of its streams", []any{"scan.starts", nil}, library.ScanFailed, "scan: not as the plan describes one"},
		{"another form", []any{"scan.form", 6}, library.ScanFormed, "form of the scan: not the deletion check's"},
		{"another picture", []any{"scanOf.stream", 1}, library.ScanUntold,
			"file read: not as its stored probe describes it"},
		{"another container", []any{"scanOf.container", "mpegts"}, library.ScanUntold,
			"file read: not as its stored probe describes it"},
		{"another codec", []any{"scan.codec", "hevc"}, library.ScanUntold, "codec of the picture: not its stored probe's"},
		{"another sha256", []any{"scan.sha256", "sha256:" + strings.Repeat("1", 64)}, library.ScanUntold,
			"sha256 of the file: not its record's"},
		{"short of its end", []any{"scan.endsAt", 3}, library.ScanUntold,
			"end of the film in the file: not the file's end"},
		{"too few packets", []any{"scan.packets", 24999}, library.ScanUntold,
			"packets read: fewer than the pictures the container counts"},
		{"another span", []any{"scan.span", map[string]any{"start": 0, "end": 400}}, library.ScanUntold,
			"span of the packets read: not the picture's by its records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f := scanned(t, "h264")
			before := f.row(t).Report
			if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, tc.kv...)); err != nil {
				t.Fatal(err)
			}
			r := f.row(t)
			if r.State != tc.state || !strings.HasPrefix(r.Reason, tc.reason) || r.Claimed {
				t.Errorf("the scan: %+v; want %s, %q", r, tc.state, tc.reason)
			}
			if (r.Failures == 1) != (tc.state == library.ScanFailed) {
				t.Errorf("%d failures of a scan %s", r.Failures, r.State)
			}
			if tc.state != library.ScanUntold && r.Report != before {
				t.Errorf("the read before it was replaced by:\n%s", r.Report)
			}
			if goes(f.kept(t)) {
				t.Error("the original goes")
			}
			why := "no original waits for a scan"
			if tc.state == library.ScanFormed {
				why = "another form"
			}
			c.noScan(t, why)
		})
	}
}

// A complete scan beside a window that decoded no frame is no word of "none":
// the read in full before it stays, and the scan is asked for again.
func TestAScanBesideAWindowOfNoFrame(t *testing.T) {
	c, f := scanned(t, "h264")
	before := f.row(t).Report
	body := changed(t, f.with)
	body["captionWindows"].([]any)[2] = map[string]any{"at": 0.3, "start": nil, "end": nil, "frames": 0, "captions": nil}
	if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, body); err != nil {
		t.Fatal(err)
	}
	if r := f.row(t); r.State != library.ScanFailed || r.Failures != 1 || r.Report != before ||
		r.Reason != "windows of the read: its windows at 30% decoded no frame" {
		t.Errorf("the scan: %+v", r)
	}
	c.now = c.now.Add(61 * time.Minute)
	c.scanJob(t, f)
}

// A scan in another form stops the scans for a day, and is no failure.
func TestAScanOfAnotherFormStopsTheScansForADay(t *testing.T) {
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	a, b := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, a, b)
	if _, err := a.put(t, c.svc, c.scanJob(t, a).Token, changed(t, a.with, "scan.form", 6)); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(23 * time.Hour)
	c.noScan(t, "another form")
	c.now = c.now.Add(2 * time.Hour)
	c.scanJob(t, a)
}

// Captions a scan found keep the original, however far it came, whatever its
// form, and from a claim whose lease ended.
func TestCaptionsAScanFoundKeepTheOriginal(t *testing.T) {
	for name, kv := range map[string][]any{
		"complete":           {"scan.captions", true},
		"of the form before": {"scan.captions", true, "scan.form", 4, "scan.subtitles", nil, "scan.starts", nil},
		"not complete":       {"scan", map[string]any{"form": 5, "codec": "h264", "complete": false, "captions": true}},
		"with an error": {"scan", map[string]any{"form": 5, "codec": "h264", "complete": false, "captions": true},
			"scanError", "film: a packet can't be read"},
		"with no window": {"scan.captions", true, "captionWindows", nil, "error", "a window can't be read"},
	} {
		for _, late := range []bool{false, true} {
			c, f := scanned(t, "h264")
			job := c.scanJob(t, f)
			if late {
				c.now = c.now.Add(time.Hour)
				c.noScan(t, "no original waits for a scan now")
			}
			r, err := f.put(t, c.svc, job.Token, changed(t, f.with, kv...))
			if err != nil || r.Captions == nil || !*r.Captions {
				t.Errorf("%s, late %v: %+v %v; want the captions kept", name, late, r, err)
				continue
			}
			if g := f.kept(t); goes(g) {
				t.Errorf("%s, late %v: the original goes", name, late)
			}
			c.now = c.now.Add(48 * time.Hour)
			c.noScan(t, "no original waits for a scan")
		}
	}
}

// A scan whose worker says nothing within its lease counts as a failure; its
// report, late, is refused (it is sent again for the next claim), and taken
// for that one.
func TestAScanReportedLate(t *testing.T) {
	c, f := scanned(t, "h264")
	c.set(t, SettingLease, "1m")
	job := c.scanJob(t, f)
	c.now = c.now.Add(ScanLeaseLeast - time.Second)
	c.noScan(t, "a scan is running")
	c.now = c.now.Add(2 * time.Second)
	c.noScan(t, "no original waits for a scan now")
	if r := f.row(t); r.State != library.ScanFailed || r.Failures != 1 || !strings.Contains(r.Reason, "no word within") {
		t.Errorf("after the lease: %+v", r)
	}
	if _, err := f.put(t, c.svc, job.Token, f.with); !errors.Is(err, ErrLate) {
		t.Errorf("the late report: %v; want ErrLate", err)
	}
	if goes(f.kept(t)) {
		t.Error("the original goes by a late report")
	}
	c.now = c.now.Add(time.Hour)
	next := c.scanJob(t, f)
	if _, err := f.put(t, c.svc, job.Token, f.with); !errors.Is(err, ErrNotTheClaim) {
		t.Errorf("the late report while another scans: %v; want ErrNotTheClaim", err)
	}
	if _, err := f.put(t, c.svc, next.Token, f.with); err != nil {
		t.Fatal(err)
	}
	if r := f.row(t); r.State != library.ScanNone || r.Failures != 0 || !goes(f.kept(t)) {
		t.Errorf("reported for the next claim: %+v", r)
	}
}

// The word that a scan goes on begins its lease again, takes a claim whose
// lease ended up again, and is refused where the original is another's, where
// another scan runs, and where scans were switched off.
func TestTheWordThatAScanGoesOn(t *testing.T) {
	ctx := context.Background()
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	a, b := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, a, b)
	job := c.scanJob(t, a)
	for range 5 {
		c.now = c.now.Add(9 * time.Minute)
		if _, err := c.svc.Hold(ctx, a.source, job.Token); err != nil {
			t.Fatal(err)
		}
		c.noScan(t, "a scan is running")
	}
	if _, err := c.svc.Hold(ctx, a.source, "another"); !errors.Is(err, ErrNotTheClaim) {
		t.Errorf("another token: %v", err)
	}
	// its lease ends, and nothing else was handed out
	c.now = c.now.Add(11 * time.Minute)
	if cl, err := c.svc.Claim(ctx, "analyzer-1", 1); err != nil || len(cl.Items) != 0 {
		t.Fatalf("%+v %v", cl, err)
	}
	if r := a.row(t); r.Failures != 1 || r.Claimed {
		t.Fatalf("after its lease: %+v", r)
	}
	if _, err := c.svc.Hold(ctx, a.source, job.Token); err != nil {
		t.Errorf("taken up again: %v", err)
	}
	if r := a.row(t); r.Failures != 0 || !r.Claimed {
		t.Errorf("taken up again: %+v; want its failure taken back", r)
	}
	// it ends again, and the other film is scanned
	c.now = c.now.Add(11 * time.Minute)
	other := c.scanJob(t, b)
	if _, err := c.svc.Hold(ctx, a.source, job.Token); !errors.Is(err, ErrNotTheClaim) {
		t.Errorf("while another scan runs: %v; want ErrNotTheClaim", err)
	}
	c.set(t, SettingScan, "off")
	if _, err := c.svc.Hold(ctx, b.source, other.Token); !errors.Is(err, ErrScanOff) {
		t.Errorf("switched off: %v; want ErrScanOff", err)
	}
	if r := b.row(t); r.Claimed || r.Failures != 0 {
		t.Errorf("switched off: %+v; want it given back, no failure", r)
	}
	// a claim of a read is held by no such word
	d := c.film(t, "f3", "h264", true)
	cl, err := c.svc.Claim(ctx, "analyzer-0", 1)
	if err != nil || len(cl.Items) != 1 {
		t.Fatal(cl, err)
	}
	if _, err := c.svc.Hold(ctx, d.source, cl.Items[0].Token); !errors.Is(err, ErrNotTheClaim) {
		t.Errorf("of a read: %v; want ErrNotTheClaim", err)
	}
}

// A scan given back is no failure. One not begun counts for nothing; one the
// window's end cut is tried in another window, with more left than it had run,
// three times; any other counts to the day's pace.
func TestAScanGivenBack(t *testing.T) {
	ctx := context.Background()
	give := func(t *testing.T, c *scanCatalog, f *scanFilm, more string) {
		t.Helper()
		b := `{"token": "` + c.scanJob(t, f).Token + `", "released": true` + more + `}`
		if _, err := c.svc.Record(ctx, f.source, report(t, b)); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.Claimed || r.Failures != 0 {
			t.Errorf("given back%s: %+v", more, r)
		}
	}
	handouts := func(c *scanCatalog) int {
		return storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_captionhandouts WHERE scan`)
	}
	for more, counted := range map[string]int{`, "reason": "away"`: 1, `, "reason": "deadline", "seconds": 0`: 0,
		`, "reason": "stopping", "seconds": 40`: 1, ``: 1} {
		c, f := scanned(t, "h264")
		give(t, c, f, more)
		if r := f.row(t); r.Overruns != 0 || handouts(c) != counted {
			t.Errorf("%q: %+v, %d of the day's scans; want %d", more, r, handouts(c), counted)
		}
		c.noScan(t, "no original waits for a scan now")
		c.now = c.now.Add(ReleaseWait + time.Second)
		c.scanJob(t, f)
	}
	c, f := scanned(t, "h264")
	c.set(t, SettingWindow, "02:00-07:00")
	day := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.UTC) }
	c.now = day(17, 5, 0)
	give(t, c, f, `, "reason": "deadline", "seconds": 7200`)
	c.now = day(17, 6, 0)
	c.noScan(t, "no original waits for a scan now") // the same window
	c.now = day(18, 5, 30)
	c.noScan(t, "no original waits for a scan now") // less left than it ran
	c.now = day(18, 2, 0)
	give(t, c, f, `, "reason": "deadline", "seconds": 7300`)
	c.now = day(19, 2, 0)
	give(t, c, f, `, "reason": "deadline", "seconds": 7300`)
	c.now = day(20, 2, 0)
	c.noScan(t, "no original waits for a scan now")
	if p, err := c.svc.Progress(ctx); err != nil || p.ScansFailed != 1 || len(p.ScanProblems) != 1 ||
		p.ScanProblems[0] != (ScanProblem{"failed", "window: ended before the scan", 1}) {
		t.Errorf("the progress: %+v %v", p, err)
	}
}

// The file or its record is another when the report comes, or later: the scan
// is none of it.
func TestAnOriginalThatChanged(t *testing.T) {
	again := func(t *testing.T, c *scanCatalog, f *scanFilm) {
		t.Helper()
		if cl := c.ask(t); len(cl.Items) != 1 || cl.Items[0].Scan {
			t.Errorf("the next claim: %+v; want its windows read again", cl)
		} else if _, err := f.put(t, c.svc, cl.Items[0].Token, f.windows); err != nil {
			t.Fatal(err)
		}
		c.now = c.now.Add(time.Hour)
		c.scanJob(t, f)
	}
	record := `UPDATE com_nalet_katalog_itemsources SET recordedat = '2026-11-02'`
	t.Run("its record, while it was scanned", func(t *testing.T) {
		c, f := scanned(t, "h264")
		job := c.scanJob(t, f)
		storetest.Exec(t, c.st, record)
		if _, err := f.put(t, c.svc, job.Token, f.with); err != nil {
			t.Fatal(err)
		}
		again(t, c, f)
	})
	t.Run("its record, later", func(t *testing.T) {
		c, f := scanned(t, "h264")
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, f.with); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, c.st, record)
		again(t, c, f)
	})
	t.Run("its file, later", func(t *testing.T) {
		c, f := scanned(t, "h264")
		if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, f.with); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_itemsources SET qh1 = 'sha256:' || repeat('2', 64)`)
		if goes(f.kept(t)) {
			t.Error("another file goes by the scan of the one before")
		}
		if cl := c.ask(t); len(cl.Items) != 1 || cl.Items[0].Scan {
			t.Errorf("the next claim: %+v; want its windows read", cl)
		}
	})
	t.Run("a record its claim did not see", func(t *testing.T) {
		c, f := scanned(t, "h264")
		job := c.scanJob(t, f)
		f.fixity()["qh1"] = "sha256:" + strings.Repeat("3", 64)
		f.Write(t, f.dir, librarytest.WholePackage, nil)
		if _, err := f.put(t, c.svc, job.Token, f.with); err != nil {
			t.Fatal(err)
		}
		if r := f.row(t); r.State != library.ScanFailed || r.Reason != "file read: not the one its record names" {
			t.Errorf("the scan: %+v", r)
		}
	})
}

// A file is not read for a scan that could tell nothing, nor for one of a disk
// that is away or of records that can't be read, which wait and count nothing.
func TestAFileIsNotReadForNothing(t *testing.T) {
	c, f := scanned(t, "h264")
	if err := os.Rename(f.media, f.media+".away"); err != nil {
		t.Fatal(err)
	}
	const looked = "none of the originals looked at can be scanned"
	c.noScan(t, looked)
	if r := f.row(t); r.Reason != "original: not at its place" || r.Failures != 0 || r.Next == nil {
		t.Errorf("away: %+v", r)
	}
	if err := os.Rename(f.media+".away", f.media); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(61 * time.Minute)
	src := filepath.Join(library.SourceDir(f.dir, f.source), "source.json")
	if err := os.Rename(src, src+".away"); err != nil {
		t.Fatal(err)
	}
	c.noScan(t, looked)
	if r := f.row(t); r.Reason != "record: not readable" || r.Failures != 0 {
		t.Errorf("no record: %+v", r)
	}
	c, f = scanned(t, "h264")
	delete(f.fixity(), "qh1")
	f.Write(t, f.dir, librarytest.WholePackage, nil)
	c.noScan(t, looked)
	if r := f.row(t); r.State != library.ScanUntold || r.Reason != "size and qh1 in its record: missing" {
		t.Errorf("a record that names no file: %+v", r)
	}
}
