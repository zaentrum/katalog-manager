package captions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Progress says how many originals wait for a scan, why none is handed out
// (the setting off, no worker that can, a scan running, nothing left), and how
// many came to an end and why. An HEVC original waits for a scan, not for its
// record.
func TestTheProgressSaysWhatWaitsForAScan(t *testing.T) {
	ctx := context.Background()
	c := newScanCatalog(t)
	fs := []*scanFilm{c.film(t, "f1", "hevc", true), c.film(t, "f2", "h264", true), c.film(t, "f3", "h264", true),
		c.film(t, "f4", "h264", true)}
	c.readFirst(t, append(fs, c.film(t, "f5", "h264", false))...)
	want := func(when, idle string, waits, scanned, untold, failed int) Progress {
		t.Helper()
		p, err := c.svc.Progress(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (idle == "") != (p.ScanIdle == "") || !strings.Contains(p.ScanIdle, idle) {
			t.Errorf("%s: idle %q; want %q", when, p.ScanIdle, idle)
		}
		if p.AwaitingScan != waits || p.Scanned != scanned || p.ScansInconclusive != untold || p.ScansFailed != failed ||
			p.AwaitingRecord != 0 || p.Read != 5 || p.ToRead != 0 {
			t.Errorf("%s: %+v; want %d waiting, %d scanned, %d inconclusive, %d failed", when, p, waits, scanned, untold, failed)
		}
		return p
	}
	want("as updated", "captions.scan is off", 4, 0, 0, 0)
	c.set(t, SettingScan, "on")
	want("switched on", "no analyzer that can make a scan asked for work within 2h", 4, 0, 0, 0)
	c.set(t, SettingBackfill, "off")
	want("the backfill off", "captions.backfill is off", 4, 0, 0, 0)
	c.ask(t) // (an analyzer that can, there while the backfill is off)
	c.set(t, SettingBackfill, "on")
	want("an analyzer that can", "", 4, 0, 0, 0)
	job := c.scanJob(t, fs[0])
	if p := want("while one runs", "a scan is running", 4, 0, 0, 0); p.Scanning != 1 || p.ScansLastDay != 1 {
		t.Errorf("while one runs: %+v", p)
	}
	for i, kv := range [][]any{nil, {"scan.endsAt", 3}, {"scan.complete", false}} {
		if i > 0 {
			job = c.scanJob(t, fs[i])
		}
		if _, err := fs[i].put(t, c.svc, job.Token, changed(t, fs[i].with, kv...)); err != nil {
			t.Fatal(err)
		}
	}
	p := want("after three", "", 2, 1, 1, 0)
	if got := p.ScanProblems; len(got) != 2 ||
		got[0] != (ScanProblem{"inconclusive", "end of the film in the file: not the file's end", 1}) ||
		got[1] != (ScanProblem{"waiting", "scan: not complete", 1}) {
		t.Errorf("the reasons: %+v", got)
	}
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_sourcecaptions SET scanfailures = 3 WHERE source_id = $1`, fs[2].source)
	if p := want("given up", "", 1, 1, 1, 1); len(p.ScanProblems) != 2 || p.ScanProblems[0].State != "failed" {
		t.Errorf("given up: %+v", p.ScanProblems)
	}
	c.now = c.now.Add(3 * time.Hour)
	want("no word of the analyzer since", "no analyzer that can make a scan", 1, 1, 1, 1)
	if _, err := fs[3].put(t, c.svc, c.scanJob(t, fs[3]).Token, fs[3].with); err != nil {
		t.Fatal(err)
	}
	want("nothing left", "no original waits for a scan", 0, 2, 1, 1)
}

// A window no scan of the file fits into is said, before and after a try.
func TestTheProgressSaysThatAWindowIsTooShort(t *testing.T) {
	c, _ := scanned(t, "h264")
	c.set(t, SettingWindow, "22:55-23:04")
	c.ask(t)
	p, err := c.svc.Progress(context.Background())
	if err != nil || p.AwaitingScan != 1 || len(p.ScanProblems) != 1 ||
		p.ScanProblems[0] != (ScanProblem{"waiting", SettingWindow + ": shorter than a scan of the file", 1}) ||
		!strings.Contains(p.ScanIdle, "need more than is left of the window") {
		t.Errorf("the progress: %+v %v", p, err)
	}
}

// How long a window is, over midnight too.
func TestTheLengthOfAWindow(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 0, "02:00-07:00": 5 * time.Hour, "22:30-01:15": 165 * time.Minute,
		"00:00-06:00": 6 * time.Hour} {
		s := DefaultSettings()
		if s.set(SettingWindow, v); s.Window.Length() != want {
			t.Errorf("%q: %s; want %s", v, s.Window.Length(), want)
		}
	}
}

// What the analyzer sends of a scan of a ten-minute film, as its own tests
// have it: each ending is kept as what it is.
func TestTheAnalyzersReportsOfAScan(t *testing.T) {
	const (
		size  = 300000000
		qh1   = "sha256:11c73e36067d3e6b2b193b5ee435080db1467ec94972b2bccbde8425d9480bfc"
		sha   = "sha256:e8671610daa5dc152578d9bfe8e25346aa73fa600f908b235f55bf51d0eb5a05"
		of    = `, "scanOf": {"container": "matroska,webm", "stream": 0, "streams": 1}`
		tail  = `, "chapters": 0, "subtitles": [], "starts": [{"index": 0, "at": 0.0, "priming": 0.0}], "firstFrame": {"primaries": "bt709", "transfer": "bt709", "matrix": "bt709", "sideData": []}}`
		file  = `, "hdr10plus": false, "sizeBytes": 300000000, "qh1": "` + qh1 + `", "sha256": "` + sha + `", "endsAt": `
		none  = `"scan": {"form": 5, "codec": "h264", "complete": true, "captions": false, "packets": 15000, "span": {"start": 0.0, "end": 600.0}` + file + `300000000` + tail + of
		short = `"scan": {"form": 5, "codec": "h264", "complete": true, "captions": false, "packets": 14000, "span": {"start": 0.0, "end": 560.0}` + file + `300000000` + tail + of
		more  = `"scan": {"form": 5, "codec": "h264", "complete": true, "captions": false, "packets": 15000, "span": {"start": 0.0, "end": 600.0}` + file + `299995904` + tail + of
	)
	for name, tc := range map[string]struct{ sent, state, reason string }{
		"scan-none": {none, library.ScanNone, ""},
		"scan-captions": {`"scan": {"form": 5, "codec": "h264", "complete": false, "captions": true}` + of,
			library.ScanCaptions, ""},
		"scan-failed": {`"scan": {"form": 5, "codec": "h264", "complete": false, "captions": false}` + of +
			`, "scanError": "ffmpeg said: [h264 @ 0x1] error while decoding MB 12 7, bytestream -5"`, library.ScanFailed,
			"ffmpeg said: [h264 @ 0x1] error while decoding MB 12 7, bytestream -5"},
		"scan-failed-no-record": {`"scanError": "ffprobe can't read its file: Invalid data found"`, library.ScanFailed,
			"ffprobe can't read its file: Invalid data found"},
		"scan-more-behind-its-film": {more, library.ScanUntold, "end of the film in the file: not the file's end"},
		"scan-short-of-its-end":     {short, library.ScanUntold, "span of the packets read: not the picture's by its records"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newScanCatalog(t)
			c.set(t, SettingScan, "on")
			f := c.film(t, "f1", "h264", true)
			// the film the analyzer's tests report of
			if err := os.Truncate(f.media, size); err != nil {
				t.Fatal(err)
			}
			dir := library.SourceDir(f.dir, f.source)
			const probe = `{"format": {"duration": "600.000000", "format_name": "matroska,webm", "start_time": "0.000000"},
				"streams": [{"avg_frame_rate": "25/1", "codec_name": "h264", "codec_type": "video", "duration": "600.000000",
				"height": 1080, "index": 0, "r_frame_rate": "25/1", "start_time": "0.000000"}]}`
			librarytest.WriteSource(t, dir, map[string]any{"sourceId": f.source, "essence": map[string]any{},
				"file":      map[string]any{"sizeBytes": size, "fixity": map[string]any{"qh1": qh1, "sha256": sha}},
				"probe":     map[string]any{"sha256": "sha256:" + library.SHA256([]byte(probe))},
				"container": map[string]any{"format": "matroska,webm", "durationMs": 600000},
				"streams":   []any{map[string]any{"index": 0, "type": "video", "codec": "h264"}}},
				map[string]string{"ffprobe.json": probe})
			if _, err := os.Stat(filepath.Join(dir, "source.json")); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $1, qh1 = $2`, size, qh1)
			windows := strings.Replace(strings.TrimSuffix(fullRead, "}"), `"sizeBytes": 6, "ffprobe": "7.1.5"`,
				`"ffprobe": "ffprobe version n7.1.5-12-g1fdbca85aa-20260731", "sizeBytes": 300000000, "qh1": "`+qh1+
					`", "captionStreams": 0, "offList": [], "gop": 2.0`, 1)
			cl, err := c.svc.Claim(context.Background(), "analyzer-0", 1)
			if err != nil || len(cl.Items) != 1 {
				t.Fatal(cl, err)
			}
			record(t, context.Background(), c.svc, f.source, cl.Items[0].Token, windows+"}")
			record(t, context.Background(), c.svc, f.source, c.scanJob(t, f).Token, windows+", "+tc.sent+`, "scanLogic": 19}`)
			if r := f.row(t); r.State != tc.state || r.Reason != tc.reason {
				t.Errorf("the scan: %+v; want %s %q", r, tc.state, tc.reason)
			}
		})
	}
}
