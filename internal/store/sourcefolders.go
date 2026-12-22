package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// DefaultFolder is what an original of the default folder names in place of a
// folder's id (com_nalet_katalog_itemsources.folder_id, migration 065). One
// that names none is of a folder that is not known, which is another thing.
const DefaultFolder = "default"

// SourceFoldersReady reports whether migration 065 is in place: an original
// names the library folder it was taken in from.
func SourceFoldersReady(ctx context.Context, q Querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1::text)
		AND attname = 'folder_id' AND attnum > 0 AND NOT attisdropped)`, SourcesTable).Scan(&ok)
	return ok, err
}

// EnsureSourceFolders applies db/migrations/065_source_folders.sql when it is
// missing, on a catalog that keeps sources (040), under the migrations' lock,
// waiting for the table a few seconds at a time, as its readers wait behind it
// (applyLockedInTurns): still in use at the end, the next start tries. Without
// it no original names its folder, and a moved series is told by where its
// episodes' files lie alone.
func (s *Store) EnsureSourceFolders(ctx context.Context) error {
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, SourcesTable).Scan(&sources); err != nil ||
		!sources {
		return err
	}
	return s.applyLockedInTurns(ctx, SourceFoldersReady, migrations.SourceFolders)
}
