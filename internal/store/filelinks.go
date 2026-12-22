package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// FileLinksTable is the table db/migrations/064_file_links.sql creates: which
// file each name of a file with more than one is.
const FileLinksTable = "com_nalet_katalog_filelinks"

// FileLink is a name of a file as a scan met it: the path, the file it is
// ("<device>:<inode>") and its size then.
type FileLink struct {
	Path, File string
	SizeBytes  int64
}

// FileLinksReady reports whether migration 064 is in place.
func (s *Store) FileLinksReady(ctx context.Context) (bool, error) {
	return fileLinksReady(ctx, s.pool)
}

func fileLinksReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, FileLinksTable).Scan(&ok)
	return ok, err
}

// EnsureFileLinks applies db/migrations/064_file_links.sql when its table is
// missing. Without it every name of a file counts as a file of its own.
func (s *Store) EnsureFileLinks(ctx context.Context) error {
	return s.applyLocked(ctx, fileLinksReady, migrations.FileLinks)
}

// FileLinks are the names recorded, by their paths.
func (s *Store) FileLinks(ctx context.Context) (map[string]FileLink, error) {
	rows, err := s.pool.Query(ctx, `SELECT path, file, sizebytes FROM `+FileLinksTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]FileLink{}
	for rows.Next() {
		var l FileLink
		if err := rows.Scan(&l.Path, &l.File, &l.SizeBytes); err != nil {
			return nil, err
		}
		out[l.Path] = l
	}
	return out, rows.Err()
}

// PutFileLink records which file the name l.Path is, in place of what was
// recorded of it.
func (s *Store) PutFileLink(ctx context.Context, l FileLink) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO `+FileLinksTable+` (path, file, sizebytes) VALUES ($1, $2, $3)
		ON CONFLICT (path) DO UPDATE SET file = EXCLUDED.file, sizebytes = EXCLUDED.sizebytes, seenat = now()`,
		l.Path, l.File, l.SizeBytes)
	return err
}
