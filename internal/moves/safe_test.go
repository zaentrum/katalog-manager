package moves

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What could lose a file, or bring a wrong one to a title: each case here has the
// title whole at the place the catalog names, whatever happens.

// ---- the end of the switch ----

// broken is a connection whose peer gets the COMMIT, and whose answer never arrives.
type broken struct {
	net.Conn
	armed *atomic.Bool
	off   atomic.Bool
}

func (c *broken) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if c.armed.Load() && bytes.Contains(bytes.ToLower(b), []byte("commit")) {
		c.armed.Store(false)
		c.off.Store(true)
	}
	return n, err
}

func (c *broken) Read(b []byte) (int, error) {
	if c.off.Load() {
		return 0, syscall.ECONNRESET
	}
	return c.Conn.Read(b)
}

// brokenInstance is an instance with connections of its own to the catalog, which
// break at a COMMIT once armed is set.
func (w *world) brokenInstance(armed *atomic.Bool) *Service {
	w.t.Helper()
	st, err := store.New(context.Background(), w.st.Pool().Config().ConnString(), "", "", func(cfg *pgxpool.Config) {
		cfg.ConnConfig.RuntimeParams["search_path"] = w.st.Pool().Config().ConnConfig.RuntimeParams["search_path"]
		cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &broken{Conn: c, armed: armed}, nil
		}
	})
	must(w.t, err)
	w.t.Cleanup(st.Close)
	own := w.st
	defer func() { w.st = own }()
	w.st = st
	return w.instance()
}

// atCommit has the catalog run do, in PL/pgSQL, when a switch is committed.
func (w *world) atCommit(do string) {
	w.t.Helper()
	w.exec(`CREATE FUNCTION atcommit() RETURNS trigger LANGUAGE plpgsql AS $$ DECLARE till timestamptz := clock_timestamp() + interval '0.7 s'; BEGIN
		IF NEW.state = 'moved' THEN ` + do + ` END IF; RETURN NULL; END $$`)
	w.exec(`CREATE CONSTRAINT TRIGGER atcommit AFTER UPDATE ON com_nalet_katalog_storagemoves DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION atcommit()`)
}

// slowly has a COMMIT take 0.7 s. The driver has the catalog cancel what runs on a
// connection that broke: one that waits for its disk is not cancelled by it, and one
// that waits for a standby is written all the same. So here.
const slowly = `WHILE clock_timestamp() < till LOOP
	BEGIN PERFORM pg_sleep(0.02); EXCEPTION WHEN query_canceled THEN NULL; END;
END LOOP;`

// The answer to a COMMIT that is written does not arrive: whether it was written is
// asked once it can be told, and never guessed. Where it can't be told in time nothing
// is put back and nothing deleted.
func TestL_C27_TheAnswerToTheCommitNeverArrives(t *testing.T) {
	for _, c := range []struct {
		name, do string
		waits    time.Duration
	}{{"a quick one", "NULL;", 20 * time.Second}, {"a slow one", slowly, 20 * time.Second}, {"one too slow to wait for", slowly, 50 * time.Millisecond}} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.atCommit(c.do)
			w.order(film, "fast")
			var armed atomic.Bool
			s := w.brokenInstance(&armed)
			s.commits = c.waits
			met := false
			s.at = func(step string) {
				if step == "renamed" && !met {
					met = true
					armed.Store(true)
				}
			}
			must(t, s.Pass(context.Background()))
			if !met || armed.Load() {
				t.Fatal("no COMMIT was cut")
			}
			for _, top := range []string{w.two.Media, w.two.Fast} {
				if got := w.holds(top + "/" + folder(film, "")); !maps.Equal(got, w.has[folder(film, "")]) {
					t.Errorf("on %s: %s", filepath.Base(top), differ(got, w.has[folder(film, "")]))
				}
			}
			w.s = w.instance()
			w.ends("the next pass", w.two.Fast)
		})
	}
}

// A COMMIT that fails is not taken for one that was written: the copy goes back, and
// is taken up again.
func TestL_C27_ACommitThatFails(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.exec(`CREATE SEQUENCE commits`)
	w.atCommit(`IF nextval('commits') = 1 THEN RAISE EXCEPTION 'not this time'; END IF;`)
	w.order(film, "fast")
	w.pass()
	w.moves(film, "waiting retry")
	w.whole("the COMMIT failed")
	if w.lies(film) != w.two.Media {
		t.Fatal("it moved")
	}
	w.gone("the COMMIT failed", w.two.Fast, folder(film, ""))
	if len(w.files(w.two.Fast+"/.work/moving")) == 0 {
		t.Error("the copy is not where it was")
	}
	w.ends("the next one is written", w.two.Fast)
}

