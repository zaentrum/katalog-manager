package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: migration 065 on a table another session
// reads for long, a dump say. The readers that come after it wait a few seconds
// at most, the migration gives way to them, and is applied once the table is
// let go.
func TestLC5TheMigrationGivesWayToTheTablesReaders(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemsources DROP COLUMN folder_id`)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM com_nalet_katalog_itemsources`); err != nil {
		t.Fatal(err)
	}

	restore := store.SetStyledLockWaits("100ms", 2, 10*time.Millisecond)
	if err := st.EnsureSourceFolders(ctx); err == nil {
		t.Error("the migration was applied while the table was read throughout")
	}
	restore()

	applied := make(chan error, 1)
	go func() { applied <- st.EnsureSourceFolders(ctx) }()
	for deadline := time.Now().Add(time.Minute); storetest.Count(t, st, `SELECT count(*) FROM pg_locks WHERE NOT granted
		AND mode = 'AccessExclusiveLock' AND relation = to_regclass('com_nalet_katalog_itemsources')`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the migration never waited for the table")
		}
	}
	read, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var n int
	if err := st.Pool().QueryRow(read, `SELECT count(*) FROM com_nalet_katalog_itemsources`).Scan(&n); err != nil {
		t.Fatalf("a reader behind the migration: %v", err)
	}
	_ = tx.Rollback(ctx)
	if err := <-applied; err != nil {
		t.Fatalf("the migration once the table was let go: %v", err)
	}
	if ready, err := store.SourceFoldersReady(ctx, st.Pool()); err != nil || !ready {
		t.Errorf("ready: %v, %v", ready, err)
	}
}
