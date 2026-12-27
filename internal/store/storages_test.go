package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// On a catalog that lacks migration 080 there is one storage and none is made;
// it changes no title, and running it again changes nothing.
func TestMigration080_L_C20(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a")
	before := lines(t, st, `SELECT to_jsonb(i)::text FROM com_nalet_katalog_items i ORDER BY id`)
	if all, err := st.Storages(ctx); err != nil || len(all) != 0 {
		t.Error("the storages without the migration: ", all, err)
	}
	if of, err := st.StoragesOf(ctx, []string{"a"}); err != nil || len(of) != 0 {
		t.Error("a title's without the migration: ", of, err)
	}
	if on, err := store.StorageOf(ctx, st.Pool(), "a"); err != nil || on != "" {
		t.Error("a title's id without the migration: ", on, err)
	}
	if uses, err := st.StorageUses(ctx, ""); err != nil || uses[""].Movies != 1 {
		t.Error("what lies on it without the migration: ", uses, err)
	}
	if _, err := st.AddStorage(ctx, store.StorageRow{}, store.StorageRow{}, "a"); !errors.Is(err, store.ErrNoStorages) {
		t.Error("made without the migration: ", err)
	}
	kind, title := "movie", "Another"
	if _, err := st.CreateItem(ctx, store.ItemWrite{Type: &kind, Title: &title}); err != nil {
		t.Error("a title made without the migration: ", err)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE title = 'Another'`)
	for range 2 {
		if err := st.EnsureStorages(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add := store.StorageRow{ID: "s2", Name: "fast", LeaveFree: 5, WhenFull: "wait"}
	if made, err := st.AddStorage(ctx, store.StorageRow{ID: "s1", Name: "media", LeaveFree: 1, WhenFull: "wait"}, add, "a"); err != nil || !made {
		t.Fatal("not made: ", err)
	}
	storetest.Exec(t, st, migrations.Storages)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storages`); n != 2 {
		t.Errorf("run again it leaves %d storages", n)
	}
	if after := lines(t, st, `SELECT (to_jsonb(i) - 'storage_id')::text FROM com_nalet_katalog_items i ORDER BY id`); after != before {
		t.Errorf("the titles changed:\n%s\nwere\n%s", after, before)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE storage_id IS NOT NULL`); n != 0 {
		t.Errorf("%d titles name a storage", n)
	}
	// A storage a title is on can't go, whoever deletes it.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = 's2'`)
	if _, err := st.Pool().Exec(ctx, `DELETE FROM com_nalet_katalog_storages WHERE id = 's2'`); err == nil {
		t.Error("the storage of a title was deleted")
	}
}

// While the migration waits for a writer of the titles they are read, and it
// goes through once the writer is done.
func TestMigration080WaitsForAWriter_L_C20(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a")
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = 'Held' WHERE id = 'a'`)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = st.EnsureStorages(ctx)
	}()
	blockedBy(t, st, pid, done)
	quick, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := st.GetItemBase(quick, "a"); err != nil {
		t.Error("the titles are not read meanwhile: ", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if err != nil {
		if err = st.EnsureStorages(ctx); err != nil {
			t.Error(err)
		}
	}
	if ok, err := st.StoragesReady(ctx); err != nil || !ok {
		t.Error("not in place: ", err)
	}
}

// A title made by hand, of no file, is kept on the storage for new titles.
func TestL_C21_ATitleMadeByHandIsKeptWithTheNewOnes(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kind, title := "series", "Pioneer One"
	on := func() string {
		t.Helper()
		i, err := st.CreateItem(ctx, store.ItemWrite{Type: &kind, Title: &title})
		if err != nil {
			t.Fatal(err)
		}
		id, err := store.StorageOf(ctx, st.Pool(), i.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := on(); got != "" {
		t.Errorf("with one storage it is on %q", got)
	}
	if _, err := st.AddStorage(ctx, store.StorageRow{ID: "s1", Name: "media", LeaveFree: 1, WhenFull: "wait"},
		store.StorageRow{ID: "s2", Name: "fast", LeaveFree: 5, WhenFull: "wait"}, "a"); err != nil {
		t.Fatal(err)
	}
	if got := on(); got != "" {
		t.Errorf("while the first has the new titles it is on %q", got)
	}
	if err := st.UpdateStorage(ctx, "fast", store.StorageChange{NewTitles: true}); err != nil {
		t.Fatal(err)
	}
	if got := on(); got != "s2" {
		t.Errorf("it is on %q, want s2", got)
	}
}
