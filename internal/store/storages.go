package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The storages titles are kept on (change L.C20 of the specification) and the
// room promised on them (L.C22), as the catalog keeps them. What is asked of a
// disk is internal/storageops': nothing here touches one.

const (
	storagesTable = "com_nalet_katalog_storages"
	placesTable   = "com_nalet_katalog_storageplaces"
	// storagesLock is taken by whoever changes the storages or what is promised
	// on them, in a transaction that asks no disk.
	storagesLock = `SELECT pg_advisory_xact_lock(hashtext('katalog-storages/' || current_schema()))`
)

// PlaceKept is how long the room for a file nobody hands over stays promised
// after it was last asked for.
const PlaceKept = 6 * time.Hour

// StorageRow is a storage as the catalog keeps it, with its last known state;
// Since is the zero time where none is known.
type StorageRow struct {
	ID, Name  string
	NewTitles bool
	LeaveFree int
	WhenFull  string
	// FinishedTo is storage.Stay, or the name of the storage its finished titles go
	// to (migration 087); one there is not counts as storage.Stay.
	FinishedTo string
	State      string
	Since      time.Time
	Size, Free int64
}

// StorageUse is what lies on a storage, and what is promised there.
type StorageUse struct {
	Movies, Series, Episodes int32
	Promised                 int64
}

// ErrNoStorage is the answer for a storage there is not.
var ErrNoStorage = errors.New("no such storage")

// ErrNoStorages says that migration 080 is not in place: the catalog keeps no
// storage.
var ErrNoStorages = errors.New("the catalog keeps no storages: migration db/migrations/080_storages.sql is not in place")

// StorageHolds refuses to take out a storage that this many titles lie on, or left
// their folders on; where there is none, how many are on their way to it.
type StorageHolds struct{ Titles, OnTheWay int }

func (e *StorageHolds) Error() string {
	return fmt.Sprintf("%d titles lie on the storage, and %d are on their way to it", e.Titles, e.OnTheWay)
}

// EnsureStorages applies db/migrations/080_storages.sql when it is missing,
// waiting for the items as EnsureCollections does. Without it the catalog has
// one storage, and no second can be made.
func (s *Store) EnsureStorages(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, storagesReady, migrations.Storages)
}

func storagesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('`+storagesTable+`') IS NOT NULL AND to_regclass('`+placesTable+`') IS NOT NULL
		AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_items')
			AND attname = 'storage_id' AND NOT attisdropped)`).Scan(&ok)
	return ok, err
}

// StoragesReady reports whether migration 080 is in place.
func (s *Store) StoragesReady(ctx context.Context) (bool, error) {
	if s.storages.Load() {
		return true, nil
	}
	ok, err := storagesReady(ctx, s.pool)
	if ok {
		s.storages.Store(true)
	}
	return ok, err
}

const storageCols = `id, name, newtitles, leavefree, whenfull, COALESCE(state, ''), COALESCE(statesince, '0001-01-01Z'),
	COALESCE(sizebytes, 0), COALESCE(freebytes, 0),
	COALESCE((SELECT o.name FROM ` + storagesTable + ` o WHERE o.name = to_jsonb(s)->>'finishedto' AND o.id <> s.id), '` + storage.Stay + `')`

// Storages are the storages, the first one first; none while the catalog has
// one.
func (s *Store) Storages(ctx context.Context) ([]StorageRow, error) {
	if ok, err := s.StoragesReady(ctx); err != nil || !ok {
		return nil, err
	}
	return storagesIn(ctx, s.pool)
}

func storagesIn(ctx context.Context, q querier) ([]StorageRow, error) {
	rows, err := q.Query(ctx, `SELECT `+storageCols+` FROM `+storagesTable+` s ORDER BY name <> $1, name`, MediaVolume)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r StorageRow, err error) {
		err = row.Scan(&r.ID, &r.Name, &r.NewTitles, &r.LeaveFree, &r.WhenFull, &r.State, &r.Since, &r.Size, &r.Free, &r.FinishedTo)
		return r, err
	})
}

// changeStorages runs do in a transaction that alone changes the storages. What do
// may have to wait for is waited for before: first holds the row of the title item,
// "" for none, and only then the lock of the storages is taken. Else everybody who
// asks for room would wait for whoever holds that one title.
func (s *Store) changeStorages(ctx context.Context, item string, do func(tx pgx.Tx) error) error {
	if ok, err := s.StoragesReady(ctx); err != nil {
		return err
	} else if !ok {
		return ErrNoStorages
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if item != "" {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE`, item); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, storagesLock); err != nil {
			return err
		}
		return do(tx)
	})
}

