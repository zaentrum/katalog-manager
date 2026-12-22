package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Two files tell each other apart by disk and number. One of the same number
// and size on what looks like another disk may be the same disk mounted twice.
func TestAFileOnADiskMountedTwiceIsNotToldApart(t *testing.T) {
	a := fileKey{dev: 1, ino: 7, nlink: 1, size: 1000}
	for name, c := range map[string]struct {
		b         fileKey
		same, err bool
	}{
		"itself":                     {a, true, false},
		"another file":               {fileKey{dev: 1, ino: 8, nlink: 1, size: 1000}, false, false},
		"another disk's":             {fileKey{dev: 2, ino: 8, nlink: 1, size: 1000}, false, false},
		"another disk's of its size": {fileKey{dev: 2, ino: 7, nlink: 1, size: 1000}, false, true},
		"another disk's number":      {fileKey{dev: 2, ino: 7, nlink: 1, size: 999}, false, false},
	} {
		if same, err := a.same(c.b); same != c.same || (err != nil) != c.err {
			t.Errorf("%s: %v, %v", name, same, err)
		}
	}
}

// What is away is asked after the files were looked at.
func TestWhatIsAwayIsAskedAfterTheFiles(t *testing.T) {
	dir := t.TempDir()
	old, by := filepath.Join(dir, "old.mkv"), filepath.Join(dir, "by.mkv")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, by); err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t)
	storetest.AddItem(t, st, "other", "movie", "Other", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('a', 'other', $1)`, by)
	l := NewLook(config.Config{NFSRoot: dir}, nil)
	l.away = func(context.Context, Querier) (outOfReach, error) { return outOfReach{}, os.Remove(by) }
	h := l.Ask(context.Background(), st.Pool(), Going{Path: old, Real: old})[0]
	if h.By == nil || h.By.Item != "other" || !strings.Contains(h.Why, "it is a file of item other too, by "+by) {
		t.Errorf("%+v", h)
	}
}

// A file goes only from where the catalog keeps files: the roots of the
// configuration, the record, the package store and the libraries' folders.
func TestWhereTheCatalogKeepsFiles(t *testing.T) {
	l := NewLook(config.Config{Share: "/share", LibraryRoot: "/lib", NFSRoot: "/media", PackagesRoot: "/packages"}, nil)
	added := []Folder{{Dir: "/archive/films"}, {Dir: ""}}
	for path, want := range map[string]bool{
		"/media/a.mkv":                    true,
		"/packages/movies/a/subs/0.vtt":   true,
		"/lib/movies/f1/a/original.mkv":   true,
		"/lib/.work/incoming/a.mkv":       true,
		"/lib/.work/staging/v/a.mkv":      true,
		"/lib/.work/extras/a/trailer.mkv": true,
		"/share/extras/a/trailer.mkv":     true,
		"/archive/films/a.mkv":            true,
		"/archive/films2/a.mkv":           false,
		"/lib/other/a.mkv":                false,
		"/share/other/a.mkv":              false,
		"/a.mkv":                          false,
	} {
		if got := l.lies(path, added); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// Which rows may hold a file: not its own, nor by another path a package's
// manifest, nor, unless the file is the platform's too, a subtitle the packager
// wrote.
func TestTheRowsThatMayHoldAFile(t *testing.T) {
	l := NewLook(config.Config{LibraryRoot: "/lib", PackagesRoot: "/packages"}, nil)
	own := func(h Holder) bool { return h.ID == "own" }
	for name, c := range map[string]struct {
		h    Holder
		path string
		want bool
	}{
		"another title's":                          {Holder{Path: "/m/b", Kind: HolderAsset}, "/m/a", true},
		"its own":                                  {Holder{Path: "/m/a", ID: "own", Kind: HolderAsset}, "/m/a", false},
		"a manifest":                               {Holder{Path: "/m/b", Kind: HolderAsset, packaged: true}, "/m/a", false},
		"a manifest at the file's path":            {Holder{Path: "/m/a", Kind: HolderAsset, packaged: true}, "/m/a", true},
		"a subtitle beside a file":                 {Holder{Path: "/m/b", Kind: HolderSubtitle}, "/m/a", true},
		"a packaged subtitle":                      {Holder{Path: "/packages/b", Kind: HolderSubtitle, ours: true}, "/m/a", false},
		"a packaged subtitle, of a packaged file":  {Holder{Path: "/packages/b", Kind: HolderSubtitle, ours: true}, "/packages/a", true},
		"a packaged subtitle at the file's path":   {Holder{Path: "/m/a", Kind: HolderSubtitle, ours: true}, "/m/a", true},
		"a title's file where the platform writes": {Holder{Path: "/packages/b", Kind: HolderAsset, ours: true}, "/m/a", true},
	} {
		if got := l.counts(c.h, Going{Path: c.path, Own: own}); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
