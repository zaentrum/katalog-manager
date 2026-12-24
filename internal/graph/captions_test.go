package graph

import (
	"encoding/json"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// captionReads says how the scans of every packet stand, one given up and why;
// retryCaptionScans has it wait again.
func TestCaptionReadsSaysHowTheScansStand(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "g1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state,
		recordedat) VALUES ('g1-src', 'g1', 'film.mkv', '/film.mkv', 6, 'present', '2026-11-01')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
		VALUES ('g1-ver', 'g1', ARRAY['g1-src'::varchar], 'complete', '/v', now())`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sourcecaptions (source_id, item_id, state, captions, captionwindows,
		ffprobeversion, framesdecoded, readat, readreport, sourcesize, sourcerecordedat, scanstate, scanreason, scanfailures,
		scansize) VALUES ('g1-src', 'g1', 'read', false, '[{"at": 0, "start": 0, "end": 1.88, "frames": 48, "captions": false,
		"interlacedFrames": 0, "repeatFrames": 0}]', '7.1.1', 48, now(), '{}', 6, '2026-11-01', 'failed', 'scan: not complete', 3, 6)`)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	const ask = `{ captionReads { read awaitingScan scanned scansInconclusive scansFailed scansHeld scanning scansLastDay scan maxScansPerDay
		scannerSeenAt scanIdle scanProblems { state reason originals } } }`
	for _, c := range []struct{ query, want string }{
		{ask, `{"captionReads":{"read":1,"awaitingScan":0,"scanned":0,"scansInconclusive":0,"scansFailed":1,"scansHeld":0,"scanning":0,` +
			`"scansLastDay":0,"scan":false,"maxScansPerDay":24,"scannerSeenAt":null,"scanIdle":"captions.scan is off",` +
			`"scanProblems":[{"state":"FAILED","reason":"scan: not complete","originals":1}]}}`},
		{`mutation { retryCaptionScans }`, `{"retryCaptionScans":1}`},
		{`mutation { retryCaptionScans }`, `{"retryCaptionScans":0}`},
		{`{ captionReads { awaitingScan scansFailed scanProblems { state } } }`,
			`{"captionReads":{"awaitingScan":1,"scansFailed":0,"scanProblems":[]}}`},
	} {
		if resp := schema.Exec(as(admin), c.query, "", nil); len(resp.Errors) > 0 || string(resp.Data) != c.want {
			t.Errorf("%s:\n%s %v\nwant\n%s", c.query, resp.Data, resp.Errors, c.want)
		}
	}
	// one the check kept whatever a scan finds waits for one, now that the check takes it (library.ScanTellsUnscanned)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_sourcecaptions SET scanstate = 'held', scanrecordedat = '2026-11-01'`)
	t.Cleanup(func() { library.ScanTellsUnscanned = true })
	for takes, want := range map[bool]string{
		true: `{"captionReads":{"awaitingScan":1,"scansHeld":0,"scanProblems":[]}}`,
		false: `{"captionReads":{"awaitingScan":0,"scansHeld":1,"scanProblems":[{"state":"HELD",` +
			`"reason":"codec of the picture: the deletion check takes no scan of it","originals":1}]}}`,
	} {
		library.ScanTellsUnscanned = takes
		if resp := schema.Exec(as(admin), `{ captionReads { awaitingScan scansHeld scanProblems { state reason originals } } }`, "",
			nil); len(resp.Errors) > 0 || string(resp.Data) != want {
			t.Errorf("one held, the check takes its scan %v:\n%s %v\nwant\n%s", takes, resp.Data, resp.Errors, want)
		}
	}
}

// captionReads, an admin's, counts originals (its package counters 0) and
// says that the retire job's extras step goes through the deletion gate,
// which a client that lets originals be deleted asks first.
func TestCaptionReadsSaysTheExtrasStepIsGated(t *testing.T) {
	st := storetest.Open(t)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	resp := schema.Exec(as(admin), `{ captionReads { originals toRead packaged packagesRead extrasGated } }`, "", nil)
	if len(resp.Errors) > 0 {
		t.Fatal(resp.Errors)
	}
	var got struct {
		CaptionReads struct {
			Originals, ToRead, Packaged, PackagesRead int
			ExtrasGated                               bool
		}
	}
	if err := json.Unmarshal(resp.Data, &got); err != nil {
		t.Fatal(err)
	}
	if c := got.CaptionReads; !c.ExtrasGated || c.Packaged != 0 || c.PackagesRead != 0 {
		t.Errorf("captionReads: %+v; want extrasGated, and no package counted", c)
	}
}
