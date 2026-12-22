package librarytest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Way is a way another row of the catalog may lead to a file by.
type Way struct {
	Name string
	// To makes the way to the file at path and answers the path it begins at. It
	// skips the test where the disk has no such way.
	To func(t *testing.T, path string) string
	// Untold is set for one of which it cannot be told whether it leads there.
	Untold bool
}

// Ways are the ways a deletion has to find.
func Ways() []Way {
	link := func(t *testing.T, to, name string) {
		t.Helper()
		if err := os.Symlink(to, name); err != nil {
			t.Fatal(err)
		}
	}
	return []Way{
		{Name: "the same path", To: func(_ *testing.T, path string) string { return path }},
		{Name: "a linked folder", To: func(t *testing.T, path string) string {
			dir := filepath.Dir(path) + " linked"
			link(t, filepath.Dir(path), dir)
			return filepath.Join(dir, filepath.Base(path))
		}},
		{Name: "a link of another name", To: func(t *testing.T, path string) string {
			name := filepath.Join(filepath.Dir(filepath.Dir(path)), "Another name"+filepath.Ext(path))
			link(t, path, name)
			return name
		}},
		{Name: "another letter case", To: func(t *testing.T, path string) string {
			other := filepath.Join(filepath.Dir(path), strings.ToUpper(filepath.Base(path)))
			if _, err := os.Stat(other); err != nil {
				t.Skip("the disk takes two spellings of a name for two names")
			}
			return other
		}},
		{Name: "a link that leads in a circle", To: func(t *testing.T, path string) string {
			name := filepath.Join(filepath.Dir(filepath.Dir(path)), "Circle"+filepath.Ext(path))
			link(t, filepath.Base(name), name)
			return name
		}, Untold: true},
	}
}
