package folderwatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Change L.C8 of the specification: what the file system reports of folders.

func videos(name string) bool { return strings.HasSuffix(name, ".mkv") }

func open(t *testing.T, dirs, skip []string) *Watch {
	t.Helper()
	w, err := Open(context.Background(), dirs, skip, videos)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w
}

func write(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// reported waits until each of the paths want below dir was reported, and
// answers what was besides.
func reported(t *testing.T, w *Watch, dir string, want ...string) (besides []string) {
	t.Helper()
	left := map[string]bool{}
	for _, p := range want {
		left[p] = true
	}
	for end := time.Now().Add(10 * time.Second); len(left) > 0; time.Sleep(5 * time.Millisecond) {
		for _, p := range w.Take(0) {
			if p = strings.TrimPrefix(p, dir+"/"); left[p] {
				delete(left, p)
			} else if !contains(want, p) {
				besides = append(besides, p)
			}
		}
		if time.Now().After(end) {
			t.Fatalf("not reported: %v; besides: %v", left, besides)
		}
	}
	return besides
}

func contains(all []string, s string) bool {
	for _, a := range all {
		if a == s {
			return true
		}
	}
	return false
}

// still waits for what is on its way, and answers what of it is not but: one
// writing of a file is several reports.
func still(w *Watch, dir, but string) (besides []string) {
	time.Sleep(200 * time.Millisecond)
	for _, p := range w.Take(0) {
		if p = strings.TrimPrefix(p, dir+"/"); p != but {
			besides = append(besides, p)
		}
	}
	return besides
}

func TestLC8WhatArrivesChangesAndGoesIsReported(t *testing.T) {
	dir, away := t.TempDir(), t.TempDir()
	write(t, dir+"/Sintel/Sintel.mkv")
	write(t, dir+"/Spring/Spring.mkv")
	w := open(t, []string{dir}, nil)

	write(t, dir+"/Big Buck Bunny.mkv")
	reported(t, w, dir, "Big Buck Bunny.mkv")
	write(t, dir+"/Sintel/Sintel.mkv")
	reported(t, w, dir, "Sintel/Sintel.mkv")
	// A folder that comes with what lies in it, however deep, and is watched then.
	write(t, away+"/Pioneer One/Season 1/one.mkv")
	move(t, away+"/Pioneer One", dir+"/Pioneer One")
	reported(t, w, dir, "Pioneer One/Season 1/one.mkv")
	write(t, dir+"/Pioneer One/Season 1/two.mkv")
	reported(t, w, dir, "Pioneer One/Season 1/two.mkv")
	write(t, dir+"/a/b/c/new.mkv")
	reported(t, w, dir, "a/b/c/new.mkv")

	if err := os.Remove(dir + "/Sintel/Sintel.mkv"); err != nil {
		t.Fatal(err)
	}
	reported(t, w, dir, "Sintel/Sintel.mkv")
	// A folder that goes is reported as a whole.
	move(t, dir+"/Spring", away+"/Spring")
	reported(t, w, dir, "Spring")
	if w.Lost() || w.Err() != nil || !w.Same() {
		t.Errorf("lost %v, %v, the same folders %v", w.Lost(), w.Err(), w.Same())
	}
}

// A folder that is renamed is reported by its old name as gone, and by its new
// one from then on alone, with the folders in it.
func TestLC8ARenamedFolderIsReportedByItsNewName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/old/Season 1/one.mkv")
	w := open(t, []string{dir}, nil)
	move(t, dir+"/old", dir+"/new")
	reported(t, w, dir, "old", "new/Season 1/one.mkv")
	still(w, dir, "")
	write(t, dir+"/new/Season 1/two.mkv")
	if besides := append(reported(t, w, dir, "new/Season 1/two.mkv"), still(w, dir, "")...); strings.Contains(strings.Join(besides, " "), "old") {
		t.Errorf("reported by the old name: %v", besides)
	}
}

// Hidden names, files of no matter and the folders of other libraries say
// nothing.
func TestLC8WhatDoesNotMatterIsNotReported(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/kids/one.mkv")
	write(t, dir+"/.trash/one.mkv")
	w := open(t, []string{dir}, []string{dir + "/kids"})
	write(t, dir+"/kids/two.mkv")
	write(t, dir+"/kids/new/three.mkv")
	write(t, dir+"/.trash/two.mkv")
	write(t, dir+"/.Sintel.mkv")
	write(t, dir+"/Sintel.mkv.part")
	write(t, dir+"/Sintel.txt")
	write(t, dir+"/last.mkv")
	if besides := append(reported(t, w, dir, "last.mkv"), still(w, dir, "last.mkv")...); len(besides) > 0 {
		t.Errorf("reported: %v", besides)
	}
}

