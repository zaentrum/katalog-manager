package rest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// namedItem is a title of a catalog of the identity tests, with its numbers
// and its ids.
func namedItem(t *testing.T, st *store.Store, id, typ, parent string, season, episode any, ids map[string]string) {
	t.Helper()
	storetest.AddItem(t, st, id, typ, "A Title "+id, parent)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = $2, episodenumber = $3 WHERE id = $1`,
		id, season, episode)
	for source, ext := range ids {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3)`, id, source, ext)
	}
}

// namedIn is what the seam's answer of the item's subtitles says of which
// title it is: the item it names, and of the identity's fields each it has,
// as "name=JSON", in the events' order.
func namedIn(t *testing.T, h http.Handler, item, token string) string {
	t.Helper()
	w := do(h, http.MethodGet, "/api/library/items/"+item+"/subtitles", "", token)
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusOK {
		t.Fatalf("the subtitles of %s: %d %s %v", item, w.Code, w.Body, err)
	}
	out := []string{strings.Trim(string(answer["itemId"]), `"`)}
	for _, name := range []string{"externalIds", "seriesExternalIds", "seasonNumber", "episodeNumber"} {
		if v, ok := answer[name]; ok {
			out = append(out, name+"="+string(v))
		}
	}
	return strings.Join(out, " ")
}

// The answer about a title's subtitles names the ids of the item it names, as
// an item event does: a movie's own, and of an episode, under a season or
// directly under its series, its series' and its numbers too. What the catalog
// knows nothing of is left out.
func TestTheSubtitlesAnswerNamesTheTitlesIds(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	addon := iss.Addon(t)

	// A movie holds numbers and a parent's ids nowhere: only an episode names them.
	namedItem(t, st, "film", "movie", "", 1, 2, map[string]string{"tmdb": "11", "imdb": "tt0000011"})
	namedItem(t, st, "bare", "movie", "", nil, nil, nil)
	namedItem(t, st, "show", "series", "", nil, nil, map[string]string{"tmdb": "20", "tvdb": "21"})
	namedItem(t, st, "season", "season", "show", 2, nil, map[string]string{"tmdb": "30"})
	namedItem(t, st, "seasoned", "episode", "season", 2, 3, map[string]string{"tmdb-episode": "40"})
	namedItem(t, st, "direct", "episode", "show", 0, 4, nil)
	namedItem(t, st, "unknown", "series", "", nil, nil, nil)
	namedItem(t, st, "loose", "episode", "unknown", nil, nil, nil)
	// an episode another one's file covers: the seam answers for that one
	namedItem(t, st, "covered", "episode", "season", 2, 5, map[string]string{"tmdb-episode": "50"})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'seasoned' WHERE id = 'covered'`)

	const seasoned = `seasoned externalIds={"tmdb-episode":"40"} seriesExternalIds={"tmdb":"20","tvdb":"21"} seasonNumber=2 episodeNumber=3`
	for _, c := range []struct{ item, want string }{
		{"film", `film externalIds={"imdb":"tt0000011","tmdb":"11"}`},
		{"bare", `bare`},
		{"seasoned", seasoned},
		{"direct", `direct seriesExternalIds={"tmdb":"20","tvdb":"21"} seasonNumber=0 episodeNumber=4`},
		{"loose", `loose`},
		{"covered", seasoned},
	} {
		if got := namedIn(t, h, c.item, addon); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.item, got, c.want)
		}
	}
}

// The ids are read when the question is asked: a title matched to another film
// between two questions is answered with the new ones at the second.
func TestTheSubtitlesAnswerNamesTheIdsOfTheNewMatch(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	addon := iss.Addon(t)
	namedItem(t, st, "film", "movie", "", nil, nil, map[string]string{"tmdb": "11"})

	if got, want := namedIn(t, h, "film", addon), `film externalIds={"tmdb":"11"}`; got != want {
		t.Errorf("before: %s, want %s", got, want)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '12' WHERE item_id = 'film'`)
	if got, want := namedIn(t, h, "film", addon), `film externalIds={"tmdb":"12"}`; got != want {
		t.Errorf("after: %s, want %s", got, want)
	}
}

// Ids that cannot be read fail the question: an answer without them would say
// the catalog knows none.
func TestTheSubtitlesAnswerFailsWhereTheIdsCannotBeRead(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	addon := iss.Addon(t)
	namedItem(t, st, "film", "movie", "", nil, nil, map[string]string{"tmdb": "11"})
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemexternalids RENAME TO externalids_away`)

	w := do(h, http.MethodGet, "/api/library/items/film/subtitles", "", addon)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "the title's ids could not be read: ") {
		t.Errorf("%d %s, want 500 saying the ids could not be read", w.Code, w.Body)
	}
}
