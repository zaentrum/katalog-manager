package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C6: a title's record carries its original title, also once that alone
// changed, and null for none; so on a catalog without migration 076.
func TestKC6TheRecordCarriesTheOriginalTitle(t *testing.T) {
	st := storetest.Open(t)
	fillProjection(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	ctx := context.Background()
	root := t.TempDir()
	cfg := config.Config{LibraryRoot: root, WorkRoot: root + "/.work"}
	paths := PathsOf(cfg)
	if _, err := paths.EnsureItemRecord(ctx, st.Pool(), fxFilm); err != nil {
		t.Fatal(err)
	}
	p := NewProjector(st.Pool(), cfg)
	says := func(what string, title, origin any) {
		t.Helper()
		if _, _, err := p.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(paths.MovieDir(fxFilm), "metadata.json"))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := DecodeDoc(b)
		if err != nil {
			t.Fatal(err)
		}
		titles, _ := get(doc, "titles").(Doc)
		origins, _ := get(doc, "fieldOrigins").(Doc)
		if got := get(titles, "original"); got != title {
			t.Errorf("%s: titles.original is %v, want %v", what, got, title)
		}
		if got := get(origins, "titles.original"); got != origin {
			t.Errorf("%s: its origin is %v, want %v", what, got, origin)
		}
	}
	says("none", nil, nil)
	if _, err := st.PutDetails(ctx, fxFilm, []store.SidecarFile{{ItemID: fxFilm, Role: store.SidecarDetails,
		Path: "/films/a.nfo", Readable: true, Gave: details.Gave{OriginalTitle: "Der Film"}}}, nil); err != nil {
		t.Fatal(err)
	}
	says("a file's", "Der Film", "legacy-catalog")
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN originaltitle`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = now() + interval '1 second'`)
	says("no column", nil, nil)
}
