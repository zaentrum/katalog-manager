package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The switch writes every column of the catalog that holds a path of a file in the
// title's folder, whichever title's row it is, and no other: not one beside the
// folder, and not one of a title whose folder begins alike.
func TestL_C27_TheSwitchWritesEveryPathOfTheCatalog(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	const from, to = "/srv/media/movies/3f/3f0c", "/srv/fast/movies/3f/3f0c"
	paths := []string{from, from + "/versions/a/original.mkv", from + "/episodes", from + "/episodes/x/item.json", from + "0/a.mkv",
		"/srv/media/.work/incoming/a.mkv", "/srv/other" + from + "/a.mkv", from + "/episodes2/a.mkv", from + "/%_/ä.mkv"}
	goes := []string{to, to + "/versions/a/original.mkv", paths[2], paths[3], paths[4], paths[5], paths[6], to + "/episodes2/a.mkv", to + "/%_/ä.mkv"}
	columns := 0
	for table, of := range store.RecordPaths {
		storetest.Exec(t, st, `DROP TABLE `+table+` CASCADE`)
		storetest.Exec(t, st, `CREATE TABLE `+table+` (id varchar, `+strings.Join(of, " varchar, ")+` varchar)`)
		for _, column := range of {
			columns++
			storetest.Exec(t, st, `INSERT INTO `+table+` (id, `+column+`) SELECT '`+column+`' || n, p FROM unnest($1::text[]) WITH ORDINALITY AS x (p, n)`, paths)
		}
	}
	if columns != 17 {
		t.Fatalf("%d columns hold a path: the switch and its test follow store.RecordPaths", columns)
	}
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		return store.MovePaths(ctx, tx, []store.MovedFolder{{From: from, To: to, But: from + "/episodes"}})
	}); err != nil {
		t.Fatal(err)
	}
	for table, of := range store.RecordPaths {
		for _, column := range of {
			rows, err := st.Pool().Query(ctx, `SELECT `+column+` FROM `+table+` WHERE id LIKE '`+column+`%' ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			want := goes
			switch table + "." + column {
			case "com_nalet_katalog_itemsources.trashpath": // the trash is the old storage's
				want = paths
			case "com_nalet_katalog_filelinks.path": // the copy is another file
				want = slices.DeleteFunc(slices.Clone(goes), func(p string) bool { return strings.HasPrefix(p, to) })
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s.%s:\n%q\nwant\n%q", table, column, got, want)
			}
		}
	}
}

// threeStorages has the catalog have the storages media, fast and large: a, b and c.
func threeStorages(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ('a', 'media', true, 5, 'wait'), ('b', 'fast', false, 5, 'wait'), ('c', 'large', false, 5, 'wait')`)
}

// The table of the moves is made where it is missing, whole, and made once.
func TestL_C27_TheTableOfTheMovesIsMade(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_storagemoves`)
	for _, when := range []string{"there is none", "it is there"} {
		if err := st.EnsureStorageMoves(ctx); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if err := st.EnsureFinishedTo(ctx); err != nil { // migration 087 adds the last column
			t.Fatalf("%s: %v", when, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM pg_attribute WHERE attrelid = 'com_nalet_katalog_storagemoves'::regclass
			AND attnum > 0 AND NOT attisdropped`); n != 17 {
			t.Errorf("%s: it has %d columns", when, n)
		}
		if _, err := st.OrderMoves(ctx, "b", []store.MoveOrder{{ItemID: "m1", From: "a", Folders: []string{"movies/m1"}}}, "ada"); err != nil {
			t.Errorf("%s: an order: %v", when, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE file IS NULL`); n != 1 {
			t.Errorf("%s: %d moves", when, n)
		}
	}
	storetest.Exec(t, st, migrations.StorageMoves)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 1 {
		t.Errorf("run again it left %d moves", n)
	}
}

// A title is ordered to a storage in the moment it is taken out: whoever comes first, no
// move goes to a storage that is none.
func TestL_C27_AStorageTakenOutWhileATitleIsOrderedThere(t *testing.T) {
	ctx := context.Background()
	for _, first := range []string{"the order", "the removal"} {
		st := storetest.Open(t)
		threeStorages(t, st)
		storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
		order := func() error {
			_, err := st.OrderMoves(ctx, "b", []store.MoveOrder{{ItemID: "m1", From: "a", Folders: []string{"movies/m1"}}}, "ada")
			return err
		}
		remove := func() error { return st.RemoveStorage(ctx, "fast") }
		table, one, two := "storagemoves", order, remove
		if first == "the removal" {
			table, one, two = "storages", remove, order
		}
		// The first of the two waits, with what it wrote, until the second waits for it.
		storetest.Exec(t, st, `CREATE FUNCTION waits() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			PERFORM pg_advisory_xact_lock(hashtext('the test/' || current_schema())); RETURN NULL; END $$`)
		storetest.Exec(t, st, `CREATE TRIGGER waits AFTER INSERT OR DELETE ON com_nalet_katalog_`+table+` FOR EACH ROW EXECUTE FUNCTION waits()`)
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('the test/' || current_schema()))`); err != nil {
			t.Fatal(err)
		}
		waiting := func(n int) {
			t.Helper()
			for range 1000 {
				var is int
				if err := tx.QueryRow(ctx, `SELECT count(DISTINCT pid) FROM pg_locks WHERE NOT granted
					AND (locktype = 'advisory' AND objid = (hashtext('the test/' || current_schema())::bigint & 4294967295)::oid
						OR $1 = 2 AND pg_blocking_pids(pid) && ARRAY(SELECT w.pid FROM pg_locks w WHERE NOT w.granted AND w.locktype = 'advisory'
							AND w.objid = (hashtext('the test/' || current_schema())::bigint & 4294967295)::oid))`, n).Scan(&is); err != nil {
					t.Fatal(err)
				}
				if is == n {
					return
				}
				time.Sleep(3 * time.Millisecond)
			}
			t.Errorf("%s comes first: the other one does not wait for it", first)
		}
		answers := [2]chan error{make(chan error, 1), make(chan error, 1)}
		go func() { answers[0] <- one() }()
		waiting(1)
		go func() { answers[1] <- two() }()
		waiting(2)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-answers[0]; err != nil {
			t.Errorf("%s comes first: %v", first, err)
		}
		err = <-answers[1]
		var holds *store.StorageHolds
		if first == "the order" && (!errors.As(err, &holds) || holds.OnTheWay != 1) || first == "the removal" && !errors.Is(err, store.ErrNoStorage) {
			t.Errorf("%s comes first, and the other is answered: %v", first, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves m
			WHERE NOT EXISTS (SELECT 1 FROM com_nalet_katalog_storages s WHERE s.id = m."to")`); n != 0 {
			t.Errorf("%s comes first: a move goes to a storage that is none", first)
		}
	}
}

// An order there is answered again, one that stays is tried again, and one to
// another storage takes its place; a folder that is owed stays owed beside it.
func TestL_C27_OneOrderATitle(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	order := func(to string) store.StorageMove {
		t.Helper()
		out, err := st.OrderMoves(ctx, to, []store.MoveOrder{{ItemID: "m1", From: "a", Bytes: 5, Folders: []string{"movies/m1"}}}, "ada")
		if err != nil || len(out) != 1 {
			t.Fatalf("%v, %v", out, err)
		}
		return out[0]
	}
	first := order("b")
	if first.State != store.MoveWaiting || first.Reason != store.MoveForTurn || first.AskedBy != "ada" || first.Bytes != 5 || first.Title != nil {
		t.Errorf("%+v", first)
	}
	if there, err := st.MoveIs(ctx, first.ID, store.MoveStays, store.StaysDamaged); err != nil || !there {
		t.Fatal(there, err)
	}
	if again := order("b"); again.ID != first.ID || again.State != store.MoveWaiting || again.Reason != store.MoveForTurn {
		t.Errorf("a title that stayed: %+v", again)
	}
	for reason, want := range map[string]string{store.MoveForRetry: store.MoveForTurn, store.MoveForRoom: store.MoveForRoom} {
		if there, err := st.MoveIs(ctx, first.ID, store.MoveWaiting, reason); err != nil || !there {
			t.Fatal(there, err)
		}
		if again := order("b"); again.ID != first.ID || again.State != store.MoveWaiting || again.Reason != want {
			t.Errorf("one that waited for %s: %+v", reason, again)
		}
	}
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		if ok, err := store.MoveSwitched(ctx, tx, first); err != nil || !ok {
			t.Errorf("%v, %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	second := order("a")
	if second.ID == first.ID {
		t.Error("an old folder that is owed is taken for an order")
	}
	if third := order("c"); third.ID == second.ID {
		t.Error("an order to another storage keeps the one there was")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 2 {
		t.Errorf("%d rows", n)
	}
	if there, err := st.MoveIs(ctx, first.ID, store.MoveCopying, ""); err != nil || there {
		t.Errorf("a switched move is copied again: %v, %v", there, err)
	}
	if n, err := st.EndMoves(ctx, []string{"m1"}); err != nil || n != 1 {
		t.Errorf("ended %d, %v", n, err)
	}
	if _, _, _, err := st.StorageMoves(ctx, store.MoveFilter{After: "x"}); !errors.Is(err, store.ErrBadCursor) {
		t.Errorf("a cursor of nothing: %v", err)
	}
}

// Room for a title is promised where it lies now, a move's own where it goes; and a
// storage a title goes to, or left a folder on, is not taken out.
func TestL_C27_TheRoomAndTheStorageOfAMove(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ('a', 'media', true, 5, 'wait'), ('b', 'fast', false, 5, 'wait')`)
	fits := func(int64) bool { return true }
	promised := func(on, to string, want bool) {
		t.Helper()
		_, there, err := st.Promise(ctx, store.StoragePlace{Storage: to, ItemID: "m1", Bytes: 5}, "", true, fits)
		if err != nil || there != want {
			t.Errorf("it lies on %s, and room on %s is promised: %v, %v", on, to, there, err)
		}
	}
	promised("a", "a", true)
	promised("a", "b", false)
	if ok, err := st.MoveRoom(ctx, "m1", "b", 5, fits); err != nil || !ok {
		t.Errorf("the room of its move: %v, %v", ok, err)
	}
	if some, err := store.PlacePromised(ctx, st.Pool(), []string{"m1"}); err != nil || !some {
		t.Errorf("a place that is promised: %v, %v", some, err)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_storageplaces WHERE COALESCE(askedfor, '') <> 'move'`)
	if some, err := store.PlacePromised(ctx, st.Pool(), []string{"m1"}); err != nil || some {
		t.Errorf("a move holds itself up: %v, %v", some, err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = 'b' WHERE id = 'm1'`)
	promised("b", "a", false)
	promised("b", "b", true)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = NULL WHERE id = 'm1'`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_storageplaces`)
	for _, there := range []bool{true, false} {
		if ok, err := st.MoveFits(ctx, "m1", "b", 5, func(int64) bool { return there }); err != nil || ok != there {
			t.Errorf("asked alone: %v, not %v: %v", ok, there, err)
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, bytes, askedfor, askedby, renewedat)
		VALUES ('p1', 'a', 'm1', 5, 'arrival', 'ada', now() - interval '7 hours')`)
	if some, err := store.PlacePromised(ctx, st.Pool(), []string{"m1"}); err != nil || some {
		t.Errorf("a place that lapsed is promised: %v, %v", some, err)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_storageplaces WHERE id = 'p1'`)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
		t.Error("who asks alone is promised room")
	}

	storetest.AddItem(t, st, "m2", "movie", "Tears of Steel", "")
	moves, err := st.OrderMoves(ctx, "b", []store.MoveOrder{{ItemID: "m1", From: "a", Folders: []string{"movies/m1"}},
		{ItemID: "m2", From: "a", Folders: []string{"movies/m2"}}}, "ada")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, titles, onTheWay int) {
		t.Helper()
		var holds *store.StorageHolds
		if err := st.RemoveStorage(ctx, "fast"); !errors.As(err, &holds) || *holds != (store.StorageHolds{Titles: titles, OnTheWay: onTheWay}) {
			t.Errorf("a storage %s: %v", what, err)
		}
	}
	refused("two titles go to", 0, 2)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'copying', reason = NULL WHERE id = $1`, moves[0].ID)
	refused("one title is copied to, and one goes to", 0, 2)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'moved', "from" = 'b', "to" = 'a' WHERE id = $1`, moves[0].ID)
	refused("a folder is owed on, and a title goes to", 1, 1)
	if err := st.DropMove(ctx, moves[0].ID); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = 'b' WHERE id = 'm1'`)
	refused("a title lies on, and another goes to", 1, 1)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = NULL`)
	if n, err := st.EndMoves(ctx, []string{"m2"}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := st.RemoveStorage(ctx, "fast"); err != nil {
		t.Errorf("a storage nothing lies on: %v", err)
	}
}

