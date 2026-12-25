package captions

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// A scan reads the whole file: it is asked for only once the package of the
// original says the numbers without which it can't go.
func TestAScanWaitsForThePackagesNumbers(t *testing.T) {
	for _, tc := range []struct{ name, list, key string }{
		{"no pictures", "video", "pictures"},
		{"no start of the picture", "video", "startMs"},
		{"no start of the sound", "audio", "startMs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScanCatalog(t)
			c.set(t, SettingScan, "on")
			f := c.film(t, "f1", "h264", true)
			dir := library.VersionDir(f.dir, f.VersionID)
			path := filepath.Join(dir, library.PackageFile)
			whole, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			pkg := changed(t, f.Package)
			delete(pkg["renditions"].(map[string]any)[tc.list].([]any)[0].(map[string]any), tc.key)
			librarytest.Write(t, path, librarytest.JSON(t, pkg))
			c.readFirst(t, f)
			c.noScan(t, "none of the originals looked at can be scanned")
			librarytest.Write(t, path, whole)
			c.now = c.now.Add(25 * time.Hour)
			c.scanJob(t, f)
		})
	}
}

// Before a scan, nothing says how many lines the original's subtitle has: it
// may have none, which needs no count of the package's. The scan is asked for.
func TestAScanDoesNotWaitForCuesTheGateDoesNotNeed(t *testing.T) {
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	f := c.film(t, "f1", "h264", true)
	path := filepath.Join(library.VersionDir(f.dir, f.VersionID), library.PackageFile)
	pkg := changed(t, f.Package)
	delete(pkg["subtitles"].([]any)[0].(map[string]any), "cues")
	librarytest.Write(t, path, librarytest.JSON(t, pkg))
	c.readFirst(t, f)
	c.scanJob(t, f)
}

// After a report of a scan in another form than the deletion check reads, the
// original's next time is a day later.
func TestAScanOfAnotherFormIsAskedOfItsOriginalADayLater(t *testing.T) {
	c, f := scanned(t, "h264")
	if _, err := f.put(t, c.svc, c.scanJob(t, f).Token, changed(t, f.with, "scan.form", 6)); err != nil {
		t.Fatal(err)
	}
	var next time.Time
	if err := c.st.Pool().QueryRow(t.Context(), `SELECT scannextat FROM com_nalet_katalog_sourcecaptions
		WHERE source_id = $1`, f.source).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if want := c.now.Add(24 * time.Hour); !next.Equal(want) {
		t.Errorf("next at %v; want %v", next, want)
	}
}
