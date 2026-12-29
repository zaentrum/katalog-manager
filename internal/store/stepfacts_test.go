package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Migration 088 waits for the steps a few seconds at a time: behind a
// transaction that stays open it gives up and says so, rather than wait with
// every report behind it, and is applied once the table is free.
func TestTheFactsMigrationGivesWayToReaders(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_reencodequeue DROP COLUMN runid`)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps`); err != nil {
		t.Fatal(err)
	}
	defer store.SetStyledLockWaits("100ms", 2, 10*time.Millisecond)()

	waiting, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	var pe *pgconn.PgError
	if err := st.EnsureStepFacts(waiting); !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Errorf("behind a reader that stays: %v; want it to give up on the lock", err)
	}
	_ = tx.Rollback(ctx)
	if err := st.EnsureStepFacts(ctx); err != nil {
		t.Errorf("once the table was let go: %v", err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM pg_attribute WHERE attrelid = 'com_nalet_katalog_reencodequeue'::regclass
		AND attname = 'runid'`); n != 1 {
		t.Errorf("the queue has %d runid columns, want the one the migration adds", n)
	}
}
