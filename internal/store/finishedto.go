package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The finished titles a storage passes on by itself (change L.C31 of the
// specification), as the catalog knows them: the storage's field, which titles are
// still to go, and which one is next. Nothing here says that a title is finished:
// that is library.Finished alone, asked before each is ordered (internal/moves).

// Whose order a move is; they go in this order.
const (
	ByAdmin = "admin"
	ByFlow  = "flow"
	ByField = "field" // finishedto of the storage the title lies on
)

// ToGo is the state the titles still to go are listed with: no move has it.
const ToGo = "to_go"

// EnsureFinishedTo applies db/migrations/087_finished_to.sql when one of its columns is
// missing. Without it no title moves.
func (s *Store) EnsureFinishedTo(ctx context.Context) error {
	return s.applyLocked(ctx, finishedToReady, migrations.FinishedTo)
}

func finishedToReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT count(*) = 2 FROM pg_attribute WHERE NOT attisdropped AND
		(attrelid = to_regclass('`+storagesTable+`') AND attname = 'finishedto' OR attrelid = to_regclass('`+movesTable+`') AND attname = 'orderedby')`).Scan(&ok)
	return ok, err
}

// namedNoMore has whoever names the storage of the name as the one its finished titles
// go to keep them, in tx.
func namedNoMore(ctx context.Context, tx pgx.Tx, name string) error {
	if ok, err := finishedToReady(ctx, tx); err != nil || !ok {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE `+storagesTable+` SET finishedto = $2 WHERE finishedto = $1`, name, storage.Stay)
	return err
}

