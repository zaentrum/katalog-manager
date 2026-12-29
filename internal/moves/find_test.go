package moves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// storageOf is the name of the storage the catalog keeps the title id on, where there are
// more than two.
func (w *world) storageOf(id string) (name string) {
	w.t.Helper()
	must(w.t, w.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(s.name, 'media') FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_storages s ON s.id = i.storage_id WHERE i.id = $1`, id).Scan(&name))
	return name
}

// onTop is where each of the titles lies.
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

// What is taken for the title on another storage: its record, and what it plays. What was
// retired since the backup, or is only beside it, does not keep it from being found, and
// the log names it; no file changes either way.
func TestL_C27_WhatIsTakenForTheTitle(t *testing.T) {
	const sub = "a subtitle"
	version := "versions/" + versionOf(film)
	original, attached := version+"/original.mkv", version+"/subs/"+library.AttachedName(sha(sub), "de", false, false)
	without := func(rel string) func(*world, string) {
		return func(w *world, dir string) { must(w.t, os.Remove(dir+"/"+rel)) }
	}
	// taken has the version be its original, as one without a package is.
	taken := func(w *world) {
		w.exec(`UPDATE com_nalet_katalog_itemversions SET state = 'taken', packageid = NULL`)
		w.exec(`DELETE FROM com_nalet_katalog_playbackassets WHERE kind = 'packaged'`)
	}
	for _, c := range []struct {
		name  string
		do    func(w *world, dir string)
		is    bool
		lacks string
	}{
		{"it is whole", func(*world, string) {}, true, ""},
		{"no record", without("item.json"), false, ""},
		{"a record that is none", func(w *world, dir string) { must(w.t, os.Truncate(dir+"/item.json", 0)) }, false, ""},
		{"another title's record", func(w *world, dir string) { w.write(dir+"/item.json", `{"itemId": "`+other+`"}`) }, false, ""},
		{"no texts", without("metadata.json"), true, ""},
		{"another version's record", func(w *world, dir string) {
			w.write(dir+"/"+version+"/version.json", `{"versionId": "`+of(film, "9")+`"}`)
		}, false, ""},
		{"no playlist", without(version + "/hls/master.m3u8"), false, ""},
		{"a short package", func(w *world, dir string) { must(w.t, os.Truncate(dir+"/"+version+"/hls/master.m3u8", 1)) }, false, ""},
		{"no end of a package", without(version + "/.complete"), false, ""},
		{"no original beside a package", without(original), true, original},
		{"a short original", func(w *world, dir string) { must(w.t, os.Truncate(dir+"/"+original, 20)) }, false, ""},
		{"another original of the size", func(w *world, dir string) {
			b, err := os.ReadFile(dir + "/" + original)
			must(w.t, err)
			w.write(dir+"/"+original, strings.Repeat("x", len(b)))
		}, false, ""},
		{"an original that is a link", func(w *world, dir string) {
			must(w.t, os.Rename(dir+"/"+original, dir+"/film.mkv"))
			must(w.t, os.Symlink(dir+"/film.mkv", dir+"/"+original))
		}, false, ""},
		{"no attached subtitle", func(w *world, _ string) {
			w.exec(`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path) VALUES ('sub1', $1, $2)`, film, w.two.Media+"/"+folder(film, "")+"/"+attached)
		}, true, attached},
		{"a version that is its original", func(w *world, _ string) { taken(w) }, true, ""},
		{"a version that is its original, without it", func(w *world, dir string) { taken(w); without(original)(w, dir) }, false, ""},
		{"another version's record beside its original", func(w *world, dir string) {
			taken(w)
			w.write(dir+"/"+version+"/version.json", `{"versionId": "`+of(film, "9")+`"}`)
		}, false, ""},
		{"a file elsewhere", func(w *world, _ string) {
			w.exec(`UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere/film.mkv' WHERE kind = 'primary'`)
		}, false, ""},
		{"among the copies alone", func(w *world, dir string) {
			must(w.t, os.MkdirAll(w.two.Fast+"/.work/moving", 0o755))
			must(w.t, os.Rename(dir, w.two.Fast+"/.work/moving/"+film))
		}, false, ""},
		{"in the trash alone", func(w *world, dir string) {
			must(w.t, os.MkdirAll(w.two.Fast+"/.work/trash/20260101", 0o755))
			must(w.t, os.Rename(dir, w.two.Fast+"/.work/trash/20260101/moved-"+film+"-x"))
		}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.moved()
			w.restored(folder(film, ""))
			c.do(w, filepath.Join(w.two.Fast, folder(film, "")))
			w.s.swept = time.Now() // a copy nobody wants goes with another pass
			before, said := storagetest.Files(t, w.two.Fast), logged(t)
			must(t, w.s.search(context.Background()))
			want := ""
			if c.is {
				w.onTop("found", w.two.Fast, film)
				want = "found on fast"
				if c.lacks != "" {
					want += ", without what the catalog still names: " + c.lacks
				}
				want += "\n"
			} else {
				w.onTop("not found", w.two.Media, film)
			}
			if is := said.String(); !strings.HasSuffix(is, want) || want == "" && is != "" {
				t.Errorf("the log says %q, not %q", is, want)
			}
			if storagetest.Files(t, w.two.Fast) != before {
				t.Error("the files changed")
			}
		})
	}
}

