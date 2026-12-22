package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// sortedPage is the ids of the titles f picks, by id, and fails t when the
// count is not of them.
func sortedPage(t *testing.T, st *store.Store, f store.TitleFilter) []string {
	t.Helper()
	p := page(t, st, f, store.TitleOrder{}, 0, "")
	ids := pageIDs(p)
	slices.Sort(ids)
	if int(p.Total) != len(ids) {
		t.Errorf("%+v: %d counted, %v listed", f, p.Total, ids)
	}
	return ids
}

// The titles whose file is gone are those whose own file is marked, as items
// picks them: not one whose file came back, not one with a package alone, not
// one whose other asset is gone, and not the series of an episode.
func TestTitlesByTheFileThatIsGone_K_C3(t *testing.T) {
	st := openTitles(t)
	ctx := context.Background()
	dir := t.TempDir()
	// The view items reads, over the base table.
	storetest.Exec(t, st, `CREATE VIEW katalogservice_items AS SELECT id, createdat, createdby, modifiedat,
		modifiedby, type, title, sorttitle, year, description, rating, durationms, parent_id, seasonnumber,
		episodenumber, tagline, NULL::varchar AS posterurl, NULL::varchar AS backdropurl, NULL::bigint AS runtimemin,
		NULL::varchar AS yeartext FROM com_nalet_katalog_items`)
	addTitles(t, st,
		aTitle{id: "gone", title: "Gone"},
		aTitle{id: "back", title: "Back"},
		aTitle{id: "here", title: "Here"},
		aTitle{id: "pack", title: "Packaged only", packaged: 5},
		aTitle{id: "side", title: "Another asset gone"},
		aTitle{id: "show", title: "Show", typ: "series"},
		aTitle{id: "ep-gone", title: "One", typ: "episode", parent: "show"},
		aTitle{id: "ep-here", title: "Two", typ: "episode", parent: "show"},
	)
	at := func(id string) string { return filepath.Join(dir, id+".mkv") }
	for _, id := range []string{"gone", "back", "here", "side", "ep-gone", "ep-here"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary)
			VALUES ('a-' || $1::varchar, $1, $2, 5, true)`, id, at(id))
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary,
		missingsince) VALUES ('o-side', 'side', '/no/such/file', 5, false, now())`)
	var files []store.KnownFile
	for _, id := range []string{"gone", "back", "ep-gone"} {
		files = append(files, store.KnownFile{AssetID: "a-" + id, ItemID: id, Path: at(id)})
	}
	if marked, err := st.MarkMissing(ctx, "", files); err != nil || len(marked) != 3 {
		t.Fatalf("marked %v: %v", marked, err)
	}
	if err := os.WriteFile(at("back"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.FileIsBack(ctx, "back"); err != nil {
		t.Fatal(err)
	}

	gone := []string{"ep-gone", "gone"}
	others := []string{"back", "ep-here", "here", "pack", "show", "side"}
	for _, c := range []struct {
		missing bool
		want    []string
	}{{true, gone}, {false, others}} {
		if got := sortedPage(t, st, store.TitleFilter{Missing: boolPtr(c.missing)}); !slices.Equal(got, c.want) {
			t.Errorf("titles, missing %t: %v, want %v", c.missing, got, c.want)
		}
		items, err := st.ListItems(ctx, store.ItemFilter{Missing: boolPtr(c.missing)})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, i := range items {
			got = append(got, i.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("items, missing %t: %v, want %v", c.missing, got, c.want)
		}
		var all []string
		for _, r := range records(t, st, store.TitleFilter{Missing: boolPtr(c.missing)}, store.TitleOrder{}) {
			all = append(all, r.ID)
		}
		slices.Sort(all)
		if !slices.Equal(all, c.want) {
			t.Errorf("every title, missing %t: %v, want %v", c.missing, all, c.want)
		}
	}
	if got := sortedPage(t, st, store.TitleFilter{}); len(got) != len(gone)+len(others) {
		t.Errorf("unfiltered: %v", got)
	}
	// With another filter: both hold.
	if got := sortedPage(t, st, store.TitleFilter{Missing: boolPtr(true), Type: "movie"}); !slices.Equal(got, []string{"gone"}) {
		t.Errorf("movies whose file is gone: %v", got)
	}

	// A cursor is of its filter.
	p := page(t, st, store.TitleFilter{Missing: boolPtr(true)}, store.TitleOrder{}, 1, "")
	if p.NextCursor == nil {
		t.Fatal("no cursor after one of two")
	}
	for _, other := range []*bool{nil, boolPtr(false)} {
		_, err := st.Titles(ctx, store.TitleFilter{Missing: other}, store.TitleOrder{}, 1, *p.NextCursor)
		var refused *store.TitleRefused
		if !errors.As(err, &refused) || refused.Code != "BAD_CURSOR" {
			t.Errorf("the cursor of the gone titles with missing %v: %v", other, err)
		}
	}
}

// A catalog without migration 066 marked no file: no title is gone, and every
// one is among the others.
func TestTitlesByTheFileThatIsGoneBeforeTheScans_K_C3(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	addTitles(t, st, aTitle{id: "a", title: "A Film"})
	if got := sortedPage(t, st, store.TitleFilter{Missing: boolPtr(true)}); len(got) != 0 {
		t.Errorf("gone: %v", got)
	}
	if got := sortedPage(t, st, store.TitleFilter{Missing: boolPtr(false)}); !slices.Equal(got, []string{"a"}) {
		t.Errorf("the others: %v", got)
	}
}
