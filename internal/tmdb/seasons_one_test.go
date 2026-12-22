package tmdb

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Enriching one episode finds its series' match, under the series or under a
// season of it; under a season of no series it has no series.
func TestEnrichingOneEpisodeFindsItsSeries(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, show1, "series", "A Show", 30)
	f.episode(30, 1, 1, 901, "The First", "")
	f.episode(30, 2, 1, 902, "The Second", "")
	storetest.AddItem(t, st, "n2", "season", "Season 2", show1)
	storetest.AddItem(t, st, "lost", "season", "Season 2", "")
	storetest.AddItem(t, st, "direct", "episode", "file one", show1)
	storetest.AddItem(t, st, "seasonal", "episode", "file two", "n2")
	storetest.AddItem(t, st, "orphan", "episode", "file three", "lost")
	for id, season := range map[string]int{"direct": 1, "seasonal": 2, "orphan": 2} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = $2, episodenumber = 1 WHERE id = $1`, id, season)
	}

	for _, c := range []struct{ id, status, message, title string }{
		{"direct", statusDone, "", "The First"},
		{"seasonal", statusDone, "", "The Second"},
		{"orphan", statusNotFound, "episode has no series parent", "file three"},
	} {
		status, msg, err := s.EnrichOne(t.Context(), c.id)
		if err != nil || status != c.status || msg != c.message {
			t.Errorf("EnrichOne(%s) = %s %q %v, want %s %q", c.id, status, msg, err, c.status, c.message)
		}
		var got string
		if err := st.Pool().QueryRow(t.Context(), `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, c.id).Scan(&got); err != nil || got != c.title {
			t.Errorf("%s is titled %q, %v; want %q", c.id, got, err, c.title)
		}
	}
}
