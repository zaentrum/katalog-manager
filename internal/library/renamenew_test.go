package library

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// noSecondName has no file get a second name, as Linux has it of another user's file.
func noSecondName(t *testing.T) {
	t.Helper()
	linkFile = func(from, to string) error { return &os.LinkError{Op: "link", Old: from, New: to, Err: syscall.EPERM} }
	t.Cleanup(func() { linkFile, renameNew = os.Link, renameOverNothing })
}

// A file that gets no second name goes back by a rename that overwrites nothing: over
// a file that is there it doesn't, and a filesystem without such a rename leaves it to
// a person.
func TestAFileWithoutASecondNameGoesBackOverNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		there  bool
		rename func(from, to string) error
		want   error
	}{
		{"nothing there", false, renameOverNothing, nil},
		{"another file there", true, renameOverNothing, errTaken},
		{"another file comes there right before", false, func(from, to string) error {
			if err := os.WriteFile(to, []byte("theirs"), 0o644); err != nil {
				return err
			}
			return renameOverNothing(from, to)
		}, errTaken},
		{"no such rename", false, func(string, string) error { return syscall.EINVAL }, errNoLink},
		{"none the kernel knows", false, func(string, string) error { return syscall.ENOSYS }, errNoLink},
		{"none the filesystem has", false, func(string, string) error { return syscall.ENOTSUP }, errNoLink},
		{"the disk fails", false, func(string, string) error { return syscall.EIO }, syscall.EIO},
	} {
		t.Run(c.name, func(t *testing.T) {
			noSecondName(t)
			renameNew = c.rename
			dir := t.TempDir()
			in, place := filepath.Join(dir, "trash", "Film.mkv"), filepath.Join(dir, "arrivals", "Film.mkv")
			librarytest.Write(t, in, []byte("the film"))
			well(t, os.MkdirAll(filepath.Dir(place), 0o775))
			if c.there {
				librarytest.Write(t, place, []byte("theirs"))
			}
			if err := putIn(in, place, dir); !errors.Is(err, c.want) {
				t.Errorf("it says %v; want %v", err, c.want)
			}
			at := in
			if c.want == nil {
				at = place
				if exists(in) {
					t.Error("it is in the trash still")
				}
			}
			if !exists(at) || content(t, at) != "the film" {
				t.Fatalf("the film is not at %s", at)
			}
			if c.want == errTaken && content(t, place) != "theirs" {
				t.Error("their file is overwritten")
			}
		})
	}
}

// An original of another user's goes back by itself where its retirement stops.
func TestAnOriginalWithoutASecondNameIsPutBack(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	f.recordedBefore(t, "maxAudioChannels")
	was := content(t, f.original)
	noSecondName(t)
	came := atStep(t, stepMoved, f.original, func() { f.touched(t) })
	if _, err := f.r.Pass(context.Background()); !came() || strings.Contains(errorText(err), "by hand") {
		t.Errorf("the pass: %v", err)
	}
	if !exists(f.original) || content(t, f.original) != was || len(f.trashed(t)) != 0 {
		t.Errorf("at its place %v, the trash %v", exists(f.original), f.trashed(t))
	}
}

