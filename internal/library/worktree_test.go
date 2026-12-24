package library

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The work folder's folders, as they lie under the library's root, sorted.
var treeFolders = []string{".work/extras", ".work/inbox", ".work/incoming", ".work/legacy", ".work/migration",
	".work/quarantine", ".work/replace", ".work/staging", ".work/trash"}

// foldersIn are the folders under dir, by their paths in it.
func foldersIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if NotThere(err) {
			return nil
		}
		if err == nil && d.IsDir() && path != dir {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o775); err != nil {
			t.Fatal(err)
		}
	}
}

// allTreeFolders are treeFolders with .work itself.
func allTreeFolders() []string {
	return append([]string{".work"}, treeFolders...)
}

// emptied is what is said of the root of a volume that is there and empty:
// byHand is the folder a new empty volume needs made once.
func emptied(root, byHand string) string {
	return missingOrEmpty(root).Error() + "; a new empty volume needs " + byHand + " made once"
}

// An installation in use whose library's root is empty, as the mount point of
// a volume that is gone, or missing, gets no folder, and the error says so;
// where the root is there, with the step by hand for a new empty volume.
func TestNothingIsMadeOfAVolumeThatIsAway(t *testing.T) {
	for name, c := range map[string]struct {
		put  string // what there is, under the test's folder
		want func(lib string) string
	}{
		"empty": {"library", func(lib string) string { return emptied(lib, lib+"/movies") }},
		// people/ is what a write into the empty mount point made
		"people alone": {"library/people/ab", func(lib string) string { return emptied(lib, lib+"/movies") }},
		// The folder above holds something: the root is not made all the same.
		"missing": {"other", func(lib string) string { return missingOrEmpty(lib).Error() }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			lib := dir + "/library"
			mkdirs(t, filepath.Join(dir, c.put))
			before := foldersIn(t, dir)
			err := EnsureWorkTree(config.Config{LibraryRoot: lib}, true)
			var away *Away
			if !errors.As(err, &away) || err.Error() != c.want(lib) || Remedy(err) != "mount the disk" {
				t.Errorf("the error: %v", err)
			}
			if after := foldersIn(t, dir); !slices.Equal(before, after) {
				t.Errorf("made: %v, before %v", after, before)
			}
		})
	}
}

// One in use whose volume is there gets the folders: the originals on it, or
// the work folder someone made on an empty new one, as the workers ask for.
func TestAVolumeInUseGetsItsFolders(t *testing.T) {
	for name, holds := range map[string][]string{"originals": {"media"}, "a work folder": {".work"},
		"an empty work folder beside the record": {"movies", ".work"}, "originals beside the people": {"media", "people"}} {
		t.Run(name, func(t *testing.T) {
			lib := t.TempDir()
			for _, d := range holds {
				mkdirs(t, filepath.Join(lib, d))
			}
			if err := EnsureWorkTree(config.Config{LibraryRoot: lib}, true); err != nil {
				t.Fatal(err)
			}
			want := allTreeFolders()
			for _, d := range holds {
				if d != ".work" {
					want = append(want, d)
				}
			}
			slices.Sort(want)
			got := foldersIn(t, lib)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("folders %v, want %v", got, want)
			}
		})
	}
}

