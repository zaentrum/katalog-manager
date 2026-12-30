package scanner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A media file that is a symbolic link is as large as the file it names, not as
// the text of the link.

// linkedSize is more than the length of any link's text here.
const linkedSize = 100_000

// linkTo makes path a link to a new file of linkedSize bytes in dir.
func linkTo(t *testing.T, dir, path string) {
	t.Helper()
	target := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(target, make([]byte, linkedSize), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// ofSize is how many assets at path are recorded with size bytes.
func ofSize(t *testing.T, f *legacy, path string, size int) int {
	t.Helper()
	return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1 AND sizebytes = $2`, path, size)
}

func TestAScanRecordsALinkWithTheSizeOfTheFileItNames(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "v2"}[v2], func(t *testing.T) {
			var f *legacy
			if v2 {
				v := newV2(t)
				f = &legacy{st: v.st, root: v.cfg.ArrivalsRoot, s: v.s}
			} else {
				st := storetest.Open(t)
				f = newShare(t, st)
			}
			setSettle(t, f.st, "0")
			link := filepath.Join(f.root, "Sintel (2010).mkv")
			if err := os.MkdirAll(f.root, 0o755); err != nil {
				t.Fatal(err)
			}
			linkTo(t, t.TempDir(), link)
			// A link that leads nowhere is no media file.
			if err := os.Symlink(filepath.Join(t.TempDir(), "nothing"), filepath.Join(f.root, "Spring (2019).mkv")); err != nil {
				t.Fatal(err)
			}
			if res := f.scan(t); res.itemsInserted != 1 || res.failed != 0 {
				t.Errorf("the scan made %d titles, %d files failed, want 1 and 0", res.itemsInserted, res.failed)
			}
			if ofSize(t, f, link, linkedSize) != 1 {
				t.Errorf("the link is not recorded with the %d bytes of its file", linkedSize)
			}
		})
	}
}

// A size recorded as the link's own is corrected by the next scan, of a row no
// scan has kept the file's time of and of one it has.
func TestAScanCorrectsTheSizeRecordedOfALink(t *testing.T) {
	for _, c := range []struct{ name, set string }{
		{"no time kept", "filemodifiedat = NULL"},
		{"a time kept", "filemodifiedat = filemodifiedat - interval '1 hour'"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := storetest.Open(t)
			f := newShare(t, st)
			firstOf(t, f)
			link := filepath.Join(f.root, "Sintel (2010).mkv")
			if err := os.MkdirAll(f.root, 0o755); err != nil {
				t.Fatal(err)
			}
			linkTo(t, t.TempDir(), link)
			f.scanned(t, "movies")
			to, err := os.Readlink(link)
			if err != nil {
				t.Fatal(err)
			}
			// The size first: a row given another size loses its time.
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = $1`, len(to))
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = now()`)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET `+c.set)
			f.scanned(t, "movies")
			if ofSize(t, f, link, linkedSize) != 1 {
				t.Errorf("the next scan left the link's own size, %d bytes", len(to))
			}
		})
	}
}

// A link has no folder listed again, and a plain file beside it is asked no
// more than without it: a second storage has every access to the disk seen.
func TestALinkCostsNoListingAndAPlainFileNoRead(t *testing.T) {
	v := newV2(t)
	two := storagetest.NewWithin(t, v.st, &v.cfg, t.TempDir()+"/fast", storagetest.Patience)
	f := &legacy{st: v.st, root: v.cfg.ArrivalsRoot, s: New(v.st, v.cfg, processing.New(v.st.Pool()), nil)}
	firstOf(t, f)
	plain := writeTo(t, f.root, "films/Sintel (2010).mkv")

	// asked is what a scan asks of the arrivals: the listings, and the accesses
	// to the plain file.
	asked := func() (listed, ofPlain []string) {
		var mu sync.Mutex
		back := two.Hold(func(op, path string) bool {
			mu.Lock()
			defer mu.Unlock()
			if op == "readdir" && strings.HasPrefix(path, f.root) {
				listed = append(listed, path)
			}
			if path == plain {
				ofPlain = append(ofPlain, op)
			}
			return false
		})
		defer back()
		f.scanned(t, "movies")
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(listed)
		return slices.Clone(listed), slices.Clone(ofPlain)
	}

	f.scanned(t, "movies")
	listed, ofPlain := asked()
	link := filepath.Join(f.root, "films/Spring (2019).mkv")
	linkTo(t, v.share, link)
	f.scanned(t, "movies")
	listedWith, ofPlainWith := asked()

	if ofSize(t, f, link, linkedSize) != 1 {
		t.Errorf("the added link is not recorded with the %d bytes of its file", linkedSize)
	}

	if len(listed) == 0 || !slices.Equal(listedWith, listed) {
		t.Errorf("with a link the scan lists\n%s\nwant\n%s", strings.Join(listedWith, "\n"), strings.Join(listed, "\n"))
	}
	// What it is and how many names it has are looked at, and it is not opened.
	if want := []string{"lstat", "lstat"}; !slices.Equal(ofPlain, want) || !slices.Equal(ofPlainWith, want) {
		t.Errorf("a plain file is asked %v, and beside a link %v, want %v", ofPlain, ofPlainWith, want)
	}
}
