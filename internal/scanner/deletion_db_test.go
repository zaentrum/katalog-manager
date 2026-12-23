package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/deletiontest"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// inFolder is the folder dir, or a link to it beside it.
func inFolder(t *testing.T, dir string, linked bool) string {
	t.Helper()
	if !linked {
		return dir
	}
	to := filepath.Join(filepath.Dir(dir), "linked")
	if err := os.Symlink(dir, to); err != nil {
		t.Fatal(err)
	}
	return to
}

// A known original a scan finds at another place while a deletion takes the file
// there: its title follows it and the file stays, or the title names it not, and
// its asset and its source name the old place still. The scan after it sees what
// is there.
func TestAnOriginalAScanFindsMovedIsThereOrNotNamed(t *testing.T) {
	deletiontest.Races(t, func(t *testing.T, linked bool) deletiontest.Place {
		f := newV2(t)
		first := f.write(t, ".work/incoming/Sintel.mkv", 3000, 's')
		f.scan(t)
		moved := filepath.Join(f.cfg.ArrivalsRoot, "Sintel (2010)", "Sintel.mkv")
		if err := os.Mkdir(filepath.Dir(moved), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(first, moved); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(inFolder(t, filepath.Dir(moved), linked), "Sintel.mkv")
		named := func(at string) int {
			return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p
				JOIN com_nalet_katalog_itemsources s ON s.id = p.sourceid WHERE p.path = $1 AND s.arrivalpath = $1`, at)
		}
		return deletiontest.Place{Store: f.st, Cfg: f.cfg, Path: path, Table: "com_nalet_katalog_playbackassets",
			Take: func() bool {
				res := &scanResult{}
				if _, done := f.s.knownArrival(context.Background(), library.PathsOf(f.cfg), path, res); !done {
					t.Error("the scan makes a title of its own of it")
				}
				return res.itemsUpdated == 1
			},
			Named: func() int {
				n := named(path)
				if n+named(first) != 1 {
					t.Error("the title's asset and source name neither the old place nor the new one, both")
				}
				return n
			}}
	})
}

// A file a scan takes for an extra, new or moved, while a deletion takes it is
// an extra, and stays, or no extra names it.
func TestAnExtraAScanTakesIsThereOrNotNamed(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "moved"}[moved], func(t *testing.T) {
			deletiontest.Races(t, func(t *testing.T, linked bool) deletiontest.Place {
				st := storetest.Open(t)
				f := newLegacy(t, st)
				storetest.AddItem(t, st, "film", "movie", "Film", "")
				path := f.write(t, "movies/Film/trailers/one.mkv")
				path = filepath.Join(inFolder(t, filepath.Dir(path), linked), "one.mkv")
				x := extraFile{path: path, kind: "trailer", title: "Trailer"}
				if moved {
					size, qh1, err := library.QH1(path)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err := st.AddExtra(t.Context(), store.ExtraWrite{ItemID: "film", Kind: "trailer", Title: "Trailer",
						SourcePath: f.root + "/movies/Film/old.mkv", SourceSize: size, SourceQH1: qh1, RegisteredBy: model.ExtraByScanner}); err != nil {
						t.Fatal(err)
					}
				}
				return deletiontest.Place{Store: st, Cfg: f.s.cfg, Path: path, Table: "com_nalet_katalog_itemextras",
					Take: func() bool {
						ex, err := f.s.takeExtra(context.Background(), x, "film", nil)
						return err == nil && ex != nil
					},
					Named: func() int {
						return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcepath = $1 AND removedat IS NULL`, path)
					}}
			})
		})
	}
}