// finishedTo has the finished titles of the storage of the name go to the one named to,
// in tx, which alone changes the storages: ErrNoStorage where one of the two is none,
// and a storage.Refused where to passes its own on, or another passes its own on to this
// one. What the field had ordered before ends with the change, whatever runs of it
// before its switch; of the same value given again only what stayed, which is tried anew.
// Where to is a storage, so does every move that waits to go to this one, whoever ordered
// it: its title would go on from here. One that runs is finished.
func finishedTo(ctx context.Context, tx pgx.Tx, name, to string) error {
	if ok, err := finishedToReady(ctx, tx); err != nil {
		return err
	} else if !ok {
		return ErrNoStorages
	}
	// The lock of the moves before any row: as who orders them takes it (changeMoves).
	for _, sql := range []string{`SET LOCAL lock_timeout = '5s'`, movesLock} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	all, err := storagesIn(ctx, tx)
	if err != nil {
		return err
	}
	var this, that StorageRow
	for _, r := range all {
		if r.Name == name {
			this = r
		} else if r.Name == to {
			that = r
		}
	}
	if this.ID == "" || to != storage.Stay && that.ID == "" {
		return ErrNoStorage
	}
	if that.ID != "" {
		if that.FinishedTo != storage.Stay {
			return storage.RefusePassesOn(that.Name, that.FinishedTo)
		}
		for _, r := range all {
			if r.FinishedTo == name {
				return storage.RefusePassesOn(r.Name, name)
			}
		}
	}
	ends := `orderedby = '` + ByField + `'`
	if that.ID != "" {
		ends = `(` + ends + ` OR state = '` + MoveStays + `')`
	}
	if this.FinishedTo == to {
		ends += ` AND state = '` + MoveStays + `'`
	}
	ends = `"from" = $1 AND ` + ends
	if that.ID != "" {
		ends = `(` + ends + ` OR "to" = $1 AND state = '` + MoveWaiting + `')`
	}
	if _, err := movesOver(ctx, tx, ends, this.ID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE `+storagesTable+` SET finishedto = $2 WHERE id = $1`, this.ID, to)
	return err
}

// passesOn refuses, in tx, an order to the storage to while that passes its finished
// titles on. One of the field's own has to be of a storage that passes its titles on to
// it still.
func passesOn(ctx context.Context, tx pgx.Tx, to, origin string, orders []MoveOrder) error {
	all, err := storagesIn(ctx, tx)
	if err != nil {
		return err
	}
	name := ""
	for _, r := range all {
		if r.ID == to {
			if name = r.Name; r.FinishedTo != storage.Stay {
				return storage.RefusePassesOn(r.Name, r.FinishedTo)
			}
		}
	}
	if origin != ByField {
		return nil
	}
	for _, o := range orders {
		for _, r := range all {
			if r.ID == o.From && r.FinishedTo != name {
				return ErrNoStorage
			}
		}
	}
	return nil
}

// ---- which titles ----

// These are read over all titles of a storage: the forms are those of which the database
// knows how many rows they leave, and joins them by hashes.
const (
	// wholeOf are the whole versions v, and wholeAt when one was finished.
	wholeOf = `v.state IN ('complete', 'taken') AND v.dir IS NOT NULL`
	wholeAt = `COALESCE(v.completedat, v.createdat)`

	// passing are the titles i that lie on the storages $1, "" for the first one: movies,
	// series and episodes, each with its move m that is not carried out. An episode
	// another's file covers has that one's.
	passing   = withMoves + lying
	withMoves = ` FROM com_nalet_katalog_items i
		LEFT JOIN ` + movesTable + ` m ON m.item_id = COALESCE(i.coveredby, i.id) AND m.` + notSwitched
	lying = ` WHERE (i.storage_id = ANY($1::text[]) OR i.storage_id IS NULL AND '' = ANY($1::text[]))
			AND CASE lower(btrim(i.type)) WHEN 'movie' THEN true WHEN 'series' THEN true WHEN 'episode' THEN true ELSE false END`

	// tried is that such a title stays, and has got no new version since: it is not tried
	// again by itself. The titles to go are those of which it is not true.
	tried = `CASE WHEN m.state = '` + MoveStays + `' THEN COALESCE((SELECT max(` + wholeAt + `) FROM com_nalet_katalog_itemversions v
		WHERE v.item_id = m.item_id AND ` + wholeOf + `) <= m.since, true) ELSE false END`

	// noStep is that no step of the title of the id s.id is under way, or to be.
	noStep = `(SELECT count(*) = 0 FROM com_nalet_katalog_itemprocessingsteps o WHERE o.item_id = s.id AND o.step <> 'retire'
		AND (o.status IN ('pending', 'in_progress') OR o.status = 'failed' AND o.nextretryat IS NOT NULL))`
)

// overTitles has read ask over all titles of a storage, without JIT: what is asked of each
// title makes such a query a costly one to the planner, and compiling it takes far longer
// than running it (noJIT).
func (s *Store) overTitles(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := noJIT(ctx, tx); err != nil {
			return err
		}
		return read(tx)
	})
}

// Passing is how many titles of a storage are still to go, and how many stay.
type Passing struct{ ToGo, Stay int32 }

// PassingOn is how many titles lie on each of the storages ids, "" for the first one, by
// whether they are still to go from it.
func (s *Store) PassingOn(ctx context.Context, ids []string) (map[string]Passing, error) {
	out := map[string]Passing{}
	err := s.overTitles(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT COALESCE(i.storage_id, ''), count(*) FILTER (WHERE NOT `+tried+`)::int, count(*) FILTER (WHERE `+tried+`)::int`+
			passing+` GROUP BY 1`, ids)
		if err != nil {
			return err
		}
		var id string
		var p Passing
		_, err = pgx.ForEachRow(rows, []any{&id, &p.ToGo, &p.Stay}, func() error {
			out[id] = p
			return nil
		})
		return err
	})
	return out, err
}

// noVersionFor is how long a title without a whole version is left alone: its file may
// be on its way.
const noVersionFor = 24 * time.Hour