// The episodes a file covers are found with it, each by its own record.
func TestL_C27_TheEpisodesOfOneFileAreFound(t *testing.T) {
	for _, whole := range []bool{true, false} {
		w := newWorld(t)
		w.show(ep1)
		storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
		w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
		record := filepath.Join(w.two.Media, folder(ep2, series), "item.json")
		w.write(record, `{"itemId": "`+ep2+`"}`)
		w.moved()
		w.restored(seriesFolder, folder(ep1, series), folder(ep2, series))
		if !whole {
			w.write(w.two.OnFast(record), `{"itemId": "`+other+`"}`)
		}
		w.pass()
		n, want := w.count(`SELECT count(*) FROM com_nalet_katalog_items WHERE storage_id = $1`, storagetest.FastID), 3
		if !whole {
			want = 1 // the series
		}
		if n != want {
			t.Errorf("whole %t: %d titles are on fast, not %d", whole, n, want)
		}
	}
}

// What happens between the look at a title's folder and its new storage: where the storage
// it was found on went away, where it lies on its own again, and where it got another one,
// it does not get the one it was found on.
func TestL_C27_WhatHappensWhileATitleIsFound(t *testing.T) {
	for _, way := range storagetest.Ways {
		w := newWorldThat(t, way.Name)
		w.movie(film)
		w.moved()
		w.restored(folder(film, ""))
		back := func() {}
		met := w.on("found", 1, func() { back = way.Take(t, w.two, w.two.Fast) })
		w.pass()
		w.onTop(way.Name, w.two.Media, film)
		back()
		w.goesOn()
		for range 20 {
			w.later(searchLeast + time.Minute)
			w.pass()
			if w.lies(film) == w.two.Fast {
				break
			}
		}
		if w.whole(way.Name + ", back"); !*met {
			t.Errorf("%s: it was not found", way.Name)
		}
		w.onTop(way.Name+", back", w.two.Fast, film)
	}

	w := newWorld(t)
	dir := w.movie(film)
	w.moved()
	w.restored(folder(film, ""))
	w.on("found", 1, func() {
		must(t, os.MkdirAll(filepath.Dir(dir), 0o755))
		must(t, os.CopyFS(dir, os.DirFS(w.two.OnFast(dir))))
	})
	w.pass()
	w.onTop("it lies there again", w.two.Media, film)

	w = newWorld(t)
	w.third()
	w.movie(film)
	w.moved()
	w.restored(folder(film, ""))
	w.on("found", 1, func() {
		w.exec(`UPDATE com_nalet_katalog_items SET storage_id = (SELECT id FROM com_nalet_katalog_storages WHERE name = 'large') WHERE id = $1`, film)
	})
	w.pass()
	if is := w.storageOf(film); is != "large" {
		t.Errorf("it got another storage meanwhile, and lies on %s", is)
	}
}

