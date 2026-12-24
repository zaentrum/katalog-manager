package itemactions

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const handedFilm = "a7a7a7a7-0000-4000-8000-000000000001"

// A title removed with its packages takes the transcoder's handoff of it in
// the package store along, and the preview counts it; removed without, the
// handoff stays.
func TestARemovalTakesTheTitlesHandoffInThePackageStore(t *testing.T) {
	for _, packages := range []bool{true, false} {
		st := storetest.Open(t)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir + "/library"}
		storetest.AddItem(t, st, handedFilm, "movie", "A Film", "")
		film := filepath.Join(cfg.NFSRoot, "A Film", "A Film.mkv")
		librarytest.Write(t, film, []byte("an original"))
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a1', $1, $2, true)`,
			handedFilm, film)
		handoff := filepath.Join(cfg.PackagesRoot, "_inbox", handedFilm)
		librarytest.Write(t, filepath.Join(handoff, "prepared.mkv"), []byte("an encode"))
		svc := New(st, cfg, processing.New(st.Pool()), nil)

		plan, err := svc.PreviewRemoval(context.Background(), handedFilm)
		if err != nil || plan.Packages != 1 {
			t.Errorf("preview: %+v, %v; want the handoff counted, 1", plan, err)
		}
		res, err := svc.RemoveItem(context.Background(), handedFilm, packages, packages, "")
		if err != nil || !res.Deleted || len(res.Errors) > 0 {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		if exists(handoff) == packages {
			t.Errorf("deletePackages %v: the handoff is there: %v", packages, exists(handoff))
		}
	}
}

// With the v2 layout a title that has no folder in the library, an episode
// with no series, takes its handoffs along too: the work folder's and the
// package store's.
func TestARemovalTakesTheHandoffsOfATitleWithNoPlaceInTheLibrary(t *testing.T) {
	l := newV2Library(t)
	storetest.AddItem(t, l.st, handedFilm, "episode", "A Loose Episode", "")
	handoffs := []string{l.p.InboxDir(handedFilm), filepath.Join(l.cfg.PackagesRoot, "_inbox", handedFilm)}
	for _, h := range handoffs {
		librarytest.Write(t, filepath.Join(h, "prepared.mkv"), []byte("an encode"))
	}
	res, err := l.svc.RemoveItem(context.Background(), handedFilm, true, true, "")
	if err != nil || !res.Deleted || len(res.Errors) > 0 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	for _, h := range handoffs {
		if exists(h) {
			t.Errorf("%s is left", h)
		}
	}
}
