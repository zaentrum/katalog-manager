package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The titles that move to another storage (change L.C27 of the specification),
// as the catalog keeps them: a row for each move, from its order until the old
// folder is gone. What is done with the files is internal/moves'.

const (
	movesTable = "com_nalet_katalog_storagemoves"
	// movesLock is taken by whoever orders or ends moves, so that two orders of
	// one series don't wait for each other's rows.
	movesLock = `SELECT pg_advisory_xact_lock(hashtext('katalog-moves/' || current_schema()))`
)

// The states of a move.
const (
	MoveWaiting  = "waiting"
	MoveCopying  = "copying"
	MoveChecking = "checking"
	MoveMoved    = "moved" // the title lies on its new storage, its old folder is there still
	MoveStays    = "stays"
	// MoveOver is a move that was ended before its title got its new storage, and
	// whose copy may lie at the title's place there. Nobody is shown it.
	MoveOver = "over"
)

// notSwitched is true of a move that is ordered and not carried out.
const notSwitched = `state NOT IN ('` + MoveMoved + `', '` + MoveOver + `')`

// What a waiting move waits for, and why a title stays.
const (
	MoveForWork       = "work"
	MoveForOriginal   = "original"
	MoveForRoom       = storage.WaitsNoRoom
	MoveForStorage    = storage.WaitsAway
	MoveForNotMounted = "not-mounted" // the storage it goes to, for a service
	MoveForHours      = "hours"
	MoveForTurn       = "turn"
	MoveForRetry      = "retry" // another try, after something that was not foreseen

	StaysDamaged  = "damaged" // a file's hash is not the one on record, or a check of one failed
	StaysFileGone = "file-gone"
	StaysNotAFile = "not-a-file" // a link, or whatever is no file and no folder
	StaysFailed   = "failed"     // no try came to its end
	StaysEnded    = "ended"      // somebody ended the move its storage's finishedto had ordered
)

// StorageMove is a move. From and To are the storages' ids, FromName and ToName
// their names, "" for one that is no storage any more. Title is nil for a title
// that was removed. File is which file the title stays for, by its path in the
// title's folder, "" for none.
type StorageMove struct {
	ID, ItemID              string
	From, To                string
	FromName, ToName        string
	Title                   *string
	State, Reason, AskedBy  string
	By                      string // whose order it is: ByAdmin, ByFlow, ByField
	File                    string
	Bytes, Copied, ReadBack int64
	Since, CreatedAt        time.Time
	SwitchedAt              *time.Time
	Folders                 []string
}

// EnsureStorageMoves applies db/migrations/085_storage_moves.sql when its table
// is missing. Without it no title moves.
func (s *Store) EnsureStorageMoves(ctx context.Context) error {
	return s.applyLocked(ctx, storageMovesReady, migrations.StorageMoves)
}

func storageMovesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('`+movesTable+`') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// StorageMovesReady reports whether migrations 085 and 087 are in place.
func (s *Store) StorageMovesReady(ctx context.Context) (bool, error) {
	if s.moves.Load() {
		return true, nil
	}
	ok, err := finishedToReady(ctx, s.pool)
	if ok {
		s.moves.Store(true)
	}
	return ok, err
}

const moveRead = `SELECT m.id, m.item_id, m."from", m."to", COALESCE(f.name, ''), COALESCE(t.name, ''), i.title, m.state,
		COALESCE(m.reason, ''), COALESCE(m.file, ''), COALESCE(m.askedby, ''), m.bytes, m.copied, m.readback, m.since, m.createdat, m.switchedat, m.folders, m.orderedby
	FROM ` + movesTable + ` m LEFT JOIN ` + storagesTable + ` f ON f.id = m."from" LEFT JOIN ` + storagesTable + ` t ON t.id = m."to"
	LEFT JOIN com_nalet_katalog_items i ON i.id = m.item_id `

func readMoves(rows pgx.Rows, err error) ([]StorageMove, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m StorageMove, err error) {
		err = row.Scan(&m.ID, &m.ItemID, &m.From, &m.To, &m.FromName, &m.ToName, &m.Title, &m.State, &m.Reason, &m.File, &m.AskedBy,
			&m.Bytes, &m.Copied, &m.ReadBack, &m.Since, &m.CreatedAt, &m.SwitchedAt, &m.Folders, &m.By)
		return m, err
	})
}

