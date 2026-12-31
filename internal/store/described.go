package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// A movie or a series an admin describes by hand (migration 093, change K.C8).
// Enrichment leaves it: no search, no id of a file and no hand-over gives it a
// match, and it has none. A match by hand ends it, in the database, whoever
// writes the id (katalog_match_id). Whoever reads whether a title is described
// and then writes by it holds the title's row.

func describedReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT count(*) = 1 FROM pg_attribute
		WHERE attrelid = to_regclass($1::text) AND attname = 'described' AND NOT attisdropped`, matchesTable).Scan(&ok)
	return ok, err
}

// EnsureDescribed applies db/migrations/093_described_by_hand.sql when it is
// missing, once 092 is there, giving way to who reads and writes the matches
// (applyLockedInTurns).
func (s *Store) EnsureDescribed(ctx context.Context) error {
	if ok, err := describedReady(ctx, s.pool); err != nil || ok {
		return err
	}
	if ok, err := matchWholeReady(ctx, s.pool); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 092 comes first, and is missing")
	}
	return s.applyLockedInTurns(ctx, describedReady, migrations.DescribedByHand)
}

// describedKnown reports whether migration 093 is in place.
func (s *Store) describedKnown(ctx context.Context) (bool, error) {
	if s.described.Load() {
		return true, nil
	}
	ok, err := describedReady(ctx, s.pool)
	if ok {
		s.described.Store(true)
	}
	return ok, err
}

// DescribedByHand reports, through q, whether an admin describes the title by
// hand; without migration 093 nobody does.
func DescribedByHand(ctx context.Context, q Querier, itemID string) (is bool, err error) {
	if ok, err := describedReady(ctx, q); err != nil || !ok {
		return false, err
	}
	err = q.QueryRow(ctx, `SELECT described IS NOT NULL FROM `+matchesTable+` WHERE item_id = $1`, itemID).Scan(&is)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return is, err
}

// SetDescribed notes in tx, which holds the title's row, that an admin describes
// it by hand, or no more. It takes the row of the title's match. The time is later
// than each answer's to that match, an episode's too, whatever the clock says: it
// is an answer to those who say that the title is the wrong one (wrongcounts.go).
func SetDescribed(ctx context.Context, tx pgx.Tx, itemID string, on bool) error {
	if !on {
		_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` SET described = NULL WHERE item_id = $1 AND described IS NOT NULL`, itemID)
		return err
	}
	at := `now()`
	if ok, err := matchAnswersReady(ctx, tx); err != nil {
		return err
	} else if ok {
		at = `GREATEST(now(), (SELECT max(a.answeredat) + interval '1 microsecond' FROM ` + matchAnswersTable + ` a WHERE a.item_id IN (
			SELECT $1::varchar UNION ALL SELECT i.id FROM com_nalet_katalog_items i WHERE i.parent_id = $1::varchar
			UNION ALL SELECT i.id FROM com_nalet_katalog_items p JOIN com_nalet_katalog_items i ON i.parent_id = p.id WHERE p.parent_id = $1::varchar)))`
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+matchesTable+` AS m (item_id, described) VALUES ($1::varchar, `+at+`)
		ON CONFLICT (item_id) DO UPDATE SET described = COALESCE(m.described, excluded.described)`, itemID)
	return err
}

// TitlesWithTmdbIDs are, through q, the titles of the type matched to each of the
// TMDB ids, but for the title except.
func TitlesWithTmdbIDs(ctx context.Context, q Querier, typ, except string, tmdbIDs []string) (map[string][]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT btrim(x.externalid), i.id FROM com_nalet_katalog_itemexternalids x
		JOIN com_nalet_katalog_items i ON i.id = x.item_id
		WHERE x.source = 'tmdb' AND btrim(x.externalid) = ANY($1) AND lower(btrim(i.type)) = $2 AND i.id <> $3
			AND COALESCE(to_jsonb(x)->>'setby', '') <> '`+ByDetailsUnknown+`'
		ORDER BY 1, 2`, tmdbIDs, typ, except)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var tmdbID, id string
	_, err = pgx.ForEachRow(rows, []any{&tmdbID, &id}, func() error {
		out[tmdbID] = append(out[tmdbID], id)
		return nil
	})
	return out, err
}

// describedSQL is, in SQL, whether the title of the expression id is described by
// hand; without migration 093 (known) none is.
func describedSQL(id string, known bool) string {
	if !known {
		return "false"
	}
	return `EXISTS (SELECT 1 FROM ` + matchesTable + ` hm WHERE hm.item_id = ` + id + ` AND hm.described IS NOT NULL)`
}
