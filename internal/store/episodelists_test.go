package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Migration 084 runs again unchanged; a list is kept of the series' match
// alone, and goes with its series.
func TestK_C40_TheListsOfMigration084(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for range 2 {
		storetest.Exec(t, st, migrations.EpisodeLists)
	}
	if err := st.EnsureEpisodeLists(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, "s1", "series", "Pellam Bay", "")
	storetest.AddItem(t, st, "e1", "episode", "Arrival", "s1")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', 's1', 'tmdb', '20')`)
	eps := []store.ListedEpisode{{Season: 1, Episode: 1, Title: "Arrival", AirDate: "2021-03-01"},
		{Season: 1, Episode: 1, Title: "Twice"}}
	rows := func() int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_listedepisodes`)
	}

	// Of another match than the series has: nothing is kept, and nothing noted.
	if err := st.SaveEpisodeList(ctx, "s1", "21", false, eps, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.FailEpisodeList(ctx, "s1", "21", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Nor of an item that is no series, or is none any more.
	if err := st.SaveEpisodeList(ctx, "e1", "20", false, eps, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists`); n != 0 {
		t.Fatalf("%d lists kept of what is no match of a series", n)
	}

	if err := st.SaveEpisodeList(ctx, "s1", "20", false, eps, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := rows(); n != 1 {
		t.Fatalf("%d episodes listed, want one of each season and number", n)
	}

	if ok, err := st.DeleteItem(ctx, "s1", store.Deletion{By: "test"}); err != nil || !ok {
		t.Fatalf("delete: %t %v", ok, err)
	}
	if n := rows() + storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists`); n != 0 {
		t.Errorf("%d rows of the list of a series that is removed", n)
	}
}
