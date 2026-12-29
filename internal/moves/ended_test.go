package moves

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What an ended move left at its title's new place goes into the trash there only where
// it surely is a copy: where the title is whole on the storage the catalog names, or was
// removed.

// isAt is how many files lie at the place of film on fast, and fails the test where one
// lies in the trash there.
func (w *world) isAt(when string) int {
	w.t.Helper()
	if in := w.trash(w.two.Fast); len(in) > 0 {
		w.t.Fatalf("%s: the trash of fast holds %v", when, in)
	}
	return len(w.files(filepath.Join(w.two.Fast, folder(film, ""))))
}

// An older backup of the catalog knows of a move that was ended, or that waited and is
// ended then, and the title lies on fast since, and only there: it is not touched,
// whatever changed of it since and whether fast is there or comes back.
func TestL_C27_AnEndedMoveOfAnOlderBackup(t *testing.T) {
	for name, do := range map[string]func(w *world, dir string) (then func()){
		"fast is there": func(*world, string) func() { return func() {} },
		"fast comes back": func(w *world, _ string) func() {
			return storagetest.Ways[0].Take(w.t, w.two, w.two.Fast)
		},
		"it got another version since": func(w *world, dir string) func() {
			must(w.t, os.Rename(library.VersionDir(dir, versionOf(film)), library.VersionDir(dir, of(film, "9"))))
			return func() {}
		},
		"its original was retired since": func(w *world, dir string) func() {
			must(w.t, os.Remove(library.VersionDir(dir, versionOf(film))+"/original.mkv"))
			return func() {}
		},
	} {
		for _, state := range []string{store.MoveOver, store.MoveWaiting} {
			t.Run(name+", "+state, func(t *testing.T) {
				w := newWorld(t)
				w.movie(film)
				w.moved()
				w.restored(folder(film, ""))
				w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, reason, folders, placed, bytes)
					VALUES ('of the backup', $1, $2, $3, $4::text, CASE WHEN $4::text = 'waiting' THEN 'work' END, ARRAY[$5], true, 100)`,
					film, storagetest.MediaID, storagetest.FastID, state, folder(film, ""))
				w.s.rest = time.Hour
				dir := filepath.Join(w.two.Fast, folder(film, ""))
				then := do(w, dir)
				w.pass()
				then()
				had := w.isAt("once it is there")
				if err := w.s.End(context.Background(), film); err != nil && code(err) != "NOT_FOUND" {
					t.Fatal(err)
				}
				for _, d := range []time.Duration{time.Minute, 2 * time.Hour, 2 * time.Hour, 25 * time.Hour} {
					w.later(d)
					w.pass()
				}
				if n := w.isAt("a day later"); n != had || n == 0 {
					t.Errorf("%d of %d files are there", n, had)
				}
			})
		}
	}
}

// left has the copy of film be left at its place on fast by a move that is ended, in the
// middle of the day, and is the folder of the title itself.
func (w *world) left() (dir string) {
	w.t.Helper()
	dir = w.movie(film)
	w.clock(12)
	w.leaves()
	return dir
}

func (w *world) leaves() {
	w.t.Helper()
	w.order(film, "fast")
	w.diesAt("renamed", 1)
	must(w.t, w.s.End(context.Background(), film))
	w.s.rest = time.Hour
}

// Whatever the catalog names in the title's folder and is not there, or is another, keeps
// the copy: it is looked at again an hour later, not before, and the log says once which
// file is missing where. Once it is there again the copy goes.
func TestL_C27_WhatIsMissingAtHomeKeepsTheCopy(t *testing.T) {
	const sub, styled = "a subtitle", "a script"
	version := "/versions/" + versionOf(film)
	attached := version + "/subs/" + library.AttachedName(sha(sub), "de", false, false)
	other9 := "/versions/" + of(film, "9")
	away := func(rel string) func(*world, string) {
		return func(w *world, dir string) { must(w.t, os.Rename(dir+rel, dir+rel+".away")) }
	}
	for _, c := range []struct {
		name, file string
		do         func(w *world, dir string)
	}{
		{"no record", "/item.json", away("/item.json")},
		{"another title's record", "/item.json", func(w *world, dir string) {
			away("/item.json")(w, dir)
			w.write(dir+"/item.json", `{"itemId": "`+other+`"}`)
		}},
		{"a record that is none", "/item.json", func(w *world, dir string) {
			away("/item.json")(w, dir)
			w.write(dir+"/item.json", "\x00\x00")
		}},
		{"no original", version + "/original.mkv", away(version + "/original.mkv")},
		{"another original of the size", version + "/original.mkv", func(w *world, dir string) {
			b, err := os.ReadFile(dir + version + "/original.mkv")
			must(w.t, err)
			away(version+"/original.mkv")(w, dir)
			w.write(dir+version+"/original.mkv", strings.Repeat("x", len(b)))
		}},
		{"an original that is a link", version + "/original.mkv", func(w *world, dir string) {
			away(version+"/original.mkv")(w, dir)
			must(w.t, os.Symlink(dir+version+"/original.mkv.away", dir+version+"/original.mkv"))
		}},
		{"no segment", version + "/hls/v0/seg0.m4s", away(version + "/hls/v0/seg0.m4s")},
		{"no end of a package", version + "/.complete", away(version + "/.complete")},
		{"another version's folder", version + "/version.json", func(w *world, dir string) {
			away(version)(w, dir)
			librarytest.WriteVersion(w.t, dir+version, librarytest.Version{VersionID: of(film, "8"), PackageID: of(film, "c"),
				SourceIDs: []string{sourceOf(film)}, CreatedAt: "2026-03-01T12:00:00Z"})
			must(w.t, os.Link(dir+version+".away/original.mkv", dir+version+"/original.mkv"))
			w.write(dir+attached, sub)
		}},
		{"no attached subtitle", attached, away(attached)},
		{"another attached subtitle", attached, func(w *world, dir string) {
			away(attached)(w, dir)
			w.write(dir+attached, "another one")
		}},
		{"no script of a subtitle", version + "/subs/a.ass", away(version + "/subs/a.ass")},
		{"no version that is replaced", other9, away(other9)},
		{"no folder at all", "/item.json", away("")},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			dir := w.left()
			w.write(dir+attached, sub)
			w.write(dir+version+"/subs/a.ass", styled) // it is no file of the package
			w.exec(`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, styledpath) VALUES ('sub1', $1, $2, NULLIF($3, ''))`, film,
				dir+attached, map[bool]string{true: dir + version + "/subs/a.ass"}[strings.Contains(c.name, "script")])
			if !strings.Contains(c.name, "script") {
				must(t, os.Remove(dir+version+"/subs/a.ass"))
			}
			librarytest.WriteVersion(t, dir+other9, librarytest.Version{VersionID: of(film, "9"), PackageID: of(film, "7"),
				SourceIDs: []string{sourceOf(film)}, CreatedAt: "2026-02-01T12:00:00Z"})
			w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat, createdat)
				VALUES ($1, $2, ARRAY[$3], 'superseded', $4, $5, '2026-02-01', '2026-02-01')`, of(film, "9"), film, sourceOf(film), of(film, "7"), dir+other9)
			w.keep(folder(film, ""))
			had := w.isAt("ended")
			w.s.searched, w.s.searchedOn = w.s.now(), w.s.connected() // else what is not there at all is found on fast
			c.do(w, dir)
			said := logged(t)
			kept := func(when string) {
				t.Helper()
				w.pass()
				if n := w.isAt(when); n != had || n == 0 {
					t.Fatalf("%s: %d of %d files are there", when, n, had)
				}
			}
			kept("the first look")
			kept("at once")
			if n := strings.Count(said.String(), "stays for now"); n != 1 || !strings.Contains(said.String(), "not whole on media: "+dir+c.file) {
				t.Errorf("the log says:\n%s", said)
			}
			back := dir + c.file
			if strings.Contains(c.name, "version's folder") {
				back = dir + version
			} else if strings.Contains(c.name, "at all") {
				back = dir
			}
			must(t, os.RemoveAll(back))
			must(t, os.Rename(back+".away", back))
			w.later(59 * time.Minute)
			kept("within the hour")
			w.later(time.Minute)
			if c.name == "no script of a subtitle" { // the package lists no such file
				return
			}
			w.pass()
			w.gone("it is whole again", w.two.Fast, folder(film, ""))
			if in := w.trash(w.two.Fast); len(in) != 1 || len(w.files(in[0])) != had {
				t.Errorf("the trash holds %v; the log:\n%s", in, said)
			}
			if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
				t.Errorf("%d rows are left", n)
			}
			w.whole("the copy went")
		})
	}
}