// A rename that fails in the middle of a switch has what was renamed before it go back.
func TestL_C27_ARenameThatFails(t *testing.T) {
	w := newWorld(t)
	dir := w.show(ep1)
	w.order(ep1, "fast")
	w.pass()
	w.order(series, "fast")
	at := w.two.OnFast(dir)
	var names []string
	w.s.at = func(step string) {
		if step != "one by one" {
			return
		}
		all, err := os.ReadDir(at)
		must(t, err)
		if names = names[:0]; len(all) == 2 { // the episodes, and the first that came
			w.write(at+"/seasons/in the way", "x")
		}
		for _, e := range all {
			names = append(names, e.Name())
		}
	}
	w.pass()
	w.goesOn()
	if len(names) < 2 || slices.Contains(names, library.ItemFile) {
		t.Errorf("its record came before %v", names)
	}
	if left := w.files(at); slices.ContainsFunc(left, func(f string) bool {
		return !strings.HasPrefix(f, "episodes/") && !strings.HasPrefix(f, "seasons/")
	}) {
		t.Errorf("some of the series is left at its new place: %v", left)
	}
	w.whole("a rename failed")
	if w.lies(series) != w.two.Media {
		t.Fatal("it moved")
	}
	w.ends("nothing is in the way", w.two.Fast)
}

// A row of the title's files that changes right before the switch is seen by it, though
// nothing in the title's folder changed.
func TestL_C27_ARowRightBeforeTheSwitch(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.on("copied", 1, func() {
		w.exec(`UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere/film.mkv' WHERE kind = 'primary'`)
	})
	w.pass()
	w.moves(film, "stays file-gone")
	if w.lies(film) != w.two.Media {
		t.Error("it moved")
	}
}

// The storage a title leaves goes away right before the copy gets its name: the title
// is not switched.
func TestL_C27_TheOldStorageIsAskedBeforeTheSwitch(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	var back func()
	w.on("written to the catalog", 1, func() { back = storagetest.Ways[0].Take(t, w.two, w.two.Media) })
	w.pass()
	if back == nil {
		t.Fatal("not met")
	}
	w.moves(film, "waiting storage-away")
	back()
	w.goesOn()
	w.ends("back", w.two.Fast)
}

// An original that waits in the trash holds the move.
func TestL_C27_AnOriginalInTheTrash(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	at := w.two.Media + "/.work/trash/20260301/" + sourceOf(film) + "/film.mkv"
	w.write(at, "an older original")
	w.exec(`UPDATE com_nalet_katalog_itemsources SET trashpath = $1`, at)
	w.order(film, "fast")
	w.pass()
	w.moves(film, "waiting original")
	must(t, os.Remove(at))
	w.pass()
	w.moves(film, store.MoveMoved)
}

// ---- the copy ----

// Each file of a copy is synced after the last of it was written, and what is compared
// is read after this machine was told to forget it.
func TestL_C27_ACopyIsReadFromItsDisk(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	var mu sync.Mutex
	did := map[string]string{}
	w.two.Hold(func(op, path string) bool {
		if strings.HasSuffix(path, partSuffix) && strings.HasPrefix(path, w.two.Fast+"/") {
			mu.Lock()
			defer mu.Unlock()
			if op == "write" || op == "sync" || op == "forget" || op == "read" {
				did[path] += op + " "
			}
		}
		return false
	})
	w.pass()
	w.moves(film, store.MoveMoved)
	mu.Lock()
	defer mu.Unlock()
	if len(did) != len(w.has[folder(film, "")]) {
		t.Errorf("%d files were copied", len(did))
	}
	for path, ops := range did {
		wrote, read := strings.Index(ops, "sync forget read "), strings.LastIndex(ops, "write ")
		if wrote < 0 || read > wrote || strings.Index(ops, "read ") < wrote {
			t.Errorf("%s: %s", filepath.Base(path), ops)
		}
	}
}