// Each volume is judged by itself: a configured folder outside the library's
// root may be on one of its own. What is away gets nothing, and holds up no
// other.
func TestEachVolumeOfTheWorkTreeOnItsOwn(t *testing.T) {
	under := func(dirs ...string) []string { slices.Sort(dirs); return dirs }
	sorted := func(t *testing.T, dir string) []string { got := foldersIn(t, dir); slices.Sort(got); return got }

	t.Run("the library's away, the arrivals' and the extras' there or away", func(t *testing.T) {
		dir := t.TempDir()
		lib := dir + "/library"
		mkdirs(t, lib, dir+"/drop/kept", dir+"/spare") // spare: a mount point left empty
		err := EnsureWorkTree(config.Config{LibraryRoot: lib, ArrivalsRoot: dir + "/drop/incoming",
			ExtrasRoot: dir + "/spare/extras"}, true)
		if err == nil || err.Error() != emptied(dir+"/spare", dir+"/spare/extras")+"\n"+emptied(lib, lib+"/movies") {
			t.Errorf("the error: %v", err)
		}
		if got, want := sorted(t, dir), under("drop", "drop/incoming", "drop/kept", "library", "spare"); !slices.Equal(got, want) {
			t.Errorf("folders %v, want %v", got, want)
		}
	})

	t.Run("the work folder's own volume away", func(t *testing.T) {
		dir := t.TempDir()
		lib := dir + "/library"
		mkdirs(t, lib+"/movies", dir+"/scratch", dir+"/drop") // scratch: a mount point left empty
		err := EnsureWorkTree(config.Config{LibraryRoot: lib, WorkRoot: dir + "/scratch", ArrivalsRoot: dir + "/drop"}, true)
		if err == nil || err.Error() != emptied(dir+"/scratch", dir+"/scratch/extras") {
			t.Errorf("the error: %v", err)
		}
		if got, want := sorted(t, dir), under("drop", "library", "library/movies", "scratch"); !slices.Equal(got, want) {
			t.Errorf("folders %v, want %v", got, want)
		}
	})

	t.Run("a new work folder on a volume that is there", func(t *testing.T) {
		dir := t.TempDir()
		lib := dir + "/library"
		mkdirs(t, lib+"/movies", dir+"/scratch/other")
		work := dir + "/scratch/work"
		if err := EnsureWorkTree(config.Config{LibraryRoot: lib, WorkRoot: work}, true); err != nil {
			t.Fatal(err)
		}
		for _, d := range treeFolders {
			if fi, err := os.Stat(filepath.Join(work, filepath.Base(d))); err != nil || !fi.IsDir() {
				t.Errorf("%s: %v", d, err)
			}
		}
	})
}

// A new installation whose work folder lies outside the library's root gets
// movies/ in the library, so that its first record is written without a step by
// hand. One in use gets nothing: there the step is that one.
func TestANewLibraryBesideItsWorkFolderTakesItsFirstRecord(t *testing.T) {
	dir := t.TempDir()
	lib, work := dir+"/library", dir+"/work"
	mkdirs(t, lib, work) // work: a mount point left empty
	cfg := config.Config{LibraryRoot: lib, WorkRoot: work}
	if err := EnsureWorkTree(cfg, true); err == nil {
		t.Error("a work folder for a volume that is away")
	}
	if got := foldersIn(t, lib); len(got) != 0 {
		t.Errorf("made in the library of a catalog in use: %v", got)
	}
	if err := EnsureWorkTree(cfg, false); err != nil {
		t.Fatal(err)
	}
	Guard(cfg)
	if err := MkdirAll(lib + "/movies/aa/one"); err != nil {
		t.Errorf("the first record's folder: %v", err)
	}

	// the step is movies/ also where the folder that is missing is another
	lib = dir + "/emptied"
	mkdirs(t, lib)
	err := EnsureWorkTree(config.Config{LibraryRoot: lib, WorkRoot: lib + "/.work"}, true)
	if err == nil || err.Error() != emptied(lib, lib+"/movies") {
		t.Errorf("the error: %v", err)
	}
	mkdirs(t, lib+"/movies")
	if err := EnsureWorkTree(config.Config{LibraryRoot: lib, WorkRoot: lib + "/.work"}, true); err != nil {
		t.Errorf("with movies/ made: %v", err)
	}
}

