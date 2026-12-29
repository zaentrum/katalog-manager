package moves

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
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
			w := newWorldThat(t, way.Name)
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
			for range 20 { // on a busy machine one may count as away once more
				w.later(searchLeast + time.Minute)
				w.pass()
				if w.lies(film) == w.two.Fast {
					break
				}
			}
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

// The service stopped in the middle of the deletion of an old folder, and an older
// backup was restored then: the title, an older version of it too, is found whole at
// its new place, for at its old one lies nothing of it.
func TestL_C27_ATitleWhoseOldFolderHalfWent(t *testing.T) {
	for _, c := range []struct {
		step string
		nth  int
	}{{"taken away", 1}, {"one old file", 1}, {"one old file", 12}} {
		w := newWorld(t)
		dir := w.movie(film)
		older := of(film, "9")
		librarytest.WriteVersion(t, library.VersionDir(dir, older), librarytest.Version{VersionID: older, PackageID: of(film, "8"),
			SourceIDs: []string{sourceOf(film)}, CreatedAt: "2026-02-01T12:00:00Z"})
		w.keep(folder(film, ""))
		w.order(film, "fast")
		w.pass()
		w.whole("moved")
		w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat, createdat)
			VALUES ($1, $2, ARRAY[$3], 'superseded', $4, $5, '2026-02-01', '2026-02-01')`, older, film, sourceOf(film), of(film, "8"),
			library.VersionDir(w.two.OnFast(dir), older)) // one that is replaced holds up a move
		w.later(Kept + time.Hour)
		w.diesAt(c.step, c.nth)
		w.gone(c.step, w.two.Media, folder(film, ""))
		w.restored(folder(film, ""))
		w.pass()
		w.whole("its old folder went in part")
		w.onTop("its old folder went in part", w.two.Fast, film)
	}
}

// logs is what is logged from now on.
func logs(t *testing.T) *bytes.Buffer {
	var said bytes.Buffer
	log.SetOutput(&said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &said
}

// again is restored of a catalog whose service runs on.
func (w *world) again(rels ...string) {
	w.t.Helper()
	s := w.s
	w.restored(rels...)
	w.s = s
}

// The daily search keeps to the hours titles move in; the one at the start does not,
// nor does the one after a storage came back.
func TestL_C27_TheHoursOfTheSearch(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.clock(12)
	const closed = "14:00-15:00"
	w.set("library.move.window", closed)
	w.restored(folder(film, ""))
	w.pass()
	w.onTop("at the start", w.two.Fast, film)

	w.again(folder(film, ""))
	w.later(24 * time.Hour)
	w.pass()
	w.onTop("a day later, not in its hours", w.two.Media, film)
	w.set("library.move.window", "")
	w.pass()
	w.onTop("a day later, in its hours", w.two.Fast, film)

	w.set("library.move.window", closed)
	w.again(folder(film, ""))
	w.s.searchedOn = []string{storagetest.MediaID} // fast was away then
	w.later(searchLeast + time.Minute)
	w.pass()
	w.onTop("a storage came back", w.two.Fast, film)
}

// A storage that went away in the middle of the search, and was back at its end,
// counts as not searched.
func TestL_C27_AStorageThatWentAwayDuringTheSearch(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.moved()
	w.restored(folder(film, ""), folder(other, ""))
	back, n := func() {}, 0
	w.s.at = func(step string) {
		if step == "not there" {
			if n++; n == 1 {
				back = storagetest.Ways[0].Take(t, w.two, w.two.Fast)
				_ = w.two.Set.Named("fast").Ask(context.Background())
			} else if n == 2 {
				back()
			}
		}
	}
	w.pass()
	w.goesOn()
	w.onTop("fast was away", w.two.Media, film)
	w.onTop("fast was back", w.two.Fast, other)
	w.pass()
	w.onTop("a moment later", w.two.Media, film)
	w.later(searchLeast + time.Minute)
	w.pass()
	w.whole("an hour later")
	w.onTop("an hour later", w.two.Fast, film)
}

// What changed since the titles were listed is no title that is gone: each that is not
// there is asked for again, one that got another version, and one that was moved.
func TestL_C27_WhatChangesWhileTheTitlesAreLookedFor(t *testing.T) {
	const third = "3f0c0000-0000-4000-8000-000000000003"
	w := newWorld(t)
	w.movie(film)
	dir := w.movie(other)
	moves := w.movie(third)
	w.restored()
	said := logs(t)
	must(t, os.Rename(w.two.Media+"/"+folder(film, ""), w.two.Media+"/"+folder(film, "")+".away"))
	met := w.on("not there", 1, func() { // film is; the others are listed and not looked at yet
		was, is := library.VersionDir(dir, versionOf(other)), library.VersionDir(dir, of(other, "9"))
		must(t, os.Rename(was, is))
		w.exec(`UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE item_id = $1`, other, is)
		must(t, os.MkdirAll(filepath.Dir(w.two.OnFast(moves)), 0o755))
		must(t, os.Rename(moves, w.two.OnFast(moves)))
		w.exec(`UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE item_id = $1`, third, library.VersionDir(w.two.OnFast(moves), versionOf(third)))
		w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $2 WHERE id = $1`, third, storagetest.FastID)
	})
	w.pass()
	if n := strings.Count(said.String(), "\n"); !*met || n != 1 || !strings.Contains(said.String(), "moves: 1 titles are not on their storage") {
		t.Errorf("it says:\n%s", said)
	}
}