// A file that changes while it is read is copied as it is in the end.
func TestL_C27_AFileThatChangesWhileItIsRead(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	var once sync.Once
	w.two.Hold(func(op, path string) bool {
		if op == "read" && path == dir+"/metadata/poster.jpg" {
			once.Do(func() {
				must(t, os.WriteFile(path, []byte("another picture, and a longer one, of "+film), 0o644))
				w.keep(folder(film, ""))
			})
		}
		return false
	})
	written := 0
	w.s.at = func(step string) {
		if step == "written" {
			written++
		}
	}
	w.pass()
	w.moves(film, store.MoveMoved)
	if n := len(w.has[folder(film, "")]); written != n {
		t.Errorf("%d copies were read back, of %d files", written, n)
	}
	w.whole("changed while it was read")
}

// What a run before copied counts where its disk has what the record says of it, and
// is copied again otherwise: with other content, with zeros a server that restarted
// left, with another date, with no hash on record, or what is not written once.
func TestL_C27_WhatWasCopiedBefore(t *testing.T) {
	version := "versions/" + versionOf(film) + "/"
	for _, c := range []struct {
		name, file string
		hurt       func(path string)
	}{
		{"as it was", "", nil},
		{"an original with other content", version + "original.mkv", func(path string) { rewrite(t, path, 'x') }},
		{"a segment with other content", version + "hls/v0/seg0.m4s", func(path string) { rewrite(t, path, 'x') }},
		{"zeros", version + "original.mkv", func(path string) { rewrite(t, path, 0) }},
		{"another date", version + "original.mkv", func(path string) {
			at := time.Now().Add(-time.Hour)
			must(t, os.Chtimes(path, at, at))
		}},
		{"no hash on record", version + "package.json", func(path string) { rewrite(t, path, 'x') }},
		{"a description", "metadata.json", func(path string) { rewrite(t, path, 'x') }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.order(film, "fast")
			w.diesAt("copied", 1)
			at := w.two.Fast + "/.work/moving/" + film
			if c.hurt != nil {
				c.hurt(at + "/" + c.file)
			}
			var again []string
			w.s.at = func(step string) {
				if step == "written" {
					again = append(again, w.files(at)...)
				}
			}
			w.pass()
			w.goesOn()
			w.moves(film, store.MoveMoved)
			w.whole(c.name)
			wrote := func(rel string) bool { return slices.Contains(again, part(rel)) }
			for _, rel := range []string{version + "original.mkv", version + "hls/v0/seg0.m4s"} {
				if wrote(rel) != (rel == c.file) {
					t.Errorf("%s was copied again: %t", rel, wrote(rel))
				}
			}
			if !wrote("metadata.json") || !wrote(version+"package.json") {
				t.Errorf("what has no hash on record was taken as it was: %v", again)
			}
		})
	}
}

// rewrite has the file at path hold nothing but b, of the same size and date.
func rewrite(t testing.TB, path string, b byte) {
	t.Helper()
	fi, err := os.Stat(path)
	must(t, err)
	must(t, os.WriteFile(path, bytes.Repeat([]byte{b}, int(fi.Size())), 0o644))
	must(t, os.Chtimes(path, fi.ModTime(), fi.ModTime()))
}

// ---- the new place ----

// A series whose folder is not on the storage the catalog names, as after an older
// backup, with the real one at the new place: that stays.
func TestL_C27_ASeriesThatLiesAtTheNewPlaceAlready(t *testing.T) {
	w := newWorld(t)
	dir := w.show()
	must(t, os.MkdirAll(filepath.Dir(w.two.OnFast(dir)), 0o755))
	must(t, os.Rename(dir, w.two.OnFast(dir)))
	before := w.files(w.two.OnFast(dir))
	w.order(series, "fast")
	w.pass()
	if after := w.files(w.two.OnFast(dir)); !slices.Equal(before, after) || len(w.trash(w.two.Fast)) > 0 {
		t.Errorf("at the new place there are %v, and %v in the trash", after, w.trash(w.two.Fast))
	}
}

