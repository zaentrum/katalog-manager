package store

import (
	"context"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// Whether the folders of a library are watched (migration 068, change L.C8 of
// the specification).

// The states of a library's watch.
const (
	WatchOn          = "on"
	WatchUnavailable = "unavailable"
)

// LibraryWatch is the watch of a library's folders: since when every change in
// them is reported, or since when it is not, and why.
type LibraryWatch struct {
	State, Note string
	Since       time.Time
}

// LibraryWatchesReady reports, asked through q, whether the table of migration
// 068 is there.
func (s *Store) LibraryWatchesReady(ctx context.Context, q Querier) (bool, error) {
	if s.watches.Load() {
		return true, nil
	}
	ok, err := libraryWatchesReady(ctx, q)
	if ok {
		s.watches.Store(true)
	}
	return ok, err
}

func libraryWatchesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_librarywatches') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// libraryWatchesApplied reports whether all of migration 068 is in place: its
// table, and its function that makes a first library, which 061 applied again
// replaces with its own.
func libraryWatchesApplied(ctx context.Context, q querier) (ok bool, err error) {
	if ok, err = libraryWatchesReady(ctx, q); err != nil || !ok {
		return false, err
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_proc WHERE oid = to_regproc('com_nalet_katalog_first_library')
		AND prosrc LIKE '%migration 068%')`).Scan(&ok)
	return ok, err
}

// EnsureLibraryWatches applies db/migrations/068_library_watches.sql when any of
// it is missing, on a catalog that has the scans of its libraries (066).
// Without it no folder is watched, and a library with the scan mode watch is
// scanned every night alone.
func (s *Store) EnsureLibraryWatches(ctx context.Context) error {
	if ok, err := libraryScansReady(ctx, s.pool); err != nil || !ok {
		return err
	}
	return s.applyLocked(ctx, libraryWatchesApplied, migrations.LibraryWatches)
}

// SetLibraryWatch keeps the watch w of the library, "" for the default folder
// of an install without one, through q; nil: there is none.
func SetLibraryWatch(ctx context.Context, q Querier, library string, w *LibraryWatch) error {
	if w == nil {
		_, err := q.Exec(ctx, `DELETE FROM com_nalet_katalog_librarywatches WHERE library_id = $1`, library)
		return err
	}
	_, err := q.Exec(ctx, `INSERT INTO com_nalet_katalog_librarywatches (library_id, state, note, since) VALUES ($1, $2, NULLIF($3, ''), $4)
		ON CONFLICT (library_id) DO UPDATE SET state = excluded.state, note = excluded.note, since = excluded.since`,
		library, w.State, w.Note, w.Since)
	return err
}

// ForgetLibraryWatches empties the watches through q: those of the instance that
// kept them before.
func ForgetLibraryWatches(ctx context.Context, q Querier) error {
	_, err := q.Exec(ctx, `DELETE FROM com_nalet_katalog_librarywatches`)
	return err
}

// Now is the database's time.
func (s *Store) Now(ctx context.Context) (at time.Time, err error) {
	err = s.pool.QueryRow(ctx, `SELECT now()`).Scan(&at)
	return at, err
}
