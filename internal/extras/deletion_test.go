package extras

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library/deletiontest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A file taken in as an extra while a deletion takes it is an extra, and stays,
// or is refused, and no extra names it.
func TestAnExtrasFileIsThereOrNotNamed(t *testing.T) {
	deletiontest.Races(t, func(t *testing.T, linked bool) deletiontest.Place {
		f := newFixture(t)
		path := f.write(t, "extras/bunny/trailer.mkv", 2000)
		if linked {
			if err := os.Symlink(filepath.Dir(path), f.dir+"/extras/linked"); err != nil {
				t.Fatal(err)
			}
			path = f.dir + "/extras/linked/trailer.mkv"
		}
		return deletiontest.Place{Store: f.st, Cfg: f.cfg, Path: path, Table: "com_nalet_katalog_itemextras",
			Take: func() bool {
				res, err := f.svc.AddExtra(asAdmin(), graph.AddExtraRequest{ItemID: film, Path: path, Kind: "trailer"})
				if err != nil {
					if r := (*graph.ExtraRefused)(nil); !errors.As(err, &r) || r.Code != codeRefused {
						t.Errorf("%v, want it refused", err)
					}
					return false
				}
				return res.Created
			},
			Named: func() int {
				return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcepath = $1 AND removedat IS NULL`, path)
			}}
	})
}