// Stopped between the rename and the end of the switch, a move leaves its copy at the
// title's new place. Whoever ends the move then, the copy goes into the trash there,
// also where that storage is away at that moment; and the move is over at once.
func TestL_C27_ACopyAtTheNewPlaceThatNobodyWants(t *testing.T) {
	for _, then := range []string{"ended", "removed", "ordered to where it lies"} {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, away %t", then, away), func(t *testing.T) {
				w := newWorld(t)
				w.movie(film)
				w.order(film, "fast")
				w.diesAt("renamed", 1)
				had := len(w.files(w.two.Fast + "/" + folder(film, "")))
				back := func() {}
				if away {
					back = storagetest.Ways[0].Take(t, w.two, w.two.Fast)
				}
				ctx := context.Background()
				switch then {
				case "ended":
					must(t, w.s.End(ctx, film))
					if err := w.s.End(ctx, film); code(err) != "NOT_FOUND" {
						t.Errorf("ended twice: %v", err)
					}
				case "removed":
					w.removed(film)
				default:
					w.order(film, "media")
				}
				if then != "removed" {
					if all, n, _, err := w.s.List(ctx, "", "", store.MoveFilter{}); err != nil || n != 0 || len(all) != 0 {
						t.Errorf("a move that is over is listed: %+v, %v", all, err)
					}
				}
				w.pass()
				if away {
					if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE state = 'over'`); n != 1 {
						t.Errorf("what is left there is not known any more")
					}
					back()
				}
				w.settles() // the pass before found that a title was removed
				w.gone(then, w.two.Fast, folder(film, ""))
				if in := w.trash(w.two.Fast); len(in) != 1 || !strings.HasPrefix(filepath.Base(in[0]), "moved-"+film) || len(w.files(in[0])) != had {
					t.Errorf("the trash holds %v", in)
				}
				if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
					t.Errorf("%d rows are left", n)
				}
				w.clean(then)
				w.whole(then)
			})
		}
	}
}

// Of a series whose folder holds an episode there, what the move put there goes, and
// the episode stays. A title that came to lie there since is let alone.
func TestL_C27_WhatAnEndedMoveLeavesAlone(t *testing.T) {
	w := newWorld(t)
	dir := w.show(ep1)
	w.order(ep1, "fast")
	w.pass()
	w.order(series, "fast")
	w.diesAt("one by one", 2)
	must(t, w.s.End(context.Background(), series))
	w.pass()
	if left := w.files(w.two.OnFast(dir)); slices.ContainsFunc(left, func(f string) bool { return !strings.HasPrefix(f, "episodes/") }) {
		t.Errorf("some of the series is there still: %v", left)
	}
	w.whole("the series' move is ended")

	w = newWorld(t)
	dir = w.movie(film)
	w.order(film, "fast")
	w.diesAt("renamed", 1)
	must(t, w.s.End(context.Background(), film))
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $1`, storagetest.FastID)
	w.pass()
	if len(w.files(w.two.OnFast(dir))) != len(w.has[folder(film, "")]) || len(w.trash(w.two.Fast)) > 0 {
		t.Error("a title went into the trash of the storage it lies on")
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		t.Errorf("%d rows are left", n)
	}
}

// diesAt runs passes that end at once until one ended at the nth step of the name.
func (w *world) diesAt(step string, nth int) {
	w.t.Helper()
	met := w.on(step, nth, func() { panic(killed{}) })
	defer func() {
		w.s = w.instance()
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
		}
		if !*met {
			w.t.Fatalf("it did not come to %q", step)
		}
	}()
	w.pass()
}

// ---- the old folder ----

// An instance that lets an old folder go loses the lock, and another one carries out
// the order back at once: the first one touches nothing of the title that is there
// again.
func TestL_C27_TheLockIsLostWhileTheOldFolderGoes(t *testing.T) {
	for _, at := range []string{"leaving", "taken away", "one old file", "deleted"} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.order(film, "fast")
			w.pass()
			w.exec(`UPDATE com_nalet_katalog_storagemoves SET switchedat = now() - interval '25 hours'`) // of this move alone
			w.order(film, "media")
			one, two := w.instance(), w.brokenInstance(new(atomic.Bool))
			one.look = time.Hour // it asks once, and then where it has to
			met := false
			one.at = func(step string) {
				if step != at || met {
					return
				}
				met = true
				w.losesLock()
				w.oneOrNothing("the lock is lost", w.two.Media)
				must(t, two.Pass(context.Background()))
				w.whole("the other instance is through")
				if w.lies(film) != w.two.Media {
					t.Error("it is not back")
				}
			}
			_ = one.Pass(context.Background()) // it ends with the lost lock, or has nothing more to do
			if !met {
				t.Fatal("not met")
			}
			w.whole("the first is through")
			w.s = w.instance()
			w.ends("a day later", w.two.Media)
		})
	}
}

