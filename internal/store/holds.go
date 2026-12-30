package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The holds on the titles' originals (retirehold, migration 040), and who set
// each (migration 082).

// EnsureHoldOwners applies db/migrations/082_hold_owners.sql when it is
// missing, waiting for the items as EnsureCollections does. Without it a hold
// names nobody, and no automation holds or releases one.
func (s *Store) EnsureHoldOwners(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, holdOwnersReady, migrations.HoldOwners)
}

func holdOwnersReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_items')
			AND attname IN ('retireholdby', 'retireholdautomation') AND NOT attisdropped) = 2
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_items')
			AND tgname = 'hold_released')`).Scan(&ok)
	return ok, err
}

// HoldOwnersReady reports whether migration 082 is in place.
func (s *Store) HoldOwnersReady(ctx context.Context) (bool, error) {
	return holdOwnersReady(ctx, s.pool)
}

// heldWith is the title of $1 and, where it is a series, its episodes: what a
// hold of it is set on.
const heldWith = `id = $1 OR (type = 'episode' AND (parent_id = $1
	OR parent_id IN (SELECT s.id FROM com_nalet_katalog_items s WHERE s.parent_id = $1 AND s.type = 'season'))
	AND EXISTS (SELECT 1 FROM com_nalet_katalog_items t WHERE t.id = $1 AND t.type = 'series'))`

// Every writer of holds locks the rows in one order, so that two of them never
// wait for each other: the series first, where the title is one or is an
// episode, then the title's rows by id.

// lockSeries locks the series that is the title id or that the episode id
// belongs to, directly or through its season, and reports whether its own hold
// is somebody else's than the automation's.
func lockSeries(ctx context.Context, tx pgx.Tx, id, automation string) (others bool, err error) {
	rows, err := tx.Query(ctx, `SELECT retirehold AND retireholdautomation IS DISTINCT FROM $2
		FROM com_nalet_katalog_items WHERE type = 'series' AND (id = $1 OR id IN (
			SELECT CASE WHEN p.type = 'series' THEN p.id ELSE p.parent_id END
			FROM com_nalet_katalog_items e JOIN com_nalet_katalog_items p ON p.id = e.parent_id
			WHERE e.id = $1 AND e.type = 'episode')) FOR NO KEY UPDATE`, id, automation)
	if err != nil {
		return false, err
	}
	series, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	return slices.Contains(series, true), err
}

// SetHold holds the originals of the title id, a series' episodes' too, or
// releases them, for a person or an automation: by names who, automation is
// the automation's full name, empty for a person. It reports whether there is
// such a title. A person who holds takes over what is held already, and a
// person releases any hold. An automation that holds leaves what is held as it
// is, its owner too; it releases one with ReleaseOwnHold.
func (s *Store) SetHold(ctx context.Context, id string, hold bool, by, automation string) (found bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockSeries(ctx, tx, id, automation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE `+heldWith+`
			ORDER BY id FOR NO KEY UPDATE`, id)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		found = len(ids) > 0
		var changes bool
		if err := tx.QueryRow(ctx, holdChanges, ids, hold).Scan(&changes); err != nil {
			return err
		}
		// The expressions read the row as it was: held already, it keeps whom
		// it names against an automation. A release names nobody.
		_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET retirehold = $2,
			retireholdby = CASE WHEN $4 <> '' AND retirehold THEN retireholdby WHEN $2 THEN NULLIF($3, '') END,
			retireholdautomation = CASE WHEN $4 <> '' AND retirehold THEN retireholdautomation WHEN $2 THEN NULLIF($4, '') END
			WHERE id = ANY($1)`, ids, hold, by, automation)
		if err != nil || !changes {
			return err
		}
		return tellHold(ctx, tx, hold, automation, id)
	})
	return found, err
}

// holdChanges asks whether the hold $2 changes any of the titles $1, whose rows
// the asker has locked. A hold that changes nothing is no fact, and one of a
// series is one fact, whichever of its episodes it changes (ReleaseOwnHold has
// a release that leaves part of a series held).
const holdChanges = `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = ANY($1) AND retirehold <> $2)`

// SetHoldOfNobody is SetHold on a catalog without migration 082, whose holds
// name nobody: an admin's.
func (s *Store) SetHoldOfNobody(ctx context.Context, id string, hold bool) (found bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE `+heldWith+`
			ORDER BY id FOR NO KEY UPDATE`, id)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		found = len(ids) > 0
		var changes bool
		if err := tx.QueryRow(ctx, holdChanges, ids, hold).Scan(&changes); err != nil || !changes {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET retirehold = $2 WHERE id = ANY($1)`, ids, hold); err != nil {
			return err
		}
		return tellHold(ctx, tx, hold, "", id)
	})
	return found, err
}

// ErrNotItsHold refuses an automation the release of a hold it did not set.
var ErrNotItsHold = errors.New("the hold was not set by this automation")

// ErrNoItem is the answer for a title there is not.
var ErrNoItem = errors.New("no such item")

// ReleaseOwnHold releases the holds of the title id, a series' episodes' too,
// that the automation set, and no other. It is refused where the title's own
// hold is somebody else's, where the series of an episode is held by somebody
// else, whose hold covers the episode, and where nothing of it is the
// automation's while something is held. Where nothing is held it does
// nothing.
//
// Where nothing of the title stays held, one fact names the title. Where
// somebody else holds an episode of it still, one fact for the series would say
// too much: each episode let go has its own, and none names the series.
func (s *Store) ReleaseOwnHold(ctx context.Context, id, automation string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		covered, err := lockSeries(ctx, tx, id, automation)
		if err != nil {
			return err
		}
		if covered {
			return ErrNotItsHold
		}
		var others bool
		rows, err := tx.Query(ctx, `SELECT id, retirehold, COALESCE(retireholdautomation = $2, false)
			FROM com_nalet_katalog_items WHERE `+heldWith+` ORDER BY id FOR NO KEY UPDATE`, id, automation)
		if err != nil {
			return err
		}
		var (
			found bool
			own   []string
		)
		for rows.Next() {
			var (
				item       string
				held, mine bool
			)
			if err := rows.Scan(&item, &held, &mine); err != nil {
				rows.Close()
				return err
			}
			found = true
			switch {
			case held && mine:
				own = append(own, item)
			case held:
				others = others || item != id
				if item == id {
					rows.Close()
					return ErrNotItsHold
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		switch {
		case !found:
			return ErrNoItem
		case len(own) == 0 && others:
			return ErrNotItsHold
		}
		_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET retirehold = false WHERE id = ANY($1)`, own)
		if err != nil || len(own) == 0 {
			return err
		}
		told := []string{id}
		if others {
			told = slices.DeleteFunc(slices.Clone(own), func(item string) bool { return item == id })
		}
		return tellHold(ctx, tx, false, automation, told...)
	})
}
