package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
)

// holding are the names in the folder at path.
func holding(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// isAway reports whether err says that the library is away.
func isAway(err error) bool {
	var away *Away
	return errors.As(err, &away)
}

// What MkdirAll makes below a guarded root: only what a library that is there
// takes, legacy's small and odd ones too.
func TestFoldersAreMadeOnlyWhereTheLibraryIs(t *testing.T) {
	title := filepath.Join(MoviesDir, "aa", "one")
	person := filepath.Join(PeopleDir, "aa", "one")
	work := filepath.Join(".work", "trash", "one")
	for name, c := range map[string]struct {
		holds               []string // made in the root: folders end in /
		title, person, work bool
	}{
		"empty":             {nil, false, false, false},
		"people/ alone":     {[]string{"people/"}, false, true, true},
		"series/ alone":     {[]string{"series/"}, true, true, true},
		"movies/ alone":     {[]string{"movies/"}, true, true, true},
		"loose files":       {[]string{"a film.mkv"}, true, true, true},
		"a folder of media": {[]string{"media/"}, true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "library")
			makeDir(t, root)
			for _, h := range c.holds {
				if dir, is := strings.CutSuffix(h, "/"); is {
					makeDir(t, filepath.Join(root, dir))
				} else if err := os.WriteFile(filepath.Join(root, h), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			Guard(config.Config{LibraryRoot: root + "/"})
			// each on the root as it was, so none counts what another made
			for _, w := range []struct {
				below string
				made  bool
			}{{title, c.title}, {filepath.Join(SeriesDir, "aa", "one"), c.title}, {person, c.person}, {work, c.work}} {
				dir := filepath.Join(root, w.below)
				top, _, _ := strings.Cut(w.below, "/")
				_, err := os.Stat(filepath.Join(root, top))
				was := err == nil
				err = MkdirAll(dir)
				if w.made && err != nil || !w.made && !isAway(err) {
					t.Errorf("%s: made %v, want %v: %v", w.below, err == nil, w.made, err)
				}
				if !was {
					removeAll(t, filepath.Join(root, top))
				}
			}
		})
	}
}

// The root itself is never made, a folder that is there is not asked about, and
// what lies outside a guarded root is not the guard's.
func TestTheGuardAsksOnlyBelowItsRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "library")
	Guard(config.Config{LibraryRoot: root})
	for _, below := range []string{"", "movies/aa", ".work/trash"} {
		if err := MkdirAll(filepath.Join(root, below)); !isAway(err) {
			t.Errorf("%q with no library's folder: %v", below, err)
		}
	}
	if err := WriteFile(filepath.Join(root, "movies", "aa", "item.json"), []byte("x")); !isAway(err) {
		t.Errorf("a file: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the library's folder was made: %v", err)
	}
	// a neighbour whose name begins as the root's does
	if err := MkdirAll(root + "-packages/movies"); err != nil {
		t.Errorf("outside the root: %v", err)
	}
	makeDir(t, root)
	if err := MkdirAll(root); err != nil {
		t.Errorf("the root that is there, empty: %v", err)
	}
	// a disk that does not answer is away too
	removeAll(t, root)
	if err := os.Symlink("library", root); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll(filepath.Join(root, "movies", "aa")); !isAway(err) {
		t.Errorf("a root that cannot be read: %v", err)
	}
}
