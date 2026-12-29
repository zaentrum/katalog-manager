package moves

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// on has do run once, when the service comes to step for the nth time.
func (w *world) on(step string, nth int, do func()) (met *bool) {
	met = new(bool)
	n := 0
	w.s.at = func(at string) {
		if at != step {
			return
		}
		if n++; n == nth {
			*met = true
			do()
		}
	}
	return met
}

// goesOn has nothing happen at a step any more.
func (w *world) goesOn() { w.s.at = func(string) {} }

// the steps of a move whose storages are asked, or that nothing holds.
var steps = []string{"copying", "written", "file", "copied", "held", "written to the catalog", "renamed", "switched"}

// Either storage goes away at each step, in each way it can: the title is whole once
// it is back, nothing was written into what stood in its place, and the move comes to
// its end.
func TestL_C27_AStorageGoesAwayAtEachStep(t *testing.T) {
	for _, step := range steps {
		for _, way := range storagetest.Ways {
			for _, fast := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, fast %t", step, way.Name, fast), func(t *testing.T) {
					w := newWorldThat(t, way.Name)
					w.movie(film)
					w.order(film, "fast")
					root := w.two.Media
					if fast {
						root = w.two.Fast
					}
					nth := 1
					if step == "file" {
						nth = 4
					}
					var back func()
					var before string
					if met := w.on(step, nth, func() {
						back = way.Take(t, w.two, root)
						if _, err := os.Stat(root); err == nil && way.Name != notAnswering {
							before = storagetest.Files(t, root)
						}
					}); *met {
						t.Fatal("met too early")
					}
					w.comes(func() bool { return back != nil })
					if is := w.move(film); !slices.Contains([]string{"waiting storage-away", "waiting retry", "moved"}, is) {
						t.Errorf("the move is %q", is)
					}
					w.pass() // nothing is done while it is away
					if is := w.move(film); is != "waiting storage-away" && is != "moved" {
						t.Errorf("the move is %q", is)
					}
					if before != "" {
						if after := storagetest.Files(t, root); after != before {
							t.Errorf("written where the storage was: %s", after)
						}
					}
					back()
					w.goesOn()
					w.whole("back")
					w.ends("back", w.two.Fast)
				})
			}
		}
	}
}

// An access that does not come back from the nth on, to either storage, whichever it
// is: nobody waits for it, as the pass ends while it hangs, and the title is whole.
func TestL_C27_AnAccessThatHangs(t *testing.T) {
	for _, fast := range []bool{true, false} {
		each(t, 9, func(t *testing.T, nth int) bool {
			w := newWorldThat(t, notAnswering)
			w.movie(film)
			w.order(film, "fast")
			root := w.two.Media
			if fast {
				root = w.two.Fast
			}
			hang, began := w.two.HangFrom(root, nth), time.Now()
			w.pass()
			_, at, _ := hang.Over()
			when := fmt.Sprintf("the %dth access hung: %s", nth, at)
			w.whole(when)
			w.ends(when, w.two.Fast)
			// None hung where there were fewer, or a busy machine ended the pass before.
			return at != "" || w.away(began)
		})
	}
}

// The storage is full in the middle: the copy goes, the title waits for room, and
// goes once there is some.
func TestL_C27_TheStorageIsFullInTheMiddle(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.on("file", 5, func() {
		w.two.Room(w.two.Fast, 1000*storagetest.GB, 0)
		w.two.Ask(t)
	})
	w.pass()
	w.moves(film, "waiting no-room")
	w.clean("full")
	w.whole("full")
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
		t.Error("room is promised to a move that waits for room")
	}
	w.goesOn()
	w.pass()
	w.moves(film, "waiting no-room")
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 500*storagetest.GB)
	w.two.Ask(t)
	w.ends("room", w.two.Fast)
	// Not full, and too small for the title: nothing is begun.
	w.order(film, "media")
	w.two.Room(w.two.Media, 1000*storagetest.GB, 10*storagetest.GB+100)
	w.two.Ask(t)
	if met := w.on("copying", 1, func() { t.Error("it is copied to where it has no room") }); *met {
		t.Error("met")
	}
	w.pass()
	w.moves(film, "waiting no-room")
	r := &run{}
	for _, full := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		var waits *held
		if err := r.noRoom(&os.PathError{Op: "write", Path: "x", Err: full}); !errors.As(err, &waits) || waits.reason != store.MoveForRoom {
			t.Errorf("%v: %v", full, err)
		}
	}
}

