package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Changes L.C21 and L.C23 of the specification: a scan with several storages.

// newTwo is a catalog with the layout v2 and a second storage fast, with a film
// in the arrivals of each, and both scanned.
func newTwo(t *testing.T) (f *legacy, two *storagetest.Two) {
	t.Helper()
	v := newV2(t)
	two = storagetest.New(t, v.st, &v.cfg, t.TempDir()+"/fast")
	f = &legacy{st: v.st, root: v.cfg.ArrivalsRoot, s: New(v.st, v.cfg, processing.New(v.st.Pool()), nil)}
	firstOf(t, f)
	writeTo(t, f.root, sintel)
	writeTo(t, two.OnFast(f.root), bunny)
	if _, files := f.scanned(t, "movies"); !strings.Contains(files, sintel) || !strings.Contains(files, bunny) {
		t.Fatalf("the first scan lists\n%s", files)
	}
	return f, two
}

// firstOf gives the catalog its first library of movies, and has a scan take new
// files at once.
func firstOf(t *testing.T, f *legacy) {
	t.Helper()
	if _, err := f.st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	setSettle(t, f.st, "0")
}

// A file that lies in the arrivals of a further storage is taken in there, as one
// copied there by hand, and its title is kept on that storage.
func TestL_C21_AScanTakesAFileInWhereItLies(t *testing.T) {
	f, two := newTwo(t)
	// A title of the first storage names none.
	for path, on := range map[string]string{filepath.Join(f.root, sintel): "", filepath.Join(two.OnFast(f.root), bunny): storagetest.FastID} {
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets a JOIN com_nalet_katalog_items i ON i.id = a.item_id
			WHERE a.path = $1 AND COALESCE(i.storage_id, '') = $2`, path, on); n != 1 {
			t.Errorf("%s is not a title of its own storage", path)
		}
	}
	if job, files := f.scanned(t, "movies"); job.Status != "done" || files != "" {
		t.Errorf("a scan again is %s, and lists\n%s", job.Status, files)
	}
}

// A link that leads to another storage is passed over: its title would lie on two.
func TestL_C21_AScanPassesALinkToAnotherStorage(t *testing.T) {
	f, two := newTwo(t)
	links := []string{filepath.Join(f.root, "Spring (2019).mkv"), filepath.Join(two.OnFast(f.root), "Spring (2019).mkv")}
	for i, top := range []string{two.Fast, two.Media} {
		writeTo(t, top, "elsewhere/spring.mkv")
		if err := os.Symlink(top+"/elsewhere/spring.mkv", links[i]); err != nil {
			t.Fatal(err)
		}
	}
	_, files := f.scanned(t, "movies")
	if strings.Count(files, "passed other-storage ") != 2 || strings.Contains(files, "added") {
		t.Errorf("the scan lists\n%s", files)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 2 {
		t.Errorf("%d titles are there, want 2", n)
	}
}

// However a storage is away, a scan reads the others, says which it did not read,
// and marks nothing on it as gone; a file gone from a storage that is there is
// gone. Once the storage is back nothing has changed.
func TestL_C23_AScanMarksNothingOnAStorageThatIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f, two := newTwo(t)
			arrivals := two.OnFast(f.root)
			back := way.Take(t, two, two.Fast)
			writeTo(t, f.root, steel)
			if err := os.RemoveAll(filepath.Dir(filepath.Join(f.root, sintel))); err != nil {
				t.Fatal(err)
			}
			job, files := f.scanned(t, "movies")
			if job.Status != "done" {
				t.Errorf("the scan is %s", job.Status)
			}
			for _, want := range []string{"gone gone " + sintel, "added added " + steel, "passed folder-unavailable " + arrivals} {
				if !strings.Contains("\n"+files+"\n", "\n"+want+"\n") {
					t.Errorf("the scan does not list %q but\n%s", want, files)
				}
			}
			if got := missing(t, f.st, f.root); got != sintel {
				t.Errorf("gone are %q, want the film of the storage that is there", got)
			}
			back()
			if _, files := f.scanned(t, "movies"); files != "" {
				t.Errorf("once it is back the scan lists\n%s", files)
			}
			if got := missing(t, f.st, f.root); got != sintel {
				t.Errorf("once it is back, gone are %q", got)
			}
		})
	}
}

// The first storage is one as any other: with it away, the further one is
// scanned, and nothing on the first is gone.
func TestL_C23_AScanGoesOnWithTheFirstStorageAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f, two := newTwo(t)
			arrivals := two.OnFast(f.root)
			back := way.Take(t, two, two.Media)
			writeTo(t, arrivals, steel)
			_, files := f.scanned(t, "movies")
			if !strings.Contains(files, steel) || !strings.Contains(files, "folder-unavailable") || missing(t, f.st, f.root) != "" {
				t.Errorf("gone are %q, and the scan lists\n%s", missing(t, f.st, f.root), files)
			}
			back()
			if _, files := f.scanned(t, "movies"); files != "" || missing(t, f.st, f.root) != "" {
				t.Errorf("once it is back gone are %q, and the scan lists\n%s", missing(t, f.st, f.root), files)
			}
		})
	}
}

// A storage that goes away while a scan looks for the files that are gone leaves
// none of its own taken for gone, though the scan read the storage before and a
// film of it really went.
func TestL_C23_AStorageThatGoesAwayDuringAScanLosesNothing(t *testing.T) {
	for _, way := range storagetest.Ways {
		// The scan looks at the first storage's arrivals once, as all of it was
		// met, and then twice for the film that went.
		for _, at := range []int{1, 2, 3} {
			t.Run(way.Name+" at look "+strconv.Itoa(at), func(t *testing.T) {
				f, two := newTwo(t)
				arrivals := two.OnFast(f.root)
				writeTo(t, arrivals, steel)
				f.scanned(t, "movies")
				if err := os.RemoveAll(filepath.Dir(filepath.Join(arrivals, steel))); err != nil {
					t.Fatal(err)
				}
				var back func()
				looks := 0
				f.s.looking = func() {
					if looks++; back == nil && looks == at {
						back = way.Take(t, two, two.Fast)
					}
				}
				_, files := f.scanned(t, "movies")
				if back == nil {
					t.Fatal("the scan looked for no file")
				}
				if got := missing(t, f.st, arrivals); got != "" || strings.Contains(files, "gone gone") {
					t.Errorf("gone are %q, and the scan lists\n%s", got, files)
				}
				f.s.looking = nil
				back()
				f.scanned(t, "movies")
				if got := missing(t, f.st, arrivals); got != steel {
					t.Errorf("once it is back, gone are %q, want the film that went", got)
				}
			})
		}
	}
}

// The arrivals of the further storages are watched with the first's, but for a
// storage that is away, which ends no watch of the others.
func TestL_C23_TheArrivalsOfAStorageThatIsAwayAreNotWatched(t *testing.T) {
	f, two := newTwo(t)
	watched := func() string {
		t.Helper()
		dirs, _, _, _, err := f.s.foldersToWatch(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(dirs, " ")
	}
	both := f.root + " " + two.OnFast(f.root)
	if got := watched(); got != both {
		t.Errorf("watched are %s, want %s", got, both)
	}
	back := two.Stall(two.Fast)
	two.Ask(t)
	if got := watched(); got != f.root {
		t.Errorf("with a storage away, watched are %s, want %s", got, f.root)
	}
	back()
	two.Ask(t)
	if got := watched(); got != both {
		t.Errorf("once it is back, watched are %s, want %s", got, both)
	}
}

// With one storage the default folder is the arrivals alone, and no link is asked
// where it leads.
func TestL_C23_WithOneStorageAScanIsAsBefore(t *testing.T) {
	v := newV2(t)
	v.s.cfg.Storages = &storage.Set{}
	f := &legacy{st: v.st, root: v.cfg.ArrivalsRoot, s: v.s}
	firstOf(t, f)
	writeTo(t, v.share, "elsewhere/spring.mkv")
	writeTo(t, f.root, sintel)
	if err := os.Symlink(v.share+"/elsewhere/spring.mkv", filepath.Join(f.root, "Spring (2019).mkv")); err != nil {
		t.Fatal(err)
	}
	if more := f.s.moreArrivals(true); more != nil {
		t.Errorf("the default folder has more folders: %v", more)
	}
	if _, files := f.scanned(t, "movies"); strings.Count(files, "added added ") != 2 || strings.Contains(files, "passed") {
		t.Errorf("the scan lists\n%s", files)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE storage_id IS NOT NULL`); n != 0 {
		t.Errorf("%d titles name a storage", n)
	}
}