// Whoever ends a move whose copy may have got the title's place on the new storage
// leaves a row that is over: nobody is shown it, it is no order any more, and it keeps
// the storage until what lies there was seen to. Any other row goes.
func TestL_C27_AMoveThatIsOver(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ('a', 'media', true, 5, 'wait'), ('b', 'fast', false, 5, 'wait'), ('c', 'large', false, 5, 'wait')`)
	order := func(to string) string {
		t.Helper()
		out, err := st.OrderMoves(ctx, to, []store.MoveOrder{{ItemID: "m1", From: "a", Folders: []string{"movies/m1"}}}, "ada")
		if err != nil || len(out) != 1 {
			t.Fatalf("%v, %v", out, err)
		}
		return out[0].ID
	}
	rows := func(want string) {
		t.Helper()
		var got string
		if err := st.Pool().QueryRow(ctx, `SELECT COALESCE(string_agg("to" || ' ' || state, ', ' ORDER BY "to", state), '') FROM com_nalet_katalog_storagemoves`).
			Scan(&got); err != nil || got != want {
			t.Errorf("the rows: %q, not %q: %v", got, want, err)
		}
	}
	for name, end := range map[string]func(id string) error{
		"ended": func(string) error {
			n, err := st.EndMoves(ctx, []string{"m1"})
			if err == nil && n != 1 {
				t.Errorf("%d moves were ended", n)
			}
			return err
		},
		"ended by the mover": func(id string) error { return st.EndMove(ctx, id) },
		"ordered elsewhere":  func(string) error { order("c"); return nil },
	} {
		for _, placed := range []bool{false, true} {
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_storagemoves`)
			id := order("b")
			if ok, err := st.MoveRoom(ctx, "m1", "b", 5, func(int64) bool { return true }); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if placed {
				for _, is := range []string{store.MoveChecking, store.MoveWaiting} {
					if ok, err := st.MoveIs(ctx, id, is, ""); err != nil || !ok {
						t.Fatal(ok, err)
					}
				}
			}
			if err := end(id); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
				t.Errorf("%s: room is promised to it still", name)
			}
			want := ""
			if name == "ordered elsewhere" {
				want = "c waiting"
			}
			if placed {
				want = strings.TrimSuffix("b over, "+want, ", ")
			}
			rows(want)
			if !placed {
				continue
			}
			if all, n, _, err := st.StorageMoves(ctx, store.MoveFilter{Storage: "b"}); err != nil || n != 0 || len(all) != 0 {
				t.Errorf("%s: it is shown: %+v, %v", name, all, err)
			}
			for _, is := range []func() (bool, error){
				func() (bool, error) { return st.MoveIs(ctx, id, store.MoveCopying, "") },
				func() (bool, error) { return st.MoveRuns(ctx, store.StorageMove{ID: id}) },
			} {
				if there, err := is(); err != nil || there {
					t.Errorf("%s: it goes on: %v, %v", name, there, err)
				}
			}
			if n, err := st.EndMoves(ctx, []string{"m1"}); err != nil || n == 1 != (name == "ordered elsewhere") {
				t.Errorf("%s: ended once more: %d, %v", name, n, err)
			}
			var holds *store.StorageHolds
			if err := st.RemoveStorage(ctx, "fast"); !errors.As(err, &holds) {
				t.Errorf("%s: its storage was taken out: %v", name, err)
			}
			order("b")
			rows("b over, b waiting")
		}
	}
}

