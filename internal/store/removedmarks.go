package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/zaentrum/katalog-manager/db/migrations"
)

// RemovedMarksTable holds the kinds of marks an admin said a title has none of
// (migration 086).
const RemovedMarksTable = "com_nalet_katalog_removedmarks"

// EnsureRemovedMarks applies db/migrations/086_removed_marks.sql when its table
// is missing. Without it no mark is recorded as removed.
func (s *Store) EnsureRemovedMarks(ctx context.Context) error {
	return s.applyLocked(ctx, removedMarksReady, migrations.RemovedMarks)
}

func removedMarksReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('`+RemovedMarksTable+`') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// LockMarks holds, in tx, the item against others who write its marks by what
// a person set of them, until tx ends; found is false where there is no such
// item (any more), and then nothing of its marks is to be written.
func LockMarks(ctx context.Context, tx pgx.Tx, itemID string) (found bool, err error) {
	tag, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, itemID)
	return tag.RowsAffected() == 1, err
}

// RemovedMarkKinds are, in tx, the kinds of marks the item is said to have
// none of; ready is false on a catalog without migration 086.
func RemovedMarkKinds(ctx context.Context, tx pgx.Tx, itemID string) (kinds map[string]bool, ready bool, err error) {
	if ready, err = removedMarksReady(ctx, tx); err != nil || !ready {
		return nil, ready, err
	}
	rows, err := tx.Query(ctx, `SELECT kind FROM `+RemovedMarksTable+` WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, ready, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, ready, err
	}
	kinds = map[string]bool{}
	for _, k := range found {
		kinds[k] = true
	}
	return kinds, ready, nil
}

// deleteRemovedMarksOf removes, in tx, what is kept of the marks removed from
// the items, on a catalog that has the table.
func deleteRemovedMarksOf(ctx context.Context, tx pgx.Tx, ids []string) error {
	ready, err := removedMarksReady(ctx, tx)
	if err != nil || !ready {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM `+RemovedMarksTable+` WHERE item_id = ANY($1)`, ids)
	return err
}
