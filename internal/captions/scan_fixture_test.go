package captions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// scanFilm is a film whose version is complete and whose original is recorded
// as one no scan has read: everything else of it lets the original go
// (librarytest.Whole).
type scanFilm struct {
	*librarytest.Whole
	st            *store.Store
	item, source  string
	media, dir    string
	windows, with map[string]any // its read without a scan, and with one
}

// fixity is the hashes the film's source record names.
func (f *scanFilm) fixity() map[string]any {
	return f.Source["file"].(map[string]any)["fixity"].(map[string]any)
}

// scanCatalog is a catalog with the scans switched on, and its clock.
type scanCatalog struct {
	st    *store.Store
	svc   *Service
	now   time.Time
	films int
}

func newScanCatalog(t *testing.T) *scanCatalog {
	t.Helper()
	c := &scanCatalog{st: storetest.Open(t), now: time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC)}
	c.svc = New(c.st).WithClock(func() time.Time { return c.now })
	return c
}

// set sets the setting key.
func (c *scanCatalog) set(t *testing.T, key, value string) {
	t.Helper()
	storetest.Exec(t, c.st, `DELETE FROM com_nalet_katalog_settings WHERE key = $1`, key)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext)
		VALUES (gen_random_uuid()::varchar, $1, $2)`, key, value)
}

// film adds a film id of the picture codec codec, packaged or not.
func (c *scanCatalog) film(t *testing.T, id, codec string, packaged bool) *scanFilm {
	t.Helper()
	dir := t.TempDir()
	c.films++
	f := &scanFilm{st: c.st, item: id, source: fmt.Sprintf("5b0e4f0e-8d0b-5a53-9a4e-%012d", c.films),
		media: filepath.Join(dir, id+".mkv"), dir: filepath.Join(dir, "movies", id)}
	content := []byte("the film " + id)
	if err := os.WriteFile(f.media, content, 0o644); err != nil {
		t.Fatal(err)
	}
	size, qh1, err := library.QH1(f.media)
	if err != nil {
		t.Fatal(err)
	}
	f.Whole = librarytest.WholeOf(t, f.source, size, qh1, "sha256:"+library.SHA256(content))
	picture := f.Source["streams"].([]any)[0].(map[string]any)
	for _, k := range []string{"captionScan", "captionSignature", "captionWindows", "captionSpan", "captionGop",
		"captionSizeBytes", "captionQh1"} {
		delete(picture, k)
	}
	delete(f.Source["essence"].(map[string]any), "closedCaptionsKnown")
	picture["codec"] = codec
	f.fixity()["sha256"] = "sha256:" + library.SHA256(content)
	probed := f.Probe["streams"].([]any)[0].(map[string]any)
	probed["codec_name"], probed["nb_frames"] = codec, "25000"
	f.Read["scan"].(map[string]any)["codec"] = codec
	f.Read["ffprobe"], f.Read["captionStreams"], f.Read["offList"], f.Read["scanLogic"] = "7.1.5", 0, []any{}, 20
	if codec == "hevc" {
		f.Read["captionsKnown"], f.Read["reason"] = false, "hevc: needs the packets' signature"
		f.Package["scan"].(map[string]any)["verified"].(map[string]any)["codec"] = codec
	}
	f.with = f.Read
	f.windows = changed(t, f.Read, "scan", nil, "scanOf", nil, "scanLogic", nil)
	f.Write(t, f.dir, librarytest.WholePackage, nil)
	storetest.AddItem(t, c.st, id, "movie", "Film "+id, "")
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, qh1,
		state, recordedat, recorddir, createdat) VALUES ($1, $2, $3, $4, $5, $6, 'present', '2026-11-01', $7, '2026-11-01')`,
		f.source, id, id+".mkv", f.media, size, qh1, library.SourceDir(f.dir, f.source))
	if packaged {
		storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
			VALUES ($1 || '-ver', $1, ARRAY[$2::varchar], 'complete', $3, now())`, id, f.source,
			library.VersionDir(f.dir, f.VersionID))
	}
	return f
}

// changed is a copy of the report r with the keys of kv changed: the value of
// a key of its scan as "scan.<key>", nil takes the key away.
func changed(t *testing.T, r map[string]any, kv ...any) map[string]any {
	t.Helper()
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(librarytest.JSON(t, r))))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(kv); i += 2 {
		in, k := out, kv[i].(string)
		for _, p := range []string{"scan", "scanOf"} {
			if rest, ok := strings.CutPrefix(k, p+"."); ok {
				in, k = out[p].(map[string]any), rest
			}
		}
		if kv[i+1] == nil {
			delete(in, k)
		} else {
			in[k] = kv[i+1]
		}
	}
	return out
}

// put reports body, a read, for the claim of token.
func (f *scanFilm) put(t *testing.T, svc *Service, token string, body map[string]any) (*Read, error) {
	t.Helper()
	b := `{"token": "` + token + `", "original": ` + string(librarytest.JSON(t, body)) + `}`
	return svc.Record(context.Background(), f.source, report(t, b))
}

// kept is what the retire job's gate says of the film's original by what the
// catalog keeps of it.
func (f *scanFilm) kept(t *testing.T) library.Gate {
	t.Helper()
	facts, err := library.FactsOf(context.Background(), f.st.Pool(), &library.Source{ID: f.source, ItemID: f.item})
	if err != nil {
		t.Fatal(err)
	}
	g, err := library.ReadGateWith(f.dir, f.VersionID, facts, f.source)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// scanRow is what the catalog notes of the scans of an original.
type scanRow struct {
	State, Reason        string
	Failures, Overruns   int
	Next                 *time.Time
	Logic                *int64
	Report               string
	Claimed, ClaimedScan bool
}

func (f *scanFilm) row(t *testing.T) (r scanRow) {
	t.Helper()
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(scanstate, ''), COALESCE(scanreason, ''),
			scanfailures, scanoverruns, scannextat, scanlogic, COALESCE(readreport, ''), claimedat IS NOT NULL, claimscan
		FROM com_nalet_katalog_sourcecaptions WHERE source_id = $1`, f.source).
		Scan(&r.State, &r.Reason, &r.Failures, &r.Overruns, &r.Next, &r.Logic, &r.Report, &r.Claimed,
			&r.ClaimedScan); err != nil {
		t.Fatal(err)
	}
	return r
}

