package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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

// An order there is answered again, one that stays is tried again, and one to
// another storage takes its place; a folder that is owed stays owed beside it.
func TestL_C27_OneOrderATitle(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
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

	moves, err := st.OrderMoves(ctx, "b", []store.MoveOrder{{ItemID: "m1", From: "a", Folders: []string{"movies/m1"}}}, "ada")
	if err != nil {
		t.Fatal(err)
	}
	var holds *store.StorageHolds
	if err := st.RemoveStorage(ctx, "fast"); !errors.As(err, &holds) {
		t.Errorf("a storage a title goes to: %v", err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'moved', "from" = 'b', "to" = 'a' WHERE id = $1`, moves[0].ID)
	if err := st.RemoveStorage(ctx, "fast"); !errors.As(err, &holds) {
		t.Errorf("a storage a folder is owed on: %v", err)
	}
	if err := st.DropMove(ctx, moves[0].ID); err != nil {
		t.Fatal(err)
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

// Whoever moves a title waits for nobody that works on it, and nobody begins with
// it while it is held.
func TestL_C27_ATitleThatIsHeld(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s1', 'm1', 'package', 'done')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('p1', 'm1', '/x')`)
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
