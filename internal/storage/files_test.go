package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hangs has the accesses to the storage d that is says not come back until the
// test ends, or back is called.
func hangs(t *testing.T, d *Disk, is func(op, path string) bool) (back func()) {
	t.Helper()
	over := make(chan struct{})
	back = sync.OnceFunc(func() { close(over) })
	t.Cleanup(back)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.before = func(op, path string) {
		if is(op, path) {
			<-over
		}
	}
	return back
}

// put writes a file on a disk.
func put(t *testing.T, path, says string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(says), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// accesses is each access to a file and to a folder there, and what changes it.
func accesses(file, dir string) (reads, changes map[string]func() error) {
	other := filepath.Join(filepath.Dir(file), "other")
	return map[string]func() error{
		"Stat":         func() error { _, err := Stat(file); return err },
		"Lstat":        func() error { _, err := Lstat(file); return err },
		"Readlink":     func() error { _, err := Readlink(file); return err },
		"EvalSymlinks": func() error { _, err := EvalSymlinks(file); return err },
		"ReadFile":     func() error { _, err := ReadFile(file); return err },
		"ReadDir":      func() error { _, err := ReadDir(dir); return err },
		"WalkDir": func() error {
			return WalkDir(dir, func(_ string, _ fs.DirEntry, err error) error { return err })
		},
		"Glob": func() error { _, err := Glob(dir + "/*.mkv"); return err },
		"Open": func() error {
			f, err := Open(file)
			if err == nil {
				_ = f.Close()
			}
			return err
		},
		"Do": func() error { return Do(file, "stat", func() error { _, err := os.Stat(file); return err }) },
	}, map[string]func() error{
		"Remove":    func() error { return Remove(file) },
		"RemoveAll": func() error { return RemoveAll(dir) },
		"Rename":    func() error { return Rename(file, other) },
		"Moves":     func() error { return Moves(file, other, func() error { return os.Rename(file, other) }) },
		"Link":      func() error { return Link(file, other) },
		"Symlink":   func() error { return Symlink(file, other) },
		"Mkdir":     func() error { return Mkdir(other, 0o755) },
		"MkdirAll":  func() error { return MkdirAll(other+"/more", 0o755) },
		"OpenFile": func() error {
			f, err := OpenFile(other, os.O_CREATE|os.O_WRONLY, 0o644)
			if err == nil {
				_ = f.Close()
			}
			return err
		},
	}
}

// ways are the ways the storage d goes away with its files; each returns what is
// at its top then, to compare.
var ways = map[string]func(t *testing.T, d *Disk){
	"missing": func(t *testing.T, d *Disk) {
		if err := os.Rename(d.Root, d.Root+".aside"); err != nil {
			t.Fatal(err)
		}
	},
	"empty": func(t *testing.T, d *Disk) {
		if err := os.Rename(d.Root, d.Root+".aside"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(d.Root, 0o755); err != nil {
			t.Fatal(err)
		}
	},
	"another's": func(t *testing.T, d *Disk) {
		if err := os.Rename(d.Root, d.Root+".aside"); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(Mark{Platform: "another", Storage: d.ID, Name: d.Name})
		put(t, filepath.Join(d.Root, MarkFile), string(b))
		put(t, filepath.Join(d.Root, "movies/of-another.mkv"), "another film")
		if err := os.MkdirAll(d.Root+"/movies/film", 0o755); err != nil {
			t.Fatal(err)
		}
	},
	"not answering": func(t *testing.T, d *Disk) { hangs(t, d, func(string, string) bool { return true }) },
}

// Whatever is asked of a file on a storage that is away is answered with that,
// in time, and never that nothing is there; and nothing is changed there, also
// where another volume lies in its place. A file on another storage is read and
// changed as before.
func TestL_C23_NoAccessTakesAnAwayStoragesFilesForGone(t *testing.T) {
	for way, take := range ways {
		t.Run(way, func(t *testing.T) {
			_, media, fast := two(t)
			dir := filepath.Join(fast.Root, "movies/film")
			file := put(t, filepath.Join(dir, "film.mkv"), "a film")
			here := put(t, filepath.Join(media.Root, "movies/film/film.mkv"), "a film")
			take(t, fast)
			listed := func(root string) (all []string) {
				_ = filepath.WalkDir(root, func(path string, _ fs.DirEntry, _ error) error { all = append(all, path); return nil })
				return all
			}
			was := listed(filepath.Dir(fast.Root))
			reads, changes := accesses(file, dir)
			for _, set := range []map[string]func() error{reads, changes} {
				for name, do := range set {
					began := time.Now()
					away(t, name, do())
					if took := time.Since(began); took > 2*time.Second {
						t.Errorf("%s: it took %s to say so", name, took)
					}
				}
			}
			if now := listed(filepath.Dir(fast.Root)); strings.Join(now, "\n") != strings.Join(was, "\n") {
				t.Errorf("the disk holds\n%s\nand held\n%s", strings.Join(now, "\n"), strings.Join(was, "\n"))
			}
			reads, _ = accesses(here, filepath.Dir(here))
			for name, do := range reads {
				if err := do(); err != nil && name != "Readlink" {
					t.Errorf("%s of the other storage: %v", name, err)
				}
			}
			if err := Remove(here); err != nil {
				t.Errorf("a file of the other storage: %v", err)
			}
		})
	}
}

// A storage whose top lies below a link holds a file by its real path too, which
// is what a deletion is given.
func TestL_C23_AFileByItsRealPathLiesOnTheStorage(t *testing.T) {
	for way, take := range ways {
		t.Run(way, func(t *testing.T) {
			Hook(t, Hooks{Limit: 200 * time.Millisecond})
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir+"/real/media/movies/one.mkv", "a film")
			file := put(t, dir+"/real/fast/movies/film/film.mkv", "a film")
			if err := os.Symlink(dir+"/real", dir+"/link"); err != nil {
				t.Fatal(err)
			}
			s := &Set{}
			t.Cleanup(func() { s.Put("", nil) })
			s.Put("platform", []Storage{{ID: "m", Name: First, Root: dir + "/link/media", NewTitles: true, LeaveFree: 1, WhenFull: Wait},
				{ID: "f", Name: "fast", Root: dir + "/link/fast", LeaveFree: 5, WhenFull: Wait}})
			for _, d := range s.All() {
				if _, err := WriteMark(d.Root, d.Mark()); err != nil {
					t.Fatal(err)
				}
			}
			s.AskAll(context.Background())
			if real, err := EvalSymlinks(dir + "/link/fast/movies/film/film.mkv"); err != nil || real != file {
				t.Fatalf("the file's real path is %s, %v", real, err)
			}
			take(t, s.Named("fast"))
			reads, changes := accesses(file, filepath.Dir(file))
			for _, set := range []map[string]func() error{reads, changes} {
				for name, do := range set {
					away(t, name, do())
				}
			}
		})
	}
}

// A storage that is there says itself that a file is not, and that a folder is
// empty.
func TestL_C23_AStorageThatIsThereSaysWhatIsNot(t *testing.T) {
	_, _, fast := two(t)
	reads, _ := accesses(fast.Root+"/movies/none/none.mkv", fast.Root+"/movies/none")
	for name, do := range reads {
		if err := do(); name == "Glob" && err != nil || name != "Glob" && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Remove(fast.Root + "/movies/none.mkv"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Remove: %v", err)
	}
	if err := RemoveAll(fast.Root + "/movies/none"); err != nil {
		t.Errorf("RemoveAll: %v", err)
	}
	if err := os.Mkdir(fast.Root+"/movies", 0o755); err != nil {
		t.Fatal(err)
	}
	if all, err := ReadDir(fast.Root + "/movies"); err != nil || len(all) != 0 {
		t.Errorf("an empty folder: %v, %v", all, err)
	}
}

// A storage that goes while a file is asked for: the empty mount point that is
// left has no file, and says nothing of the one there was.
func TestL_C23_TheMarkIsReadAfterNothingWasFound(t *testing.T) {
	_, _, fast := two(t)
	file := put(t, filepath.Join(fast.Root, "movies/film.mkv"), "a film")
	fast.mu.Lock()
	fast.before = func(op, _ string) {
		if op == "lstat" {
			ways["empty"](t, fast)
		}
	}
	fast.mu.Unlock()
	_, err := Lstat(file)
	away(t, "a file of a storage that goes right then", err)
}

// The mark is read right before each file goes, not once for a folder: a
// storage another takes the place of midway loses nothing more.
func TestL_C23_TheMarkIsReadRightBeforeEachDeletion(t *testing.T) {
	_, _, fast := two(t)
	dir := filepath.Join(fast.Root, "movies/film")
	for _, name := range []string{"a", "one/b", "two/c"} { // of a folder the files go first
		put(t, filepath.Join(dir, name), name)
	}
	var removed atomic.Int32
	fast.mu.Lock()
	fast.before = func(op, _ string) {
		if op == "remove" && removed.Add(1) == 1 { // the first goes, and then the mark is another's
			b, _ := json.Marshal(Mark{Platform: "another", Storage: fast.ID, Name: fast.Name})
			_ = os.WriteFile(filepath.Join(fast.Root, MarkFile), b, 0o644)
		}
	}
	fast.mu.Unlock()
	away(t, "the folder", RemoveAll(dir))
	away(t, "a file", Remove(filepath.Join(dir, "two/c")))
	for _, name := range []string{"one/b", "two/c"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A package has thousands of files, and a share takes its time for each question:
// the mark is read once for the files of a folder, and once for the folder itself.
// A file that goes meanwhile is no error, and a link goes without what it leads to.
func TestL_C23_TheMarkIsReadOnceForTheFilesOfAFolder(t *testing.T) {
	_, _, fast := two(t)
	dir, kept := filepath.Join(fast.Root, "movies/film"), put(t, filepath.Join(fast.Root, "movies/other/kept"), "kept")
	for i := range 300 {
		put(t, filepath.Join(dir, fmt.Sprintf("hls/v%d/%d.m4s", i%3, i)), "a segment")
	}
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(dir, "hls/link")); err != nil {
		t.Fatal(err)
	}
	var marks, removed atomic.Int32
	fast.mu.Lock()
	fast.before = func(op, path string) {
		switch op {
		case "mark":
			marks.Add(1)
		case "remove":
			if removed.Add(1) == 1 {
				_ = os.Remove(path) // someone else was faster
			}
		}
	}
	fast.mu.Unlock()
	if err := RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder is there: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("where the link led: %v", err)
	}
	// The film's folder, hls and three in it; and one for the file that was gone.
	if n := marks.Load(); n > 2*5+1 || removed.Load() != 306 {
		t.Errorf("the mark was read %d times for %d deletions", n, removed.Load())
	}
}

// A share whose server is off takes a bounded number of threads, whatever is
// asked of it, holds up nothing on another, and is asked again once it answers.
func TestL_C23_AShareThatHangsTakesABoundedNumberOfThreads(t *testing.T) {
	_, media, fast := two(t)
	here := put(t, filepath.Join(media.Root, "film.mkv"), "a film")
	there := put(t, filepath.Join(fast.Root, "film.mkv"), "a film")
	var waiting atomic.Int32
	over := make(chan struct{})
	fast.mu.Lock()
	fast.before = func(string, string) {
		waiting.Add(1)
		<-over
	}
	fast.mu.Unlock()
	var all sync.WaitGroup
	for range 100 {
		all.Add(1)
		go func() {
			defer all.Done()
			_, err := Lstat(there)
			away(t, "a file there", err)
		}()
	}
	began := time.Now()
	if _, err := Lstat(here); err != nil || time.Since(began) > 100*time.Millisecond {
		t.Errorf("a file on the first storage: %v after %s", err, time.Since(began))
	}
	all.Wait()
	if n := waiting.Load(); n > mostBlocked+1 { // and the one that asks for the mark
		t.Errorf("%d threads wait for the share, at most %d may", n, mostBlocked+1)
	}
	close(over)
	var err error
	for range 100 {
		if err = fast.Ask(context.Background()); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, stat := Lstat(there); err != nil || stat != nil {
		t.Errorf("the share is back: %v, %v", err, stat)
	}
}

// A file that is open when its storage stops answering is read, written and
// closed no more, and nothing written is said to be on the disk.
func TestL_C23_AnOpenFileOfAStorageThatGoes(t *testing.T) {
	_, _, fast := two(t)
	path := put(t, filepath.Join(fast.Root, "film.mkv"), strings.Repeat("a film ", 100))
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(io.LimitReader(r, 6)); string(b) != "a film" || err != nil {
		t.Fatalf("%q, %v", b, err)
	}
	w, err := OpenFile(filepath.Join(fast.Root, "new"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("half")); err != nil {
		t.Fatal(err)
	}
	hangs(t, fast, func(string, string) bool { return true })
	away(t, "Sync", w.Sync())
	away(t, "Close", w.Close())
	_, err = r.Read(make([]byte, 6))
	away(t, "Read", err)
	_, err = r.Stat()
	away(t, "Stat", err)
}

// there waits until the storage d is there again, for what it still owes may take a
// moment to come back.
func there(t *testing.T, d *Disk) {
	t.Helper()
	var err error
	for range 200 {
		if err = d.Ask(context.Background()); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("it is not back: %v", err)
}

// A share carries out what was given up on once it is back. Until a change has
// come back its storage is away, though it answers: nothing is read or changed
// there, the same change is not begun a second time, and what is asked after it
// finds what it left.
func TestL_C23_AStorageIsAwayWhileAChangeIsStillOut(t *testing.T) {
	open := func(path string) (*File, error) { return OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644) }
	cases := map[string]struct {
		op string
		do func(t *testing.T, file, dir string) func() error
	}{
		"Write": {"write", func(t *testing.T, file, _ string) func() error {
			f, err := open(file)
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := f.Write([]byte("more")); return err }
		}},
		"WriteAt": {"write", func(t *testing.T, file, _ string) func() error {
			f, err := open(file)
			if err != nil {
				t.Fatal(err)
			}
			return func() error { _, err := f.WriteAt([]byte("more"), 0); return err }
		}},
		"Sync": {"sync", func(t *testing.T, file, _ string) func() error {
			f, err := open(file)
			if err != nil {
				t.Fatal(err)
			}
			return f.Sync
		}},
		"Close": {"close", func(t *testing.T, file, _ string) func() error {
			f, err := open(file)
			if err != nil {
				t.Fatal(err)
			}
			return f.Close
		}},
	}
	ops := map[string]string{"Remove": "remove", "RemoveAll": "remove", "Rename": "rename", "Moves": "rename", "Link": "link",
		"Symlink": "symlink", "Mkdir": "mkdir", "MkdirAll": "mkdir", "OpenFile": "open"}
	_, changes := accesses("", "")
	for name := range changes {
		if ops[name] == "" {
			t.Fatalf("%s is no change that is held here", name)
		}
		cases[name] = struct {
			op string
			do func(t *testing.T, file, dir string) func() error
		}{ops[name], func(_ *testing.T, file, dir string) func() error { _, all := accesses(file, dir); return all[name] }}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, media, fast := two(t)
			dir := filepath.Join(fast.Root, "movies/film")
			file := put(t, filepath.Join(dir, "film.mkv"), "a film")
			here := put(t, filepath.Join(media.Root, "film.mkv"), "a film")
			do := c.do(t, file, dir)
			var begun atomic.Int32
			back := hangs(t, fast, func(op, _ string) bool {
				if op == c.op {
					begun.Add(1)
				}
				return op == c.op
			})
			away(t, "what is given up on", do())
			why := "a change from before is still open"
			if c.op == "remove" {
				why = "a deletion from before is still open"
			}
			for range 3 { // its mark is there each time
				if err := fast.Ask(context.Background()); err == nil || !strings.HasSuffix(err.Error(), why) {
					t.Errorf("asked, it says %v, want %s", err, why)
				}
			}
			if is := fast.State(); is.Word != IsAway || is.Why != why {
				t.Errorf("it is %s: %s", is.Word, is.Why)
			}
			if began := time.Now(); WasAway(context.Background(), began, file) == nil {
				t.Error("what comes next is not told that it is away")
			}
			away(t, "the same again", do())
			reads, more := accesses(file, dir)
			for name, do := range reads {
				away(t, name, do())
			}
			for name, do := range more {
				away(t, name, do())
			}
			if n := begun.Load(); n != 1 && c.op != "close" { // a file is always closed
				t.Errorf("%d changes were begun, want the first alone", n)
			}
			if _, err := Lstat(here); err != nil {
				t.Errorf("the other storage: %v", err)
			}
			back()
			there(t, fast)
			// What it left is what is found now.
			_, gone := os.Lstat(file)
			_, made := os.Lstat(filepath.Join(dir, "other"))
			raw, _ := os.ReadFile(file)
			if want := c.op == "remove" || c.op == "rename"; (gone != nil) != want {
				t.Errorf("its file: %v", gone)
			}
			if want := c.op != "remove" && c.op != "sync" && c.op != "close" && c.op != "write"; (made == nil) != want {
				t.Errorf("what it makes: %v", made)
			}
			if c.op == "write" && !strings.HasPrefix(string(raw), "more") {
				t.Errorf("it wrote %q", raw)
			}
			if err := MkdirAll(dir, 0o755); err != nil {
				t.Errorf("once it has come back: %v", err)
			}
		})
	}
}

// A file that is being written when its storage goes is closed once that is back,
// and what the close still writes is out until then. A read that is out changes
// nothing, and keeps the storage away no longer than it takes to answer.
func TestL_C23_WhatIsClosedWhileAStorageIsAwayIsStillOut(t *testing.T) {
	_, _, fast := two(t)
	file := put(t, filepath.Join(fast.Root, "film.mkv"), "a film")
	w, err := OpenFile(filepath.Join(fast.Root, "new"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(fast.Root, MarkFile)
	own, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	away(t, "its mark is gone", fast.Ask(context.Background()))
	back := hangs(t, fast, func(op, path string) bool { return op == "close" || op == "lstat" })
	away(t, "Close of the one that is read", r.Close())
	if why := fast.open(); why != "" {
		t.Errorf("a file that is read is closed: %s", why)
	}
	away(t, "Close of the one that is written", w.Close())
	if is := fast.State(); is.Why != "its mark is not there" {
		t.Errorf("it is away as %s", is.Why)
	}
	put(t, mark, string(own))
	if err := fast.Ask(context.Background()); err == nil || !strings.Contains(err.Error(), "a change from before") {
		t.Errorf("its mark is back, and the close is out: %v", err)
	}
	back()
	there(t, fast)

	back = hangs(t, fast, func(op, _ string) bool { return op == "lstat" })
	_, err = Lstat(file)
	away(t, "a read that is out", err)
	there(t, fast)
	if _, err := ReadFile(file); err != nil {
		t.Errorf("with a read out: %v", err)
	}
	back()
}

// The mark is read once a change has its thread: what the storage was before it
// waited for one says nothing.
func TestL_C23_TheMarkIsReadOnceAChangeHasItsThread(t *testing.T) {
	_, _, fast := two(t)
	file := put(t, filepath.Join(fast.Root, "movies/film.mkv"), "a film")
	mark := filepath.Join(fast.Root, MarkFile)
	own, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	another, _ := json.Marshal(Mark{Platform: "another", Storage: fast.ID, Name: fast.Name})
	for name, do := range map[string]func() error{
		"Remove": func() error { return Remove(file) },
		"OpenFile": func() error {
			_, err := OpenFile(filepath.Join(fast.Root, "new"), os.O_CREATE|os.O_WRONLY, 0o644)
			return err
		},
	} {
		for range mostBlocked {
			fast.blocked <- struct{}{}
		}
		said := make(chan error, 1)
		go func() { said <- do() }()
		time.Sleep(50 * time.Millisecond) // it waits for a thread
		put(t, mark, string(another))
		for range mostBlocked {
			<-fast.blocked
		}
		away(t, name, <-said)
		put(t, mark, string(own))
		there(t, fast)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fast.Root, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file was made: %v", err)
	}
}

// While one that was given up on still runs on a volume, as it takes the mark
// away, no other begins there: the mark the next one wrote would go.
func TestL_C23_NothingIsDoneOnAVolumeBesideWhatWasGivenUpOn(t *testing.T) {
	root := t.TempDir()
	m := Mark{Platform: "platform", Storage: "f", Name: "fast"}
	if _, err := WriteMark(root, m); err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	var tried atomic.Bool
	Hook(t, Hooks{Before: func(op, _ string) {
		if op == "try" && !tried.Swap(true) {
			<-over
		}
	}})
	const limit = 50 * time.Millisecond
	if err := Within(limit, root, func() error { return RemoveMark(root, m) }); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("%v, want it given up on", err)
	}
	take := func() error { _, err := WriteMark(root, m); return err }
	if err := Within(limit, root+"/", take); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("the next one: %v", err)
	}
	if err := Within(limit, t.TempDir(), func() error { return nil }); err != nil {
		t.Errorf("another volume: %v", err)
	}
	close(over)
	err := ErrNoAnswer
	for range 200 {
		if err = Within(limit, root, take); !errors.Is(err, ErrNoAnswer) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if is, read := ReadMark(root); err != nil || read != nil || is != m {
		t.Errorf("the mark is %+v, %v; %v", is, read, err)
	}
}

// What was found while a storage was away says nothing, also once it is back.
func TestL_C23_AStorageWasAway(t *testing.T) {
	_, media, fast := two(t)
	began := time.Now()
	if was := WasAway(context.Background(), began, media.Root, fast.Root); was != nil {
		t.Errorf("both are there: %v", was)
	}
	mark := filepath.Join(fast.Root, MarkFile)
	own, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	away(t, "it is away", There(context.Background(), media.Root, fast.Root))
	put(t, mark, string(own))
	if err := There(context.Background(), fast.Root); err != nil {
		t.Fatal(err)
	}
	if was := WasAway(context.Background(), began, fast.Root); was == nil || was.Storage != "fast" {
		t.Errorf("it was away meanwhile: %v", was)
	}
	if was := WasAway(context.Background(), time.Now(), fast.Root); was != nil {
		t.Errorf("it is there since: %v", was)
	}
	if !Further(fast.Root+"/movies") || Further(media.Root+"/movies") || Further("/elsewhere") {
		t.Error("the further storage is not the one it is")
	}
}

// With one storage each access is the standard library's own: no thread, no
// mark, no question.
func TestL_C23_WithOneStorageAFileIsAskedForAsBefore(t *testing.T) {
	Hook(t, Hooks{Before: func(op, path string) { t.Errorf("%s of %s asked a storage", op, path) }})
	s := &Set{}
	dir := t.TempDir()
	s.Put("platform", []Storage{{ID: "m", Name: First, Root: dir}})
	file := put(t, dir+"/movies/film.mkv", "a film")
	reads, changes := accesses(file, filepath.Dir(file))
	for name, do := range reads {
		if err := do(); err != nil && name != "Readlink" {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"Link", "Rename", "Mkdir"} {
		_ = os.Remove(filepath.Dir(file) + "/other")
		if err := changes[name](); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	f, err := Open(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Plain() != io.ReadSeeker(f.File) {
		t.Error("a file is not sent as the standard library sends it")
	}
	if _, err := os.Stat(filepath.Join(dir, MarkFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a mark: %v", err)
	}
}

// bare are the files that may ask the file system itself, and why no title's
// file is asked for there.
var bare = map[string]string{
	"internal/storage/":                     "asks for the marks, and is what the others ask through",
	"internal/folderwatch/storage_linux.go": "reads the kernel's list of mounts, and a folder's kind on a thread of its own",
	"internal/library/renamenew_linux.go":   "within Moves",
	"internal/library/renamenew_darwin.go":  "within Moves",
	"internal/names/names.go":               "the rule's code as the schemas have it: what asks there is Table.Check, which nothing here calls",
	"internal/events/events.go":             "the event bus's certificates",
	"internal/export/join.go":               "a join's temporary files",
	"internal/library/librarytest/":         "tests",
	"internal/library/deletiontest/":        "tests",
	"internal/store/storetest/storetest.go": "tests",
}

// Every file is asked for through this package: what asks the file system by
// itself takes an away storage's files for gone, or waits for it for ever.
func TestL_C23_NoFileIsAskedForBesideTheStorages(t *testing.T) {
	asks := map[string]map[string]bool{"os": {}, "filepath": {}, "syscall": {}, "unix": {}, "ioutil": {}}
	for pkg, names := range map[string]string{
		"os": "Stat Lstat ReadFile ReadDir Open OpenFile OpenRoot Create CreateTemp MkdirTemp Remove RemoveAll Rename Mkdir MkdirAll " +
			"Link Symlink Readlink WriteFile Truncate Chmod Chown Lchown Chtimes DirFS CopyFS",
		"filepath": "Walk WalkDir Glob EvalSymlinks",
		"syscall":  "Stat Lstat Statfs Open Rename Unlink Rmdir Mkdir Link Symlink",
		"unix":     "Stat Lstat Statfs Open Rename Renameat2 RenamexNp Unlink Rmdir Mkdir Link Symlink",
	} {
		for _, name := range strings.Fields(names) {
			asks[pkg][name] = true
		}
	}
	root, used := filepath.Join("..", ".."), map[string]bool{}
	for _, top := range []string{"cmd", "internal"} {
		if err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			may := ""
			for file := range bare {
				if strings.HasPrefix(rel, file) {
					may = file
				}
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				of, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := of.X.(*ast.Ident); ok && asks[pkg.Name][of.Sel.Name] {
					if used[may] = true; may == "" {
						t.Errorf("%s asks the file system itself: use storage.%s", set.Position(of.Pos()), of.Sel.Name)
					}
				}
				return true
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for file, why := range bare {
		if !used[file] {
			t.Errorf("%s (%s) asks the file system no more: take it off the list", file, why)
		}
	}
}