// A folder the configuration sets is judged by itself, also below the
// library's root, where it may be a volume of its own: its empty mount point
// gets nothing, and once it holds something its folders are made.
func TestASetRootIsJudgedByItself(t *testing.T) {
	for name, c := range map[string]struct {
		mount  string // the mount point, under the library's root
		set    func(cfg *config.Config, lib string)
		byHand string // under the library's root
	}{
		"WORK_ROOT": {"scratch", func(c *config.Config, lib string) { c.WorkRoot = lib + "/scratch" },
			"scratch/incoming"},
		"WORK_ROOT at the default": {".work", func(c *config.Config, lib string) { c.WorkRoot = lib + "/.work" },
			".work/incoming"},
		"ARRIVALS_ROOT": {"drop", func(c *config.Config, lib string) { c.ArrivalsRoot = lib + "/drop/incoming" },
			"drop/incoming"},
		"EXTRAS_ROOT": {"spare", func(c *config.Config, lib string) { c.ExtrasRoot = lib + "/spare/extras" },
			"spare/extras"},
	} {
		t.Run(name, func(t *testing.T) {
			lib := t.TempDir()
			mount := filepath.Join(lib, c.mount)
			mkdirs(t, lib+"/movies", mount)
			cfg := config.Config{LibraryRoot: lib}
			c.set(&cfg, lib)
			err := EnsureWorkTree(cfg, true)
			if err == nil || err.Error() != emptied(mount, filepath.Join(lib, c.byHand)) {
				t.Errorf("the error: %v", err)
			}
			if got := foldersIn(t, mount); len(got) != 0 {
				t.Errorf("made in the empty mount point: %v", got)
			}

			mkdirs(t, mount+"/kept")
			if err := EnsureWorkTree(cfg, true); err != nil {
				t.Errorf("with the volume there: %v", err)
			}
			if _, err := os.Stat(filepath.Join(lib, c.byHand)); err != nil {
				t.Error(err)
			}
		})
	}
}

// Folders are made one level at a time, each only while the volume's root is
// the folder that was looked at: one whose volume goes meanwhile is not made
// again, and nothing is made in the mount point it leaves.
func TestAVolumeThatGoesMeanwhileIsNotMadeAgain(t *testing.T) {
	// unmount puts an empty folder in the place of the one that is moved away.
	unmount := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Rename(path, path+".gone"); err != nil {
			t.Fatal(err)
		}
		mkdirs(t, path)
	}
	for name, c := range map[string]struct {
		work  string // WORK_ROOT, under the test's folder; "" the default
		at    int    // the folder being made when the volume goes
		goes  func(t *testing.T, dir string)
		empty string // the mount point left, under the test's folder
	}{
		"the folder is removed": {at: 1, goes: func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir + "/library"); err != nil {
				t.Fatal(err)
			}
		}},
		"the mount point stays": {at: 1, empty: "library",
			goes: func(t *testing.T, dir string) { unmount(t, dir+"/library") }},
		"between two levels": {at: 2, empty: "library",
			goes: func(t *testing.T, dir string) { unmount(t, dir+"/library") }},
		"before a set root is made": {work: "mnt/work", at: 1, empty: "mnt",
			goes: func(t *testing.T, dir string) { unmount(t, dir+"/mnt") }},
		"below a set root": {work: "scratch", at: 1, empty: "scratch",
			goes: func(t *testing.T, dir string) { unmount(t, dir+"/scratch") }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mkdirs(t, dir+"/library/movies", dir+"/mnt/other", dir+"/scratch/other")
			cfg := config.Config{LibraryRoot: dir + "/library"}
			if c.work != "" {
				cfg.WorkRoot = filepath.Join(dir, c.work)
			}
			was := making
			t.Cleanup(func() { making = was })
			made := 0
			making = func(string) {
				if made++; made == c.at {
					c.goes(t, dir)
				}
			}
			if err := EnsureWorkTree(cfg, true); err == nil {
				t.Error("no error")
			}
			if c.empty == "" {
				if _, err := os.Stat(dir + "/library"); !os.IsNotExist(err) {
					t.Errorf("made again: %v", err)
				}
				return
			}
			if got := foldersIn(t, filepath.Join(dir, c.empty)); len(got) != 0 {
				t.Errorf("made in the empty mount point: %v", got)
			}
		})
	}
}