// AddStorage keeps the storage add, and first with it where the catalog has
// none yet. One that is there by its name changes nothing: false.
func (s *Store) AddStorage(ctx context.Context, first, add StorageRow, by string) (made bool, err error) {
	err = s.changeStorages(ctx, "", func(tx pgx.Tx) error {
		all, err := storagesIn(ctx, tx)
		if err != nil {
			return err
		}
		for _, is := range all {
			if is.Name == add.Name {
				return nil
			}
		}
		rows := []StorageRow{add}
		if len(all) == 0 {
			first.NewTitles = true
			rows = []StorageRow{first, add}
		}
		for _, r := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO `+storagesTable+` (id, name, newtitles, leavefree, whenfull, createdby)
				VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''))`, r.ID, r.Name, r.NewTitles, r.LeaveFree, r.WhenFull, by); err != nil {
				return err
			}
		}
		// A catalog from before migration 087 that took a storage of this name out left
		// it named: titles would go to the new one that nobody sent there.
		if err := namedNoMore(ctx, tx, add.Name); err != nil {
			return err
		}
		made = true
		return nil
	})
	return made, err
}

// StorageChange is what of a storage is changed; nil stays as it is. NewTitles
// has the new titles go to it, and to no other any more.
type StorageChange struct {
	NewTitles bool
	LeaveFree *int
	WhenFull  *string
	// FinishedTo ends, with the change, the moves the field had ordered before.
	FinishedTo *string
}

// UpdateStorage changes the storage of the name: ErrNoStorage where there is
// none, or where WhenFull or FinishedTo names none; what FinishedTo is refused with
// besides (finishedTo).
func (s *Store) UpdateStorage(ctx context.Context, name string, c StorageChange) error {
	err := s.changeStorages(ctx, "", func(tx pgx.Tx) error {
		if c.FinishedTo != nil {
			if err := finishedTo(ctx, tx, name, *c.FinishedTo); err != nil {
				return err
			}
		}
		if c.WhenFull != nil && *c.WhenFull != "wait" {
			var there bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+storagesTable+` WHERE name = $1 AND name <> $2)`,
				*c.WhenFull, name).Scan(&there); err != nil {
				return err
			} else if !there {
				return ErrNoStorage
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE `+storagesTable+` SET leavefree = COALESCE($2, leavefree), whenfull = COALESCE($3, whenfull)
			WHERE name = $1`, name, c.LeaveFree, c.WhenFull)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNoStorage
		}
		if !c.NewTitles {
			return nil
		}
		// One after the other: one alone may have them at any moment.
		if _, err := tx.Exec(ctx, `UPDATE `+storagesTable+` SET newtitles = false WHERE newtitles AND name <> $1`, name); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE `+storagesTable+` SET newtitles = true WHERE name = $1`, name)
		return err
	})
	if lockNotAvailable(err) {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return err
}

// RemoveStorage takes out the storage of the name, which is not the first, and
// the room promised there: StorageHolds where a title lies on it or goes to it. New titles
// that went to it go to the first one. With the last further storage the first
// one's row goes too: the catalog has one storage again.
func (s *Store) RemoveStorage(ctx context.Context, name string) error {
	return s.changeStorages(ctx, "", func(tx pgx.Tx) error {
		var id string
		var newTitles bool
		err := tx.QueryRow(ctx, `SELECT id, newtitles FROM `+storagesTable+` WHERE name = $1 AND name <> $2 FOR UPDATE`,
			name, MediaVolume).Scan(&id, &newTitles)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoStorage
		} else if err != nil {
			return err
		}
		var is StorageHolds
		holds, comes := `SELECT id FROM com_nalet_katalog_items WHERE storage_id = $1`, `SELECT 0`
		if ok, err := storageMovesReady(ctx, tx); err != nil {
			return err
		} else if ok { // a title whose old folder lies there still, and one on its way there
			holds += ` UNION SELECT item_id FROM ` + movesTable + ` WHERE state = 'moved' AND "from" = $1`
			comes = `SELECT count(DISTINCT item_id) FROM ` + movesTable + ` WHERE state <> 'moved' AND "to" = $1`
		}
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM (`+holds+`) h), (`+comes+`)`, id).Scan(&is.Titles, &is.OnTheWay); err != nil {
			return err
		} else if is.Titles > 0 || is.OnTheWay > 0 {
			return &is
		}
		for _, sql := range []string{
			`DELETE FROM ` + storagesTable + ` WHERE name = $1`,
			`UPDATE ` + storagesTable + ` SET whenfull = 'wait' WHERE whenfull = $1`,
			`DELETE FROM ` + storagesTable + ` WHERE $1 <> name AND (SELECT count(*) FROM ` + storagesTable + `) = 1`,
		} {
			if _, err := tx.Exec(ctx, sql, name); err != nil {
				return err
			}
		}
		if newTitles {
			if _, err := tx.Exec(ctx, `UPDATE `+storagesTable+` SET newtitles = true WHERE name = $1`, MediaVolume); err != nil {
				return err
			}
		}
		return namedNoMore(ctx, tx, name)
	})
}

