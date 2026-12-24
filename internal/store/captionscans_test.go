package store_test

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Migration 075 is applied after those before it, says it is in place, leaves
// a read and a hand-out from before it as they were, and changes nothing when
// it is applied again.
func TestTheCaptionScansMigration(t *testing.T) {
	ctx := context.Background()
	st := storetest.OpenBase(t)
	if err := st.EnsureCaptionsSpan(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sourcecaptions (source_id, item_id, state, captions, captionwindows,
		ffprobeversion, framesdecoded, readat, readreport) VALUES ('s1', 'i1', 'read', false,
		'[{"at": 0, "start": 0, "end": 1.88, "frames": 48, "captions": false}]', '7.1.1', 48, now(), '{"as": "sent"}')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_captionhandouts (source_id, handedoutat) VALUES ('s1', now())`)
	if ok, err := st.CaptionScansReady(ctx); err != nil || ok {
		t.Fatalf("before the migration: %v %v; want it missing", ok, err)
	}
	if err := st.EnsureCaptionScans(ctx); err != nil {
		t.Fatal(err)
	}
	as := func(when string) {
		t.Helper()
		if ok, err := st.CaptionScansReady(ctx); err != nil || !ok {
			t.Errorf("%s: %v %v; want it in place", when, ok, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_sourcecaptions c
			JOIN com_nalet_katalog_captionhandouts h ON h.source_id = c.source_id AND NOT h.scan
			WHERE c.state = 'read' AND c.readreport = '{"as": "sent"}' AND NOT c.claimscan AND c.scanfailures = 0`); n != 1 {
			t.Errorf("%s: the read or its hand-out is not as it was", when)
		}
	}
	as("applied")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_sourcecaptions SET scanstate = 'none', scanform = 4`)
	if _, err := st.Pool().Exec(ctx, migrations.CaptionScans); err != nil {
		t.Fatal(err)
	}
	as("applied again")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_sourcecaptions WHERE scanstate = 'none'`); n != 1 {
		t.Error("applied again, it changed a scan")
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_sourcecaptions SET scanstate = 'held'`)
	if _, err := st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_sourcecaptions SET scanstate = 'perhaps'`); err == nil {
		t.Error("a state there is not is kept")
	}
}
