package library

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// ErrNotStill says that a file is not what it was when it was read, so that
// nothing of the catalog is to name it: it went, or another took its place.
var ErrNotStill = errors.New("the file is not there as it was")

// Still is asked, by whoever writes a row that names the file at path, once the
// row is written and before it is committed: an error (ErrNotStill) says that
// the file is not the one it was (was), and that the row is to be taken back. A
// deletion lets no one write such a row while it takes a file (Look.Delete), so
// the row may have waited for it; and one that comes later finds the row, and
// keeps the file.
func Still(path string, was os.FileInfo) error {
	now, err := storage.Stat(path)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrNotStill, err)
	case was == nil || !os.SameFile(was, now):
		return fmt.Errorf("%w: another lies at %s by now", ErrNotStill, path)
	}
	return nil
}

// ErrFollowed says that an original was not where it was known when its title
// was to follow it, or that its new place is another title's by now.
var ErrFollowed = errors.New("the original or its new place changed meanwhile")

// Follow has the title of the original k, which moved, follow it to path, where
// it was read as was: its primary asset and its source name the new place. Both
// do, or neither: it takes the path as an ingest, a scan and a deletion take it,
// and holds the source, so that whoever changes it, to retire it say, comes
// before it or after it, and looks at the file again before it commits (Still).
// ErrFollowed when
// something else became of either meanwhile, k at path already excepted, and
// ErrOtherStorage when path is on another storage than the title.
func (p Paths) Follow(ctx context.Context, q Beginner, k *Source, path string, was os.FileInfo) error {
	old := ""
	if k.ArrivalPath != nil {
		old = *k.ArrivalPath
	}
	return store.Again(func() error {
		return pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, path); err != nil {
				return err
			}
			var at, state string
			var another bool
			err := tx.QueryRow(ctx, `SELECT COALESCE(s.arrivalpath, ''), s.state, EXISTS (SELECT 1
					FROM com_nalet_katalog_playbackassets a WHERE a.path = $2 AND a.item_id <> s.item_id)
				FROM com_nalet_katalog_itemsources s WHERE s.id = $1 FOR UPDATE OF s`, k.ID, path).Scan(&at, &state, &another)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return ErrFollowed
			case err != nil:
				return err
			case state != SourcePresent || another || at != old && at != path:
				return ErrFollowed
			}
			if own, err := p.OfTitle(ctx, tx, k.ItemID); err != nil {
				return err
			} else if own.storage != p.Holding(path).storage {
				return ErrOtherStorage
			}
			// The asset loses what it kept of the old place, when it was last
			// modified and that it was gone (migration 066, file_replaced).
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET path = $3, sourceid = $2
				WHERE item_id = $1 AND COALESCE(kind, 'primary') = 'primary' AND (sourceid = $2 OR (sourceid IS NULL AND path = $4))`,
				k.ItemID, k.ID, path, old); err != nil {
				return err
			}
			if err := p.MoveSource(ctx, tx, k, path); err != nil {
				return err
			}
			return Still(path, was)
		})
	})
}