// The files of a title are others once a row of any of them came, changed or went, and
// not for a row of another title's.
func TestL_C27_TheFilesOfATitleAreOthers(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.AddItem(t, st, "m2", "movie", "Tears of Steel", "")
	print := func() string {
		t.Helper()
		is, err := store.TitlePrint(ctx, st.Pool(), []string{"m1"})
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	for table, c := range map[string]struct{ columns, values, change string }{
		"playbackassets": {"path", "'/a.mkv'", "path = '/b.mkv'"},
		"itemversions":   {"sourceids, state", "'{}', 'building'", "state = 'complete'"},
		"itemsources":    {"filename, sizebytes, state", "'a.mkv', 1, 'present'", "arrivalpath = '/b.mkv'"},
		"itemextras":     {"kind, title, registeredby, state", "'trailer', 'x', 'api', 'pending'", "state = 'ready'"},
		"subtitleassets": {"path", "'/a.srt'", "lang = 'de'"},
	} {
		none := print()
		add := `INSERT INTO com_nalet_katalog_` + table + ` (id, item_id, ` + c.columns + `) VALUES ($1, $2, ` + c.values + `)`
		storetest.Exec(t, st, add, "x2", "m2")
		if print() != none {
			t.Errorf("%s: another title's counts", table)
		}
		storetest.Exec(t, st, add, "x1", "m1")
		one := print()
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_`+table+` SET `+c.change+` WHERE id = 'x1'`)
		other := print()
		if one == none || other == one || other == none {
			t.Errorf("%s: a row that comes and changes is not seen: %q, %q, %q", table, none, one, other)
		}
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_`+table+` WHERE id = 'x1'`)
		if print() != none {
			t.Errorf("%s: it is another without the row", table)
		}
	}
}

