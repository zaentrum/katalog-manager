package library

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The projector's lock is a catalog's: held for this one, it holds back every
// pass; held for another catalog on the same database, none of this one's.
func TestTheProjectorsLockIsTheCatalogs(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	fillProjection(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	root := t.TempDir()
	cfg := config.Config{LibraryRoot: root, WorkRoot: root + "/.work"}
	if _, err := PathsOf(cfg).EnsureItemRecord(ctx, st.Pool(), fxFilm); err != nil {
		t.Fatal(err)
	}
	passWhileHeld := func(by *store.Store) int {
		t.Helper()
		conn, err := by.Pool().Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(`+projectorLock+`)`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(`+projectorLock+`)`) }()
		n, _, err := NewProjector(st.Pool(), cfg).Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := passWhileHeld(st); n != 0 {
		t.Errorf("a pass while this catalog's lock is held projected %d items", n)
	}
	if n := passWhileHeld(storetest.Open(t)); n != 1 {
		t.Errorf("a pass while another catalog's lock is held projected %d items, want 1", n)
	}
}

// While a release rolls out, an instance of the one before runs beside this
// one, and holds the projector's lock unscoped: in the schema public, which a
// catalog has when none is chosen, both hold the same one, and never project
// at once.
func TestTheProjectorsLockIsTheOneOfTheReleaseBefore(t *testing.T) {
	ctx := context.Background()
	tx, err := storetest.Open(t).Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	same := func() (same bool) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT `+projectorLock+` = hashtext('library-projector')`).Scan(&same); err != nil {
			t.Fatal(err)
		}
		return same
	}
	if same() {
		t.Error("in a schema of its own a catalog's lock is every catalog's")
	}
	if _, err := tx.Exec(ctx, `SET LOCAL search_path TO public`); err != nil {
		t.Fatal(err)
	}
	if !same() {
		t.Error("in the schema public the lock is not the one of the release before")
	}
}