// A title the catalog has no row of keeps its copy, unless it was removed; and it keeps it
// then too while an episode its file covered is in the catalog.
func TestL_C27_TheCopyOfATitleTheCatalogDoesNotKnow(t *testing.T) {
	w := newWorld(t)
	w.left()
	w.removed(film)
	w.exec(`DELETE FROM com_nalet_katalog_deleteditems`)
	w.pass()
	if w.isAt("the catalog does not know it") == 0 {
		t.Fatal("its copy went")
	}
	w.exec(`INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby) VALUES ($1, 'movie', 'Sintel', 'ada')`, film)
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET folders = folders || $1::text`, folder(ep2, series))
	storetest.AddItem(t, w.st, series, "series", "Caminandes", "")
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.later(time.Hour)
	w.pass()
	if w.isAt("an episode of its file is in the catalog") == 0 {
		t.Fatal("its copy went")
	}
	w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, ep2)
	w.later(time.Hour)
	w.pass()
	w.gone("it was removed", w.two.Fast, folder(film, ""))
}

// Where the catalog has no file of the title at all, nothing says that a version in the
// copy is needless; what can be written anew is.
func TestL_C27_TheCopyOfATitleWithoutAFile(t *testing.T) {
	w := newWorld(t)
	dir := w.left()
	for _, table := range []string{"playbackassets", "itemversions", "itemsources"} {
		w.exec(`DELETE FROM com_nalet_katalog_`+table+` WHERE item_id = $1`, film)
	}
	w.pass()
	if w.isAt("the catalog has no file of it") == 0 {
		t.Fatal("its copy went, with a version in it")
	}
	must(t, os.RemoveAll(w.two.OnFast(dir)+"/versions"))
	w.later(time.Hour)
	w.pass()
	w.gone("there is no version in it", w.two.Fast, folder(film, ""))
}

// A copy the catalog has a file in stays, however whole the title is at home.
func TestL_C27_TheCopyOfATitleWithAFileOnRecord(t *testing.T) {
	w := newWorld(t)
	dir := w.left()
	w.exec(`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path) VALUES ('sub1', $1, $2)`, film, w.two.OnFast(dir)+"/metadata/poster.jpg")
	w.pass()
	if w.isAt("a file in it is on record") == 0 {
		t.Fatal("its copy went")
	}
	w.exec(`DELETE FROM com_nalet_katalog_subtitleassets WHERE id = 'sub1'`)
	w.later(time.Hour)
	w.pass()
	w.gone("none is", w.two.Fast, folder(film, ""))
}

// Of the episodes one file covers each has a folder: where one of them is not whole at
// home, the copy of none goes.
func TestL_C27_TheCopyOfEpisodesOfOneFile(t *testing.T) {
	w := newWorld(t)
	w.show(ep1)
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
	record := filepath.Join(w.two.Media, folder(ep2, series), "item.json")
	w.write(record, `{"itemId": "`+ep2+`"}`)
	w.clock(12)
	w.order(ep1, "fast")
	w.diesAt("renamed", 1)
	must(t, w.s.End(context.Background(), ep1))
	w.s.rest = time.Hour
	must(t, os.Rename(record, record+".away"))
	w.pass()
	for _, id := range []string{ep1, ep2} {
		if len(w.files(filepath.Join(w.two.Fast, folder(id, series)))) == 0 {
			t.Fatalf("the copy of %s went", id)
		}
	}
	must(t, os.Rename(record+".away", record))
	w.later(time.Hour)
	w.pass()
	w.gone("whole", w.two.Fast, folder(ep1, series))
	w.gone("whole", w.two.Fast, folder(ep2, series))
}

// Before the copy goes the storage it lies on, and the title's own, are asked for their
// marks: where one went away since, nothing goes.
func TestL_C27_TheStoragesOfAnEndedMoveAreAsked(t *testing.T) {
	for _, way := range storagetest.Ways {
		for _, own := range []bool{true, false} {
			w := newWorldThat(t, way.Name)
			w.movie(film)
			w.order(film, "fast")
			w.diesAt("renamed", 1)
			must(t, w.s.End(context.Background(), film))
			top := w.two.Fast
			if own {
				top = w.two.Media
			}
			had := w.isAt("ended")
			back := way.Take(t, w.two, top)
			w.pass()
			back()
			if n := w.isAt(way.Name); n != had || n == 0 {
				t.Errorf("%s, its own %t: %d of %d files are there", way.Name, own, n, had)
			}
			w.settles()
			w.gone(way.Name+", back", w.two.Fast, folder(film, ""))
		}
	}

	w := newWorld(t)
	w.left()
	var first string
	due := false
	w.two.Hold(func(op, path string) bool {
		if due && first == "" && strings.HasPrefix(path, w.two.Fast+"/") {
			first = op
		}
		return false
	})
	w.s.at = func(step string) { due = due || step == "taking back" }
	w.pass()
	if first != "mark" {
		t.Errorf("what is asked first before the copy goes is %q", first)
	}
}

// While others hold the title its copy stays: they may be changing what is read here.
func TestL_C27_TheCopyOfATitleOthersHold(t *testing.T) {
	w := newWorld(t)
	w.left()
	tx, err := w.st.Pool().Begin(context.Background())
	must(t, err)
	_, err = tx.Exec(context.Background(), `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, film)
	must(t, err)
	w.pass()
	must(t, tx.Rollback(context.Background()))
	if w.isAt("others hold it") == 0 {
		t.Fatal("its copy went")
	}
	w.pass()
	w.gone("nobody holds it", w.two.Fast, folder(film, ""))
}