// A disk that does not answer as it should, a link that leads nowhere and a
// file in a folder's place are said, and nothing is made.
func TestWhatIsNoVolumeThatIsThere(t *testing.T) {
	for name, c := range map[string]struct {
		make func(t *testing.T, lib string)
		say  func(lib string) string
	}{
		"a root that can't be read": {func(t *testing.T, lib string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every folder")
			}
			mkdirs(t, lib+"/movies")
			if err := os.Chmod(lib, 0o333); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(lib, 0o775) })
		}, func(lib string) string { return "disk of " + lib + ": not ready (" }},
		"a link that leads nowhere": {func(t *testing.T, lib string) {
			mkdirs(t, lib+"/movies")
			if err := os.Symlink(lib+"/elsewhere", lib+"/.work"); err != nil {
				t.Fatal(err)
			}
		}, func(lib string) string { return "the link " + lib + "/.work leads nowhere" }},
		// The folder's own disk does not say: nothing is tried on it.
		"a folder whose disk does not say": {func(t *testing.T, lib string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every folder")
			}
			mkdirs(t, lib+"/movies", lib+"/.work")
			if err := os.Chmod(lib+"/.work", 0o666); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(lib+"/.work", 0o775) })
		}, func(lib string) string { return "disk of " + lib + "/.work/incoming: not ready (" }},
		"a file in the work folder's place": {func(t *testing.T, lib string) {
			mkdirs(t, lib+"/movies")
			if err := os.WriteFile(lib+"/.work", nil, 0o664); err != nil {
				t.Fatal(err)
			}
		}, func(lib string) string { return lib + "/.work is no folder" }},
	} {
		t.Run(name, func(t *testing.T) {
			lib := t.TempDir() + "/library"
			c.make(t, lib)
			err := EnsureWorkTree(config.Config{LibraryRoot: lib}, true)
			if err == nil || !strings.Contains(err.Error(), c.say(lib)) {
				t.Errorf("the error: %v", err)
			}
			_ = os.Chmod(lib, 0o775)
			if fi, err := os.Stat(lib + "/.work/incoming"); err == nil {
				t.Errorf("made %s", fi.Name())
			}
		})
	}
}

// Anything the catalog holds that lay on the library's volumes makes it one in
// use; a new one holds none of it.
func TestWhatMakesACatalogInUse(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('1', 'library.layout', 'v2')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_people (id, name) VALUES ('p', 'Ada')`)
	if in, err := InUse(ctx, st.Pool()); err != nil || in {
		t.Fatalf("a new catalog: %v, %v", in, err)
	}
	for table, row := range map[string]string{
		"com_nalet_katalog_items":          `(id, type, title) VALUES ('m', 'movie', 'A Film')`,
		"com_nalet_katalog_deleteditems":   `(id, type, title, deletedby) VALUES ('m', 'movie', 'A Film', 'test')`,
		"com_nalet_katalog_playbackassets": `(id, item_id, path) VALUES ('a', 'm', '/packages/m/master.m3u8')`,
		"com_nalet_katalog_itemsources":    `(id, item_id, filename, sizebytes) VALUES ('s', 'm', 'a.mkv', 1)`,
		"com_nalet_katalog_itemversions":   `(id, item_id, state) VALUES ('v', 'm', 'superseded')`,
		"com_nalet_katalog_itemextras": `(id, item_id, kind, title, registeredby) VALUES ('x', 'm', 'trailer', 'A Trailer',
			'api')`,
	} {
		storetest.Exec(t, st, `INSERT INTO `+table+` `+row)
		if in, err := InUse(ctx, st.Pool()); err != nil || !in {
			t.Errorf("a row in %s alone: in use %v, %v", table, in, err)
		}
		storetest.Exec(t, st, `DELETE FROM `+table)
	}

	// A table of a migration that is not in place holds nothing; without the
	// titles' the database has not answered.
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_itemextras CASCADE`)
	if in, err := InUse(ctx, st.Pool()); err != nil || in {
		t.Errorf("without the extras' table: %v, %v", in, err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items RENAME TO items_elsewhere`)
	if in, err := InUse(ctx, st.Pool()); err == nil {
		t.Errorf("without the titles' table: %v, no error", in)
	}
}

// keptTree is a catalog of the v2 layout with a work folder to be kept.
func keptTree(t *testing.T) (*store.Store, string, *WorkTree) {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('1', 'library.layout', 'v2')`)
	lib := t.TempDir()
	w := NewWorkTree(st.Pool(), config.Config{LibraryRoot: lib})
	w.every, w.answer = 10*time.Millisecond, 5*time.Second
	return st, lib, w
}