// On a network share, whose client has no rename that overwrites nothing, the moves of an
// adoption take the service's own files and a folder as anywhere, over nothing that is
// there; another user's file is refused with the reason.
func TestAnAdoptionsMovesOnANetworkShare(t *testing.T) {
	served, mounted := storetest.NetworkShare(t)
	dir := filepath.Join(mounted, "moves")
	in, to := filepath.Join(dir, "media", "Film.mkv"), filepath.Join(dir, "arrivals", "Film", "Film.mkv")
	librarytest.Write(t, in, []byte("the film"))
	if err := renameNew(in, filepath.Join(dir, "media", "other.mkv")); !noSuchRename(err) {
		t.Fatalf("the share renames over nothing: %v", err)
	}
	if err := renameInto(in, to); err != nil || exists(in) || content(t, to) != "the film" {
		t.Errorf("its own file: %v; at its old place %v", err, exists(in))
	}
	librarytest.Write(t, in, []byte("theirs"))
	if err := renameInto(to, in); err == nil || content(t, in) != "theirs" || content(t, to) != "the film" {
		t.Errorf("over another: %v", err)
	}
	librarytest.Write(t, filepath.Join(dir, "staged", "item", ItemFile), []byte("{}"))
	if err := renameInto(filepath.Join(dir, "staged", "item"), filepath.Join(dir, "library", "item")); err != nil ||
		!exists(filepath.Join(dir, "library", "item", ItemFile)) {
		t.Errorf("a folder: %v", err)
	}
	if b, err := os.ReadFile("/proc/sys/fs/protected_hardlinks"); err != nil || strings.TrimSpace(string(b)) == "0" || os.Geteuid() == 0 {
		t.Skipf("this user links every file: %q, %v", b, err)
	}
	// one the share's client has not seen yet: it keeps for a while whose a file was
	librarytest.Write(t, filepath.Join(served, "theirs", "Film.mkv"), []byte("the film"))
	if out, err := exec.Command("sudo", "-n", "chown", "root:root", filepath.Join(served, "theirs", "Film.mkv")).CombinedOutput(); err != nil {
		t.Fatalf("chown: %v, %s", err, out)
	}
	theirs, at := filepath.Join(mounted, "theirs", "Film.mkv"), filepath.Join(mounted, "theirs", "again.mkv")
	if err := renameInto(theirs, at); err == nil || !strings.Contains(err.Error(), "to be moved by hand; hard link: ") ||
		!strings.Contains(err.Error(), "owner: user 0") || exists(at) || content(t, theirs) != "the film" {
		t.Errorf("another user's file: %v", err)
	}
}

// What Linux does with a file of another user's that this one can't write: it gets no
// second name (fs.protected_hardlinks), and goes back by the rename on the disk itself;
// on a network share, whose client has none, it is left to a person.
func TestAnothersFileGoesBackWhereTheFilesystemLetsIt(t *testing.T) {
	served, mounted := storetest.NetworkShare(t)
	if b, err := os.ReadFile("/proc/sys/fs/protected_hardlinks"); err != nil || strings.TrimSpace(string(b)) == "0" || os.Geteuid() == 0 {
		t.Skipf("this user links every file: %q, %v", b, err)
	}
	for _, c := range []struct {
		name, dir string
		want      error
	}{{"disk", served, nil}, {"share", mounted, errNoLink}} {
		t.Run(c.name, func(t *testing.T) {
			theirs := filepath.Join(served, c.name)
			librarytest.Write(t, filepath.Join(theirs, "trash", "Film.mkv"), []byte("the film"))
			well(t, os.MkdirAll(filepath.Join(theirs, "arrivals"), 0o775))
			if out, err := exec.Command("sudo", "-n", "chown", "root:root", filepath.Join(theirs, "trash", "Film.mkv")).CombinedOutput(); err != nil {
				t.Fatalf("chown: %v, %s", err, out)
			}
			well(t, os.Chmod(theirs, 0o775))
			in, place := filepath.Join(c.dir, c.name, "trash", "Film.mkv"), filepath.Join(c.dir, c.name, "arrivals", "Film.mkv")
			if err := os.Link(in, place); !errors.Is(err, syscall.EPERM) {
				t.Fatalf("a second name: %v; want it refused", err)
			}
			err := putIn(in, place, c.dir)
			if !errors.Is(err, c.want) {
				t.Errorf("it says %v; want %v", err, c.want)
			}
			at := map[bool]string{true: place, false: in}[c.want == nil]
			if !exists(at) || content(t, at) != "the film" {
				t.Errorf("the film is not at %s", at)
			}
		})
	}
}
