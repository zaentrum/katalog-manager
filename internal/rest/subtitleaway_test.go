package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A configured folder that is missing is away, also while the folder around it
// holds something.
func TestAConfiguredFolderThatIsMissingIsAway(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	arrivals := f.cfg.Roots(true).Arrivals
	must(t, os.Rename(arrivals, filepath.Join(t.TempDir(), "away")))
	must(t, os.WriteFile(filepath.Join(filepath.Dir(arrivals), "other"), nil, 0o644))
	if code, body := f.record(); code != http.StatusServiceUnavailable || !strings.Contains(body, filepath.Base(sub)) {
		t.Errorf("%d %s, want 503", code, body)
	}
}

// A disk mounted below a configured folder is told from an emptied folder once
// its folder is a library's.
func TestAMountedFolderThatIsALibrarysIsWaitedFor(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	arrivals := f.cfg.Roots(true).Arrivals
	cfg := f.cfg
	cfg.Share = arrivals // the volume "media", of which the folder is /tv
	h, iss := server(t, f.st, cfg)
	f.h, f.svc = h, iss.Service(t, "zaentrum-manager")
	mount := arrivals + "/tv"
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET path = $1 WHERE id = 's-de'`, mount+"/"+filepath.Base(sub))
	must(t, os.Mkdir(mount, 0o755)) // its disk away
	if code, body := f.record(); code != http.StatusOK {
		t.Errorf("a folder of no library: %d %s, want it taken for emptied", code, body)
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('tv', 'TV', 'movies')`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f-tv', 'tv', 'media', '/tv')`)
	if code, body := f.record(); code != http.StatusServiceUnavailable {
		t.Errorf("a library's folder: %d %s, want 503", code, body)
	}
}
