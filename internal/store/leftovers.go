package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// What tells a folder on disk that is named by an id the catalog has no more
// (Query.leftovers): the ids it has, and those it removed. A title's removal is
// told by the deletion log, an extra's, which left with its title, by the list
// of migration 077.

// The tables db/migrations/077_removed_extras.sql creates.
const (
	RemovedExtrasTable   = "com_nalet_katalog_removedextras"
	RemovedPackagesTable = "com_nalet_katalog_removedpackages"
)

// RemovedExtrasReady reports whether migration 077 is in place.
func RemovedExtrasReady(ctx context.Context, q Querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND to_regclass($2::text) IS NOT NULL`,
		RemovedExtrasTable, RemovedPackagesTable).Scan(&ok)
	return ok, err
}

// notePackagesAsked keeps, in tx, for the items of ids, which are about to be
// deleted, and their extras, whether their removal asked for the packages to go
// too: an earlier removal's answer goes either way. Nothing without migration
// 077.
func notePackagesAsked(ctx context.Context, tx pgx.Tx, ids []string, asked bool) error {
	if ok, err := RemovedExtrasReady(ctx, tx); err != nil || !ok {
		return err
	}
	all := `SELECT unnest($1::text[])`
	var extras bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, extrasTable).Scan(&extras); err != nil {
		return err
	}
	if extras {
		all += ` UNION SELECT id FROM ` + extrasTable + ` WHERE item_id = ANY($1)`
	}
	if _, err := tx.Exec(ctx, `DELETE FROM `+RemovedPackagesTable+` WHERE id IN (`+all+`)`, ids); err != nil || !asked {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+RemovedPackagesTable+` (id) `+all+` ON CONFLICT (id) DO NOTHING`, ids)
	return err
}

// EnsureRemovedExtras applies db/migrations/077_removed_extras.sql when its
// table is missing. Without it no folder of an extra is told to be a leftover.
func (s *Store) EnsureRemovedExtras(ctx context.Context) error {
	ready, err := RemovedExtrasReady(ctx, s.pool)
	if err != nil || ready {
		return err
	}
	_, err = s.pool.Exec(ctx, migrations.RemovedExtras)
	return err
}

// noteRemovedExtras lists, in tx, the extras of the items of ids, which are
// about to be deleted with them; nothing without migration 077.
func noteRemovedExtras(ctx context.Context, tx pgx.Tx, ids []string) error {
	if ok, err := RemovedExtrasReady(ctx, tx); err != nil || !ok {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+RemovedExtrasTable+` (id, item_id)
		SELECT id, item_id FROM `+extrasTable+` WHERE item_id = ANY($1)
		ON CONFLICT (id) DO UPDATE SET item_id = EXCLUDED.item_id, removedat = now()`, ids)
	return err
}

// Removed is a title or an extra the catalog removed: the title's name, its
// own or that of the title the extra was of ("" when the log has none), its
// type ("extra" for an extra), when, and whether the removal asked for its
// packages to go (false also when that is not known).
type Removed struct {
	Title, Type string
	At          *time.Time
	Packages    bool
}

// PresentIDs are those of ids that are an item's or an extra's of the catalog,
// a removed extra's row among them: its package goes by itself.
func PresentIDs(ctx context.Context, q Querier, ids []string) (map[string]bool, error) {
	sql := `SELECT id FROM com_nalet_katalog_items WHERE id = ANY($1)`
	var extras bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, extrasTable).Scan(&extras); err != nil {
		return nil, err
	}
	if extras {
		sql += ` UNION SELECT id FROM ` + extrasTable + ` WHERE id = ANY($1)`
	}
	rows, err := q.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, id := range found {
		out[id] = true
	}
	return out, err
}

// RemovedIDs are those of ids the catalog removed: a title in the deletion log
// (a person is none), or an extra that left with its title (migration 077).
func RemovedIDs(ctx context.Context, q Querier, ids []string) (map[string]Removed, error) {
	sql := `SELECT id, title, type, deletedat AT TIME ZONE 'utc' FROM com_nalet_katalog_deleteditems
		WHERE id = ANY($1) AND type <> 'person'`
	ready, err := RemovedExtrasReady(ctx, q)
	if err != nil {
		return nil, err
	}
	asked := `false`
	if ready {
		sql += ` UNION ALL SELECT x.id, COALESCE(d.title, ''), 'extra', x.removedat FROM ` + RemovedExtrasTable + ` x
			LEFT JOIN com_nalet_katalog_deleteditems d ON d.id = x.item_id WHERE x.id = ANY($1)`
		asked = `EXISTS (SELECT 1 FROM ` + RemovedPackagesTable + ` p WHERE p.id = r.id)`
	}
	sql = `SELECT r.*, ` + asked + ` FROM (` + sql + `) r`
	rows, err := q.Query(ctx, sql, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Removed{}
	for rows.Next() {
		var id string
		var r Removed
		if err := rows.Scan(&id, &r.Title, &r.Type, &r.At, &r.Packages); err != nil {
			return nil, err
		}
		out[id] = r
	}
	return out, rows.Err()
}
