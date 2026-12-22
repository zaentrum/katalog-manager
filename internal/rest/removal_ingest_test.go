package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A removal and an ingest with the library's v2 layout, which writes the asset
// of the file before its source, never wait for each other: both are done.
func TestARemovalAndAnIngestWaitForEachOtherInNoCircle(t *testing.T) {
	f := newV2Film(t)
	arrivals := f.cfg.Roots(true).Arrivals
	original := filepath.Join(arrivals, "A Film (2024)", "A Film (2024).mkv")
	librarytest.Write(t, original, []byte("an original"))
	path := filepath.Join(arrivals, "Another Film (2020).mkv")
	librarytest.Write(t, path, []byte("another film"))
	storetest.SlowAsset(t, f.st, path)
	type answer struct {
		code int
		body string
	}
	ingested := make(chan answer, 1)
	go func() {
		w := do(f.h, http.MethodPost, "/api/ingest", `{"path": "`+path+`", "type": "movie", "title": "Another Film"}`, f.svc)
		ingested <- answer{w.Code, w.Body.String()}
	}()
	storetest.Writing(t, f.st)
	res, err := itemactions.New(f.st, f.cfg, processing.New(f.st.Pool()), nil).RemoveItem(t.Context(), filmItem, true, false, "")
	if _, stat := os.Stat(original); err != nil || res.FilesRemoved != 1 || !os.IsNotExist(stat) {
		t.Errorf("the removal: %+v, %v; its file: %v", res, err, stat)
	}
	if a := <-ingested; a.code != http.StatusOK {
		t.Errorf("the ingest: %d %s", a.code, a.body)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1`, path); n != 1 {
		t.Error("the file taken in has no source")
	}
}
