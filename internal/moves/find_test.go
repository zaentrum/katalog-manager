package moves

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// restored has the catalog say again that the titles in the folders rels lie on
// media, as an older backup of it does, and know of no move.
func (w *world) restored(rels ...string) {
	w.t.Helper()
	must(w.t, pgx.BeginFunc(context.Background(), w.st.Pool(), func(tx pgx.Tx) error {
		for _, rel := range rels {
			f := store.MovedFolder{From: filepath.Join(w.two.Fast, rel), To: filepath.Join(w.two.Media, rel)}
			f.But = filepath.Join(f.From, "episodes")
			if err := store.MovePaths(context.Background(), tx, []store.MovedFolder{f}); err != nil {
				return err
			}
			if err := store.MoveItems(context.Background(), tx, "", []string{idOf(rel)}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(context.Background(), `DELETE FROM com_nalet_katalog_storagemoves`)
		return err
	}))
	w.s = w.instance()
}

// moved has everything there is go to fast, and its old folders go.
func (w *world) moved() {
	w.t.Helper()
	for rel := range w.has {
		w.order(idOf(rel), "fast")
	}
	w.ends("moved", w.two.Fast)
}

// on is where each of the titles lies.
func (w *world) onTop(when, top string, ids ...string) {
	w.t.Helper()
	for _, id := range ids {
		if is := w.lies(id); is != top {
			w.t.Errorf("%s: %s lies on %s, not on %s", when, id, filepath.Base(is), filepath.Base(top))
		}
	}
}

const seriesFolder = "series/5e/" + series

// After an older backup was restored each title that moved since is found where it
// is, a series and each of its episodes for itself, and no file is touched.
func TestL_C27_ATitleFoundAfterARestore(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.show(ep1, ep2)
	w.moved()
	w.movie(other) // that one never moved
	before := storagetest.Files(t, w.two.Fast) + storagetest.Files(t, w.two.Media)
	w.restored(folder(film, ""), seriesFolder, folder(ep1, series))
	w.onTop("restored", w.two.Media, film, series, ep1)
	w.pass()
	w.whole("found")
	w.onTop("found", w.two.Fast, film, series, ep1, ep2)
	w.onTop("found", w.two.Media, other)
	if after := storagetest.Files(t, w.two.Fast) + storagetest.Files(t, w.two.Media); after != before {
		t.Errorf("the files changed:\n%s\nwere\n%s", after, before)
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		t.Errorf("%d moves", n)
	}
}

// A title is not looked for while its own storage is away, for it may lie there, nor
// found on one that is; once the storage is back it is.
func TestL_C27_ATitleIsNotFoundWhileAStorageIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		for _, own := range []bool{true, false} {
			w := newWorld(t)
			w.movie(film)
			w.moved()
			w.restored(folder(film, ""))
			top := w.two.Fast
			if own {
				top = w.two.Media
			}
			back := way.Take(t, w.two, top)
			w.pass()
			w.onTop(way.Name, w.two.Media, film)
			back()
			w.pass()
			w.onTop(way.Name+", back a moment ago", w.two.Media, film)
			w.later(searchLeast + time.Minute)
			w.pass()
			w.whole(way.Name + ", back")
			w.onTop(way.Name+", back", w.two.Fast, film)
		}
	}
}

// What is not whole on the other storage is not taken for the title.
func TestL_C27_AFolderThatIsNotWholeIsNotTheTitle(t *testing.T) {
	version := "versions/" + versionOf(film)
	for name, change := range map[string]func(t *testing.T, dir string) error{
		"no record":           func(_ *testing.T, dir string) error { return os.Remove(dir + "/item.json") },
		"no original":         func(_ *testing.T, dir string) error { return os.Remove(dir + "/" + version + "/original.mkv") },
		"a short original":    func(_ *testing.T, dir string) error { return os.Truncate(dir+"/"+version+"/original.mkv", 20) },
		"no playlist":         func(_ *testing.T, dir string) error { return os.Remove(dir + "/" + version + "/hls/master.m3u8") },
		"a short package":     func(_ *testing.T, dir string) error { return os.Truncate(dir+"/"+version+"/hls/master.m3u8", 1) },
		"no end of a package": func(_ *testing.T, dir string) error { return os.Remove(dir + "/" + version + "/.complete") },
	} {
		w := newWorld(t)
		w.movie(film)
		w.moved()
		w.restored(folder(film, ""))
		must(t, change(t, filepath.Join(w.two.Fast, folder(film, ""))))
		before := storagetest.Files(t, w.two.Fast)
		w.pass()
		w.onTop(name, w.two.Media, film)
		if storagetest.Files(t, w.two.Fast) != before {
			t.Errorf("%s: the files changed", name)
		}
	}
}

// A backup of the day of the move: the title is whole at both places, and lies where
// the catalog says.
func TestL_C27_ATitleOnTwoStorages(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.restored(folder(film, ""))
	w.pass()
	w.whole("both")
	w.onTop("both", w.two.Media, film)
}

