package library

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// metadataSchema is the contract's schema of a metadata.json.
func metadataSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseRegexpEngine(schemaPattern)
	for _, name := range []string{"metadata.schema.json", "defs.schema.json"} {
		b, err := os.ReadFile(filepath.Join(contractDir, "library", "v2", name))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource(schemaBase+name, doc); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile(schemaBase + "metadata.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Change L.C13 of the specification: the collection field of a film's record
// names its series, the collection and the film's place, and follows them.
func TestARecordNamesTheCollectionOfItsSeries_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	fillProjection(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	root := t.TempDir()
	cfg := config.Config{LibraryRoot: root, WorkRoot: root + "/.work"}
	paths := PathsOf(cfg)
	for _, id := range []string{fxFilm, fxPlain, fxSeries} {
		if _, err := paths.EnsureItemRecord(ctx, st.Pool(), id); err != nil {
			t.Fatal(err)
		}
	}
	p, schema := NewProjector(st.Pool(), cfg), metadataSchema(t)
	records := func(when, film, plain string) {
		t.Helper()
		if _, _, err := p.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{fxFilm: film, fxPlain: plain} {
			b, err := os.ReadFile(filepath.Join(paths.MovieDir(id), "metadata.json"))
			if err != nil {
				t.Fatal(err)
			}
			d, err := DecodeDoc(b)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Encode(get(d, "collection"))
			if err != nil {
				t.Fatal(err)
			}
			if g := strings.Join(strings.Fields(string(got)), " "); g != want {
				t.Errorf("%s: the collection of %s: %s, want %s", when, id, g, want)
			}
			if get(get(d, "externalIds").(Doc), "tmdbCollection") != nil {
				t.Errorf("%s: %s has its series among its own ids", when, id)
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(doc); err != nil {
				t.Errorf("%s: the contract refuses the record of %s: %v", when, id, err)
			}
		}
	}
	settle := func(d *store.FilmSeriesDetails) string {
		t.Helper()
		out, err := st.SettleFilmSeries(ctx, "900", d)
		if err != nil {
			t.Fatal(err)
		}
		return out.Collection
	}
	records("at first", "null", "null")

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '7' WHERE id = 'x4'`)
	if _, kept, err := st.KeepFilmSeries(ctx, fxFilm, 45745, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	records("a series, no collection", `{ "tmdbCollection": "900" }`, "null")
	if _, kept, err := st.KeepFilmSeries(ctx, fxPlain, 7, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	id := settle(&store.FilmSeriesDetails{Name: "The Set"})
	records("a collection", `{ "tmdbCollection": "900", "name": "The Set", "order": 1 }`,
		`{ "tmdbCollection": "900", "name": "The Set", "order": 2 }`)

	name := "By Hand"
	if _, err := st.UpdateCollection(ctx, id, &name, nil, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MoveInCollection(ctx, id, fxPlain, 1, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	records("changed by an admin", `{ "tmdbCollection": "900", "name": "By Hand", "order": 2 }`,
		`{ "tmdbCollection": "900", "name": "By Hand", "order": 1 }`)
	if _, err := st.RemoveFromCollection(ctx, id, fxPlain, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	records("one taken out", `{ "tmdbCollection": "900", "name": "By Hand", "order": 2 }`, `{ "tmdbCollection": "900" }`)

	// A theme of the same films is in no record.
	theme, err := st.CreateCollection(ctx, "A Theme", nil, "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToCollection(ctx, theme.ID, []string{fxPlain, fxFilm}, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = clock_timestamp()`)
	records("in a theme", `{ "tmdbCollection": "900", "name": "By Hand", "order": 2 }`, `{ "tmdbCollection": "900" }`)

	if err := st.DeleteCollection(ctx, id, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	records("deleted by an admin", `{ "tmdbCollection": "900" }`, `{ "tmdbCollection": "900" }`)
	if _, kept, err := st.KeepFilmSeries(ctx, fxFilm, 45745, "", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	records("in no series any more", "null", `{ "tmdbCollection": "900" }`)
}

// On a catalog without collections a record names the series alone.
func TestARecordOnACatalogWithoutCollections_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	storetest.AddItem(t, st, fxFilm, "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('s', $1, 'tmdb-collection', '900')`, fxFilm)
	d, err := collectionOf(context.Background(), st.Pool(), fxFilm)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := Encode(d); strings.Join(strings.Fields(string(b)), "") != `{"tmdbCollection":"900"}` {
		t.Errorf("%s", b)
	}
}