// KeepStorageState keeps what is known of the storage id: its state, since
// when, its size and its free space.
func (s *Store) KeepStorageState(ctx context.Context, r StorageRow) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+storagesTable+` SET state = $2::text,
			statesince = CASE WHEN state IS DISTINCT FROM $2::text OR statesince IS NULL THEN $3 ELSE statesince END,
			sizebytes = NULLIF($4::bigint, 0), freebytes = CASE WHEN $4::bigint = 0 THEN NULL ELSE $5::bigint END
		WHERE id = $1`, r.ID, r.State, r.Since, r.Size, r.Free)
	return err
}

// StorageUses is what lies on each storage by its id, and what is promised
// there. first is the id of the first one, whose titles name none.
func (s *Store) StorageUses(ctx context.Context, first string) (map[string]StorageUse, error) {
	out := map[string]StorageUse{}
	ready, err := s.StoragesReady(ctx)
	if err != nil {
		return nil, err
	}
	id := `$1::text`
	if ready {
		id = `COALESCE(i.storage_id, $1::text)`
	}
	rows, err := s.pool.Query(ctx, `SELECT `+id+`, count(*) FILTER (WHERE lower(btrim(i.type)) = 'movie'),
			count(*) FILTER (WHERE lower(btrim(i.type)) = 'series'), count(*) FILTER (WHERE lower(btrim(i.type)) = 'episode')
		FROM com_nalet_katalog_items i GROUP BY 1`, first)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var on string
		var u StorageUse
		if err := rows.Scan(&on, &u.Movies, &u.Series, &u.Episodes); err != nil {
			rows.Close()
			return nil, err
		}
		out[on] = u
	}
	if rows.Close(); rows.Err() != nil || !ready {
		return out, rows.Err()
	}
	rows, err = s.pool.Query(ctx, `SELECT p.storage_id, sum(p.bytes)::bigint FROM `+placesTable+` p WHERE `+placeHolds+` GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var on string
		var n int64
		if err := rows.Scan(&on, &n); err != nil {
			return nil, err
		}
		u := out[on]
		u.Promised = n
		out[on] = u
	}
	return out, rows.Err()
}

// ---- a title's storage ----

// OnStorage notes in q that the items ids are kept on the storage id; "" is the
// first one, which is noted nowhere. It is the transaction's that makes them.
func OnStorage(ctx context.Context, q Querier, id string, ids ...string) error {
	if id == "" || len(ids) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = ANY($2::text[])
		AND lower(btrim(type)) IN ('movie', 'series', 'episode')`, id, ids)
	return err
}