// MoveOrder is a title that is to go to another storage: From where it lies,
// Bytes what is on record of its size.
type MoveOrder struct {
	ItemID, From string
	Bytes        int64
	Folders      []string
}

// OrderMoves orders the titles to the storage to, in their order, and answers
// their moves. A title on its way there keeps the move it has, and one that
// stays, or waits for another try, is tried anew; an order to another storage
// ends. ErrBusy where others held the moves for too long, and ErrNoStorage where the
// storage is none any more: its row is held, so that whoever takes it out at the same
// moment (RemoveStorage) comes before the order, or finds it. A storage that passes its
// finished titles on is refused (storage.RefusePassesOn).
//
// It is an admin's order, OrderMovesAs one of origin's: ByFlow, or ByField, which leaves
// a title alone that has a move of anybody's, but for one that stayed and got a new
// version since, and which is ErrNoStorage where the field says otherwise by now. A move
// keeps whoever ordered it first until one that goes before orders it, or, where it
// stayed, anybody.
func (s *Store) OrderMoves(ctx context.Context, to string, orders []MoveOrder, by string) ([]StorageMove, error) {
	return s.OrderMovesAs(ctx, ByAdmin, to, orders, by)
}

// inTurn is the turn of a move by whose order it is, its name in SQL being given.
func inTurn(by string) string {
	return `array_position(ARRAY['` + ByAdmin + `', '` + ByFlow + `', '` + ByField + `'], ` + by + `::text)`
}

// OrderMovesAs is OrderMoves of origin's.
func (s *Store) OrderMovesAs(ctx context.Context, origin, to string, orders []MoveOrder, by string) ([]StorageMove, error) {
	var ids []string
	err := s.changeMoves(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `SELECT 1 FROM `+storagesTable+` WHERE id = $1 FOR KEY SHARE`, to)
		if err != nil {
			return err
		} else if tag.RowsAffected() == 0 {
			return ErrNoStorage
		}
		if err := passesOn(ctx, tx, to, origin, orders); err != nil {
			return err
		}
		ids = ids[:0]
		for n, o := range orders {
			var id string
			if origin == ByField {
				var has bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+movesTable+` m WHERE m.item_id = $1 AND m.`+notSwitched+`
					AND NOT (m.state = 'stays' AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v WHERE v.item_id = m.item_id
						AND v.state IN ('complete', 'taken') AND COALESCE(v.completedat, v.createdat) > m.since)))`, o.ItemID).Scan(&has); err != nil {
					return err
				} else if has {
					continue
				}
			}
			const anew = `(state = 'stays' OR state = 'waiting' AND COALESCE(reason, '') = '` + MoveForRetry + `')`
			before := `(state = 'stays' OR ` + inTurn("$4") + ` < ` + inTurn("orderedby") + `)`
			err := tx.QueryRow(ctx, `UPDATE `+movesTable+` SET
					orderedby = CASE WHEN `+before+` THEN $4 ELSE orderedby END,
					askedby = CASE WHEN `+before+` THEN NULLIF($5::text, '') ELSE askedby END,
					state = CASE WHEN `+anew+` THEN 'waiting' ELSE state END,
					reason = CASE WHEN `+anew+` THEN $3 ELSE reason END, file = NULL,
					since = CASE WHEN `+anew+` THEN now() ELSE since END
				WHERE item_id = $1 AND "to" = $2 AND `+notSwitched+` RETURNING id`, o.ItemID, to, MoveForTurn, origin, by).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				if _, err := movesOver(ctx, tx, `item_id = $1`, o.ItemID); err != nil {
					return err
				}
				err = tx.QueryRow(ctx, `INSERT INTO `+movesTable+` (id, item_id, "from", "to", state, reason, askedby, bytes, folders, createdat, orderedby)
					VALUES (gen_random_uuid()::varchar, $1, $2, $3, 'waiting', $4, NULLIF($5, ''), $6, COALESCE($7::text[], '{}'),
						now() + make_interval(secs => $8::float8 / 1000000), $9) RETURNING id`,
					o.ItemID, o.From, to, MoveForTurn, by, o.Bytes, o.Folders, n, origin).Scan(&id)
			}
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return readMoves(s.pool.Query(ctx, moveRead+`WHERE m.id = ANY($1) ORDER BY array_position($1, m.id::text)`, ids))
}