// Where the storage with the later one of two copies goes away while that is looked at, the
// earlier one is not taken for the title: it is looked for again.
func TestL_C27_AStorageThatGoesAwayWhileAVersionIsChecked(t *testing.T) {
	w := newWorldThat(t, notAnswering)
	large := w.third()
	w.movie(film)
	w.moved()
	dir := filepath.Join(large, folder(film, ""))
	must(t, os.MkdirAll(filepath.Dir(dir), 0o755))
	must(t, os.CopyFS(dir, os.DirFS(filepath.Join(w.two.Fast, folder(film, "")))))
	later := time.Now().Add(time.Hour)
	must(t, os.Chtimes(dir+"/item.json", later, later))
	w.restored(folder(film, ""))
	back := w.two.Hold(func(_, path string) bool {
		return strings.HasPrefix(path, dir) && filepath.Base(path) == library.PackageFile
	})
	w.pass()
	if is := w.storageOf(film); is != "media" {
		t.Errorf("it was found on %s while large was away", is)
	}
	back()
	for range 20 {
		storagetest.Answers(w.two.Set, large)
		w.later(searchLeast + time.Minute)
		w.pass()
		if w.storageOf(film) != "media" {
			break
		}
	}
	if is := w.storageOf(film); is != "large" {
		t.Errorf("it lies on %s, and the later record on large", is)
	}
}

// Once a title is found the orders it has no use for any more end: one to where it is, and
// one that stays as its file was gone. One to another storage goes on from there.
func TestL_C27_TheOrdersOfATitleThatIsFound(t *testing.T) {
	for _, c := range []struct{ to, state, reason, want string }{
		{"fast", store.MoveWaiting, store.MoveForTurn, ""},
		{"fast", store.MoveCopying, "", ""},
		{"fast", store.MoveStays, store.StaysDamaged, ""},
		{"large", store.MoveStays, store.StaysFileGone, ""},
		{"large", store.MoveStays, store.StaysDamaged, "stays damaged"},
		{"large", store.MoveWaiting, store.MoveForTurn, "moved"},
	} {
		for _, placed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s %s %s, placed %t", c.to, c.state, c.reason, placed), func(t *testing.T) {
				w := newWorld(t)
				w.third()
				w.movie(film)
				w.moved()
				w.later(-Kept - time.Hour) // it is today again: an old folder stays its day
				w.restored(folder(film, ""))
				w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, reason, folders, placed, bytes)
					VALUES ('of the backup', $1, $2, (SELECT id FROM com_nalet_katalog_storages WHERE name = $3), $4, NULLIF($5, ''), ARRAY[$6], $7, 100)`,
					film, storagetest.MediaID, c.to, c.state, c.reason, folder(film, ""), placed)
				w.exec(`INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, bytes, askedfor, askedby, renewedat)
					SELECT 'p1', "to", item_id, 100, 'move', 'katalog-manager', now() FROM com_nalet_katalog_storagemoves WHERE state = 'copying'`)
				before := storagetest.Files(t, w.two.Fast)
				w.pass()
				w.moves(film, c.want)
				if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE "from" = $1`, storagetest.FastID); c.want != "" && n != 1 {
					t.Error("it does not go from where the title is")
				}
				on := "fast"
				if c.want == store.MoveMoved {
					on = "large"
				}
				if is := w.storageOf(film); is != on {
					t.Errorf("it lies on %s, not on %s", is, on)
				}
				if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
					t.Errorf("%d places are promised", n)
				}
				if storagetest.Files(t, w.two.Fast) != before {
					t.Error("the files on fast changed")
				}
				w.pass()
				if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE state = 'over'`); n != 0 {
					t.Error("a move that is over is there still")
				}
			})
		}
	}
}

// Where the copy of an ended move is all there is of a title it is the title from then on:
// it stays at its place, and the move is over.
func TestL_C27_TheCopyOfAnEndedMoveIsFound(t *testing.T) {
	w := newWorld(t)
	dir := w.left()
	must(t, os.RemoveAll(dir))
	for range 2 {
		w.pass()
		w.isAt("found") // nothing is in the trash
		w.whole("found")
		w.onTop("found", w.two.Fast, film)
		w.later(25 * time.Hour)
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		t.Errorf("%d moves are left", n)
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

// What changed since a folder was listed is no title that is gone: each that is not there
// is asked for again, one that has no whole version any more, and one that got the storage
// it lies on.
func TestL_C27_WhatChangesWhileTheTitlesAreLookedFor(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.moved()
	w.restored(folder(film, ""), folder(other, ""))
	said := logged(t)
	n := 0
	w.s.at = func(step string) {
		if step != "not there" {
			return
		}
		if n++; n == 1 { // film is; the other one is to be looked at next
			w.exec(`DELETE FROM com_nalet_katalog_itemversions WHERE item_id = $1`, film)
			w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $2 WHERE id = $1`, other, storagetest.FastID)
			w.exec(`UPDATE com_nalet_katalog_itemversions SET dir = $2 || substr(dir, length($1) + 1)`, w.two.Media, w.two.Fast)
		}
	}
	w.pass()
	if n != 2 || said.Len() > 0 || w.s.searchAgain {
		t.Errorf("%d were not there; again %t; it says:\n%s", n, w.s.searchAgain, said)
	}
}