// onNewTitlesStorage notes in tx that the item id, made of no file, is kept on
// the storage for new titles.
func (s *Store) onNewTitlesStorage(ctx context.Context, tx pgx.Tx, id string) error {
	var there bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('`+storagesTable+`') IS NOT NULL`).Scan(&there); err != nil || !there {
		return err
	}
	var on string
	err := tx.QueryRow(ctx, `SELECT id FROM `+storagesTable+` WHERE newtitles AND name <> $1`, MediaVolume).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return OnStorage(ctx, tx, on, id)
}

// OnStorageOf notes in q that the item id is kept on the storage of the item
// with, whose file it plays.
func OnStorageOf(ctx context.Context, q Querier, with, id string) error {
	var differ bool
	if err := q.QueryRow(ctx, `SELECT COALESCE((SELECT `+StorageIDSQL("i")+` FROM com_nalet_katalog_items i WHERE i.id = $1), '')
		<> COALESCE((SELECT `+StorageIDSQL("i")+` FROM com_nalet_katalog_items i WHERE i.id = $2), '')`, with, id).Scan(&differ); err != nil || !differ {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET storage_id =
		(SELECT storage_id FROM com_nalet_katalog_items WHERE id = $1) WHERE id = $2`, with, id)
	return err
}

// StorageOf is the id of the storage the item id is kept on, "" for the first
// one, and for an item there is not.
func StorageOf(ctx context.Context, q Querier, id string) (string, error) {
	var on string
	err := q.QueryRow(ctx, `SELECT COALESCE(`+StorageIDSQL("i")+`, '') FROM com_nalet_katalog_items i WHERE i.id = $1`, id).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return on, err
}

// StorageName is the name of the storage id, "" where the catalog has none of
// that id.
func StorageName(ctx context.Context, q Querier, id string) (name string, err error) {
	err = q.QueryRow(ctx, `SELECT name FROM `+storagesTable+` WHERE id = $1`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// StoragesOf are the names of the storages the items ids are kept on; an item
// that is no movie, series or episode has none, and with one storage none has.
func (s *Store) StoragesOf(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if ok, err := s.StoragesReady(ctx); err != nil || !ok {
		return out, err
	}
	rows, err := s.pool.Query(ctx, `SELECT i.id, n.name FROM com_nalet_katalog_items i
		JOIN `+storagesTable+` n ON n.id = i.storage_id OR i.storage_id IS NULL AND n.name = $2
		WHERE i.id = ANY($1) AND lower(btrim(i.type)) IN ('movie', 'series', 'episode')`, ids, MediaVolume)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// StorageIDSQL is the id of the storage of the item i (a name of the items in
// the query around it), NULL for the first one, and on a catalog without
// migration 080.
func StorageIDSQL(i string) string { return `(to_jsonb(` + i + `)->>'storage_id')` }

// ---- places ----

// placeHolds is true of a place p whose room is still promised: it was asked
// for within PlaceKept, or a step of its title, or its extra, that needs it is
// under way.
var placeHolds = fmt.Sprintf(`(p.renewedat > now() - interval '%d seconds' OR p.askedfor IS NULL AND EXISTS (
	SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s WHERE s.item_id = p.item_id AND s.step IN ('transcode', 'package', 'takein')
		AND (s.status IN ('pending', 'in_progress') OR s.status = 'failed' AND s.nextretryat IS NOT NULL))
	OR EXISTS (SELECT 1 FROM %s x WHERE x.item_id = p.item_id AND p.askedfor = '%s' || x.id AND x.removedat IS NULL
		AND x.state NOT IN ('ready', 'failed', 'missing')))`, int(PlaceKept.Seconds()), extrasTable, extraPlace)

// StoragePlace is room promised on a storage: for the title ItemID, or while no
// title has it for what AskedFor says.
type StoragePlace struct {
	ID, Storage, ItemID, AskedFor, AskedBy string
	Bytes                                  int64
}

// Promise finds whether the room p is there beside what is promised to others,
// which fits says, and promises it with keep: id is the place's then. A place
// asked for again is that one, and not a second: the one renew names, the one
// the title has for the same, or, of who lost the id, the caller's for the same
// use and as many bytes, which two files share too rarely to count. Its storage
// may be full since, so its room is asked for as a new one's. Where it is not
// there any more a caller's place ends; a title's own stays, as what is under
// way still needs it.
func (s *Store) Promise(ctx context.Context, p StoragePlace, renew string, keep bool,
	fits func(promised int64) bool) (id string, there bool, err error) {
	// A title's, its extra's or its move's, under way.
	own := p.AskedFor == "" || p.AskedFor == movePlace || strings.HasPrefix(p.AskedFor, extraPlace)
	err = s.changeStorages(ctx, p.ItemID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM `+placesTable+` p WHERE NOT `+placeHolds); err != nil {
			return err
		}
		if there, err := stillOn(ctx, tx, p); err != nil || !there {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM `+placesTable+` WHERE storage_id = $1
				AND item_id IS NOT DISTINCT FROM NULLIF($3, '') AND COALESCE(askedfor, '') = $4
				AND ($7 OR COALESCE(askedby, '') = $6 AND (id = $2 OR bytes = $5))
			ORDER BY id = $2 DESC, renewedat LIMIT 1`, p.Storage, renew, p.ItemID, p.AskedFor, p.Bytes, p.AskedBy, own).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var promised int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(bytes), 0)::bigint FROM `+placesTable+` WHERE storage_id = $1 AND id <> $2`,
			p.Storage, id).Scan(&promised); err != nil {
			return err
		}
		there = fits(promised)
		switch {
		case !keep, !there && own:
			id = ""
			return nil
		case !there:
			_, err := tx.Exec(ctx, `DELETE FROM `+placesTable+` WHERE id = $1`, id)
			id = ""
			return err
		case id != "":
			_, err = tx.Exec(ctx, `UPDATE `+placesTable+` SET bytes = $2, renewedat = now() WHERE id = $1`, id, p.Bytes)
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO `+placesTable+` (id, storage_id, item_id, askedfor, bytes, askedby)
			VALUES (gen_random_uuid()::varchar, $1, NULLIF($2, ''), NULLIF($3, ''), $4, NULLIF($5, '')) RETURNING id`,
			p.Storage, p.ItemID, p.AskedFor, p.Bytes, p.AskedBy).Scan(&id)
	})
	return id, there, err
}