// Beside the package a title's folder changes while it is copied, and right before
// the switch: what is new goes with it.
func TestL_C27_TextsAndPicturesThatChangeMeanwhile(t *testing.T) {
	for _, step := range []string{"copying", "written", "file", "copied"} {
		w := newWorld(t)
		dir := w.movie(film)
		w.order(film, "fast")
		const sub = "a subtitle"
		name := "subs/" + library.AttachedName(sha(sub), "de", false, false)
		met := w.on(step, 1, func() {
			librarytest.Write(t, dir+"/metadata.json", []byte(`{"of": "another description"}`))
			librarytest.Write(t, dir+"/metadata/backdrop.jpg", []byte("a new picture"))
			must(t, os.Remove(dir+"/metadata/poster.jpg"))
			librarytest.Write(t, dir+"/events/20260302T120000Z-00000002-edited/event.json", []byte(`{"n": 2}`))
			must(t, os.MkdirAll(dir+"/metadata/empty", 0o755))
			path := library.VersionDir(dir, versionOf(film)) + "/" + name
			librarytest.Write(t, path, []byte(sub))
			w.exec(`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path) VALUES ('sub1', $1, $2)`, film, path)
			w.keep(folder(film, ""))
		})
		w.pass()
		if !*met {
			t.Fatal("not met")
		}
		w.moves(film, store.MoveMoved)
		w.whole("changed at " + step)
		if _, err := os.Stat(w.two.Fast + "/" + folder(film, "") + "/metadata/empty"); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(w.two.Fast + "/" + folder(film, "") + "/versions/" + versionOf(film) + "/" + name); err != nil {
			t.Error(err)
		}
		w.ends("changed at "+step, w.two.Fast)
	}
}

// A picture that comes, one that is written anew and one that goes right before the
// switch are seen by their folder alone: no row of the catalog says it.
func TestL_C27_APictureRightBeforeTheSwitch(t *testing.T) {
	for name, do := range map[string]func(dir string) error{
		"comes":           func(dir string) error { return os.WriteFile(dir+"/metadata/logo.png", []byte("a logo"), 0o644) },
		"goes":            func(dir string) error { return os.Remove(dir + "/metadata/poster.jpg") },
		"is written anew": func(dir string) error { return library.WriteFile(dir+"/metadata/poster.jpg", []byte("another poster")) },
	} {
		w := newWorld(t)
		dir := w.movie(film)
		w.order(film, "fast")
		if met := w.on("copied", 1, func() {
			must(t, do(dir))
			w.keep(folder(film, ""))
		}); *met {
			t.Fatal("met too early")
		}
		w.pass()
		w.moves(film, store.MoveMoved)
		w.whole("a picture " + name)
		w.ends("a picture "+name, w.two.Fast)
	}
}

// Work on a title comes before its move: the copy goes, the move waits, and begins
// anew with what the work made.
func TestL_C27_WorkComesFirst(t *testing.T) {
	for _, step := range []string{"copying", "written", "file", "copied"} {
		w := newWorld(t)
		dir := w.movie(film)
		w.order(film, "fast")
		begun, files := false, 0
		w.s.at = func(at string) {
			if at == step && !begun {
				begun = true
				w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE item_id = $1`, film)
			} else if begun && at == "file" {
				files++
			}
		}
		w.pass()
		if files > 1 {
			t.Errorf("work at %s, and %d files were copied after it", step, files)
		}
		w.moves(film, "waiting work")
		w.clean("work at " + step)
		w.whole("work at " + step)
		w.goesOn()
		w.pass()
		w.moves(film, "waiting work")
		// The work puts another version in the place of the one there was.
		v := of(film, "9")
		must(t, os.RemoveAll(library.VersionDir(dir, versionOf(film))+"/hls"))
		must(t, os.Rename(library.VersionDir(dir, versionOf(film)), library.VersionDir(dir, v)))
		must(t, os.RemoveAll(library.VersionDir(dir, v)))
		librarytest.WriteVersion(t, library.VersionDir(dir, v), librarytest.Version{VersionID: v, PackageID: of(film, "8"),
			SourceIDs: []string{sourceOf(film)}, CreatedAt: "2026-03-01T12:00:00Z"})
		content := "another file"
		original := library.VersionDir(dir, v) + "/original.mkv"
		w.write(original, content)
		size, qh1, err := library.QH1(original)
		must(t, err)
		librarytest.WriteSource(t, library.SourceDir(dir, sourceOf(film)), librarytest.Recorded(map[string]any{"sourceId": sourceOf(film),
			"file": map[string]any{"fixity": map[string]any{"sha256": sha(content), "qh1": qh1}}}), nil)
		w.exec(`UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, sizebytes = $3, qh1 = $4 WHERE item_id = $1`, film, original, size, qh1)
		w.exec(`UPDATE com_nalet_katalog_itemversions SET id = $2, dir = $3, packageid = $4 WHERE item_id = $1`, film, v, library.VersionDir(dir, v), of(film, "8"))
		w.exec(`DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, film)
		w.exec(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind) VALUES ('p9', $1, $2, $3, true, 'primary')`,
			film, original, size)
		w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE item_id = $1`, film)
		w.keep(folder(film, ""))
		w.ends("the work is done", w.two.Fast)
	}
}

