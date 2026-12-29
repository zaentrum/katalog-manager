package rest

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// movedMeanwhile sends the report body of the film while its title is held as a switch
// holds it, moves the title to the first storage once the report waits for it, and fails
// the test unless the report is refused for that.
func movedMeanwhile(t *testing.T, f *v2Film, body string) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := library.LockItem(ctx, tx, filmItem); err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() {
		code, m := f.complete(t, body)
		answer <- fmt.Sprint(code, " ", m)
	}()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) < 1; time.Sleep(5 * time.Millisecond) {
		select {
		case got := <-answer:
			t.Fatalf("the report does not wait for the title: %s", got)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("the report never waits for the title")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET storage_id = NULL WHERE id = $1`, filmItem); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-answer:
		if !strings.HasPrefix(got, fmt.Sprint(http.StatusConflict)) || !strings.Contains(got, "moved to another storage") {
			t.Errorf("the report is answered %s", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the report is not answered")
	}
}

// A package that a run nobody waited for any more reports while its title is switched
// to another storage is refused once the title lies there: the catalog names no file in
// the folder the title left.
func TestL_C27_APackageOfATitleThatMovedMeanwhile(t *testing.T) {
	f := newV2Film(t)
	keptFilm(t, f)
	movedMeanwhile(t, f, f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage)))
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state = 'complete'`, filmItem); n != 0 {
		t.Error("the version is recorded in the folder the title left")
	}
}

// So is an original that was taken in.
func TestL_C27_AnOriginalTakenInOfATitleThatMovedMeanwhile(t *testing.T) {
	f := newV2Film(t)
	f.renameIn(t, f.arrived(t), filmVersion)
	librarytest.Write(t, filepath.Join(library.VersionDir(f.itemDir, filmVersion), "version.json"), librarytest.JSON(t, map[string]any{
		"schema": "zaentrum.library.version/2", "versionId": filmVersion, "sourceIds": []string{filmSource},
		"originalFiles": []string{"original.mkv"}}))
	keptFilm(t, f)
	vdir := library.VersionDir(f.itemDir, filmVersion)
	movedMeanwhile(t, f, takeInPayload(vdir, filepath.Join(vdir, "original.mkv")))
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state = 'taken'`, filmItem); n != 0 {
		t.Error("the version is recorded in the folder the title left")
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = $1 AND recordedat IS NOT NULL`, filmSource); n != 0 {
		t.Error("its original is recorded there")
	}
}

// And the package of an extra whose title moves while the package is read.
func TestL_C27_AnExtraOfATitleThatMovedMeanwhile(t *testing.T) {
	f := newV2Film(t)
	two := keptFilm(t, f)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'packaging')`, extraX1, filmItem)
	const pid = "5e1d0000-0000-4000-8000-000000000001"
	dir := library.ExtraDir(f.itemDir, extraX1)
	complete := librarytest.WriteExtra(t, dir, librarytest.Extra{ExtraID: extraX1, PackageID: pid, CreatedAt: "2026-10-06T09:00:00Z",
		Package: map[string]any{"durationMs": 52000, "renditions": map[string]any{"video": []map[string]any{
			{"id": "v0", "codec": "hvc1.1.6.L93.90", "width": 1280, "height": 720}}}}})
	var once sync.Once
	over := two.Hold(func(_, path string) bool {
		if path == filepath.Join(dir, library.ExtraFile) {
			once.Do(func() {
				if _, err := f.st.Pool().Exec(context.Background(), `UPDATE com_nalet_katalog_items SET storage_id = NULL WHERE id = $1`, filmItem); err != nil {
					t.Error(err)
				}
			})
		}
		return false
	})
	defer over()
	w := do(f.h, http.MethodPost, "/api/extras/"+extraX1+"/packaging-complete", fmt.Sprintf(`{"layout": "v2", "extraId": %q, "extraDir": %q,
		"packageId": %q, "complete": %q, "package": {}, "source": {}}`, extraX1, dir, pid, complete), f.svc)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "moved to another storage") {
		t.Errorf("the report is answered %d %s", w.Code, w.Body)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE recordedat IS NOT NULL OR state = 'ready'`); n != 0 {
		t.Error("the extra is recorded in the folder the title left")
	}
}
