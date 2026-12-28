package captions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// kept has the films be on the storage fast of a second one, and the service
// know both.
func (c *scanCatalog) kept(t *testing.T, films ...*scanFilm) *storagetest.Two {
	t.Helper()
	cfg := config.Config{LibraryRoot: t.TempDir()}
	two := storagetest.New(t, c.st, &cfg, t.TempDir()+"/fast")
	c.svc = New(c.st).In(cfg).WithClock(func() time.Time { return c.now })
	for _, f := range films {
		// where it lies on the first storage, and from there to the other
		at := filepath.Join(two.Media, "films", f.item)
		was := filepath.Dir(f.media)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(was, at); err != nil {
			t.Fatal(err)
		}
		for _, of := range []string{"itemsources.arrivalpath", "itemsources.recorddir", "itemversions.dir"} {
			table, col, _ := strings.Cut(of, ".")
			storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_`+table+` SET `+col+` = $3 || substr(`+col+`, length($2) + 1)
				WHERE item_id = $1 AND starts_with(`+col+`, $2)`, f.item, was, at)
		}
		two.KeepOnFast(t, c.st, f.item, at)
		f.media, f.dir = filepath.Join(two.OnFast(at), filepath.Base(f.media)), filepath.Join(two.OnFast(at), "movies", f.item)
	}
	return two
}

// Of the originals of a storage that is away none is handed out, to be read or
// scanned, and none counts as failed; the other storage's go on.
func TestL_C23_NoCaptionsAreReadOnAnAwayStorage(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			c := newScanCatalog(t)
			c.set(t, SettingInflight, "3")
			first, other := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
			two := c.kept(t, first)
			back := way.Take(t, two, two.Fast)
			cl, err := c.svc.Claim(ctx, "analyzer-0", 3)
			if err != nil || len(cl.Items) != 1 || cl.Items[0].SourceID != other.source {
				t.Fatalf("while the storage is away: %+v, %v; want the other's alone", cl, err)
			}
			if n := storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_sourcecaptions WHERE source_id = $1`, first.source); n != 0 {
				t.Error("something is noted of an original that was not looked at")
			}
			back()
			if cl, err = c.svc.Claim(ctx, "analyzer-0", 3); err != nil || len(cl.Items) != 1 || cl.Items[0].SourceID != first.source {
				t.Fatalf("with the storage back: %+v, %v", cl, err)
			}
			// Its storage goes while it is read: that says nothing of the file.
			back = way.Take(t, two, two.Fast)
			r, err := first.put(t, c.svc, cl.Items[0].Token, changed(t, first.windows, "captionWindows", nil, "error", "a window can't be read"))
			back()
			if err != nil || r.Failures != 0 {
				t.Errorf("a failure while the storage is away: %+v, %v", r, err)
			}
			c.now = c.now.Add(48 * time.Hour)
			if cl, err = c.svc.Claim(ctx, "analyzer-0", 3); err != nil || len(cl.Items) == 0 || cl.Items[0].SourceID != first.source {
				t.Errorf("once it is back for long: %+v, %v", cl, err)
			}
		})
	}
}

// A scan is asked for of no original there either.
func TestL_C23_NoScanOfAnOriginalOnAnAwayStorage(t *testing.T) {
	c, f := scanned(t, "h264")
	two := c.kept(t, f)
	back := two.Stall(two.Fast)
	c.noScan(t, "")
	back()
	if r := f.row(t); r.Failures != 0 || r.Reason != "" || r.Claimed {
		t.Errorf("noted of it: %+v", r)
	}
	two.Ask(t)
	c.scanJob(t, f)
}