// ask is a claim of a worker that can make a scan.
func (c *scanCatalog) ask(t *testing.T) Claim {
	t.Helper()
	cl, err := c.svc.Ask(context.Background(), Asker{Worker: "analyzer-0", Limit: 1, Scan: true})
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

// scanJob is the claim of a scan of f, which must be handed out now.
func (c *scanCatalog) scanJob(t *testing.T, f *scanFilm) Job {
	t.Helper()
	cl := c.ask(t)
	if len(cl.Items) != 1 || !cl.Items[0].Scan || cl.Items[0].SourceID != f.source {
		t.Fatalf("the claim: %+v; want the scan of %s", cl, f.item)
	}
	return cl.Items[0]
}

// noScan has no scan handed out, saying why.
func (c *scanCatalog) noScan(t *testing.T, why string) {
	t.Helper()
	if cl := c.ask(t); len(cl.Items) != 0 || !strings.Contains(cl.Idle, why) {
		t.Errorf("the claim: %+v; want none, saying %q", cl, why)
	}
}

// scanned is a catalog with the scans on and one film whose windows are read.
func scanned(t *testing.T, codec string) (*scanCatalog, *scanFilm) {
	t.Helper()
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	f := c.film(t, "f1", codec, true)
	c.readFirst(t, f)
	return c, f
}

// goes reports whether the gate lets the original go.
func goes(g library.Gate) bool { return g.Unknown == "" && len(g.Beyond()) == 0 }

// readFirst has the film's windows read by an ordinary claim.
func (c *scanCatalog) readFirst(t *testing.T, fs ...*scanFilm) {
	t.Helper()
	for range fs {
		cl, err := c.svc.Claim(context.Background(), "analyzer-0", 1)
		if err != nil || len(cl.Items) != 1 {
			t.Fatalf("the claim of a first read: %+v, %v", cl, err)
		}
		for _, f := range fs {
			if f.source == cl.Items[0].SourceID {
				if _, err := f.put(t, c.svc, cl.Items[0].Token, f.windows); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