// Each thing that makes a title unfinished holds its move up, and says so.
func TestL_C27_WhatATitleWaitsFor(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	storetest.AddItem(t, w.st, other, "movie", "Another", "")
	w.order(film, "fast")
	src := sourceOf(film)
	for _, c := range []struct{ name, set, back, want string }{
		{"a failed step that is tried again", `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'failed', nextretryat = now()`,
			`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done', nextretryat = NULL`, "waiting work"},
		{"a version that is built", `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state) VALUES ('b1', '` + film + `', '{}', 'building')`,
			`DELETE FROM com_nalet_katalog_itemversions WHERE id = 'b1'`, "waiting work"},
		{"a place that is promised", `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, bytes, askedfor, askedby, renewedat)
			VALUES ('p1', '` + storagetest.MediaID + `', '` + film + `', 5, 'arrival', 'ada', now())`,
			`DELETE FROM com_nalet_katalog_storageplaces`, "waiting work"},
		{"an original that is retired", `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE id = '` + src + `'`,
			`UPDATE com_nalet_katalog_itemsources SET state = 'present' WHERE id = '` + src + `'`, "waiting original"},
		{"no version", `UPDATE com_nalet_katalog_itemversions SET state = 'removed'`, `UPDATE com_nalet_katalog_itemversions SET state = 'complete'`,
			"stays file-gone"},
		{"a step that finds the storage not mounted", `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, details)
			VALUES ('n1', '` + other + `', 'package', 'pending', '` + store.WaitsNotMounted + `fast')`,
			`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 'n1'`, "waiting not-mounted"},
		{"a step that waits for room where it goes", `WITH there AS (UPDATE com_nalet_katalog_items SET storage_id = '` + storagetest.FastID + `'
				WHERE id = '` + other + `') INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, details)
				VALUES ('r1', '` + other + `', 'package', 'pending', '` + store.WaitsFor + store.MoveForRoom + `')`,
			`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 'r1'`, "waiting no-room"},
	} {
		w.exec(c.set)
		w.pass()
		if is := w.move(film); is != c.want {
			t.Errorf("%s: %q, not %q", c.name, is, c.want)
		}
		w.exec(c.back)
		if w.lies(film) != w.two.Media {
			t.Fatalf("%s: it moved", c.name)
		}
		w.order(film, "fast") // one that stays is tried again when it is ordered again
	}
	w.ends("nothing holds it up", w.two.Fast)
}

// removed removes the title id as the catalog does: its rows and its folder where it
// lies now.
func (w *world) removed(id string) {
	w.t.Helper()
	rel := folder(id, "")
	top := w.lies(id)
	for _, table := range []string{"playbackassets", "itemversions", "itemsources", "itemprocessingsteps"} {
		w.exec(`DELETE FROM com_nalet_katalog_`+table+` WHERE item_id = $1`, id)
	}
	w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
	w.exec(`INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby) VALUES ($1, 'movie', 'Sintel', 'ada')`, id)
	must(w.t, os.RemoveAll(filepath.Join(top, rel)))
	delete(w.has, rel)
}

// A title that is removed at each step, with the storages there and with the old one
// away: its copy goes, its old folder is owed until it can go, and the other titles
// lose nothing.
func TestL_C27_ATitleThatIsRemoved(t *testing.T) {
	for _, step := range []string{"copying", "written", "file", "copied", "switched", "leaving", "one old file"} {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, away %t", step, away), func(t *testing.T) {
				w := newWorld(t)
				w.movie(film)
				w.movie(other)
				w.order(film, "fast")
				if step == "leaving" || step == "one old file" {
					w.pass()
					w.later(Kept + time.Hour)
				}
				var back func()
				met := w.on(step, 1, func() {
					w.removed(film)
					if away {
						back = storagetest.Ways[0].Take(t, w.two, w.two.Media)
					}
				})
				w.pass()
				if !*met {
					t.Fatal("not met")
				}
				w.goesOn()
				w.pass()
				if away {
					if step == "switched" && w.move(film) != store.MoveMoved {
						t.Errorf("the old folder is not owed: %q", w.move(film))
					}
					back()
				}
				w.s.sweepsNow()
				w.pass()
				w.gone("removed", w.two.Media, folder(film, ""))
				w.gone("removed", w.two.Fast, folder(film, ""))
				w.clean("removed")
				if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
					t.Errorf("its move is there still: %q", w.move(film))
				}
				w.whole("the other title")
			})
		}
	}
}

// A title the catalog has no row of, and did not remove, as after an older backup of
// it: its old folder stays.
func TestL_C27_ATitleTheCatalogDoesNotKnow(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.removed(film)
	w.exec(`DELETE FROM com_nalet_katalog_deleteditems`)
	w.later(Kept + time.Hour)
	w.pass()
	if len(w.files(dir)) == 0 {
		t.Error("the folder of a title nobody removed went")
	}
}