// Titles that can't be looked at on a storage are one line of the log, once.
func TestL_C27_TitlesThatCantBeLookedAt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	said := logs(t)
	top := w.two.Media + "/movies/3f"
	must(t, os.Chmod(top, 0))
	defer func() { _ = os.Chmod(top, 0o755) }()
	for range 2 {
		w.pass()
		w.later(25 * time.Hour)
	}
	if n := strings.Count(said.String(), "\n"); n != 1 || !strings.Contains(said.String(), "moves: 2 titles can't be looked for on media, title "+film) {
		t.Errorf("it says:\n%s", said)
	}
	must(t, os.Chmod(top, 0o755))
	w.pass()
	w.whole("they are there")
}

// What a wait asks every few seconds, the page of a title's moves and their end take as
// many statements for a series of 1,000 episodes as for one of a single episode.
func TestL_C27_AskingForALongSeriesIsCheap(t *testing.T) {
	ctx := context.Background()
	asked := map[int][]int{}
	for _, n := range []int{1, 1000} {
		w := newWorld(t)
		storetest.AddItem(t, w.st, series, "series", "Caminandes", "")
		w.exec(`INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, seasonnumber, episodenumber, createdat, modifiedat)
			SELECT '5e1e0000-0000-4000-8000-1' || lpad(n::text, 11, '0'), 'episode', 'Episode', $1, 1, n, now(), now() FROM generate_series(1, $2) n`, series, n)
		if moves := w.order(series, "fast"); len(moves) != n+1 {
			t.Fatalf("%d moves", len(moves))
		}
		st, sent := storetest.Counted(t, w.st)
		s := New(st, w.cfg)
		if _, err := s.State(ctx, series, "fast"); err != nil { // what is asked once
			t.Fatal(err)
		}
		sent.Take()
		if is, err := s.State(ctx, series, "fast"); err != nil || is != store.MoveWaiting {
			t.Errorf("%q, %v", is, err)
		}
		asked[n] = append(asked[n], len(sent.Take()))
		if _, total, _, err := s.List(ctx, series, "fast", store.MoveFilter{}); err != nil || int(total) != n+1 {
			t.Errorf("%d moves, %v", total, err)
		}
		asked[n] = append(asked[n], len(sent.Take()))
		must(t, s.End(ctx, series))
		asked[n] = append(asked[n], len(sent.Take()))
		if left := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); left != 0 {
			t.Errorf("%d moves are left", left)
		}
	}
	t.Logf("statements for the state, a page and the end: %v", asked[1000])
	if !slices.Equal(asked[1], asked[1000]) || asked[1000][0] != 1 || asked[1000][1] != 3 {
		t.Errorf("statements: %v", asked)
	}
}