// ended waits until every goroutine of w has ended.
func ended(t *testing.T, w *WorkTree) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		w.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("the keeper does not end")
	}
}

func started(t *testing.T, w *WorkTree) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	// Its folders go with the test: nothing may be made in them then.
	t.Cleanup(func() {
		cancel()
		ended(t, w)
	})
	done := make(chan struct{})
	go func() {
		w.Start(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the start waits on")
	}
}

func comes(t *testing.T, path string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s does not come", path)
		}
	}
}

// A new installation has its folders when the start returns, also where its
// root is not there yet. With the legacy layout nothing is made.
func TestANewInstallationHasItsFoldersAtTheStart(t *testing.T) {
	_, lib, w := keptTree(t)
	started(t, w)
	got := foldersIn(t, lib)
	slices.Sort(got)
	if want := allTreeFolders(); !slices.Equal(got, want) {
		t.Errorf("folders %v, want %v", got, want)
	}

	st, lib, w := keptTree(t)
	w.cfg.LibraryRoot = lib + "/not/yet"
	started(t, w)
	if _, err := os.Stat(lib + "/not/yet/.work/incoming"); err != nil {
		t.Error(err)
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_settings SET valuetext = 'legacy' WHERE key = 'library.layout'`)
	w.cfg.LibraryRoot = lib + "/legacy"
	started(t, w)
	if _, err := os.Stat(lib + "/legacy"); !os.IsNotExist(err) {
		t.Errorf("made with the legacy layout: %v", err)
	}
}

// A database that does not answer at the start has nothing made on a guess:
// neither one that errs nor one that waits. The folders are made once it does.
func TestNothingIsMadeWithoutTheDatabasesWord(t *testing.T) {
	t.Run("it errs", func(t *testing.T) {
		st, lib, w := keptTree(t)
		storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items RENAME TO items_elsewhere`)
		started(t, w)
		if got := foldersIn(t, lib); len(got) != 0 {
			t.Fatalf("made on a guess: %v", got)
		}
		storetest.Exec(t, st, `ALTER TABLE items_elsewhere RENAME TO com_nalet_katalog_items`)
		comes(t, lib+"/.work/incoming")
	})
	t.Run("it waits", func(t *testing.T) {
		st, lib, w := keptTree(t)
		w.answer = time.Second
		tx, err := st.Pool().Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(context.Background(), `LOCK TABLE com_nalet_katalog_items IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		started(t, w)
		if got := foldersIn(t, lib); len(got) != 0 {
			t.Fatalf("made on a guess: %v", got)
		}
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		comes(t, lib+"/.work/incoming")
	})
}

// A disk that does not answer holds the start up no longer than a look waits,
// nor does telling of it; the folders are made once it answers, and the last
// word told is that it did.
func TestADiskThatDoesNotAnswerHoldsNoStart(t *testing.T) {
	_, lib, w := keptTree(t)
	w.answer = time.Second // the database's two answers have to be in by then
	answer, written := make(chan struct{}), make(chan struct{})
	w.Looking = func(string) { <-answer }
	told := make(chan bool, 100)
	w.Looked = func(_ context.Context, dir string, answered bool) {
		if dir != lib+"/.work/incoming" {
			t.Errorf("the arrivals %q", dir)
		}
		if !answered {
			<-written // the database takes its time over this word
		}
		told <- answered
	}
	started(t, w)
	if got := foldersIn(t, lib); len(got) != 0 {
		t.Fatalf("made with the disk silent: %v", got)
	}
	next := func() bool {
		t.Helper()
		select {
		case got := <-told:
			return got
		case <-time.After(10 * time.Second):
			t.Fatal("nothing more is told")
			return false
		}
	}
	close(answer)
	comes(t, lib+"/.work/trash")
	if !next() {
		t.Fatal("its answer is not told of")
	}
	close(written)
	if next() {
		t.Fatal("that it did not answer is not told of")
	}
	if !next() {
		t.Error("the last word is that it did not answer")
	}
}

// A volume that does not answer holds up no other: the others' folders are
// made, the arrivals folder on one of them is not said to be out of reach, and
// the silent one is not asked again until it has answered.
func TestAVolumeThatDoesNotAnswerHoldsUpNoOther(t *testing.T) {
	st, lib, w := keptTree(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES ('m', 'movie', 'A Film')`)
	spare := t.TempDir()
	mkdirs(t, lib+"/movies", spare+"/kept")
	w.cfg.ExtrasRoot = spare + "/extras"
	w.answer = time.Second // the database's two answers have to be in by then
	answer := make(chan struct{})
	var asked atomic.Int32
	w.Looking = func(root string) {
		if root == spare+"/extras" {
			asked.Add(1)
			<-answer
		}
	}
	told := make(chan bool, 100)
	w.Looked = func(_ context.Context, _ string, answered bool) { told <- answered }
	said := logged(t)
	started(t, w)
	free := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(free) // before the one that waits for the keeper
	for _, d := range []string{"incoming", "replace", "inbox", "staging", "trash", "quarantine", "migration", "legacy"} {
		if _, err := os.Stat(lib + "/.work/" + d); err != nil {
			t.Error(err)
		}
	}
	time.Sleep(100 * time.Millisecond) // several of w.every
	if n := asked.Load(); n != 1 {
		t.Errorf("the silent volume was asked %d times", n)
	}
	if _, err := os.Stat(spare + "/extras"); !os.IsNotExist(err) {
		t.Errorf("made on the silent volume: %v", err)
	}
	if len(told) != 1 || !<-told {
		t.Error("the arrivals' volume answered, and nothing else is to be said of it")
	}
	if got := said.lines("could not be made"); len(got) != 1 ||
		!strings.Contains(got[0], "on "+spare+"/extras: disk: no answer within 1s;") {
		t.Errorf("logged %q", got)
	}
	free()
	comes(t, spare+"/extras")
}

// Why a volume's folders could not be made is logged once while it lasts, and
// that they are there, once they are.
func TestAVolumeThatIsAwayIsSaidOnce(t *testing.T) {
	st, lib, w := keptTree(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES ('m', 'movie', 'A Film')`)
	looks := make(chan struct{}, 1)
	w.Looked = func(context.Context, string, bool) {
		select {
		case looks <- struct{}{}:
		default:
		}
	}
	said := logged(t)
	started(t, w)
	for i := 0; i < 5; i++ {
		select {
		case <-looks:
		case <-time.After(10 * time.Second):
			t.Fatal("no look follows")
		}
	}
	got := said.lines("catalog: the library's work folder")
	want := "could not be made on " + lib + ": " + emptied(lib, lib+"/movies") + "; it is tried again every 10ms"
	if len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Errorf("logged %q", got)
	}
	mkdirs(t, lib+"/movies")
	ended(t, w) // by itself: nothing is left to do
	if got := said.lines("catalog: the library's work folder"); len(got) != 1 ||
		!strings.HasSuffix(got[0], "is there on "+lib) {
		t.Errorf("logged %q", got)
	}
}

// A look that waits for the disk when the service ends is left without a word:
// the disk did not fail to answer.
func TestTheKeeperEndsWithTheService(t *testing.T) {
	_, _, w := keptTree(t)
	w.answer = time.Minute
	looking, answer := make(chan struct{}), make(chan struct{})
	w.Looking = func(string) {
		close(looking)
		<-answer
	}
	var silent atomic.Bool
	w.Looked = func(_ context.Context, _ string, answered bool) {
		if !answered {
			silent.Store(true)
		}
	}
	said := logged(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	returned := make(chan struct{})
	go func() {
		w.Start(ctx)
		close(returned)
	}()
	for _, c := range []<-chan struct{}{looking, returned} {
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal("the start waits on")
		}
		cancel()
	}
	close(answer)
	ended(t, w)
	if got := said.lines("catalog: the library's work folder"); len(got) != 0 || silent.Load() {
		t.Errorf("said at the end: %q, silent %v", got, silent.Load())
	}
}