// Where two other storages have it, it is the one whose record was written last.
func TestL_C27_ATitleOnTwoOtherStorages(t *testing.T) {
	for _, later := range []string{"fast", "large"} {
		w := newWorld(t)
		large := w.third()
		w.movie(film)
		w.moved()
		dir := filepath.Join(large, folder(film, ""))
		must(t, os.MkdirAll(filepath.Dir(dir), 0o755))
		must(t, os.CopyFS(dir, os.DirFS(filepath.Join(w.two.Fast, folder(film, "")))))
		day := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		for top, name := range map[string]string{w.two.Fast: "fast", large: "large"} {
			at := day
			if name == later {
				at = day.Add(time.Hour)
			}
			for _, file := range []string{"/item.json", "/metadata.json"} {
				must(t, os.Chtimes(filepath.Join(top, folder(film, ""))+file, at, at))
			}
		}
		w.restored(folder(film, ""))
		w.pass()
		var on string
		must(t, w.st.Pool().QueryRow(context.Background(), `SELECT s.name FROM com_nalet_katalog_items i
			JOIN com_nalet_katalog_storages s ON s.id = i.storage_id WHERE i.id = $1`, film).Scan(&on))
		if on != later {
			t.Errorf("it lies on %s, and the record on %s is the later one", on, later)
		}
	}
}

// third is a third storage, large.
func (w *world) third() string {
	w.t.Helper()
	const id = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	large := w.t.TempDir() + "/large"
	must(w.t, os.MkdirAll(large+"/.work", 0o755))
	w.two.Room(large, 1000*storagetest.GB, 500*storagetest.GB)
	w.exec(`INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ($1, 'large', false, 5, 'wait')`, id)
	_, err := storage.WriteMark(large, storage.Mark{Platform: storagetest.Platform, Storage: id, Name: "large"})
	must(w.t, err)
	var all []storage.Storage
	for _, d := range w.two.Set.All() {
		all = append(all, d.Storage)
	}
	w.two.Set.Put(storagetest.Platform, append(all, storage.Storage{ID: id, Name: "large", Root: large, LeaveFree: 5, WhenFull: storage.Wait}),
		w.cfg.WorkRoot, w.cfg.ArrivalsRoot)
	w.two.Ask(w.t)
	return large
}

// The old folder was being deleted when the backup was made, or after it: from its
// first file on the title is found at its new place.
func TestL_C27_ATitleWhoseOldFolderHalfWent(t *testing.T) {
	for nth := 2; nth < 6; nth++ {
		w := newWorld(t)
		w.movie(film)
		w.order(film, "fast")
		w.pass()
		w.later(Kept + time.Hour)
		if step := w.dies(nth); step != "one old file" {
			t.Fatalf("step %d is %q", nth, step)
		}
		w.restored(folder(film, ""))
		w.pass()
		w.whole("its old folder went in part")
		w.onTop("its old folder went in part", w.two.Fast, film)
	}
}

// What changed since the title was looked for is not written over, and one that
// others hold is looked for again an hour later.
func TestL_C27_ATitleThatChangesWhileItIsFound(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.restored(folder(film, ""))
	w.on("found", 1, func() {
		w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() WHERE item_id = $1`, film)
	})
	w.pass()
	w.onTop("changed", w.two.Media, film)
	w.goesOn()

	w.later(searchEvery + time.Hour)
	tx, err := w.st.Pool().Begin(context.Background())
	must(t, err)
	_, err = tx.Exec(context.Background(), `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, film)
	must(t, err)
	w.pass()
	must(t, tx.Rollback(context.Background()))
	w.onTop("held", w.two.Media, film)
	w.pass()
	w.onTop("held a moment ago", w.two.Media, film)
	w.later(searchLeast + time.Minute)
	w.pass()
	w.whole("found")
	w.onTop("found", w.two.Fast, film)
}

// Where an order stands, how much is done, and what it waits for in words.
func TestL_C27_WhereAnOrderStands(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.show(ep1, ep2)
	ctx := context.Background()
	stands := func(when, id, to, want string) {
		t.Helper()
		if is, err := w.s.State(ctx, id, to); err != nil || is != want {
			t.Errorf("%s: %q, %v, not %q", when, is, err, want)
		}
	}
	stands("not ordered", film, "fast", "")
	stands("where it lies", film, "media", "moved")
	stands("nobody's", "3f0c0000-0000-4000-8000-00000000dead", "fast", "")
	if _, err := w.s.State(ctx, film, "large"); code(err) != "NOT_FOUND" {
		t.Errorf("no storage: %v", err)
	}
	w.order(series, "fast")
	stands("ordered", series, "fast", "waiting")
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'damaged' WHERE item_id = $1`, ep1)
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET state = 'copying' WHERE item_id = $1`, ep2)
	stands("one waits", series, "fast", "waiting")
	w.pass()
	stands("one stays", series, "fast", "stays")
	stands("one that moved", ep2, "fast", "moved")
	w.order(ep1, "fast")
	w.pass()
	stands("all moved", series, "fast", "moved")
	stands("all moved, there before", series, "media", "")

	for _, c := range []struct {
		m           store.StorageMove
		done, waits string
	}{
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForTurn, Bytes: 100}, "", "turn"},
		{store.StorageMove{State: store.MoveCopying, Bytes: 100, Copied: 50, ReadBack: 30}, "40 %", ""},
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForHours, Bytes: 100, Copied: 100, ReadBack: 100}, "100 %", "hours"},
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForRoom}, "", "room"},
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForStorage}, "", "storage"},
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForNotMounted, ToName: "large"}, "", "large: not mounted"},
		{store.StorageMove{State: store.MoveStays, Reason: store.StaysFileGone}, "", "file gone"},
		{store.StorageMove{State: store.MoveStays, Reason: store.StaysNotPlain}, "", "not plain"},
		{store.StorageMove{State: store.MoveMoved, Bytes: 5}, "100 %", ""},
	} {
		if done, waits := Done(c.m), WaitsFor(c.m); done != c.done || waits != c.waits {
			t.Errorf("%+v: %q and %q", c.m, done, waits)
		}
	}
}