// changeMoves runs do in a transaction that alone orders or ends moves.
func (s *Store) changeMoves(ctx context.Context, do func(tx pgx.Tx) error) error {
	if ok, err := s.StorageMovesReady(ctx); err != nil {
		return err
	} else if !ok {
		return ErrNoStorages
	}
	err := Again(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, movesLock); err != nil {
				return err
			}
			return do(tx)
		})
	})
	if lockNotAvailable(err) {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return err
}

// EndMoves ends the moves of the items that were not switched yet, and answers
// how many there were. Their copies go with the mover's next pass. The title of one the
// field had ordered stays from then on, as StaysEnded: else it would be found again.
func (s *Store) EndMoves(ctx context.Context, items []string) (n int, err error) {
	const which = `item_id = ANY($1) AND reason IS DISTINCT FROM '` + StaysEnded + `'`
	err = s.changeMoves(ctx, func(tx pgx.Tx) error {
		// Held, so that none is switched before it is ended.
		rows, err := tx.Query(ctx, `SELECT item_id, "from", "to" FROM `+movesTable+` WHERE `+which+` AND orderedby = '`+ByField+`' AND `+notSwitched+` FOR UPDATE`, items)
		if err != nil {
			return err
		}
		own, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (m [3]string, err error) {
			return m, row.Scan(&m[0], &m[1], &m[2])
		})
		if err != nil {
			return err
		}
		if n, err = movesOver(ctx, tx, which, items); err != nil {
			return err
		}
		for _, m := range own {
			if _, err := tx.Exec(ctx, `INSERT INTO `+movesTable+` (id, item_id, "from", "to", state, reason, orderedby)
				VALUES (gen_random_uuid()::varchar, $1, $2, $3, '`+MoveStays+`', '`+StaysEnded+`', '`+ByField+`')`, m[0], m[1], m[2]); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// EndMove ends the move id, as EndMoves does.
func (s *Store) EndMove(ctx context.Context, id string) error {
	return s.changeMoves(ctx, func(tx pgx.Tx) error {
		_, err := movesOver(ctx, tx, `id = $1`, id)
		return err
	})
}

// movesOver ends, in tx, the moves of which where is true and that were not switched
// yet, and answers how many there were: whoever ends one ends it here, and with it
// what is promised to it. The row of one whose copy may lie at the title's new place
// stays, as one that is over, until that place was asked (DropMove); any other goes.
func movesOver(ctx context.Context, tx pgx.Tx, where string, args ...any) (n int, err error) {
	if _, err := tx.Exec(ctx, `DELETE FROM `+placesTable+` WHERE askedfor = '`+movePlace+`' AND item_id IN
		(SELECT item_id FROM `+movesTable+` WHERE `+where+` AND `+notSwitched+`)`, args...); err != nil {
		return 0, err
	}
	for _, sql := range []string{
		`UPDATE ` + movesTable + ` SET state = '` + MoveOver + `', reason = NULL, file = NULL, since = now() WHERE ` + where + ` AND ` + notSwitched + ` AND placed`,
		`DELETE FROM ` + movesTable + ` WHERE ` + where + ` AND ` + notSwitched,
	} {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return 0, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// TitlesFound ends, in tx, what moves the items ids have that their titles, which were
// found on the storage on, have no use for any more: one to that storage, and one that
// stays as its file was gone. One to another storage goes on, from where they are now.
func TitlesFound(ctx context.Context, tx pgx.Tx, ids []string, on string) error {
	if _, err := movesOver(ctx, tx, `item_id = ANY($1) AND ("to" = $2 OR state = '`+MoveStays+`' AND reason = '`+StaysFileGone+`')`, ids, on); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE `+movesTable+` SET "from" = $2 WHERE item_id = ANY($1) AND `+notSwitched+` AND "from" <> $2`, ids, on)
	return err
}

// MoveFilter is which moves a page holds: those of the titles Items, nil for
// every one, those from or to the storage Storage, by its id, and those in the
// state State.
type MoveFilter struct {
	Items          []string
	Storage, State string
	First          int32
	After          string
}

// StorageMoves is a page of the moves of f, the one ordered first first, how
// many there are, and the cursor of the next page, nil on the last. Before
// migration 085 there are none.
func (s *Store) StorageMoves(ctx context.Context, f MoveFilter) (out []StorageMove, total int32, next *string, err error) {
	after, err := readCursor(f.After, "ordered")
	if err != nil {
		return nil, 0, nil, err
	}
	if ok, err := s.StorageMovesReady(ctx); err != nil || !ok {
		return nil, 0, nil, err
	}
	where := `WHERE ($1::text[] IS NULL OR m.item_id = ANY($1)) AND ($2 = '' OR $2 IN (m."from", m."to")) AND ($3 = '' OR m.state = $3)
		AND m.state <> '` + MoveOver + `'`
	args := []any{f.Items, f.Storage, f.State}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM `+movesTable+` m `+where, args...).Scan(&total); err != nil {
		return nil, 0, nil, err
	}
	size := pageSize(f.First)
	if after != nil {
		at, err := time.Parse(time.RFC3339Nano, after.Text)
		if err != nil {
			return nil, 0, nil, ErrBadCursor
		}
		where += ` AND (m.createdat, m.id) > ($5, $6)`
		args = append(args, size+1, at, after.ID)
	} else {
		args = append(args, size+1)
	}
	out, err = readMoves(s.pool.Query(ctx, moveRead+where+` ORDER BY m.createdat, m.id LIMIT $4`, args...))
	if err == nil && len(out) > int(size) {
		out = out[:size]
		last := out[size-1]
		c := pageCursor{Order: "ordered", Text: last.CreatedAt.UTC().Format(time.RFC3339Nano), ID: last.ID}.String()
		next = &c
	}
	return out, total, next, err
}

// OrderedTitle is a title an order is of: the storage it lies on, "" for the first
// one, and the state of its move to a storage, "" where none goes there.
type OrderedTitle struct{ ID, Storage, Move string }

// OrderedTitles are the titles an order of the title id is of: itself, or the
// episode whose file covers it, and of a series its episodes, but those another's
// file covers; each with its move to the storage to. None is a title that is not
// there. It is asked in one statement, however many episodes there are, so that no
// title is switched between where it lies and where its move stands.
func (s *Store) OrderedTitles(ctx context.Context, id, to string) ([]OrderedTitle, error) {
	move := `''`
	if ok, err := s.StorageMovesReady(ctx); err != nil {
		return nil, err
	} else if ok {
		move = `COALESCE((SELECT m.state FROM ` + movesTable + ` m WHERE m.item_id = i.id AND m."to" = $2 AND m.` + notSwitched + `), '')`
	}
	rows, err := s.pool.Query(ctx, `WITH own AS (SELECT i.id, lower(btrim(i.type)) = 'series' AS series FROM com_nalet_katalog_items i
			WHERE i.id = (SELECT COALESCE(to_jsonb(c)->>'coveredby', c.id) FROM com_nalet_katalog_items c WHERE c.id = $1)
				AND lower(btrim(i.type)) IN ('movie', 'series', 'episode')),
		above AS (SELECT id FROM own WHERE series
			UNION SELECT s.id FROM com_nalet_katalog_items s JOIN own ON own.series AND s.parent_id = own.id),
		ordered AS (SELECT id FROM own UNION SELECT e.id FROM com_nalet_katalog_items e JOIN above ON e.parent_id = above.id
			WHERE lower(btrim(e.type)) = 'episode' AND to_jsonb(e)->>'coveredby' IS NULL)
		SELECT i.id, COALESCE(`+StorageIDSQL("i")+`, ''), `+move+` FROM ordered o JOIN com_nalet_katalog_items i ON i.id = o.id
		WHERE $2::text IS NOT NULL`, id, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (t OrderedTitle, err error) {
		return t, row.Scan(&t.ID, &t.Storage, &t.Move)
	})
}

// MovesIn are all the moves in one of the states, in their turn: an admin's before a
// flow's before the field's, and of each the one ordered first first.
func (s *Store) MovesIn(ctx context.Context, states ...string) ([]StorageMove, error) {
	return readMoves(s.pool.Query(ctx, moveRead+`WHERE m.state = ANY($1) ORDER BY `+inTurn("m.orderedby")+`, m.createdat, m.id`, states))
}

// MoveIs notes the state of the move id, with its reason: since when it is so
// changes where one of the two does. The copy of one that is checked may get its
// place from then on, which the row keeps. there is false for a move that was ended,
// or switched.
func (s *Store) MoveIs(ctx context.Context, id, state, reason string) (there bool, err error) {
	return s.moveIs(ctx, id, state, reason, "")
}

// TitleStays notes that the title of the move id stays where it is for reason, and
// for which file, "" for none, as MoveIs does.
func (s *Store) TitleStays(ctx context.Context, id, reason, file string) (there bool, err error) {
	return s.moveIs(ctx, id, MoveStays, reason, file)
}

func (s *Store) moveIs(ctx context.Context, id, state, reason, file string) (there bool, err error) {
	tag, err := s.pool.Exec(ctx, `UPDATE `+movesTable+` SET
			since = CASE WHEN state = $2::text AND reason IS NOT DISTINCT FROM NULLIF($3::text, '') THEN since ELSE now() END,
			state = $2::text, reason = NULLIF($3::text, ''), file = NULLIF($4::text, ''), placed = placed OR $2::text = '`+MoveChecking+`'
		WHERE id = $1 AND `+notSwitched, id, state, reason, file)
	return tag.RowsAffected() == 1, err
}

// MovesWait has the moves that wait, or ran, wait for reason: all but except,
// and those that wait for one of but, which says more.
func (s *Store) MovesWait(ctx context.Context, reason string, except []string, but ...string) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+movesTable+` SET since = now(), state = 'waiting', reason = $1::text
		WHERE state IN ('waiting', 'copying', 'checking') AND NOT (id = ANY($2::text[]))
		  AND NOT (state = 'waiting' AND (reason = $1::text OR reason = ANY($3::text[])))`, reason, notNil(except), notNil(but))
	return err
}

func notNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// MoveRuns notes how far the move m is, where it lies, and its folders; there is
// false once it was ended.
func (s *Store) MoveRuns(ctx context.Context, m StorageMove) (there bool, err error) {
	tag, err := s.pool.Exec(ctx, `UPDATE `+movesTable+` SET "from" = $2, bytes = $3, copied = $4, readback = $5, folders = $6
		WHERE id = $1 AND `+notSwitched, m.ID, m.From, m.Bytes, m.Copied, m.ReadBack, m.Folders)
	return tag.RowsAffected() == 1, err
}

// MoveWritten reports whether the switch of the move id was written, after a COMMIT
// nobody knows the end of. It asks for the row itself: a transaction that still ends
// holds it, and is waited for, wait at the most. An error is no answer, and so is a
// row that is not there: then either may be so.
func (s *Store) MoveWritten(ctx context.Context, id string, wait time.Duration) (written bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	defer cancel()
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = '%dms'`, wait.Milliseconds())); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT state = '`+MoveMoved+`' FROM `+movesTable+` WHERE id = $1 FOR UPDATE`, id).Scan(&written)
	})
	return written && err == nil, err
}

