package library

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
)

// joinsFolder is a line that works out a folder of the record, of the arrivals
// or of the work folder by itself.
var joinsFolder = regexp.MustCompile(`\b(Join|append|add|range)\b.*\b(MoviesDir|SeriesDir|PeopleDir|Work(Incoming|Extras|Replace|Inbox|Staging|Trash|Quarantine|Migration|Legacy))\b|\.Roots\(true\)`)

// mayJoin are the files that may, and why. A file is added here only for a
// folder that is never a title's on a further storage.
var mayJoin = map[string]string{
	"internal/library/paths.go":       "the one place",
	"internal/library/worktree.go":    "makes the first storage's folders",
	"internal/library/guard.go":       "asks whether the first storage's record is there",
	"internal/library/project.go":     "asks whether the first storage's record is there",
	"internal/library/folderrules.go": "names the platform's own places to an admin",
	"internal/storageops/service.go":  "says what the first storage's places are",
	// a second storage for the tests
	"internal/storage/storagetest/storagetest.go": "says what the first storage's places are",
}

// Where a title's folder, its arrivals or its work folder lie is worked out in
// one place (Paths): a job that joins them by itself would look on the first
// storage for a title of another, and take what it does not find for gone.
func TestL_C20_OneFunctionSaysWhereAFolderLies(t *testing.T) {
	root := filepath.Join("..", "..")
	used := map[string]bool{}
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for n, line := range strings.Split(string(b), "\n") {
				if !joinsFolder.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				if used[rel] = true; mayJoin[rel] == "" {
					t.Errorf("%s:%d works out a folder by itself, not by library.Paths: %s", rel, n+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for file, why := range mayJoin {
		if !used[file] {
			t.Errorf("%s (%s) works out no folder any more: take it off the list", file, why)
		}
	}
}

// An installation with one storage has the folders it had: whatever way the
// storage is asked for, it is the library's own.
func TestL_C20_OneStorageIsTheLibrarysOwn(t *testing.T) {
	p := testPaths
	movie := Place{ID: movieID, Type: "movie"}
	of, err := p.OfTitle(t.Context(), nil, movieID) // asks no catalog
	if err != nil {
		t.Fatal(err)
	}
	all := p.Storages()
	if len(all) != 1 {
		t.Fatalf("%d storages", len(all))
	}
	for what, got := range map[string]Paths{"Storages": all[0], "Of": p.Of(movie), "OfTitle": of,
		"Holding an arrival": p.Holding("/var/lib/katalog/.work/incoming/a.mkv"), "Holding a stranger": p.Holding("/elsewhere/a.mkv")} {
		if got != p {
			t.Errorf("%s: %+v, want %+v", what, got, p)
		}
	}
	for got, want := range map[string]string{
		p.MoviesTop():                     "/var/lib/katalog/movies",
		p.SeriesTop():                     "/var/lib/katalog/series",
		p.InboxTop():                      "/var/lib/katalog/.work/inbox",
		p.StagingTop():                    "/var/lib/katalog/.work/staging",
		p.TrashTop():                      "/var/lib/katalog/.work/trash",
		p.MigrationTop():                  "/var/lib/katalog/.work/migration",
		strings.Join(p.RecordTops(), " "): "/var/lib/katalog/movies /var/lib/katalog/series /var/lib/katalog/people",
		// as before the v2 layout and with the environment's own roots
		PathsOf(config.Config{Share: "/s"}).ItemDir(movie):                      "/s/movies/f0/" + movieID,
		PathsOf(config.Config{Share: "/s", WorkRoot: "/w"}).InboxDir(movieID):   "/w/inbox/" + movieID,
		PathsOf(config.Config{Share: "/s", ArrivalsRoot: "/a"}).Arrivals:        "/a",
		PathsOf(config.Config{Share: "/s", ArrivalsRoot: "/a"}).TrashTop():      "/s/.work/trash",
		PathsOf(config.Config{Share: "/s", LibraryRoot: "/l"}).StagingDir("9a"): "/l/.work/staging/9a",
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}