// The storage of an old folder goes away while the folder goes, and the one an ended
// move was to go to before that was asked, in each way it can: nothing is touched
// where it was, and once it is back all comes to its end.
func TestL_C27_TheStorageOfWhatGoesIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		for _, step := range []string{"leaving", "taken away", "one old file", "ended"} {
			t.Run(way.Name+", "+step, func(t *testing.T) {
				w := newWorldThat(t, way.Name)
				w.movie(film)
				w.order(film, "fast")
				var back func()
				if step == "ended" {
					w.diesAt("renamed", 1)
					back = way.Take(t, w.two, w.two.Fast)
					must(t, w.s.End(context.Background(), film))
					w.pass()
					if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE state = 'over'`); n != 1 {
						t.Error("what is left there is not known any more")
					}
					back()
					w.settles()
					w.gone("back", w.two.Fast, folder(film, ""))
					w.whole("back")
					return
				}
				w.settles()
				w.later(Kept + time.Hour)
				w.on(step, 1, func() { back = way.Take(t, w.two, w.two.Media) })
				w.comes(func() bool { return back != nil })
				w.moves(film, store.MoveMoved)
				w.whole("away")
				back()
				w.goesOn()
				w.oneOrNothing("back", w.two.Media)
				w.ends("back", w.two.Fast)
				if left := w.trash(w.two.Media); len(left) > 0 {
					t.Errorf("the trash holds %v", left)
				}
			})
		}
	}
}

// The files that are at their new place are deleted at once, and what was written into
// the old folder in the last moment stays in the trash, where it goes with its day.
func TestL_C27_AFileWrittenIntoTheOldFolder(t *testing.T) {
	for _, late := range []bool{false, true} {
		w := newWorld(t)
		dir := w.movie(film)
		rel := "versions/" + versionOf(film) + "/original.mkv"
		w.order(film, "fast")
		w.pass()
		w.later(Kept + time.Hour)
		write := func() {
			b, err := os.ReadFile(dir + "/" + rel)
			must(t, err)
			must(t, os.WriteFile(dir+"/"+rel, bytes.ToUpper(b), 0o644)) // of the same size
		}
		if !late {
			write()
			w.pass()
			if len(w.files(dir)) != len(w.has[folder(film, "")]) {
				t.Error("the folder went, and with it what was written last")
			}
			continue
		}
		var once sync.Once
		w.two.Hold(func(op, path string) bool {
			if op == "rename" && path == dir {
				once.Do(write)
			}
			return false
		})
		w.pass()
		w.gone("late", w.two.Media, folder(film, ""))
		in := w.trash(w.two.Media)
		if len(in) != 1 || !slices.Equal(w.files(in[0]), []string{rel}) {
			t.Fatalf("the trash holds %v", w.files(w.two.Media+"/.work/trash"))
		}
		if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
			t.Error("the folder is owed still")
		}
	}
}

// Of a series' own folder its record leaves its place first: without it the folder is
// no title's.
func TestL_C27_ASeriesOldFolderGoesRecordFirst(t *testing.T) {
	w := newWorld(t)
	dir := w.show(ep1)
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'in_progress'`) // the episode stays
	w.order(series, "fast")
	w.pass()
	w.later(Kept + time.Hour)
	var mu sync.Mutex
	var went []string
	w.two.Hold(func(op, path string) bool {
		if op == "rename" && filepath.Dir(path) == dir {
			mu.Lock()
			defer mu.Unlock()
			went = append(went, filepath.Base(path))
		}
		return false
	})
	w.pass()
	mu.Lock()
	defer mu.Unlock()
	if len(went) < 4 || went[0] != library.ItemFile || slices.Contains(went, "episodes") {
		t.Errorf("they went in this order: %v", went)
	}
	w.whole("the series' folder went, and the episode's did not")
}

// A title that is ordered elsewhere, or found, while its old folder is compared: the
// folder is not taken away, as the catalog is asked once more under the title's lock.
func TestL_C27_ATitleThatChangesItsPlaceMeanwhile(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.later(Kept + time.Hour)
	w.s.look = time.Hour // the catalog is asked at the start, and then under the lock alone
	var once sync.Once
	w.two.Hold(func(op, path string) bool {
		if op == "lstat" && path == w.two.OnFast(dir) {
			once.Do(func() { w.exec(`UPDATE com_nalet_katalog_items SET storage_id = NULL`) })
		}
		return false
	})
	w.pass()
	if len(w.files(dir)) != len(w.has[folder(film, "")]) {
		t.Error("the folder the catalog names went")
	}
}

// Two storages that are one disk: the old folder is the new one, and stays.
func TestL_C27_OneDiskTwice(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	for _, rel := range w.files(dir) {
		must(t, os.Remove(w.two.OnFast(dir)+"/"+rel))
		must(t, os.Link(dir+"/"+rel, w.two.OnFast(dir)+"/"+rel))
	}
	w.later(Kept + time.Hour)
	w.pass()
	if len(w.files(dir)) != len(w.has[folder(film, "")]) {
		t.Error("the folder went")
	}
}

// A file of an extra that is another at the new place holds the old folder, as does any
// file that is empty there, until the catalog packaged the extra anew or removed it.
func TestL_C27_AnExtraThatIsAnotherAtTheNewPlace(t *testing.T) {
	const x = "7a7a0000-0000-4000-8000-000000000001"
	seg := "extras/" + x + "/hls/v0/seg0.m4s"
	for _, c := range []struct {
		name, file string
		now        string
		then       string
		goes       bool
	}{
		{"cut to nothing", seg, "", "", false},
		{"cut short", seg, "a segment", "", false},
		{"cut to nothing, and packaged anew", seg, "", `UPDATE com_nalet_katalog_itemextras SET packagedat = now() + interval '1 minute'`, false},
		{"packaged anew", seg, "a segment", `UPDATE com_nalet_katalog_itemextras SET packagedat = now() + interval '1 minute'`, true},
		{"removed", seg, "none", `UPDATE com_nalet_katalog_itemextras SET removedat = now()`, true},
		{"an event that is empty", "events/20260301T120000Z-00000001-taken/event.json", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			dir := w.movie(film)
			w.write(dir+"/"+seg, strings.Repeat("a segment of the extra ", 40))
			w.exec(`INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, packagedat, recordpath, packagepath)
				VALUES ($1, $2, 'featurette', 'About it', 'api', 'ready', now() - interval '1 day', $3, $3)`, x, film, dir+"/extras/"+x)
			w.keep(folder(film, ""))
			w.order(film, "fast")
			w.pass()
			w.whole("moved")
			at := w.two.OnFast(dir) + "/" + c.file
			if c.now == "none" {
				must(t, os.Remove(at))
			} else {
				must(t, os.WriteFile(at, []byte(c.now), 0o644))
			}
			if c.then != "" {
				w.exec(c.then)
			}
			w.later(Kept + time.Hour)
			w.pass()
			if left := w.files(dir); (len(left) == 0) != c.goes {
				t.Errorf("%d files are left in the old folder", len(left))
			}
		})
	}
}

// Folders of an old move that are no title's, or another's, have nothing deleted.
func TestL_C27_OddFoldersOfAnOldFolder(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.order(film, "fast")
	w.pass()
	w.later(Kept + time.Hour)
	before := storagetest.Files(t, w.two.Media)
	for _, odd := range []string{`{}`, `{movies}`, `{"movies/3f"}`, `{"movies/3f/../3f"}`, `{""}`, `{/}`, `{.}`, `{"movies/3f/` + other + `"}`} {
		w.exec(`UPDATE com_nalet_katalog_storagemoves SET folders = $1::text[]`, odd)
		w.pass()
		if after := storagetest.Files(t, w.two.Media); after != before {
			t.Fatalf("%s: files went", odd)
		}
	}
	w.whole("odd folders")
}

// A storage whose top is a link is moved to and from as any other.
func TestL_C27_AStorageWhoseTopIsALink(t *testing.T) {
	real, link := t.TempDir()+"/disk", t.TempDir()+"/fast"
	must(t, errors.Join(os.MkdirAll(real, 0o755), os.Symlink(real, link)))
	w := newWorldOn(t, link, patient)
	w.movie(film)
	w.show(ep1)
	librarytest.Write(t, w.two.Media+"/movies/readme.txt", []byte("x"))
	for _, to := range []string{"fast", "media"} {
		w.order(film, to)
		w.order(series, to)
		top := w.two.Media
		if to == "fast" {
			top = w.two.Fast
		}
		w.ends("to "+to, top)
	}
}