// DropMove takes out the move id, of which nothing is owed any more.
func (s *Store) DropMove(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM `+movesTable+` WHERE id = $1`, id)
	return err
}

// MoveSwitched notes in tx that the title of the move id lies on its new
// storage, and that no folder is owed there any more; false where the move was
// ended meanwhile.
func MoveSwitched(ctx context.Context, tx pgx.Tx, m StorageMove) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE `+movesTable+` SET state = 'moved', reason = NULL, since = now(), switchedat = now(),
			bytes = $2, copied = $2, readback = $2, folders = $3, placed = false
		WHERE id = $1 AND `+notSwitched, m.ID, m.Bytes, m.Folders)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM `+movesTable+` WHERE item_id = $1 AND "from" = $2 AND state = 'moved' AND id <> $3`,
		m.ItemID, m.To, m.ID)
	return true, err
}

// movePlace is what the room of a title's move is asked for as.
const movePlace = "move"

// MoveRoom asks for the room of the move of the title item on the storage to, as
// Promise does.
func (s *Store) MoveRoom(ctx context.Context, item, to string, bytes int64, fits func(promised int64) bool) (bool, error) {
	return s.moveRoom(ctx, item, to, bytes, true, fits)
}

// MoveFits is MoveRoom that promises nothing.
func (s *Store) MoveFits(ctx context.Context, item, to string, bytes int64, fits func(promised int64) bool) (bool, error) {
	return s.moveRoom(ctx, item, to, bytes, false, fits)
}

func (s *Store) moveRoom(ctx context.Context, item, to string, bytes int64, keep bool, fits func(promised int64) bool) (bool, error) {
	_, there, err := s.Promise(ctx, StoragePlace{Storage: to, ItemID: item, AskedFor: movePlace, AskedBy: "katalog-manager",
		Bytes: bytes}, "", keep, fits)
	return there, err
}

// MoveRoomLeft has the room promised to the move of the title item be what is
// still to be written, 0 for none.
func (s *Store) MoveRoomLeft(ctx context.Context, item string, bytes int64) error {
	if bytes <= 0 {
		return MoveRoomOver(ctx, s.pool, item)
	}
	_, err := s.pool.Exec(ctx, `UPDATE `+placesTable+` SET bytes = $2, renewedat = now() WHERE item_id = $1 AND askedfor = $3`,
		item, bytes, movePlace)
	return err
}

// MoveRoomOver ends what is promised to the move of the title item.
func MoveRoomOver(ctx context.Context, q Querier, item string) error {
	_, err := q.Exec(ctx, `DELETE FROM `+placesTable+` WHERE item_id = $1 AND askedfor = $2`, item, movePlace)
	return err
}

// PlacePromised reports whether a place is promised to one of the items, a
// move's own aside.
func PlacePromised(ctx context.Context, q Querier, items []string) (some bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+placesTable+` p WHERE p.item_id = ANY($1)
		AND COALESCE(p.askedfor, '') <> $2 AND `+placeHolds+`)`, items, movePlace).Scan(&some)
	return some, err
}

// StepsWait reports whether the step of a title of the storage id waits for what
// waits says (WaitsFor): room, or a worker that has the storage mounted. first
// says that it is the first storage, whose titles name none.
func (s *Store) StepsWait(ctx context.Context, id string, first bool, waits string) (some bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps o
		JOIN com_nalet_katalog_items i ON i.id = o.item_id
		WHERE o.status = 'pending' AND o.details = $3 AND (i.storage_id = $1 OR $2 AND i.storage_id IS NULL))`,
		id, first, WaitsFor+waits).Scan(&some)
	return some, err
}