// Folders that can't be listed, and titles that can't be looked at, are one line of the
// log for each storage, once.
func TestL_C27_TitlesThatCantBeLookedAt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.moved()
	w.restored(folder(film, ""), folder(other, ""))
	said := logged(t)
	top := w.two.Media + "/movies/3f"
	must(t, os.MkdirAll(top, 0o755))
	must(t, os.Chmod(top, 0))
	defer func() { _ = os.Chmod(top, 0o755) }()
	for range 2 {
		w.pass()
		w.later(25 * time.Hour)
	}
	if n := strings.Count(said.String(), "\n"); n != 1 || !strings.Contains(said.String(), "moves: titles can't be looked for on media: 3, one of them: ") {
		t.Errorf("it says:\n%s", said)
	}
	w.onTop("nobody knows whether they are there", w.two.Media, film, other)
	must(t, os.Chmod(top, 0o755))
	w.pass()
	w.whole("they are not there")
	w.onTop("they are not there", w.two.Fast, film, other)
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
		if _, _, err := s.State(ctx, series, "fast"); err != nil { // what is asked once
			t.Fatal(err)
		}
		sent.Take()
		if is, _, err := s.State(ctx, series, "fast"); err != nil || is != store.MoveWaiting {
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

// What changed since the title was looked for is not written over: it is looked for again
// an hour later, and so is one that others hold; nothing is said of it.
func TestL_C27_ATitleThatChangesWhileItIsFound(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.restored(folder(film, ""))
	w.on("found", 1, func() {
		w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() WHERE item_id = $1`, film)
	})
	said := logged(t)
	w.pass()
	w.onTop("changed", w.two.Media, film)
	if said.Len() > 0 {
		t.Errorf("it says:\n%s", said)
	}
	w.goesOn()
	w.pass()
	w.onTop("changed a moment ago", w.two.Media, film)

	w.later(searchLeast + time.Minute)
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
		is, over, err := w.s.State(ctx, id, to)
		if is = strings.TrimSpace(is + " " + over); err != nil || is != want {
			t.Errorf("%s: %q, %v, not %q", when, is, err, want)
		}
	}
	stands("not ordered", film, "fast", "stays ended")
	stands("where it lies", film, "media", "moved")
	stands("nobody's", "3f0c0000-0000-4000-8000-00000000dead", "fast", "stays removed")
	if _, _, err := w.s.State(ctx, film, "large"); code(err) != "NOT_FOUND" {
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
	stands("all moved, there before", series, "media", "stays ended")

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
	stands("ended", film, "fast", "stays ended")
	w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state) VALUES ('over', $1, $2, $3, 'over')`,
		film, storagetest.MediaID, storagetest.FastID)
	stands("ended, and its copy to be seen to", film, "fast", "stays ended")
	w.exec(`DELETE FROM com_nalet_katalog_storagemoves WHERE id = 'over'`)
	w.order(film, "fast")
	w.removed(film)
	stands("removed", film, "fast", "stays removed")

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
