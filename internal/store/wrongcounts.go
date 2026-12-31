package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// How many people say that a title is another one than its match (migration 095,
// change K.C52). chino-api keeps who said it and tells the number alone, whole
// each time. A number is of one match and its last answer (MatchSaid): it says
// nothing once either is another, and nobody puts it to 0. chino-api tells each
// once an hour; one not told for a day says nothing either (wrongCountKept).

const wrongCountsTable = "com_nalet_katalog_wrongcounts"

const (
	// WrongCountMost is the highest number that is taken, WrongSeqMost the highest
	// order of one.
	WrongCountMost = 1_000_000
	WrongSeqMost   = 1 << 53

	// wrongCountKept is, in SQL, how long a number counts after it was told.
	wrongCountKept = `interval '1 day'`
)

func wrongCountsReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND to_regprocedure('katalog_match_said(text)') IS NOT NULL`,
		wrongCountsTable).Scan(&ok)
	return ok, err
}

// WrongCountsReady reports whether migration 095 is in place, remembered once it
// is.
func (s *Store) WrongCountsReady(ctx context.Context) (bool, error) {
	if s.wrongCounts.Load() {
		return true, nil
	}
	ok, err := wrongCountsReady(ctx, s.pool)
	if ok {
		s.wrongCounts.Store(true)
	}
	return ok, err
}

// EnsureWrongCounts applies db/migrations/095_wrong_counts.sql when it is
// missing, once 094 is there, giving way to who reads and writes the titles
// (applyLockedInTurns).
func (s *Store) EnsureWrongCounts(ctx context.Context) error {
	if ok, err := wrongCountsReady(ctx, s.pool); err != nil || ok {
		return err
	}
	if ok, err := matchAnswersReady(ctx, s.pool); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 094 comes first, and is missing")
	}
	return s.applyLockedInTurns(ctx, wrongCountsReady, migrations.WrongCounts)
}

// MatchSaid is which match a title has, and when an admin last said something of
// it, nil for never (katalog_match_said). Owner is whose match it is: the title,
// an episode's series, "" for an episode of none.
type MatchSaid struct {
	Owner    string
	Revision int32
	At       *time.Time
}

func (m MatchSaid) same(o MatchSaid) bool {
	return m.Owner == o.Owner && m.Revision == o.Revision && (m.At == nil) == (o.At == nil) && (m.At == nil || m.At.Equal(*o.At))
}

// WrongCount is the number of people who say that a title is the wrong one, of
// the match Said. Seq is the teller's own order.
type WrongCount struct {
	Count int32
	Seq   int64
	Said  MatchSaid
}

// WrongSaidOfAnother refuses a number told of another match, or of before its
// last answer: Now is what the title has.
type WrongSaidOfAnother struct{ Now MatchSaid }

func (e *WrongSaidOfAnother) Error() string {
	return "the title has another match, or another answer to it, than the number is of"
}

// WrongCountOlder refuses a number that is older than the one the title has, or
// another one of the same Seq: Seq is that one's.
type WrongCountOlder struct{ Seq int64 }

func (e *WrongCountOlder) Error() string { return "the title has a later number" }

// SetWrongCount keeps n for the title, a movie, a series or an episode: whole, so
// that one told twice counts once, and for a day from the last time. Once the one
// the title has was not told for a day, any other takes its place. Refused with
// nothing changed: a MatchRefused NOT_FOUND for any other id, WrongSaidOfAnother
// and WrongCountOlder; ErrBusy where others held the title.
func (s *Store) SetWrongCount(ctx context.Context, itemID string, n WrongCount) error {
	if ok, err := s.WrongCountsReady(ctx); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 095 (how many say a title is wrong) is not applied")
	}
	err := Again(func() error {
		return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			return setWrongCount(ctx, tx, itemID, n)
		})
	})
	if err != nil && HeldUp(err) && !errors.Is(err, ErrBusy) {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return err
}

func setWrongCount(ctx context.Context, tx pgx.Tx, itemID string, n WrongCount) error {
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '3s'`); err != nil {
		return err
	}
	// The title stays, and so does its match with the answer to it: whoever
	// changes either holds the match's row (HoldMatch, and the trigger that counts
	// the matches). The title first, as everywhere.
	var kind string
	err := tx.QueryRow(ctx, `SELECT lower(btrim(type)) FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE`, itemID).Scan(&kind)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if kind != "movie" && kind != "series" && kind != "episode" {
		return matchRefused(http.StatusNotFound, "NOT_FOUND", "there is no movie, series or episode %s", itemID)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM `+matchesTable+` WHERE item_id = (SELECT CASE WHEN lower(btrim(i.type)) <> 'episode' THEN i.id
			WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END
		FROM com_nalet_katalog_items i LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id WHERE i.id = $1) FOR SHARE`, itemID); err != nil {
		return err
	}
	var now MatchSaid
	if err := tx.QueryRow(ctx, `SELECT owner, revision, at FROM katalog_match_said($1)`, itemID).Scan(&now.Owner, &now.Revision, &now.At); err != nil {
		return err
	}
	if !now.same(n.Said) {
		return &WrongSaidOfAnother{Now: now}
	}
	// The row's own lock lets one teller after the other compare.
	tag, err := tx.Exec(ctx, `INSERT INTO `+wrongCountsTable+` AS w (item_id, count, seq, owner, revision, answeredat) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (item_id) DO UPDATE SET count = excluded.count, seq = excluded.seq, owner = excluded.owner,
			revision = excluded.revision, answeredat = excluded.answeredat, toldat = excluded.toldat
		WHERE w.seq < excluded.seq OR w.toldat <= now() - `+wrongCountKept+`
			OR (w.seq, w.count, w.owner, w.revision) = (excluded.seq, excluded.count, excluded.owner, excluded.revision)
			AND w.answeredat IS NOT DISTINCT FROM excluded.answeredat`, itemID, n.Count, n.Seq, n.Said.Owner, n.Said.Revision, n.Said.At)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	var has int64
	if err := tx.QueryRow(ctx, `SELECT seq FROM `+wrongCountsTable+` WHERE item_id = $1`, itemID).Scan(&has); err != nil {
		return err
	}
	return &WrongCountOlder{Seq: has}
}

// viewersSQL is, in SQL, the entry v of a WITH clause: the titles people say are
// the wrong ones, each with how many, of the match it has now and told within the
// day. Of the titles $1 alone when asked for some.
func viewersSQL(some bool) string {
	of := ""
	if some {
		of = ` AND w.item_id = ANY($1::text[])`
	}
	return `v AS (SELECT w.item_id, w.count AS viewers FROM ` + wrongCountsTable + ` w CROSS JOIN LATERAL katalog_match_said(w.item_id) n
		WHERE w.count > 0 AND w.toldat > now() - ` + wrongCountKept + of + ` AND n.owner = w.owner AND n.revision = w.revision AND n.at IS NOT DISTINCT FROM w.answeredat)`
}

// viewersOf is how many people say of each of the titles, through q, that it is
// the wrong one; a title nobody says it of is not in it. None without migration
// 095.
func (s *Store) viewersOf(ctx context.Context, q Querier, itemIDs []string) (map[string]int32, error) {
	if !s.wrongCounts.Load() {
		if ok, err := wrongCountsReady(ctx, q); err != nil || !ok {
			return nil, err
		}
	}
	rows, err := q.Query(ctx, `WITH `+viewersSQL(true)+` SELECT item_id, viewers FROM v`, itemIDs)
	if err != nil {
		return nil, err
	}
	out := map[string]int32{}
	var id string
	var n int32
	_, err = pgx.ForEachRow(rows, []any{&id, &n}, func() error {
		out[id] = n
		return nil
	})
	return out, err
}
