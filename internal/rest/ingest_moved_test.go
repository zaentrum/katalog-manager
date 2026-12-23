package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/deletiontest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An original that moved, handed over at its new place while a deletion takes
// the file there: its title follows it and the file stays, or the title is
// refused and names it not, its asset and its source as they were.
func TestAnOriginalHandedOverAtItsNewPlaceIsThereOrNotNamed(t *testing.T) {
	deletiontest.Races(t, func(t *testing.T, linked bool) deletiontest.Place {
		st := storetest.Open(t)
		v2Layout(t, st)
		dir := t.TempDir()
		cfg := v2Config(dir)
		h, iss := server(t, st, cfg)
		svc := iss.Service(t, "zaentrum-manager")
		ingest := func(path string) int {
			return do(h, http.MethodPost, "/api/ingest", `{"path": "`+path+`", "type": "movie", "title": "Sintel"}`, svc).Code
		}
		files(t, dir, map[string]int64{".work/incoming/Sintel.mkv": 3000})
		first := cfg.ArrivalsRoot + "/Sintel.mkv"
		if code := ingest(first); code != http.StatusOK {
			t.Fatalf("the original: %d", code)
		}
		folder := filepath.Join(cfg.ArrivalsRoot, "Sintel (2010)")
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(first, filepath.Join(folder, "Sintel.mkv")); err != nil {
			t.Fatal(err)
		}
		if linked {
			if err := os.Symlink(folder, filepath.Join(cfg.ArrivalsRoot, "linked")); err != nil {
				t.Fatal(err)
			}
			folder = filepath.Join(cfg.ArrivalsRoot, "linked")
		}
		path := filepath.Join(folder, "Sintel.mkv")
		return deletiontest.Place{Store: st, Cfg: cfg, Path: path, Table: "com_nalet_katalog_playbackassets",
			Take: func() bool {
				switch code := ingest(path); code {
				case http.StatusOK:
					return true
				case http.StatusConflict:
				default:
					t.Errorf("the hand-over: %d, want 200 or 409", code)
				}
				return false
			},
			Named: func() int {
				n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p
					JOIN com_nalet_katalog_itemsources s ON s.id = p.sourceid WHERE p.path = $1 AND s.arrivalpath = $1`, path)
				if whole := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p
					JOIN com_nalet_katalog_itemsources s ON s.id = p.sourceid WHERE p.path = $1 AND s.arrivalpath = $1`, first); n+whole != 1 {
					t.Errorf("the title's asset and source name neither the old place nor the new one, both")
				}
				return n
			}}
	})
}

// A file taken in as an extra through the API while a deletion takes it is
// refused, or stays.
func TestAnExtraRefusedAsItsFileWent(t *testing.T) {
	st := storetest.Open(t)
	cfg := extrasConfig(t.TempDir())
	trailer := aFilmWithATrailer(t, st, cfg)
	h, iss := extrasServer(t, st, cfg, &kafkaRecorder{})
	written, release := storetest.Paused(t, st, "com_nalet_katalog_itemextras")
	answer, admin := make(chan string, 1), iss.Admin(t)
	go func() {
		w := do(h, http.MethodPost, "/api/extras", `{"itemId": "`+filmItem+`", "path": "`+trailer+`", "kind": "trailer"}`, admin)
		answer <- http.StatusText(w.Code) + " " + w.Body.String()
	}()
	written()
	if err := os.Remove(trailer); err != nil { // by someone who does not ask the catalog
		t.Fatal(err)
	}
	release()
	if got := <-answer; !strings.HasPrefix(got, "Bad Request ") || !strings.Contains(got, "EXTRA_REFUSED") {
		t.Errorf("an extra whose file went: %s", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras`); n != 0 {
		t.Errorf("%d extras, want none", n)
	}
}
