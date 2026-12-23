package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12: migration 070 is applied when any of it is missing.
func TestMigration070IsAppliedWhenAnyOfItIsMissing_L_C12(t *testing.T) {
	ctx := context.Background()
	for what, drop := range map[string]string{
		"the titles of the collections":  `DROP TABLE com_nalet_katalog_collectionitems CASCADE`,
		"the pictures":                   `DROP TABLE com_nalet_katalog_collectionartwork`,
		"the deleted":                    `DROP TABLE com_nalet_katalog_collectionsdeleted`,
		"the index of the names":         `DROP INDEX idx_collections_name`,
		"the index of the film series":   `DROP INDEX idx_collections_filmseries`,
		"the index of a title's":         `DROP INDEX idx_collectionitems_item`,
		"the index of the order":         `DROP INDEX idx_collectionitems_order`,
		"the trigger on the titles":      `DROP TRIGGER item_leaves_collections ON com_nalet_katalog_items`,
		"the collections and what hangs": `DROP TABLE com_nalet_katalog_collections, com_nalet_katalog_collectionitems, com_nalet_katalog_collectionartwork`,
	} {
		t.Run(what, func(t *testing.T) {
			st := storetest.Open(t)
			storetest.Exec(t, st, drop)
			if ok, err := st.CollectionsReady(ctx); err != nil || ok {
				t.Fatal("ready without it", err)
			}
			if err := st.EnsureCollections(ctx); err != nil {
				t.Fatal(err)
			}
			if ok, err := st.CollectionsReady(ctx); err != nil || !ok {
				t.Fatal("not ready after it was applied again", err)
			}
			movies(t, st, "a", "b")
			id := made(t, st, "Again", "a", "b").ID
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET type = 'episode' WHERE id = 'a'`)
			if got := held(t, st, id); got != "b" {
				t.Errorf("it holds %q", got)
			}
			if err := st.DeleteCollection(ctx, id, "admin-1", nil); err != nil {
				t.Error(err)
			}
		})
	}

	// A table that is there without a column is not made a second time: the
	// start says so.
	for _, column := range []string{"com_nalet_katalog_collections DROP COLUMN createdby",
		"com_nalet_katalog_collectionartwork DROP COLUMN url", "com_nalet_katalog_collectionsdeleted DROP COLUMN deletedby"} {
		t.Run(column, func(t *testing.T) {
			st := storetest.Open(t)
			storetest.Exec(t, st, `ALTER TABLE `+column)
			if ok, err := st.CollectionsReady(ctx); err != nil || ok {
				t.Fatal("ready without the column", err)
			}
			if err := st.EnsureCollections(ctx); err == nil || !strings.Contains(err.Error(), "without one of its columns") {
				t.Error("the start says: ", err)
			}
			if _, err := st.CreateCollection(ctx, "No", nil, "a"); err != store.ErrNoCollections {
				t.Error("a change: ", err)
			}
		})
	}
}

// Migration 070 gives way to a writer of the titles and tries again.
func TestMigration070TriesAgain_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a")
	defer store.SetStyledLockWaits("300ms", 100, 300*time.Millisecond)()
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = 'Held' WHERE id = 'a'`)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = st.EnsureCollections(ctx)
	}()
	blockedBy(t, st, pid, done)
	// The first try gives up.
	for until := time.Now().Add(20 * time.Second); storetest.Count(t, st,
		`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("it waits on and on")
		}
	}
	blockedBy(t, st, pid, done) // and another one waits
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.CollectionsReady(ctx); err != nil || !ok {
		t.Error("not ready", err)
	}
}
