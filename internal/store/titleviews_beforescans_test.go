package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C33: a catalog without migration 066 marked no file: the views' filter by
// a gone file picks no series, and all of them without one; no title reads as
// gone, in its status, its numbers, the CSV or the order by gone episodes.
func TestK_C33_AViewOfACatalogWithoutTheScansHasNothingGone(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	storetest.StatusView(t, st)
	ctx := context.Background()
	addTitles(t, st,
		aTitle{id: "m", title: "A"},
		aTitle{id: "s1", typ: "series", title: "B"},
		aTitle{id: "s2", typ: "series", title: "C"},
		aTitle{id: "e1", typ: "episode", title: "D", parent: "s1"},
		aTitle{id: "e2", typ: "episode", title: "E", parent: "s2"})
	if ok, err := st.LibraryScansReady(ctx); ok || err != nil {
		t.Fatalf("the catalog has the scans: %v %v", ok, err)
	}

	series := store.TitleFilter{View: store.ViewSeries}
	gone, there := series, series
	gone.Missing, there.Missing = boolPtr(true), boolPtr(false)
	for _, sort := range []string{store.TitlesByTitle, store.TitlesByGoneEpisodes} {
		asc := false
		o := store.TitleOrder{Sort: sort, Descending: &asc}
		if p := page(t, st, gone, o, 10, ""); len(p.Rows) != 0 || p.Total != 0 {
			t.Errorf("by %s, the series with a gone file: %d of %d", sort, len(p.Rows), p.Total)
		}
		if got := walk(t, st, there, o, 1); !slices.Equal(got, []string{"s1", "s2"}) {
			t.Errorf("by %s, the series without one: %v", sort, got)
		}
	}

	ids := []string{"m", "s1", "e1"}
	statuses, err := st.StatusesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := st.FileFactsOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	numbers, err := st.SeriesNumbersOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"m", "e1"} {
		if statuses[id] != store.StatusWaiting || facts[id].Gone {
			t.Errorf("%s: %q, gone %v", id, statuses[id], facts[id].Gone)
		}
	}
	if n := numbers["s1"]; n.Gone != 0 || n.Status != store.StatusWaiting || n.Episodes != 1 {
		t.Errorf("s1: %+v", n)
	}
	for _, view := range []string{store.ViewMovies, store.ViewSeries} {
		rows := 0
		err := st.EachTitle(ctx, store.TitleFilter{View: view}, store.TitleOrder{}, func() {},
			func(r store.TitleRecord) error {
				rows++
				if r.Status == nil || *r.Status != store.StatusWaiting || r.Gone != nil && *r.Gone != 0 {
					t.Errorf("%s of the CSV of %s: %v, gone %v", r.ID, view, r.Status, r.Gone)
				}
				return nil
			})
		if err != nil || rows == 0 {
			t.Errorf("the CSV of %s: %d rows, %v", view, rows, err)
		}
	}
}
