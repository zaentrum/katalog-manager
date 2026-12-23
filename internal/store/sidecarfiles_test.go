package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: migration 071 and what the store keeps of
// the files beside titles. Every title here is made up.

const without071 = `DROP TABLE com_nalet_katalog_sidecarfiles, com_nalet_katalog_handfields, com_nalet_katalog_beforefiles,
	com_nalet_katalog_genresgone; DROP INDEX idx_itemgenres_item`

// The migration indexes the genres' link table. A write open on it is waited
// for a few seconds at a time, so that the writes after it are not held up, and
// the migration is applied once the table is free.
func TestLC9TheMigrationGivesWayToTheGenresWriters(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, without071)
	const write = `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id) VALUES ($1, 'i', 'g')`
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, write, "held"); err != nil {
		t.Fatal(err)
	}

	defer store.SetStyledLockWaits("300ms", 100, 200*time.Millisecond)()
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	applied := make(chan error, 1)
	go func() { applied <- st.EnsureSidecarFiles(stop) }()
	for deadline := time.Now().Add(20 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_locks
		WHERE NOT granted AND relation = to_regclass('com_nalet_katalog_itemgenres')`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the migration never waited for the table")
		}
	}
	later, stopLater := context.WithTimeout(ctx, 10*time.Second)
	defer stopLater()
	if _, err := st.Pool().Exec(later, write, "later"); err != nil {
		t.Fatalf("a write behind the migration: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("the migration once the table was free: %v", err)
	}
	if ready, err := st.SidecarFilesReady(ctx, st.Pool()); err != nil || !ready {
		t.Errorf("ready: %v, %v", ready, err)
	}
}

// What a role may do to the items it may do to the tables of migration 071.
func TestLC9TheRolesOfTheItemsMayUseTheNewTables(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, without071)
	tag := make([]byte, 6)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	reader, other := "Reader-"+hex.EncodeToString(tag), "other_"+hex.EncodeToString(tag)
	for _, role := range []string{reader, other} {
		storetest.Exec(t, st, `CREATE ROLE "`+role+`"`)
		t.Cleanup(func() {
			storetest.Exec(t, st, `DROP OWNED BY "`+role+`"`)
			storetest.Exec(t, st, `DROP ROLE "`+role+`"`)
		})
	}
	storetest.Exec(t, st, `GRANT SELECT ON com_nalet_katalog_items TO "`+reader+`"`)
	if err := st.EnsureSidecarFiles(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"com_nalet_katalog_sidecarfiles", "com_nalet_katalog_handfields",
		"com_nalet_katalog_beforefiles", "com_nalet_katalog_genresgone"} {
		if got, want := lines(t, st, `SELECT concat_ws(' ', has_table_privilege($1, $3, 'SELECT'),
				has_table_privilege($1, $3, 'INSERT, UPDATE, DELETE'), has_table_privilege($2, $3, 'SELECT'))`, reader, other, table),
			"t f f"; got != want {
			t.Errorf("%s: the reader reads, writes, and another reads: %s, want %s", table, got, want)
		}
	}
}

const sidecarTitle = "c1c1c1c1-0000-4000-8000-000000000001"

func sidecarCatalog(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, createdat, modifiedat)
		VALUES ($1, 'movie', 'Scanned Name', 'scanned name', now(), now())`, sidecarTitle)
	return st
}

func putDetails(st *store.Store, g details.Gave) error {
	_, err := st.PutDetails(context.Background(), sidecarTitle, []store.SidecarFile{{ItemID: sidecarTitle,
		Role: store.SidecarDetails, Path: "/films/a.nfo", Readable: true, Gave: g}}, nil)
	return err
}

// A scan's write holds the title's row from the start: a title locked
// meanwhile takes nothing from its file.
func TestLC9AScanWaitsForTheTitlesRow(t *testing.T) {
	st := sidecarCatalog(t)
	ctx := context.Background()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var holder int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		sidecarTitle).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- putDetails(st, details.Gave{Title: "From The File"}) }()
	for deadline := time.Now().Add(10 * time.Second); storetest.Count(t, st,
		`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holder) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the scan's write did not wait")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, sidecarTitle); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := lines(t, st, `SELECT title FROM com_nalet_katalog_items`); got != "Scanned Name" {
		t.Errorf("title %q: a locked title took its file's", got)
	}
}

// A deleted title leaves nothing of its files behind.
func TestLC9ADeletedTitleLeavesNoRecords(t *testing.T) {
	st := sidecarCatalog(t)
	ctx := context.Background()
	if err := putDetails(st, details.Gave{Title: "From The File", Genres: []string{"Filed"}}); err != nil {
		t.Fatal(err)
	}
	if err := putDetails(st, details.Gave{Title: "From The File"}); err != nil {
		t.Fatal(err)
	}
	title := "Typed By Hand"
	if _, err := st.UpdateItem(ctx, sidecarTitle, store.ItemWrite{Title: &title}); err != nil {
		t.Fatal(err)
	}
	const left = `SELECT concat_ws(' ', (SELECT count(*) FROM com_nalet_katalog_sidecarfiles),
		(SELECT count(*) FROM com_nalet_katalog_handfields), (SELECT count(*) FROM com_nalet_katalog_beforefiles),
		(SELECT count(*) FROM com_nalet_katalog_genresgone))`
	if got := lines(t, st, left); got != "1 1 1 1" {
		t.Fatalf("records %q before the delete", got)
	}
	if _, err := st.DeleteItem(ctx, sidecarTitle, store.Deletion{By: "anna", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if got := lines(t, st, left); got != "0 0 0 0" {
		t.Errorf("records %q after the delete", got)
	}
}

// The name of a match is kept of a series alone, and not of a locked one.
func TestLC9TheNameOfAMatchIsKeptOfSeries(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, metadatalocked)
		VALUES ('film', 'movie', 'A', false), ('show', 'series', 'B', false), ('locked', 'series', 'C', true)`)
	for _, id := range []string{"film", "show", "locked"} {
		if err := store.KeepMatchName(ctx, st.Pool(), id, "Matched", "matched", nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := lines(t, st, `SELECT item_id FROM com_nalet_katalog_beforefiles`); got != "show" {
		t.Errorf("kept of %q, want the show", got)
	}
}
