package main

import (
	"net/http"
	"os"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The service as run wires it makes nothing in the empty mount point of a
// library that is away: a worker record that would record the title is answered
// 503, and the title is not noted as recorded.
func TestTheServiceRecordsNothingIntoAnEmptyMountPoint(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "0a000000-0000-4000-8000-000000000001", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a1', '0a000000-0000-4000-8000-000000000001', '/nowhere/A Film.mkv', true)`)
	lib := t.TempDir() // the mount point, left empty
	srv := startedService(t, st, lib)

	if code, body := asked(t, srv, http.MethodGet, "/api/analyze/items/0a000000-0000-4000-8000-000000000001", ""); code != http.StatusServiceUnavailable {
		t.Errorf("the worker record: %d %s", code, body)
	}
	if made, err := os.ReadDir(lib); err != nil || len(made) != 0 {
		t.Errorf("made in the mount point: %v %v", made, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE recordedat IS NOT NULL`); n != 0 {
		t.Error("the title is noted as recorded")
	}
}