// stillOn reports whether the title of the place p lies on its storage still: it
// may have been moved to another since p was asked for. tx holds the title's row
// (changeStorages): a switch under way was waited for, and none is made before tx
// ends. A move's own place is on the storage it goes to.
func stillOn(ctx context.Context, tx pgx.Tx, p StoragePlace) (there bool, err error) {
	if p.ItemID == "" || p.AskedFor == movePlace {
		return true, nil
	}
	err = tx.QueryRow(ctx, `SELECT COALESCE(i.storage_id = $2, EXISTS (SELECT 1 FROM `+storagesTable+` s WHERE s.id = $2 AND s.name = $3))
		FROM com_nalet_katalog_items i WHERE i.id = $1`, p.ItemID, p.Storage, MediaVolume).Scan(&there)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return there, err
}

// WaitsBehind reports whether another title's step waits for room on the
// storage of the title item that comes before this one's: any where the title's
// does not wait yet, and the older ones where it does. A title that has its room
// promised waits behind none.
func (s *Store) WaitsBehind(ctx context.Context, item string) (behind bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM `+placesTable+` p WHERE p.item_id = $1 AND p.askedfor IS NULL)
		AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps o JOIN com_nalet_katalog_items i ON i.id = o.item_id
			WHERE o.status = 'pending' AND o.dispatchedat IS NULL AND o.step IN ('transcode', 'package') AND o.details = $2
			AND o.item_id <> $1
			AND i.storage_id IS NOT DISTINCT FROM (SELECT m.storage_id FROM com_nalet_katalog_items m WHERE m.id = $1)
			AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps w WHERE w.item_id = $1 AND w.status = 'pending'
				AND w.step IN ('transcode', 'package') AND w.details = ANY($3::text[])
				AND (w.createdat, w.item_id) < (o.createdat, o.item_id)))`,
		item, WaitsFor+storage.WaitsNoRoom, []string{WaitsFor + storage.WaitsNoRoom, WaitsFor + storage.WaitsAway}).Scan(&behind)
	return behind, err
}

// PlaceStorage is the storage of the place that p, asked for a new title, asks
// for again (Promise), "" for none.
func (s *Store) PlaceStorage(ctx context.Context, p StoragePlace, renew string) (storage string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT p.storage_id FROM `+placesTable+` p
		WHERE p.item_id IS NULL AND p.askedfor = $1 AND COALESCE(p.askedby, '') = $2 AND (p.id = $3 OR p.bytes = $4) AND `+placeHolds+`
		ORDER BY p.id = $3 DESC, p.renewedat LIMIT 1`, p.AskedFor, p.AskedBy, renew, p.Bytes).Scan(&storage)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return storage, err
}

