package rest

import (
	"net/http"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func addPicture(t *testing.T, st *store.Store, item, kind string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes)
		VALUES (gen_random_uuid()::varchar, $1, $2, 'image/jpeg',
			convert_to($2::varchar || ' of ' || $1::varchar, 'UTF8'))`, item, kind)
}

// A title without a picture of the asked kind gets its parent's, else its
// parent's parent's: an episode its season's, else its series'. No further,
// and a circle of parents ends.
func TestArtworkIsTakenFromTheSeasonElseTheSeries(t *testing.T) {
	st := storetest.Open(t)
	for _, it := range [][3]string{
		{"show", "series", ""}, {"bare", "season", "show"}, {"drawn", "season", "show"},
		{"e-bare", "episode", "bare"}, {"e-drawn", "episode", "drawn"}, {"e-own", "episode", "drawn"},
		{"e-direct", "episode", "show"}, {"below", "episode", "e-bare"}, {"film", "movie", ""},
		{"self", "episode", "self"}, {"ring-a", "season", "ring-b"}, {"ring-b", "series", "ring-a"},
	} {
		storetest.AddItem(t, st, it[0], it[1], it[0], it[2])
	}
	for _, p := range [][2]string{{"show", "poster"}, {"drawn", "poster"}, {"drawn", "backdrop"},
		{"e-own", "poster"}, {"show", "backdrop"}} {
		addPicture(t, st, p[0], p[1])
	}
	h := router(t, st)
	tok := "?stream=" + streamToken("viewer-1", time.Now().Add(time.Hour))
	for _, c := range []struct{ path, want string }{ // want "": 404
		{"e-bare/poster", "poster of show"},
		{"e-bare/backdrop", "backdrop of show"},
		{"e-drawn/poster", "poster of drawn"},
		{"e-own/poster", "poster of e-own"},
		{"e-own/backdrop", "backdrop of drawn"},
		{"e-direct/poster", "poster of show"},
		{"bare/poster", "poster of show"},
		{"show/poster", "poster of show"},
		{"below/poster", ""}, // three levels down
		{"film/poster", ""},
		{"self/poster", ""},
		{"ring-a/poster", ""},
		{"nothing/poster", ""},
	} {
		w := get(h, "/api/artwork/"+c.path+tok)
		switch {
		case c.want == "" && w.Code != http.StatusNotFound:
			t.Errorf("%s: %d %q, want 404", c.path, w.Code, w.Body.String())
		case c.want != "" && (w.Code != http.StatusOK || w.Body.String() != c.want):
			t.Errorf("%s: %d %q, want %q", c.path, w.Code, w.Body.String(), c.want)
		}
	}
}

// An episode is rated by its season, not by its series above it: a viewer held
// back from the series is not given the series' picture through an episode.
func TestACappedViewerIsNotGivenTheSeriesPictureThroughAnEpisode(t *testing.T) {
	st := storetest.Open(t)
	for _, it := range [][3]string{
		{"high", "series", ""}, {"high-1", "season", "high"}, {"high-e", "episode", "high-1"},
		{"low", "series", ""}, {"low-1", "season", "low"}, {"low-e", "episode", "low-1"},
	} {
		storetest.AddItem(t, st, it[0], it[1], it[0], it[2])
	}
	addPicture(t, st, "high", "poster")
	addPicture(t, st, "low", "poster")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET min_age = CASE id WHEN 'high' THEN 18 ELSE 6 END
		WHERE id IN ('high', 'low')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext)
		VALUES ('u', 'ratings.unrated_for_capped', 'show')`)
	h := router(t, st)
	capped := "?stream=" + streamToken("kid-1;max_rating=12", time.Now().Add(time.Hour))
	if w := get(h, "/api/artwork/low-e/poster"+capped); w.Code != http.StatusOK || w.Body.String() != "poster of low" {
		t.Errorf("of a series within the cap: %d %q, want its poster", w.Code, w.Body.String())
	}
	if w := get(h, "/api/artwork/high-e/poster"+capped); w.Code != http.StatusNotFound {
		t.Errorf("of a series above the cap: %d %q, want 404", w.Code, w.Body.String())
	}
}