// One report may say that a file was written and that its rights changed: it was
// written. One that says the rights alone says nothing of what it holds.
func TestLC8AWriteReportedWithAChangeOfTheRights(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir+"/Sintel.mkv")
	w := open(t, []string{dir}, nil)
	still(w, dir, "")
	for op, want := range map[fsnotify.Op]int{fsnotify.Chmod: 0, fsnotify.Write | fsnotify.Chmod: 1, fsnotify.Create | fsnotify.Chmod: 1} {
		if err := w.see(context.Background(), fsnotify.Event{Name: path, Op: op}); err != nil {
			t.Fatal(err)
		}
		if got := w.Take(0); len(got) != want {
			t.Errorf("%s has %v looked at", op, got)
		}
	}
}

// A path waits until nothing was reported of it for as long as asked, and
// holds up no other.
func TestLC8AFileThatIsStillWrittenWaits(t *testing.T) {
	dir := t.TempDir()
	w := open(t, []string{dir}, nil)
	write(t, dir+"/done.mkv")
	f, err := os.Create(dir + "/copied.mkv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const quiet = 600 * time.Millisecond
	var got []string
	last := time.Now()
	for range 20 {
		if _, err := f.WriteString("more"); err != nil {
			t.Fatal(err)
		}
		last = time.Now()
		for _, p := range w.Take(quiet) {
			got = append(got, filepath.Base(p))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fmt.Sprint(got) != "[done.mkv]" {
		t.Errorf("while the other is written: %v", got)
	}
	for len(w.Take(quiet)) == 0 {
		if time.Since(last) > 10*time.Second {
			t.Fatal("the file is never quiet")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if since := time.Since(last); since < quiet {
		t.Errorf("quiet %s after the last word was written", since)
	}
}

// A folder in it that can't be read keeps no other from being watched; one that
// can be read later is, with what lies in it.
func TestLC8AFolderThatCantBeReadIsPassedOver(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	dir := t.TempDir()
	write(t, dir+"/closed/one.mkv")
	write(t, dir+"/open/one.mkv")
	if err := os.Chmod(dir+"/closed", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir+"/closed", 0o755) })
	w := open(t, []string{dir}, nil)
	write(t, dir+"/open/two.mkv")
	reported(t, w, dir, "open/two.mkv")
	if err := os.Chmod(dir+"/closed", 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" {
		return // the service runs on Linux; macOS reports nothing of a folder it could not open
	}
	reported(t, w, dir, "closed/one.mkv")
}

func TestLC8FoldersThatCantBeWatched(t *testing.T) {
	dir := t.TempDir()
	if _, err := Open(context.Background(), []string{dir, dir + "/none"}, nil, videos); !errors.Is(err, ErrAway) {
		t.Errorf("a folder that is not there: %v", err)
	}
	for _, limit := range []error{syscall.ENOSPC, syscall.EMFILE} {
		if err := tooMany(&os.PathError{Op: "watch", Path: dir, Err: limit}); !errors.Is(err, ErrTooMany) || !errors.Is(err, limit) {
			t.Errorf("%v is %v", limit, err)
		}
	}
	if err := tooMany(syscall.EACCES); errors.Is(err, ErrTooMany) {
		t.Error("a folder that can't be read is a limit reached")
	}
}

// Another folder at the path of one that is watched, as a disk that is mounted
// there leaves it, is told without a report.
func TestLC8AnotherFolderAtThePathIsTold(t *testing.T) {
	dir := t.TempDir()
	write(t, dir+"/films/Sintel.mkv")
	w := open(t, []string{dir + "/films"}, nil)
	if !w.Same() {
		t.Error("the folder is another one at once")
	}
	move(t, dir+"/films", dir+"/away")
	if w.Same() {
		t.Error("the folder is away, and still the same")
	}
	write(t, dir+"/films/Sintel.mkv")
	if w.Same() {
		t.Error("another folder is still the same")
	}
}

// More paths than are kept are reports lost: the folders are read as a whole.
func TestLC8TooManyPathsAreAsReportsLost(t *testing.T) {
	w := open(t, []string{t.TempDir()}, nil)
	for i := range maxPending {
		w.pend(fmt.Sprint("/", i))
	}
	if w.Lost() {
		t.Error("lost already")
	}
	if w.pend("/one more"); !w.Lost() || w.Lost() || len(w.Take(0)) != 0 {
		t.Error("not said once to be lost")
	}
}