// Since when a move is so changes with its state and its reason alone; an export that
// ended without a word holds a folder for two minutes; and a title that comes back to
// where its old folder lies owes that no more.
func TestL_C27_WhatTheRowsOfAMoveSay(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	threeStorages(t, st)
	order := func(from, to string) store.StorageMove {
		t.Helper()
		out, err := st.OrderMoves(ctx, to, []store.MoveOrder{{ItemID: "m1", From: from, Folders: []string{"movies/m1"}}}, "ada")
		if err != nil || len(out) != 1 {
			t.Fatalf("%v, %v", out, err)
		}
		return out[0]
	}
	first := order("a", "b")
	since := func(do func() error) string {
		t.Helper()
		if err := do(); err != nil {
			t.Fatal(err)
		}
		var is string
		if err := st.Pool().QueryRow(ctx, `SELECT since::text FROM com_nalet_katalog_storagemoves WHERE id = $1`, first.ID).Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	is := func(state, reason string) func() error {
		return func() error { _, err := st.MoveIs(ctx, first.ID, state, reason); return err }
	}
	room := since(is(store.MoveWaiting, store.MoveForRoom))
	if since(is(store.MoveWaiting, store.MoveForRoom)) != room ||
		since(func() error { return st.MovesWait(ctx, store.MoveForRoom, nil) }) != room ||
		since(func() error { return st.MovesWait(ctx, store.MoveForTurn, nil, store.MoveForRoom) }) != room ||
		since(func() error { order("a", "b"); return nil }) != room {
		t.Error("it waits for the same, and since is new")
	}
	if work := since(is(store.MoveWaiting, store.MoveForWork)); work == room || since(is(store.MoveCopying, "")) == work {
		t.Error("it is another state or reason, and since is the same")
	}

	if err := st.ExportRuns(ctx, "x", "m1"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		if some, err := st.Exported(ctx, []string{"m1"}); err != nil || some != want {
			t.Errorf("an export reads it: %v, not %v: %v", some, want, err)
		}
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_exporttickets SET expiresat = now() - interval '1 second'`)
	}

	switched := func(m store.StorageMove) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
			if ok, err := store.MoveSwitched(ctx, tx, m); err != nil || !ok {
				t.Errorf("%v, %v", ok, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	switched(first)
	back := order("b", "a")
	switched(back)
	owed, err := st.MovesIn(ctx, store.MoveMoved)
	if err != nil || len(owed) != 1 || owed[0].ID != back.ID {
		t.Errorf("a folder is owed where the title lies: %+v, %v", owed, err)
	}
}

// An order of a series is one of its episodes too, under a season or not, but not of one
// another's file covers, which is asked of as that one; and each stands with the storage
// it lies on and its move to the one that is asked for, no other move.
func TestL_C27_TheTitlesOfAnOrder(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	for _, i := range [][3]string{{"s", "series", ""}, {"s1", "season", "s"}, {"e1", "episode", "s1"}, {"e2", "episode", "s1"}, {"e3", "episode", "s"},
		{"m", "movie", ""}, {"other", "series", ""}, {"o1", "episode", "other"}} {
		storetest.AddItem(t, st, i[0], i[1], i[0], i[2])
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ('a', 'media', true, 5, 'wait'), ('b', 'fast', false, 5, 'wait'), ('c', 'large', false, 5, 'wait')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'e1' WHERE id = 'e2'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = 'b' WHERE id = 'e3'`)
	order := func(id, to string) store.StorageMove {
		t.Helper()
		out, err := st.OrderMoves(ctx, to, []store.MoveOrder{{ItemID: id, From: "a", Folders: []string{"x"}}}, "ada")
		if err != nil || len(out) != 1 {
			t.Fatalf("%v, %v", out, err)
		}
		return out[0]
	}
	order("s", "c")
	stays := order("e1", "b")
	if there, err := st.TitleStays(ctx, stays.ID, store.StaysDamaged, "versions/v/original.mkv"); err != nil || !there {
		t.Fatal(there, err)
	}
	for id, want := range map[string]string{
		"s":  "e1  stays, e3 b , s  ",
		"e1": "e1  stays", "e2": "e1  stays", "e3": "e3 b ",
		"m": "m  ", "s1": "", "nobody": "",
	} {
		all, err := st.OrderedTitles(ctx, id, "b")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, i := range all {
			got = append(got, i.ID+" "+i.Storage+" "+i.Move)
		}
		slices.Sort(got)
		if is := strings.Join(got, ", "); is != want {
			t.Errorf("%s: %q, not %q", id, is, want)
		}
	}

	// The file is told as long as the title stays for it, and no longer.
	file := func(want string) {
		t.Helper()
		all, _, _, err := st.StorageMoves(ctx, store.MoveFilter{Items: []string{"e1"}})
		if err != nil || len(all) != 1 || all[0].File != want {
			t.Errorf("the file: %+v, not %q: %v", all, want, err)
		}
	}
	file("versions/v/original.mkv")
	order("e1", "b")
	file("")
	for _, is := range []string{store.MoveStays, store.MoveWaiting} {
		if _, err := st.TitleStays(ctx, stays.ID, store.StaysNotAFile, "a link"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.MoveIs(ctx, stays.ID, is, ""); err != nil {
			t.Fatal(err)
		}
		file("")
	}
}

// Whoever moves a title waits for nobody that works on it, and nobody begins with
// it while it is held.
func TestL_C27_ATitleThatIsHeld(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s1', 'm1', 'package', 'done')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('p1', 'm1', '/x')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_reencodequeue (id, item_id, state) VALUES ('q1', 'm1', 'done')`)
	held, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if err := store.HoldTitle(ctx, held, []string{"m1"}); err != nil {
		t.Fatal(err)
	}
	other, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if err := store.HoldTitle(ctx, other, []string{"m1"}); !store.HeldUp(err) {
		t.Errorf("held twice: %v", err)
	}
	for _, sql := range []string{
		`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE id = 's1'`,
		// A step the title did not have is written for the item that is there, held (processing).
		`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) SELECT 's2', i.id, 'transcode', 'pending'
			FROM (SELECT id FROM com_nalet_katalog_items WHERE id = 'm1' FOR KEY SHARE) i`,
		`UPDATE com_nalet_katalog_playbackassets SET path = '/y' WHERE id = 'p1'`,
		`UPDATE com_nalet_katalog_reencodequeue SET state = 'queued' WHERE id = 'q1'`,
		`DELETE FROM com_nalet_katalog_items WHERE id = 'm1'`,
	} {
		err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '50ms'`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, sql)
			return err
		})
		if !store.HeldUp(err) {
			t.Errorf("%s: %v", sql, err)
		}
	}
}