// NextToGo are the first n titles that may go from the storage id, "" for the first one,
// the one that is finished longest first: with a whole version, no move, and no step
// under way. Where there is none, a series none of whose episodes there is to go, and a
// title that has had no version for a day. But are left out. Whether one is finished is
// still to be asked.
func (s *Store) NextToGo(ctx context.Context, id string, but []string, n int) (out []string, err error) {
	err = s.overTitles(ctx, func(tx pgx.Tx) error {
		out, err = nextToGo(ctx, tx, id, but, n)
		return err
	})
	return out, err
}

func nextToGo(ctx context.Context, tx pgx.Tx, id string, but []string, n int) ([]string, error) {
	// But, the steps, and whether a version is the title's last, are looked at in this
	// order until n are found, not for every title there.
	rows, err := tx.Query(ctx, `SELECT s.id FROM (SELECT i.id, v.id AS version, `+wholeAt+` AS at`+withMoves+`
			JOIN com_nalet_katalog_itemversions v ON v.item_id = i.id AND `+wholeOf+lying+`
			AND lower(btrim(i.type)) <> 'series' AND i.coveredby IS NULL
			AND CASE WHEN m.id IS NULL THEN true WHEN m.state = '`+MoveStays+`' THEN NOT `+tried+` ELSE false END
			ORDER BY 3, 1 OFFSET 0) s
		WHERE s.id NOT IN (SELECT unnest($2::text[]))
			AND (SELECT count(*) = 0 FROM com_nalet_katalog_itemversions v WHERE v.item_id = s.id AND `+wholeOf+` AND (`+wholeAt+`, v.id) > (s.at, s.version))
			AND `+noStep+` ORDER BY s.at, s.id LIMIT $3`, []string{id}, notNil(but), n)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(out) > 0 {
		return out, err
	}
	rows, err = tx.Query(ctx, `WITH waited AS MATERIALIZED (SELECT DISTINCT COALESCE(p.parent_id, e.parent_id) AS id
			FROM (SELECT i.parent_id`+passing+` AND lower(btrim(i.type)) = 'episode' AND i.parent_id IS NOT NULL AND NOT `+tried+` OFFSET 0) e
			LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id AND lower(btrim(p.type)) = 'season')
		SELECT s.id FROM (SELECT i.id`+passing+` AND i.coveredby IS NULL AND i.id NOT IN (SELECT unnest($2::text[])) AND m.id IS NULL
			AND CASE WHEN lower(btrim(i.type)) = 'series' THEN i.id NOT IN (SELECT id FROM waited WHERE id IS NOT NULL)
				ELSE i.createdat < now() - $4::interval
					AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v WHERE v.item_id = i.id AND `+wholeOf+`) END
			ORDER BY 1 OFFSET 0) s
		WHERE `+noStep+` ORDER BY s.id LIMIT $3`, []string{id}, notNil(but), n, noVersionFor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GoingPrint tells the catalog apart from that of a moment ago for the titles to go: it
// is another once anything that makes a title finished, or unfinished, was written, or
// one that stayed is to be tried again. It reads the counters the database keeps of each
// table, and none of the tables but that of the moves.
func (s *Store) GoingPrint(ctx context.Context) (print string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT string_agg(concat_ws(' ', relid, n_tup_ins, n_tup_upd, n_tup_del), ',' ORDER BY relid)
			FROM pg_stat_user_tables WHERE schemaname = current_schema() AND relname = ANY($1)), '') || ' ' ||
		(SELECT count(*) FROM `+movesTable+` WHERE state = '`+MoveStays+`')`,
		[]string{"com_nalet_katalog_itemversions", "com_nalet_katalog_itemprocessingsteps", SourcesTable, extrasTable,
			"com_nalet_katalog_pictureareas", "com_nalet_katalog_chapterreads", "com_nalet_katalog_reencodequeue"}).Scan(&print)
	return print, err
}

// TitlesToGo is a page of the titles that are still to go from the storages ids, "" for
// the first one, as moves that are not ordered: those PassingOn counts, the one finished
// longest first. ItemID says which, From is the storage's id, "" for the first one, and
// Since when its version was finished, or the title made where it has none.
func (s *Store) TitlesToGo(ctx context.Context, ids []string, f MoveFilter) (out []StorageMove, total int32, next *string, err error) {
	err = s.overTitles(ctx, func(tx pgx.Tx) error {
		out, total, next, err = titlesToGo(ctx, tx, ids, f)
		return err
	})
	return out, total, next, err
}

func titlesToGo(ctx context.Context, tx pgx.Tx, ids []string, f MoveFilter) (out []StorageMove, total int32, next *string, err error) {
	after, err := readCursor(f.After, ToGo)
	if err != nil {
		return nil, 0, nil, err
	}
	where := ` AND NOT ` + tried + ` AND ($2::text[] IS NULL OR i.id = ANY($2))`
	args := []any{ids, f.Items}
	if err := tx.QueryRow(ctx, `SELECT count(*)::int`+passing+where, args...).Scan(&total); err != nil {
		return nil, 0, nil, err
	}
	where = withMoves + ` LEFT JOIN (SELECT v.item_id, max(` + wholeAt + `) AS at FROM com_nalet_katalog_itemversions v
		WHERE ` + wholeOf + ` GROUP BY 1) v ON v.item_id = COALESCE(i.coveredby, i.id)` + lying + where
	size := pageSize(f.First)
	args = append(args, size+1)
	// A title without a version comes after all that have one.
	const at = `COALESCE(v.at, '9999-12-31Z')`
	if after != nil {
		when, err := time.Parse(time.RFC3339Nano, after.Text)
		if err != nil {
			return nil, 0, nil, ErrBadCursor
		}
		where += ` AND (` + at + `, i.id) > ($4, $5)`
		args = append(args, when, after.ID)
	}
	rows, err := tx.Query(ctx, `SELECT i.id, i.title, COALESCE(i.storage_id, ''), `+at+`, COALESCE(v.at, i.createdat, now())`+where+
		` ORDER BY 4, 1 LIMIT $3`, args...)
	if err != nil {
		return nil, 0, nil, err
	}
	var last time.Time
	defer rows.Close()
	for rows.Next() {
		m := StorageMove{State: ToGo, By: ByField}
		var when time.Time
		if err := rows.Scan(&m.ItemID, &m.Title, &m.From, &when, &m.Since); err != nil {
			return nil, 0, nil, err
		}
		if len(out) == int(size) {
			c := pageCursor{Order: ToGo, Text: last.UTC().Format(time.RFC3339Nano), ID: out[size-1].ID}.String()
			next = &c
			break
		}
		m.ID, last = m.ItemID, when
		out = append(out, m)
	}
	return out, total, next, rows.Err()
}

// TitlesBytes is how many titles lie on the storage id, "" for the first one, and how
// much the catalog has on record of them: their originals, their packages, their extras.
func (s *Store) TitlesBytes(ctx context.Context, id string) (n int32, bytes int64, err error) {
	sources, _, err := s.originalsReady(ctx)
	if err != nil {
		return 0, 0, err
	}
	err = s.overTitles(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*)::int, COALESCE(sum(CASE WHEN %s THEN COALESCE(%s, 0) + COALESCE(%s, 0) ELSE 0 END
				+ COALESCE(x.bytes, 0)), 0)::bigint
			FROM com_nalet_katalog_items i LEFT JOIN (SELECT item_id, sum(COALESCE(sourcesize, 0) + COALESCE(packagesizebytes, 0)) AS bytes
				FROM %s WHERE removedat IS NULL GROUP BY 1) x ON x.item_id = i.id
			WHERE COALESCE(i.storage_id, '') = $1 AND lower(btrim(i.type)) IN ('movie', 'series', 'episode')`,
			mayHaveFile("i"), originalBytesOf("i.id", sources), packageBytesOf("i.id"), extrasTable), id).Scan(&n, &bytes)
	})
	return n, bytes, err
}
