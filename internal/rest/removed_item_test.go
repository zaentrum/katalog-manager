package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A worker whose package job waited asks for its title, or for an extra of
// it, while the title is removed with its packages, its original kept: it
// waits until the title is gone and is told there is none. No version is made
// for it to work in, so nothing moves the original where no one finds it.
func TestAWorkerOfATitleBeingRemovedIsToldItIsGone(t *testing.T) {
	const extra = "a1aaaaaa-0000-4000-8000-000000000001"
	f := newLostFilm(t)
	ctx := context.Background()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, modifiedat, dispatchedat)
		VALUES ('st', $1, 'package', 'pending', now(), now())`, filmItem)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state)
		VALUES ($1, $2, 'trailer', 'A Trailer', 'api', 'queued')`, extra, filmItem)
	librarytest.Write(t, f.itemDir+"/item.json", []byte("{}\n"))

	// The removal's commit waits for this lock, its files gone by then.
	storetest.Exec(t, f.st, `CREATE FUNCTION hold() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		PERFORM pg_advisory_xact_lock(hashtext(current_schema() || 'hold')); RETURN NULL; END $$`)
	storetest.Exec(t, f.st, `CREATE CONSTRAINT TRIGGER hold AFTER DELETE ON com_nalet_katalog_items
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION hold()`)
	hold, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema() || 'hold'))`); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		res graph.RemoveResult
		err error
	}
	removed := make(chan answer, 1)
	go func() {
		svc := itemactions.New(f.st, f.cfg, processing.New(f.st.Pool()), nil)
		res, err := svc.RemoveItem(ctx, filmItem, false, true, "")
		removed <- answer{res, err}
	}()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(f.itemDir); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the removal deleted no folder")
		}
	}

	paths := []string{"/api/analyze/items/" + filmItem, "/api/analyze/extras/" + extra}
	asked := make([]chan *httptest.ResponseRecorder, len(paths))
	for i, path := range paths {
		asked[i] = make(chan *httptest.ResponseRecorder, 1)
		go func() { asked[i] <- do(f.h, http.MethodGet, path, "", f.svc) }()
	}
	time.Sleep(300 * time.Millisecond)
	for i, path := range paths {
		select {
		case w := <-asked[i]:
			t.Errorf("GET %s was answered while the title goes: %d %s", path, w.Code, w.Body.String())
			asked[i] <- w
		default:
		}
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if a := <-removed; a.err != nil || !a.res.Deleted {
		t.Errorf("RemoveItem: %+v, %v", a.res, a.err)
	}
	for i, path := range paths {
		if w := <-asked[i]; w.Code != http.StatusNotFound {
			t.Errorf("GET %s once the title is gone: %d %s, want 404", path, w.Code, w.Body.String())
		}
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE item_id = $1`, filmItem); n != 0 {
		t.Errorf("%d versions of the title removed", n)
	}
	if _, err := os.Lstat(f.itemDir); !os.IsNotExist(err) {
		t.Errorf("the title's folder is there again: %v", err)
	}
	if _, err := os.Lstat(f.arrival); err != nil {
		t.Errorf("the original: %v", err)
	}
}
