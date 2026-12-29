package rest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A package that a run nobody waited for any more reports while its title is switched
// to another storage is refused once the title lies there: the catalog names no file in
// the folder the title left.
func TestL_C27_APackageOfATitleThatMovedMeanwhile(t *testing.T) {
	f := newV2Film(t)
	keptFilm(t, f)
	body := f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))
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
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state = 'complete'`, filmItem); n != 0 {
		t.Error("the version is recorded in the folder the title left")
	}
}