// ---- the old folder ----

// A catalog that does not answer says nothing of an old folder: it is looked at with the
// next pass, not an hour later.
func TestL_C27_ACatalogThatDoesNotAnswerForAnOldFolder(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.clock(12)
	w.later(Kept + time.Minute)
	w.s.rest = time.Hour
	w.exec(`CREATE FUNCTION givenup() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'given up' USING ERRCODE = '57014'; END $$`)
	w.exec(`CREATE TRIGGER givenup BEFORE DELETE ON com_nalet_katalog_storagemoves FOR EACH ROW EXECUTE FUNCTION givenup()`)
	w.pass()
	w.moves(film, store.MoveMoved)
	w.exec(`DROP TRIGGER givenup ON com_nalet_katalog_storagemoves`)
	w.pass()
	w.moves(film, "")
}

// The folder of a removed title stays while an episode its file covered is in the
// catalog, as after an older backup.
func TestL_C27_AnEpisodeThatIsInTheCatalogAgain(t *testing.T) {
	w := newWorld(t)
	w.show(ep1)
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
	w.write(filepath.Join(w.two.Media, folder(ep2, series), "item.json"), `{"itemId": "`+ep2+`"}`)
	w.order(ep1, "fast")
	w.pass()
	w.moves(ep1, store.MoveMoved)
	for _, table := range []string{"playbackassets", "itemversions", "itemsources", "itemprocessingsteps"} {
		w.exec(`DELETE FROM com_nalet_katalog_`+table+` WHERE item_id = $1`, ep1)
	}
	w.exec(`UPDATE com_nalet_katalog_items SET coveredby = NULL, storage_id = NULL WHERE id = $1`, ep2)
	w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, ep1)
	w.exec(`INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby) VALUES ($1, 'episode', 'x', 'ada')`, ep1)
	w.later(Kept + time.Hour)
	w.pass()
	for _, id := range []string{ep1, ep2} {
		if len(w.files(filepath.Join(w.two.Media, folder(id, series)))) == 0 {
			t.Errorf("the folder of %s went", id)
		}
	}
	w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, ep2)
	w.pass()
	w.gone("both were removed", w.two.Media, folder(ep1, series))
}

