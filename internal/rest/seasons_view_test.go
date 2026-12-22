package rest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The analyzer's view of an episode names its series and the series' TMDB id,
// under the series or under a season of it; a movie, an episode without a
// series and one under a season of no series name none.
func TestTheAnalyzersViewNamesAnEpisodesSeries(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "lost", "season", "Season 3", "")
	storetest.AddItem(t, st, "direct", "episode", "Under its series", "s1")
	storetest.AddItem(t, st, "seasonal", "episode", "Under a season", "n1")
	storetest.AddItem(t, st, "orphan", "episode", "Under no series", "lost")
	storetest.AddItem(t, st, "alone", "episode", "Without a parent", "")
	storetest.AddItem(t, st, "film", "movie", "A Film", "")
	// The season's own id must not pass for the series'.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES
		('x1', 's1', 'tmdb', '30'), ('x2', 'n1', 'tmdb', '31'), ('x3', 'film', 'tmdb', '10')`)
	all := []string{"direct", "seasonal", "orphan", "alone", "film"}
	for _, id := range all {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1::varchar, $1::varchar, '/media/' || $1::varchar || '.mkv', true)`, id)
	}

	h, iss := server(t, st, testConfig(t.TempDir()))
	for _, id := range all {
		w := do(h, http.MethodGet, "/api/analyze/items/"+id, "", iss.Service(t, "zaentrum-manager"))
		var body map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body.String())
		}
		var title, tmdbID, movie any
		switch id {
		case "direct", "seasonal":
			title, tmdbID = "A Series", "30"
		case "film":
			movie = "10"
		}
		if body["seriesTitle"] != title || body["seriesTmdbId"] != tmdbID || body["movieTmdbId"] != movie {
			t.Errorf("%s: series %v %v, movie %v; want %v %v, %v", id,
				body["seriesTitle"], body["seriesTmdbId"], body["movieTmdbId"], title, tmdbID, movie)
		}
	}
}