// extraPlace starts what a place of an extra under way was asked for.
const extraPlace = "extra:"

// ExtraPlace is what the place of the extra id under way was asked for.
func ExtraPlace(id string) string { return extraPlace + id }

// PlaceTaken gives the title p.ItemID, whose file was handed over in tx, the
// place that was asked for it: of the caller's for that use, the nearest in
// size. It holds what the title needs from here on, still bytes, for the title
// or for the extra named, in place of one it had. A file nobody asked a place
// for gets none, and leaves the title the one it has: the room is asked for
// before its first step.
func PlaceTaken(ctx context.Context, tx pgx.Tx, p StoragePlace, extra string, still int64) error {
	askedFor := ""
	if extra != "" {
		askedFor = extraPlace + extra
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM `+placesTable+` WHERE storage_id = $1 AND (item_id IS NULL OR item_id = $2) AND askedfor = $3
				AND COALESCE(askedby, '') = $4 AND abs(bytes - $5) <= $5 / 100
			ORDER BY abs(bytes - $5), renewedat LIMIT 1 FOR UPDATE SKIP LOCKED`,
		p.Storage, p.ItemID, p.AskedFor, p.AskedBy, p.Bytes).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM `+placesTable+` WHERE item_id = $1 AND COALESCE(askedfor, '') = $2`,
		p.ItemID, askedFor); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE `+placesTable+` SET item_id = $2, askedfor = NULLIF($3, ''), bytes = $4, renewedat = now() WHERE id = $1`,
		id, p.ItemID, askedFor, still)
	return err
}

// PlaceTakenAgain is PlaceTaken of a file that is the title's already, as a scan
// took it in first. A title that has the caller's place had this file handed
// over before: none is taken for it a second time, which would be another
// file's. Once its package is whole it needs none, and the place asked for just
// this file ends.
func PlaceTakenAgain(ctx context.Context, tx pgx.Tx, p StoragePlace, still int64) error {
	var had, whole bool
	if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM `+placesTable+` WHERE item_id = $1 AND askedfor IS NULL AND COALESCE(askedby, '') = $2),
			EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'package'
				AND status IN ('done', 'skipped', 'not_applicable'))`, p.ItemID, p.AskedBy).Scan(&had, &whole); err != nil || had {
		return err
	}
	if !whole {
		return PlaceTaken(ctx, tx, p, "", still)
	}
	_, err := tx.Exec(ctx, `DELETE FROM `+placesTable+` WHERE id = (SELECT id FROM `+placesTable+` WHERE storage_id = $1
			AND item_id IS NULL AND askedfor = $2 AND COALESCE(askedby, '') = $3 AND bytes = $4
			ORDER BY renewedat LIMIT 1 FOR UPDATE SKIP LOCKED)`, p.Storage, p.AskedFor, p.AskedBy, p.Bytes)
	return err
}

// PlaceOver ends what is promised to the title item, or to its extra: its
// package is whole.
func PlaceOver(ctx context.Context, q Querier, item, extra string) error {
	var there bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('`+placesTable+`') IS NOT NULL`).Scan(&there); err != nil || !there {
		return err
	}
	askedFor := ""
	if extra != "" {
		askedFor = extraPlace + extra
	}
	_, err := q.Exec(ctx, `DELETE FROM `+placesTable+` WHERE item_id = $1 AND COALESCE(askedfor, '') = $2`, item, askedFor)
	return err
}

// ---- the platform's id ----

// PlatformID is the id the marks of the catalog's storages name, made the first
// time it is asked for. It says whose a storage is, and nothing else.
func (s *Store) PlatformID(ctx context.Context) (id string, err error) {
	err = s.changeStorages(ctx, "", func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT valuetext FROM com_nalet_katalog_settings WHERE key = $1 ORDER BY createdat LIMIT 1`,
			PlatformSetting).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_settings
				(id, createdat, modifiedat, key, valuetext, valuetype, description)
			VALUES (gen_random_uuid()::varchar, now(), now(), $1, gen_random_uuid()::varchar, 'string',
				'The id the marks of this catalog''s storages name. Changed, every storage counts as away.')
			RETURNING valuetext`, PlatformSetting).Scan(&id)
	})
	return id, err
}

// PlatformSetting is the setting that keeps PlatformID.
const PlatformSetting = "storages.platform"
