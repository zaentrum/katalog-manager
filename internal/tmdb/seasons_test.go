package tmdb

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Enriching a series enriches every episode of it once, under it or under a
// season of it, and none of another series.
func TestEnrichingASeriesReachesTheEpisodesUnderItsSeasons(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, show1, "series", "A Show", 30)
	f.tv(30, "A Show")
	f.episode(30, 1, 1, 901, "The First", "")
	f.episode(30, 2, 1, 902, "The Second", "")
	storetest.AddItem(t, st, "n2", "season", "Season 2", show1)
	storetest.AddItem(t, st, "direct", "episode", "file one", show1)
	storetest.AddItem(t, st, "seasonal", "episode", "file two", "n2")
	storetest.AddItem(t, st, "other", "series", "Another Show", "")
	storetest.AddItem(t, st, "n1", "season", "Season 1", "other")
	storetest.AddItem(t, st, "elsewhere", "episode", "file three", "n1")
	for id, season := range map[string]int{"direct": 1, "seasonal": 2, "elsewhere": 1} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = $2, episodenumber = 1 WHERE id = $1`, id, season)
	}

	enrich(t, s, show1)

	for id, want := range map[string]string{"direct": "The First", "seasonal": "The Second", "elsewhere": "file three"} {
		var got string
		if err := st.Pool().QueryRow(t.Context(), `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s is titled %q, %v; want %q", id, got, err, want)
		}
	}
	if got := f.calls("/3/tv/30/season/2/episode/1"); len(got) != 1 {
		t.Errorf("the episode under its season was read %d times: %q", len(got), got)
	}
}