// A move that is ended leaves nothing, wherever it is ended, and copies no other file.
func TestL_C27_AMoveThatIsEnded(t *testing.T) {
	for _, step := range []string{"copying", "written", "file", "copied"} {
		w := newWorld(t)
		w.movie(film)
		w.order(film, "fast")
		ended, after := false, 0
		w.s.at = func(at string) {
			if ended && at == "written" {
				after++
			} else if !ended && at == step {
				ended = true
				must(t, w.s.End(context.Background(), film))
			}
		}
		w.pass()
		if !ended || after != 0 {
			t.Errorf("ended at %s: %v, and %d files were copied after it", step, ended, after)
		}
		w.goesOn()
		w.s.sweepsNow()
		w.pass()
		w.whole("ended at " + step)
		w.clean("ended at " + step)
		w.moves(film, "")
		if w.lies(film) != w.two.Media {
			t.Errorf("ended at %s, and it moved", step)
		}
	}
}

// Of two instances one moves, and the other does nothing meanwhile.
func TestL_C27_TwoInstances(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.order(film, "fast")
	w.order(other, "fast")
	one, two := w.s, w.instance()
	var first, second []string
	two.at = func(step string) { second = append(second, step) }
	one.at = func(step string) {
		first = append(first, step)
		if step == "file" {
			must(t, two.Pass(context.Background()))
		}
	}
	w.pass()
	if len(second) != 0 || !slices.Contains(first, "switched") {
		t.Errorf("one did %v, the other %v", first, second)
	}
	var both sync.WaitGroup
	for _, s := range []*Service{w.instance(), w.instance(), w.instance()} {
		both.Add(1)
		go func() {
			defer both.Done()
			if err := s.Pass(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	both.Wait()
	w.ends("two instances", w.two.Fast)
}

// An instance that lost the lock stops before its next portion, and another goes on.
func TestL_C27_TheLockIsLost(t *testing.T) {
	for _, step := range []string{"written", "file", "copied", "written to the catalog", "renamed"} {
		w := newWorld(t)
		w.movie(film)
		w.order(film, "fast")
		after := 0
		lost := false
		w.s.at = func(at string) {
			if lost {
				after++
			}
			if at == step && !lost {
				lost = true
				w.losesLock()
			}
		}
		if err := w.s.Pass(context.Background()); !errors.Is(err, dblock.ErrLost) {
			t.Errorf("lost at %s: %v", step, err)
		}
		if after > 1 {
			t.Errorf("lost at %s: %d steps were taken after it", step, after)
		}
		w.whole("lost at " + step)
		if w.lies(film) != w.two.Media {
			t.Errorf("lost at %s: it was switched all the same", step)
		}
		w.s = w.instance()
		w.ends("lost at "+step, w.two.Fast)
	}
}

// A film that is sent from the old folder while that goes is sent whole; an export
// that runs keeps the folder.
func TestL_C27_AFilmThatIsReadWhileItsOldFolderGoes(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	path := library.VersionDir(dir, versionOf(film)) + "/original.mkv"
	want, err := os.ReadFile(path)
	must(t, err)
	w.order(film, "fast")
	w.pass()
	ctx := context.Background()
	must(t, w.st.ExportRuns(ctx, "x", film))
	w.later(Kept + time.Hour)
	w.pass()
	if len(w.files(dir)) != len(w.has[folder(film, "")]) {
		t.Error("the folder an export reads went")
	}
	must(t, w.st.ExportOver(ctx, "x"))
	f, err := storage.Open(path)
	must(t, err)
	defer f.Close()
	begin := make([]byte, 10)
	_, err = io.ReadFull(f, begin)
	must(t, err)
	w.pass()
	w.gone("a day later", w.two.Media, folder(film, ""))
	rest, err := io.ReadAll(f)
	if err != nil || string(begin)+string(rest) != string(want) {
		t.Errorf("the film is not sent whole: %q, %v", string(begin)+string(rest), err)
	}
}

// The old folder goes after four hours where a step waits for room there, at any hour,
// and after a day elsewhere, in the hours titles move in; not before the title has every
// file of it.
func TestL_C27_WhenTheOldFolderGoes(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.movie(other)
	w.order(film, "fast")
	w.pass()
	w.clock(12)
	waits := func() {
		w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending', details = $2 WHERE item_id = $1`, other, store.WaitsFor+store.MoveForRoom)
	}
	there := func(when string, want bool) {
		t.Helper()
		w.pass()
		if _, err := os.Stat(dir + "/item.json"); (err == nil) != want {
			t.Fatalf("%s: %v", when, err)
		}
	}
	waits()
	w.later(KeptLeast - time.Minute)
	there("not four hours yet, and a step waits for room", true)
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done', details = NULL WHERE item_id = $1`, other)
	w.set("library.move.window", "13:00-14:00") // not now, at four
	w.later(2 * time.Minute)
	there("four hours, and nobody waits", true)
	at := w.two.OnFast(library.VersionDir(dir, versionOf(film)) + "/original.mkv")
	must(t, os.Rename(at, at+".away"))
	waits()
	there("a file is not at its new place", true)
	must(t, os.Rename(at+".away", at))
	must(t, os.WriteFile(at, []byte("short"), 0o644))
	there("a file has another size at its new place", true)
	w.write(at, "the film "+film+strings.Repeat(".", 200))
	there("four hours, and a step waits for room", false)
	w.whole("gone sooner")

	w = newWorld(t)
	dir = w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.clock(12)
	w.set("library.move.window", "13:00-14:00")
	w.later(Kept + 30*time.Minute)
	there("a day, and outside the hours", true)
	w.later(time.Hour)
	there("a day, and in the hours", false)
	w.whole("gone after a day")
}

// The storage the title lies on goes away while its old folder is deleted: what is
// left of that stays until the storage is back.
func TestL_C27_TheNewStorageGoesAwayWhileTheOldFolderGoes(t *testing.T) {
	for _, way := range storagetest.Ways {
		w := newWorldThat(t, way.Name)
		w.movie(film)
		w.order(film, "fast")
		w.settles()
		w.later(Kept + time.Hour)
		var back func()
		met := w.on("one old file", 2, func() {
			back = way.Take(t, w.two, w.two.Fast)
			w.two.Ask(t)
		})
		w.comes(func() bool { return *met })
		w.gone(way.Name, w.two.Media, folder(film, ""))
		if had, left := len(w.has[folder(film, "")]), len(w.files(w.two.Media+"/.work/trash")); left != had-2 {
			t.Errorf("%s: %d of %d files are left", way.Name, left, had)
		}
		w.moves(film, store.MoveMoved)
		back()
		w.goesOn()
		w.ends(way.Name+", back", w.two.Fast)
	}
}

// What the catalog removed of the title since the switch does not keep its old
// folder, and what it can't tell does.
func TestL_C27_WhatWentSinceTheSwitch(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.later(Kept + time.Hour)
	at := w.two.OnFast(library.VersionDir(dir, versionOf(film)))
	must(t, os.Remove(at+"/original.mkv"))
	must(t, os.Remove(w.two.OnFast(dir)+"/metadata/poster.jpg")) // the catalog writes it from what it has
	w.pass()
	if _, err := os.Stat(library.VersionDir(dir, versionOf(film)) + "/original.mkv"); err != nil {
		t.Fatal("the last copy of an original went: ", err)
	}
	w.exec(`UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL WHERE item_id = $1`, film)
	w.pass()
	w.gone("its original was deleted", w.two.Media, folder(film, ""))
}

// A file the catalog has on record in the old folder still, as one that was written
// down while the title was switched, keeps the folder.
func TestL_C27_AFileOnRecordKeepsTheOldFolder(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	path := library.VersionDir(dir, versionOf(film)) + "/original.mkv"
	w.later(Kept + time.Hour)
	for _, c := range []struct{ table, column string }{{"playbackassets", "path"}, {"subtitleassets", "path"}, {"subtitleassets", "styledpath"}} {
		w.exec(`INSERT INTO com_nalet_katalog_`+c.table+` (id, item_id, path) VALUES ('late', $1, $2)`, film, w.two.OnFast(path))
		w.exec(`UPDATE com_nalet_katalog_`+c.table+` SET `+c.column+` = $1 WHERE id = 'late'`, path)
		w.pass()
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a file that is on record went, in %s.%s: %v", c.table, c.column, err)
		}
		w.exec(`DELETE FROM com_nalet_katalog_` + c.table + ` WHERE id = 'late'`)
	}
	w.ends("none is on record there", w.two.Fast)
}

// Ordered back while its old folder lies there, the title goes back whole; what lay
// there goes into the trash, and never what it plays.
func TestL_C27_OrderedBackAtOnce(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.order(film, "media")
	w.pass()
	w.moves(film, store.MoveMoved)
	w.whole("back")
	if w.lies(film) != w.two.Media {
		t.Fatal("it lies on fast")
	}
	trash, _ := filepath.Glob(w.two.Media + "/.work/trash/*/*")
	if len(trash) != 1 || !strings.HasPrefix(filepath.Base(trash[0]), "moved-"+film) {
		t.Errorf("the trash holds %v", trash)
	}
	w.ends("back", w.two.Media)
}

// Outside its hours the move stops between two portions, keeps its copy, and goes on
// where it was.
func TestL_C27_TheHours(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.clock(12)
	const closed = "14:00-15:00"
	w.set("library.move.window", closed)
	w.pass()
	w.moves(film, "waiting hours")
	w.clean("before its hours")
	w.set("library.move.window", "")
	files, paused := 0, 0
	w.s.at = func(step string) {
		switch step {
		case "file":
			if files++; files == 3 {
				w.set("library.move.window", closed)
			}
		case "paused":
			if paused++; paused == 3 {
				w.set("library.move.window", "")
				return
			}
			w.moves(film, "waiting hours")
			if left := w.files(w.two.Fast + "/.work/moving"); len(left) < 3 || files != 3 {
				t.Errorf("paused after %d files, and of the copy there are %v", files, left)
			}
		}
	}
	w.pass()
	if paused != 3 || files != len(w.has[folder(film, "")]) {
		t.Errorf("paused %d times, %d files were copied", paused, files)
	}
	w.goesOn()
	w.clock(12)
	w.ends("after its hours", w.two.Fast)
}

// What the record contradicts, what is no file, and a file outside the folder keep a
// title where it is, and the move says which file it is; its copy goes.
func TestL_C27_ATitleThatStays(t *testing.T) {
	version := "versions/" + versionOf(film) + "/"
	for _, c := range []struct {
		name, want, file string
		do               func(w *world, dir string)
	}{
		{"a segment that is not as its package lists it", "stays damaged", version + "hls/v0/seg0.m4s", func(w *world, dir string) {
			path := dir + "/" + version + "hls/v0/seg0.m4s"
			was, err := os.ReadFile(path)
			must(w.t, err)
			was[0] ^= 1
			must(w.t, os.WriteFile(path, was, 0o644))
		}},
		{"a package that lacks a segment", "stays file-gone", version + "hls/v0/seg0.m4s", func(w *world, dir string) {
			must(w.t, os.Remove(dir+"/"+version+"hls/v0/seg0.m4s"))
		}},
		{"a list of a package that is none", "stays damaged", version + library.SumsFile, func(w *world, dir string) {
			must(w.t, os.WriteFile(dir+"/"+version+library.SumsFile, []byte("nothing\n"), 0o644))
		}},
		{"an original whose hash is another", "stays damaged", version + "original.mkv", func(w *world, dir string) {
			at := library.VersionDir(dir, versionOf(film)) + "/original.mkv"
			b, err := os.ReadFile(at)
			must(w.t, err)
			b[len(b)-1] ^= 1
			must(w.t, os.WriteFile(at, b, 0o644))
			w.exec(`UPDATE com_nalet_katalog_itemsources SET qh1 = NULL`)
		}},
		{"an original whose record has its quick hash alone", "stays damaged", version + "original.mkv", func(w *world, dir string) {
			librarytest.WriteSource(w.t, library.SourceDir(dir, sourceOf(film)), librarytest.Recorded(map[string]any{"sourceId": sourceOf(film)}), nil)
			w.exec(`UPDATE com_nalet_katalog_itemsources SET qh1 = $1`, "sha256:"+strings.Repeat("0", 64))
		}},
		{"an original that is gone", "stays file-gone", version + "original.mkv", func(w *world, dir string) {
			must(w.t, os.Remove(library.VersionDir(dir, versionOf(film))+"/original.mkv"))
		}},
		{"a package.json that is not the one its version was completed with", "stays damaged", version + library.CompleteFile, func(w *world, dir string) {
			at := library.VersionDir(dir, versionOf(film)) + "/" + library.PackageFile
			b, err := os.ReadFile(at)
			must(w.t, err)
			must(w.t, os.WriteFile(at, append(b, '\n'), 0o644))
		}},
		{"a file outside its folder", "stays file-gone", "film.mkv", func(w *world, dir string) {
			w.exec(`UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere/film.mkv' WHERE kind = 'primary'`)
		}},
		{"a folder that is gone", "stays file-gone", "", func(w *world, dir string) { must(w.t, os.RemoveAll(dir)) }},
		{"a link", "stays not-a-file", version + "link.mkv", func(w *world, dir string) {
			must(w.t, os.Symlink("/elsewhere/film.mkv", dir+"/versions/"+versionOf(film)+"/link.mkv"))
		}},
		{"a socket", "stays not-a-file", "pipe", func(w *world, dir string) { must(w.t, syscall.Mkfifo(dir+"/pipe", 0o644)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			dir := w.movie(film)
			c.do(w, dir)
			before := storageFiles(w, dir)
			w.order(film, "fast")
			w.pass()
			w.moves(film, c.want)
			w.clean("it stays")
			if all, err := w.st.MovesIn(context.Background(), store.MoveStays); err != nil || len(all) != 1 || all[0].File != c.file {
				t.Errorf("it does not say that it is %q: %+v, %v", c.file, all, err)
			}
			if again := w.order(film, "fast"); again[0].File != "" {
				t.Errorf("ordered again it names %q still", again[0].File)
			}
			if w.lies(film) != w.two.Media || storageFiles(w, dir) != before {
				t.Error("its folder changed")
			}
			if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
				t.Error("room is promised to it")
			}
		})
	}
}

func storageFiles(w *world, dir string) string {
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return strings.Join(w.files(dir), " ")
}

// A copy that does not read back as it was written is made again; one that never
// does is not switched.
func TestL_C27_ACopyThatIsBad(t *testing.T) {
	for _, always := range []bool{false, true} {
		w := newWorld(t)
		dir := w.movie(film)
		w.order(film, "fast")
		n := 0
		w.s.at = func(step string) {
			if step != "written" {
				return
			}
			if n++; n > 2 && !always {
				return
			}
			_ = filepath.WalkDir(w.two.Fast+"/.work/moving", func(path string, d os.DirEntry, err error) error {
				if err == nil && strings.HasSuffix(path, partSuffix) {
					b, err := os.ReadFile(path)
					must(t, err)
					if len(b) > 0 {
						b[0] ^= 1
					}
					must(t, os.WriteFile(path, b, 0o644))
				}
				return nil
			})
		}
		w.pass()
		if always {
			w.moves(film, "waiting retry")
			w.whole("a bad copy")
			if w.lies(film) != w.two.Media {
				t.Error("a bad copy was switched")
			}
			for range 4 {
				w.moves(film, "waiting retry")
				w.pass()
			}
			w.moves(film, "stays failed")
			if _, err := os.Stat(dir + "/" + w.file()); w.file() == "" || err != nil {
				t.Errorf("it says that its copy of %q is bad: %v", w.file(), err)
			}
			w.clean("no copy was good")
			w.order(film, "fast")
		} else {
			w.moves(film, store.MoveMoved)
			w.whole("a bad copy")
		}
		w.goesOn()
		w.ends("good copies", w.two.Fast)
	}
}

// A copy that is another on its share's server than what this machine wrote is found,
// though this machine has the right one in its memory still: size and date are the same.
func TestL_C27_ACopyThatIsBadOnItsServer(t *testing.T) {
	served, mounted := storetest.NetworkShare(t)
	w := newWorldOn(t, mounted+"/fast", patient)
	w.movie(film)
	w.order(film, "fast")
	bad := 0
	w.s.at = func(step string) {
		if step != "written" || bad > 0 {
			return
		}
		_ = filepath.WalkDir(served+"/fast/.work/moving", func(path string, d os.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(path, "original.mkv"+partSuffix) {
				bad++
				fi, err := d.Info()
				must(t, err)
				b, err := os.ReadFile(path)
				must(t, err)
				b[0] ^= 1
				f, err := os.OpenFile(path, os.O_WRONLY, 0)
				must(t, err)
				_, err = f.WriteAt(b[:1], 0)
				must(t, errors.Join(err, f.Close(), os.Chtimes(path, fi.ModTime(), fi.ModTime())))
			}
			return nil
		})
	}
	w.pass()
	if bad != 1 {
		t.Fatal("no copy was made bad")
	}
	w.goesOn()
	w.moves(film, store.MoveMoved)
	w.whole("a copy that was bad on the server")
}

// What a restored older catalog left at the new place goes into the trash there.
func TestL_C27_WhatLiesAtTheNewPlace(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	librarytest.Write(t, w.two.OnFast(dir)+"/versions/old/original.mkv", []byte("an older one"))
	w.order(film, "fast")
	w.pass()
	w.whole("moved")
	trash, err := filepath.Glob(w.two.Fast + "/.work/trash/*/*")
	if err != nil || len(trash) != 1 {
		t.Fatalf("%v, %v", trash, err)
	}
	if b, err := os.ReadFile(trash[0] + "/versions/old/original.mkv"); err != nil || string(b) != "an older one" {
		t.Errorf("%q, %v", b, err)
	}
}

// ---- how much, and how quickly ----

// disk is a disk that does one thing at a time: it writes rate bytes a second, and
// takes look for any other access.
type disk struct {
	root    string
	look    time.Duration
	rate    float64
	mu      sync.Mutex
	written map[string]int64
	looks   int           // how many other accesses there were
	longest time.Duration // the longest it was at one thing: others wait for it as long
}

func (d *disk) before(op, path string) {
	if !strings.HasPrefix(path, d.root+"/") {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if op != "sync" || d.rate == 0 {
		d.looks++
		time.Sleep(d.look)
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	n := fi.Size() - d.written[path]
	d.written[path] = fi.Size()
	takes := time.Duration(float64(n) / d.rate * float64(time.Second))
	d.longest = max(d.longest, takes)
	time.Sleep(takes)
}

// on has the storages do as d does, within the limit an access has in life.
func (d *disk) on(w *world) {
	w.t.Helper()
	d.written = map[string]int64{}
	storage.Hook(w.t.(*testing.T), storage.Hooks{OneCase: true, Before: d.before, Room: func(string) (int64, int64, error) {
		return 1000 * storagetest.GB, 500 * storagetest.GB, nil
	}})
	var all []storage.Storage
	for _, is := range w.two.Set.All() {
		all = append(all, is.Storage)
	}
	w.two.Set.Put("", nil)
	w.two.Set.Put(storagetest.Platform, all, w.cfg.LibraryRoot, w.cfg.WorkRoot, w.cfg.ArrivalsRoot)
	w.two.Ask(w.t)
}

// A storage that writes 1 MB a second is never called away for what the move itself
// writes there, and whoever else asks it something waits about a second at the most.
func TestL_C27_AStorageThatWritesOneMegabyteASecond(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	path := library.VersionDir(dir, versionOf(film)) + "/original.mkv"
	content := strings.Repeat("0123456789abcdef", 6<<20/16)
	w.write(path, content)
	librarytest.WriteSource(t, library.SourceDir(dir, sourceOf(film)), librarytest.Recorded(map[string]any{"sourceId": sourceOf(film),
		"file": map[string]any{"fixity": map[string]any{"sha256": sha(content)}}}), nil)
	size, qh1, err := library.QH1(path)
	must(t, err)
	w.exec(`UPDATE com_nalet_katalog_itemsources SET sizebytes = $1, qh1 = $2`, size, qh1)
	w.keep(folder(film, ""))
	d := &disk{root: w.two.Fast, rate: 1e6}
	d.on(w)
	w.order(film, "fast")
	ctx, stop := context.WithCancel(context.Background())
	var others sync.WaitGroup
	others.Add(1)
	go func() {
		defer others.Done()
		for ctx.Err() == nil {
			if _, err := storage.Lstat(w.two.Fast + "/movies"); err != nil {
				t.Errorf("another access: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	began := time.Now()
	w.pass()
	stop()
	others.Wait()
	w.moves(film, store.MoveMoved)
	w.whole("a slow storage")
	t.Logf("6 MiB took %s, and the longest the disk was at one portion is %s", time.Since(began), d.longest)
	if d.longest == 0 || d.longest > 2*aim {
		t.Errorf("the disk was at one portion for %s", d.longest)
	}
}

// The portions follow the disk, and one that becomes slow from one moment to the next
// answers in time all the same.
func TestL_C27_ThePortions(t *testing.T) {
	p := portion{firstPortion}
	write := func(rate float64) time.Duration {
		d := time.Duration(float64(p.size) / rate * float64(time.Second))
		p.took(p.size, d)
		return d
	}
	for range 20 {
		write(200e6)
	}
	if p.size != mostPortion || mostPortion > 64<<20 {
		t.Errorf("a quick disk is given %d bytes at once", p.size)
	}
	if first := write(1e6); first >= storage.Answer {
		t.Errorf("a disk that became slow needs %s for the first portion, and counts as away after %s", first, storage.Answer)
	}
	var last time.Duration
	for range 10 {
		last = write(1e6)
	}
	if last > 2*aim || p.size < leastPortion {
		t.Errorf("then %s for %d bytes", last, p.size)
	}
}

// The rate holds for what is read, written and read back, each for itself, and
// another one from the next portion on.
func TestL_C27_TheRate(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	content := strings.Repeat("0123456789abcdef", 3<<20/16)
	w.write(library.VersionDir(dir, versionOf(film))+"/original.mkv", content)
	librarytest.WriteSource(t, library.SourceDir(dir, sourceOf(film)), librarytest.Recorded(map[string]any{"sourceId": sourceOf(film),
		"file": map[string]any{"fixity": map[string]any{"sha256": sha(content)}}}), nil)
	w.exec(`UPDATE com_nalet_katalog_itemsources SET qh1 = NULL`)
	w.keep(folder(film, ""))
	w.set("library.move.rate", "2")
	w.order(film, "fast")
	began := time.Now()
	w.pass()
	w.moves(film, store.MoveMoved)
	if took := time.Since(began); took < 1800*time.Millisecond {
		t.Errorf("3 MiB read and read back at 2 MiB a second took %s", took)
	}
	w.whole("moved")
	var m meter
	if m.takes(1<<20, 1<<20); time.Until(m.free) <= 0 {
		t.Error("the next bytes need not wait")
	}
	if m.takes(1<<40, 0); !m.free.IsZero() {
		t.Error("without a limit the next bytes wait")
	}
}

// How long the title's lock is held for a folder of 1,300 files on disks where one
// look takes 30 ms: the disks are asked for its folders, and not for its files.
func TestL_C27_HowLongTheLockIsHeld(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	for n := range 1300 {
		w.write(fmt.Sprintf("%s/events/%02d/%04d.json", dir, n%4, n), fmt.Sprint(n))
	}
	w.keep(folder(film, ""))
	d := &disk{root: filepath.Dir(w.two.Media)}
	d.on(w)
	w.order(film, "fast")
	var began time.Time
	var held time.Duration
	looks := 0
	w.s.at = func(step string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch step {
		case "copied":
			d.look = 30 * time.Millisecond
		case "held":
			began, looks = time.Now(), d.looks
		case "switched":
			held, looks, d.look = time.Since(began), d.looks-looks, 0
		}
	}
	w.pass()
	w.moves(film, store.MoveMoved)
	w.whole("1,300 files")
	t.Logf("the lock was held for %s, and %d looks", held, looks)
	if looks == 0 || looks > 60 {
		t.Errorf("the disks were asked %d times while the lock was held", looks)
	}
}
