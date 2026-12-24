package itemactions

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Every file of the titles the library's contract shows as examples has a name a
// worker or the catalog gives, but for the originals: one that has none would keep
// the folder of every title removed.
func TestTheContractsExamplesHaveWorkersNames(t *testing.T) {
	examples := filepath.Join("..", "library", "testdata", "contract", "library", "v2", "examples")
	files := 0
	for _, kind := range []string{"movies", "series"} {
		folders, err := filepath.Glob(filepath.Join(examples, kind, "*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range folders {
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || d.Name() == ".keep" { // which stands for the segments
					return err
				}
				rel, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				files++
				if original := strings.HasPrefix(d.Name(), "original."); notAWorkers(recordLayout, filepath.ToSlash(rel)) != original {
					t.Errorf("%s: taken for a file no worker writes: %v", rel, !original)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if files == 0 {
		t.Error("the contract shows no title")
	}
}