// An attached subtitle the catalog has, and that is not at the new place, keeps the old
// folder; one that was taken off the title does not.
func TestL_C27_AnAttachedSubtitleThatIsMissing(t *testing.T) {
	const sub = "a subtitle"
	w := newWorld(t)
	dir := w.movie(film)
	path := library.VersionDir(dir, versionOf(film)) + "/subs/" + library.AttachedName(sha(sub), "de", false, false)
	w.write(path, sub)
	w.exec(`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path) VALUES ('sub1', $1, $2)`, film, path)
	w.keep(folder(film, ""))
	w.order(film, "fast")
	w.pass()
	w.whole("moved")
	must(t, os.Remove(w.two.OnFast(path)))
	w.later(Kept + time.Hour)
	w.pass()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("the last copy of a subtitle went: ", err)
	}
	w.exec(`DELETE FROM com_nalet_katalog_subtitleassets WHERE id = 'sub1'`)
	w.pass()
	w.gone("it was taken off", w.two.Media, folder(film, ""))
}

// A file of the record that is not there is gone, and none that can't be read: the title
// stays at once, and is not tried again.
func TestL_C27_ARecordThatIsGone(t *testing.T) {
	for _, name := range []string{library.CompleteFile, library.PackageFile} {
		w := newWorld(t)
		must(t, os.Remove(library.VersionDir(w.movie(film), versionOf(film))+"/"+name))
		w.order(film, "fast")
		w.pass()
		if is := w.move(film); is != "stays file-gone" {
			t.Errorf("%s is gone: %q", name, is)
		}
	}
}