// A file in the folder of an episode another's file covers is told with that
// episode's id before it, one of the copy as the file it is of, and one that lies
// nowhere in the title by its name, but for what failed: that may be no file of it.
func TestL_C27_TheFileOfATitleThatStays(t *testing.T) {
	r := &run{ids: []string{ep1, ep2}, src: []string{"/srv/media/" + folder(ep1, series), "/srv/media/" + folder(ep2, series)},
		at:  []string{"/srv/fast/.work/moving/" + ep1, "/srv/fast/.work/moving/" + ep2},
		dst: []string{"/srv/fast/" + folder(ep1, series), "/srv/fast/" + folder(ep2, series)}}
	for path, want := range map[string][2]string{
		"": {"", ""}, r.src[0] + "/item.json": {"item.json", "item.json"},
		r.src[1] + "/metadata/a.jpg":  {ep2 + "/metadata/a.jpg", ep2 + "/metadata/a.jpg"},
		r.at[0] + "/versions/v/a.mkv": {"versions/v/a.mkv", "versions/v/a.mkv"},
		part(r.at[1] + "/item.json"):  {ep2 + "/item.json", ep2 + "/item.json"},
		r.dst[0] + "/item.json":       {"item.json", "item.json"},
		r.src[0]:                      {ep1, ""}, "/srv/media/elsewhere/film.mkv": {"film.mkv", ""}, "/srv/fast/.work/moving": {"moving", ""},
	} {
		if is, failed := r.inFolder(path), r.within(path); is != want[0] || failed != want[1] {
			t.Errorf("%s: %q and %q, not %q", path, is, failed, want)
		}
	}
	for path, err := range map[string]error{
		"/a": fmt.Errorf("x: %w", &fs.PathError{Op: "read", Path: "/a", Err: fs.ErrPermission}),
		"/b": &os.LinkError{Op: "rename", Old: "/b", New: "/c", Err: fs.ErrPermission}, "": errors.New("another"),
	} {
		if is := pathOf(err); is != path {
			t.Errorf("%v: %q", err, is)
		}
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
	stands("not ordered", film, "fast", "stays")
	stands("where it lies", film, "media", "moved")
	stands("nobody's", "3f0c0000-0000-4000-8000-00000000dead", "fast", "stays")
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
	stands("all moved, there before", series, "media", "stays")

	// It stayed once, and was found there later, as after a restore.
	w.order(film, "fast")
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'damaged' WHERE item_id = $1`, film)
	stands("it stays", film, "fast", "stays")
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $2 WHERE id = $1`, film, storagetest.FastID)
	stands("it lies there, whatever the row says", film, "fast", "moved")
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET state = 'waiting', reason = 'turn' WHERE item_id = $1`, film)
	stands("it lies there, and its move waits still", film, "fast", "moved")
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = NULL WHERE id = $1`, film)
	must(t, w.s.End(ctx, film))
	stands("ended", film, "fast", "stays")
	w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state) VALUES ('over', $1, $2, $3, 'over')`,
		film, storagetest.MediaID, storagetest.FastID)
	stands("ended, and its copy to be seen to", film, "fast", "stays")
	w.exec(`DELETE FROM com_nalet_katalog_storagemoves WHERE id = 'over'`)
	w.order(film, "fast")
	w.removed(film)
	stands("removed", film, "fast", "stays")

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
		{store.StorageMove{State: store.MoveStays, Reason: store.StaysNotAFile}, "", "not a file"},
		{store.StorageMove{State: store.MoveWaiting, Reason: store.MoveForRetry}, "", "another try"},
		{store.StorageMove{State: store.MoveStays, Reason: store.StaysFailed}, "", "failed"},
		{store.StorageMove{State: store.MoveMoved, Bytes: 5}, "100 %", ""},
	} {
		if done, waits := Done(c.m), WaitsFor(c.m); done != c.done || waits != c.waits {
			t.Errorf("%+v: %q and %q", c.m, done, waits)
		}
	}
}