// StepsNotMounted reports whether some step's worker has no volume of the name.
func (s *Store) StepsNotMounted(ctx context.Context, name string) (some bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
		WHERE status = 'pending' AND details = $1)`, WaitsNotMounted+name).Scan(&some)
	return some, err
}

// ExtrasBytes is what the extras of each of the items ids have on record: their
// originals and their packages.
func (s *Store) ExtrasBytes(ctx context.Context, ids []string) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT item_id, sum(COALESCE(sourcesize, 0) + COALESCE(packagesizebytes, 0))::bigint
		FROM `+extrasTable+` WHERE item_id = ANY($1) AND removedat IS NULL GROUP BY 1`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// TitlePaths are the full paths of what the items ids play and keep: their files,
// the folders of their versions, their originals.
func (s *Store) TitlePaths(ctx context.Context, ids []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT path FROM com_nalet_katalog_playbackassets
			WHERE item_id = ANY($1) AND COALESCE(kind, 'primary') <> 'trailer' AND path IS NOT NULL
		UNION SELECT dir FROM com_nalet_katalog_itemversions WHERE item_id = ANY($1) AND state IN ('complete', 'taken') AND dir IS NOT NULL
		UNION SELECT arrivalpath FROM `+SourcesTable+` WHERE item_id = ANY($1) AND state IN ('present', 'superseded') AND arrivalpath IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RecordedPaths are the full paths, in q, of all the item id has on record that is to
// be there: own is what it plays and keeps, its files, the folders of its versions and
// its originals; beside are its subtitles, fonts, trailers and extras, and the records
// of its originals.
func RecordedPaths(ctx context.Context, q Querier, id string) (own, beside []string, err error) {
	rows, err := q.Query(ctx, `SELECT COALESCE(kind, 'primary') <> 'trailer', path FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND path IS NOT NULL
		UNION SELECT true, dir FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state IN ('complete', 'taken', 'superseded') AND dir IS NOT NULL
		UNION SELECT true, arrivalpath FROM `+SourcesTable+` WHERE item_id = $1 AND state IN ('present', 'superseded', 'retiring') AND arrivalpath IS NOT NULL
		UNION SELECT false, recorddir FROM `+SourcesTable+` WHERE item_id = $1 AND state <> 'removed' AND recorddir IS NOT NULL
		UNION SELECT false, path FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 AND path IS NOT NULL
		UNION SELECT false, styledpath FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 AND styledpath IS NOT NULL
		UNION SELECT false, path FROM com_nalet_katalog_fontassets WHERE item_id = $1 AND path IS NOT NULL
		UNION SELECT false, recordpath FROM `+extrasTable+` WHERE item_id = $1 AND removedat IS NULL AND recordpath IS NOT NULL
		UNION SELECT false, packagepath FROM `+extrasTable+` WHERE item_id = $1 AND removedat IS NULL AND packagepath IS NOT NULL
		ORDER BY 2`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var is bool
		var path string
		if err := rows.Scan(&is, &path); err != nil {
			return nil, nil, err
		}
		if is {
			own = append(own, path)
		} else {
			beside = append(beside, path)
		}
	}
	return own, beside, rows.Err()
}

// TitlePrint tells the files of the items ids apart from those of a moment ago, as
// q reads the catalog: it is another once a version, an original, an extra, a
// subtitle or a file of theirs changed.
func TitlePrint(ctx context.Context, q Querier, ids []string) (print string, err error) {
	var parts []string
	for _, table := range []string{"com_nalet_katalog_playbackassets", "com_nalet_katalog_itemversions", SourcesTable, extrasTable,
		"com_nalet_katalog_subtitleassets"} {
		parts = append(parts, `COALESCE((SELECT md5(string_agg(to_jsonb(t)::text, ' ' ORDER BY t.id)) FROM `+table+` t WHERE t.item_id = ANY($1)), '')`)
	}
	err = q.QueryRow(ctx, `SELECT `+strings.Join(parts, ` || ' ' || `), ids).Scan(&print)
	return print, err
}

// HoldTitle holds the rows of the items ids by which something may begin to work on
// them, until tx ends, and waits for nobody: a step asked for, sent out or reported,
// a claim, a room asked for wait for the end of tx, and see then what it wrote.
func HoldTitle(ctx context.Context, tx pgx.Tx, ids []string) error {
	for _, of := range []string{"com_nalet_katalog_items WHERE id", "com_nalet_katalog_itemprocessingsteps WHERE item_id",
		"com_nalet_katalog_itemversions WHERE item_id", SourcesTable + " WHERE item_id", extrasTable + " WHERE item_id",
		"com_nalet_katalog_playbackassets WHERE item_id", "com_nalet_katalog_pictureareas WHERE item_id",
		"com_nalet_katalog_chapterreads WHERE item_id", "com_nalet_katalog_reencodequeue WHERE item_id",
		SourceCaptionsTable + " WHERE source_id"} {
		in := `ANY($1)`
		if strings.HasSuffix(of, "source_id") {
			in = `ANY(ARRAY(SELECT s.id FROM ` + SourcesTable + ` s WHERE s.item_id = ANY($1))::text[])`
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM `+of+` = `+in+` FOR UPDATE NOWAIT`, ids); err != nil {
			return err
		}
	}
	return nil
}

// HeldUp reports whether err says that others held what was asked for (HoldTitle, a
// lock not waited for any longer), or that the database gave the write up: it wrote
// nothing.
func HeldUp(err error) bool { return lockNotAvailable(err) || GaveUp(err) }

// ---- exports ----

// exportRuns starts what a running export is kept as among the tickets: no ticket's
// hash, so that it starts no download.
const exportRuns = "running:"

// ExportRuns notes that the export id reads the title item for two more minutes.
func (s *Store) ExportRuns(ctx context.Context, id, item string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO `+exportTicketsTable+` (hash, item_id, source, actor, expiresat)
		VALUES ($1, $2, 'running', '', now() + interval '2 minutes') ON CONFLICT (hash) DO UPDATE SET expiresat = EXCLUDED.expiresat`,
		exportRuns+id, item)
	return err
}

// ExportOver notes that the export id ended.
func (s *Store) ExportOver(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM `+exportTicketsTable+` WHERE hash = $1`, exportRuns+id)
	return err
}

// Exported reports whether an export reads one of the items ids.
func (s *Store) Exported(ctx context.Context, ids []string) (some bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+exportTicketsTable+`
		WHERE item_id = ANY($1) AND starts_with(hash, '`+exportRuns+`') AND expiresat > now())`, ids).Scan(&some)
	return some, err
}

// ---- what the switch writes ----

// notMoved are the columns of RecordPaths the switch does not write: the trash is
// the old storage's, and a line of filelinks says which file on which disk it is.
var notMoved = map[string]string{"com_nalet_katalog_itemsources": "trashpath", "com_nalet_katalog_filelinks": "path"}

// MovedFolder is a title's folder and its new place. But is what lies in it and
// does not go with it, "" for nothing: the episodes of a series.
type MovedFolder struct{ From, To, But string }

// MovePaths gives, in tx, every path of the catalog in one of the folders its new
// beginning, in whichever title's row it stands. When a file changed, and since
// when it is missing, stays: the trigger file_given empties both with a new path,
// so they are written back after it.
func MovePaths(ctx context.Context, tx pgx.Tx, folders []MovedFolder) error {
	for table, columns := range RecordPaths {
		var there []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(attname::text), '{}') FROM pg_attribute
			WHERE attrelid = to_regclass($1) AND attname = ANY($2::text[]) AND NOT attisdropped`, table,
			append(slices.Clone(columns), "missingsince", "filemodifiedat")).Scan(&there); err != nil {
			return err
		}
		for _, f := range folders {
			for _, column := range columns {
				if !slices.Contains(there, column) {
					continue
				}
				in := `(` + column + ` = $1::text OR starts_with(` + column + `, $1::text || '/')) AND ($2::text = '' OR ` + column +
					` <> $2::text AND NOT starts_with(` + column + `, $2::text || '/'))`
				switch {
				case table == "com_nalet_katalog_filelinks":
					if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE `+in, f.From, f.But); err != nil {
						return err
					}
					continue
				case notMoved[table] == column:
					continue
				}
				if err := movePath(ctx, tx, table, column, in, f, slices.Contains(there, "missingsince")); err != nil {
					return fmt.Errorf("%s.%s: %w", strings.TrimPrefix(table, "com_nalet_katalog_"), column, err)
				}
			}
		}
	}
	return nil
}

// FilesIn reports whether the catalog has, in q, a file of a title on record in the folder
// dir, but for what lies in the folder but there: one that was written down while its
// title was switched. What was read out of a file, or listed on a storage, is none.
func FilesIn(ctx context.Context, q Querier, dir, but string) (some bool, err error) {
	if but != "" {
		but = dir + "/" + but
	}
	var asks []string
	for _, of := range []string{"playbackassets path", "itemversions dir", "itemsources arrivalpath", "itemsources recorddir",
		"subtitleassets path", "subtitleassets styledpath", "fontassets path", "itemextras recordpath", "itemextras packagepath"} {
		table, column, _ := strings.Cut(of, " ")
		asks = append(asks, `EXISTS (SELECT 1 FROM com_nalet_katalog_`+table+` WHERE starts_with(`+column+`, $1::text || '/')
			AND ($2::text = '' OR NOT starts_with(`+column+`, $2::text || '/')))`)
	}
	err = q.QueryRow(ctx, `SELECT `+strings.Join(asks, " OR "), dir, but).Scan(&some)
	return some, err
}

func movePath(ctx context.Context, tx pgx.Tx, table, column, in string, f MovedFolder, dated bool) error {
	type file struct {
		id               string
		changed, missing *time.Time
	}
	var files []file
	if dated {
		rows, err := tx.Query(ctx, `SELECT id, filemodifiedat, missingsince FROM `+table+` WHERE `+in+`
			AND (filemodifiedat IS NOT NULL OR missingsince IS NOT NULL)`, f.From, f.But)
		if err != nil {
			return err
		}
		if files, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (x file, err error) {
			return x, row.Scan(&x.id, &x.changed, &x.missing)
		}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE `+table+` SET `+column+` = $3::text || substr(`+column+`, length($1) + 1) WHERE `+in,
		f.From, f.But, f.To); err != nil {
		return err
	}
	for _, x := range files {
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET filemodifiedat = $2, missingsince = $3 WHERE id = $1`, x.id, x.changed, x.missing); err != nil {
			return err
		}
	}
	return nil
}

// MoveItems keeps the items ids on the storage id from now on, in tx; "" is the
// first one. What is on disk of them is written again there: the projector may
// have written into the old folder meanwhile.
func MoveItems(ctx context.Context, tx pgx.Tx, id string, ids []string) error {
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET storage_id = NULLIF($1, ''), libraryprojectedat = NULL
		WHERE id = ANY($2)`, id, ids)
	return err
}
