package rest

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// volumeAway takes the film's library volume away, leaving its empty mount
// point, and answers what brings it back, having seen that nothing was made in
// it.
func (f *v2Film) volumeAway(t *testing.T) (back func()) {
	t.Helper()
	library.Guard(f.cfg)
	root := f.cfg.Roots(true).Library
	if err := os.Rename(root, root+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if made, err := os.ReadDir(root); err != nil || len(made) != 0 {
			t.Errorf("made in the mount point: %v %v", made, err)
		}
		if err := os.Remove(root); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(root+".away", root); err != nil {
			t.Fatal(err)
		}
	}
}

// A packaging report while the library is away is not a broken package: it is
// answered 503, which the packager asks again, nothing is recorded, and it is
// taken once the volume is back.
func TestAPackagingReportWaitsForTheLibrary(t *testing.T) {
	f := newV2Film(t)
	complete := f.version(t, filmVersion, filmPackage)
	body := f.payload(filmVersion, filmPackage, complete)
	back := f.volumeAway(t)
	if code, m := f.complete(t, body); code != http.StatusServiceUnavailable {
		t.Errorf("the report: %d %v", code, m)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE id = $1 AND state = 'building'`,
		filmVersion); n != 1 {
		t.Error("the version is not being built any more")
	}
	back()
	if code, m := f.complete(t, body); code != http.StatusOK {
		t.Errorf("the report once the volume is back: %d %v", code, m)
	}
}

func TestAnExtrasPackagingReportWaitsForTheLibrary(t *testing.T) {
	f := newV2Film(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'packaging')`, extraX1, filmItem)
	body := `{"layout": "v2", "extraId": "` + extraX1 + `", "extraDir": "` + library.ExtraDir(f.itemDir, extraX1) +
		`", "packageId": "5e1d0000-0000-4000-8000-000000000001", "complete": "sha256:` + strings.Repeat("1", 64) +
		`", "package": {}, "source": {}}`
	back := f.volumeAway(t)
	if w := do(f.h, http.MethodPost, "/api/extras/"+extraX1+"/packaging-complete", body, f.svc); w.Code != http.StatusServiceUnavailable {
		t.Errorf("the report: %d %s", w.Code, w.Body)
	}
	back()
}

// A worker record that would record the title first is answered 503 while the
// library is away, the title's and an extra's alike; once it is back they are
// recorded.
func TestAWorkerRecordWaitsForTheLibrary(t *testing.T) {
	f := newV2Film(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'packaging')`, extraX1, filmItem)
	records := []string{"/api/analyze/items/" + filmItem, "/api/analyze/extras/" + extraX1}
	recorded := func() int {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND recordedat IS NOT NULL`, filmItem)
	}
	back := f.volumeAway(t)
	for _, path := range records {
		if w := do(f.h, http.MethodGet, path, "", f.svc); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if recorded() != 0 {
		t.Error("the film is noted as recorded")
	}
	back()
	for _, path := range records {
		if w := do(f.h, http.MethodGet, path, "", f.svc); w.Code != http.StatusOK {
			t.Errorf("%s once the volume is back: %d %s", path, w.Code, w.Body)
		}
	}
	if recorded() != 1 {
		t.Error("the film is not recorded")
	}
}

func TestAnAttachedSubtitleWaitsForTheLibrary(t *testing.T) {
	f := newV2Film(t)
	if code, m := f.complete(t, f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))); code != http.StatusOK {
		t.Fatalf("the version: %d %v", code, m)
	}
	rows := f.rowsOf(t, filmItem)
	back := f.volumeAway(t)
	w := do(f.h, http.MethodPost, "/api/library/items/"+filmItem+"/subtitles",
		attachBody(t, map[string]any{"language": "ger", "origin": "transcribed", "content": germanSRT}), f.svc)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("attach: %d %s", w.Code, w.Body)
	}
	if now := f.rowsOf(t, filmItem); now != rows {
		t.Errorf("recorded: %s", now)
	}
	back()
	f.attachTo(t, filmItem, f.svc)
}
