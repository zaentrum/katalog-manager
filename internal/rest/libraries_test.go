package rest

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// placedTitles is ratedTitles with a library for each: m12 in movies with
// everything of the series in shows, m16 in kids, the unrated film in a
// library of its own. An album, which no library holds, has artwork too.
func placedTitles(t *testing.T, st *store.Store) {
	t.Helper()
	ratedTitles(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES
		('kids', 'Kids', 'movies'), ('other', 'Other', 'movies')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items i SET library_id = l.lib
		FROM (VALUES ('m16', 'kids'), ('unrated', 'other')) AS l(id, lib) WHERE i.id = l.id`)
	storetest.AddItem(t, st, "al", "album", "al", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes)
		VALUES ('art-al', 'al', 'poster', 'image/jpeg', convert_to('poster of al', 'UTF8'))`)
}

// personOf is the claims of a signed-in person with the claims more.
func personOf(more map[string]any) map[string]any {
	c := map[string]any{"sub": "person-1", "azp": "zaentrum-web", "aud": "chino",
		"realm_access": map[string]any{"roles": []string{"zaentrum-user"}}}
	for k, v := range more {
		c[k] = v
	}
	return c
}

// A person limited to some libraries (a bearer's libraries, or the ones its
// stream token carries) is served the titles of these, an episode with its
// series, and answered as for a title there is not for every other; with a cap
// too a title has to be allowed by both; an empty list and a claim that is no
// list serve nothing. Everyone else is served everything.
func TestAPersonIsServedTheTitlesOfTheirLibraries(t *testing.T) {
	st := storetest.Open(t)
	placedTitles(t, st)
	h, iss := server(t, st, testConfig(t.TempDir()))
	exp := time.Now().Add(time.Hour)
	bearer := func(claims map[string]any) []string {
		return []string{"", "Authorization", "Bearer " + iss.Token(t, personOf(claims))}
	}
	stream := func(user string) []string { return []string{"?stream=" + streamToken(user, exp)} }

	titles := []string{"m12", "m16", "unrated", "s16", "e-of-s16", "e6"}
	all := strings.Join(titles, " ")
	for _, c := range []struct {
		name   string
		auth   []string
		served string
	}{
		{"movies", bearer(map[string]any{"libraries": []string{"movies"}}), "m12"},
		{"shows", bearer(map[string]any{"libraries": []string{"shows"}}), "s16 e-of-s16 e6"},
		{"movies and kids", bearer(map[string]any{"libraries": []string{"movies", "kids"}}), "m12 m16"},
		{"kids and shows at 12", bearer(map[string]any{"libraries": []string{"kids", "shows"}, "max_rating": 12}), "e6"},
		{"a library there is not", bearer(map[string]any{"libraries": []string{"gone"}}), ""},
		{"an empty list", bearer(map[string]any{"libraries": []string{}}), ""},
		{"a claim that is no list", bearer(map[string]any{"libraries": "movies"}), ""},
		{"a stream token of shows", stream("person-1;libraries=shows"), "s16 e-of-s16 e6"},
		{"a stream token of movies and kids at 12", stream("person-1;libraries=movies,kids;max_rating=12"), "m12"},
		{"a stream token of no library", stream("person-1;libraries="), ""},
		{"a bearer without a list", bearer(nil), all},
		{"an admin", []string{"", "Authorization", "Bearer " + iss.Admin(t)}, all},
		{"a stream token without a list", stream("person-1"), all},
	} {
		for _, id := range titles {
			for route, got := range servedOf(t, h, id, c.auth) {
				if !strings.HasSuffix(route, "/artwork/") && strings.HasPrefix(c.auth[0], "?stream=") {
					continue // a stream token reads artwork alone
				}
				want := "as missing"
				if strings.Contains(" "+c.served+" ", " "+id+" ") {
					want = "served"
				}
				if got != want {
					t.Errorf("%s, %s of %s: %s, want %s", c.name, route, id, got, want)
				}
			}
		}
	}

	// An item of no library is served to nobody who is limited.
	movies := bearer(map[string]any{"libraries": []string{"movies"}})
	if w := get(h, "/api/artwork/al/poster", movies[1:]...); w.Code != http.StatusNotFound {
		t.Errorf("an album's artwork: %d, want 404", w.Code)
	}
	// A title moved to another library is the other's from the next request.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 'm12'`)
	if got := servedOf(t, h, "m12", movies)["play"]; got != "as missing" {
		t.Errorf("a title that left the person's library: %s", got)
	}
	// An episode the catalog put into another library than its series needs
	// both.
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DISABLE TRIGGER USER`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'movies' WHERE id = 'e6'`)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items ENABLE TRIGGER USER`)
	for want, libraries := range map[string][]string{"as missing": {"movies"}, "served": {"movies", "shows"}} {
		if got := servedOf(t, h, "e6", bearer(map[string]any{"libraries": libraries}))["play"]; got != want {
			t.Errorf("an episode of movies whose series is of shows, limited to %v: %s, want %s", libraries, got, want)
		}
	}
}

// libraryRoutes are the routes a signed-in person may call, each with a title
// in whose place {id} is asked about, or why a person's libraries do not apply.
// Every other route is refused to them whatever their libraries.
var libraryRoutes = map[string]struct {
	seen, hidden, none string // of a library of the person, of another, of no title
	open               string
}{
	"GET /api/artwork/{itemId}/{kind}":        {seen: "/api/artwork/m12/poster", hidden: "/api/artwork/m16/poster", none: "/api/artwork/nothing/poster"},
	"GET /api/manage/artwork/{itemId}/{kind}": {seen: "/api/manage/artwork/m12/poster", hidden: "/api/manage/artwork/m16/poster", none: "/api/manage/artwork/nothing/poster"},
	"GET /api/play/{itemId}":                  {seen: "/api/play/m12", hidden: "/api/play/m16", none: "/api/play/nothing"},
	"GET /api/subtitles/items/{itemId}":       {seen: "/api/subtitles/items/m12", hidden: "/api/subtitles/items/m16", none: "/api/subtitles/items/nothing"},
	"GET /api/subtitles/{subId}":              {seen: "/api/subtitles/sub-m12", hidden: "/api/subtitles/sub-m16", none: "/api/subtitles/nothing"},

	// A collection's picture: two of its titles have to be the person's.
	"GET /api/artwork/collection/{collectionId}/{kind}": {seen: "/api/artwork/collection/ours/poster",
		hidden: "/api/artwork/collection/theirs/poster", none: "/api/artwork/collection/nothing/poster"},
	"GET /api/manage/artwork/collection/{collectionId}/{kind}": {seen: "/api/manage/artwork/collection/ours/poster",
		hidden: "/api/manage/artwork/collection/theirs/poster", none: "/api/manage/artwork/collection/nothing/poster"},

	"GET /api/artwork/person/{personId}/profile":        {open: "a person's portrait names no title; the rating cap leaves it as well"},
	"GET /api/manage/artwork/person/{personId}/profile": {open: "a person's portrait names no title; the rating cap leaves it as well"},
	"GET /api/library/subtitles/languages":              {open: "a setting of the instance, no title"},
}

// Every route a person may call is held to their libraries, or says why not,
// and every other route is refused to them: a route added without a place in
// libraryRoutes, or in routes as one a viewer may not call, fails here. A title
// of another library is answered as one there is not, byte for byte and header
// for header, and no answer about a title may be shared between callers.
func TestEveryRouteIsHeldToTheLibraries(t *testing.T) {
	st := storetest.Open(t)
	placedTitles(t, st)
	// Two collections: one with two films of the person's library, one with
	// one of them and one of another.
	storetest.AddItem(t, st, "m12b", "movie", "m12b", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'movies' WHERE id = 'm12b'`)
	for id, titles := range map[string][2]string{"ours": {"m12", "m12b"}, "theirs": {"m12", "m16"}} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ($1, $1)`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
			VALUES ($1, $2, 1), ($1, $3, 2)`, id, titles[0], titles[1])
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes)
			VALUES ($1, 'poster', 'image/jpeg', convert_to($2, 'UTF8'))`, id, "poster with "+titles[1])
	}
	h, iss := server(t, st, testConfig(t.TempDir()))
	limited := iss.Token(t, personOf(map[string]any{"libraries": []string{"movies"}}))

	r := chi.NewRouter()
	New(Deps{}).Register(r)
	who := map[string]route{}
	for _, rt := range routes {
		who[rt.method+" "+r.Find(chi.NewRouteContext(), rt.method, rt.path)] = rt
	}
	mounted := map[string]bool{}
	if err := chi.Walk(r, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		name := method + " " + pattern
		mounted[name] = true
		if _, decided := libraryRoutes[name]; decided {
			return nil
		}
		rt, ok := who[name]
		if !ok || rt.who == "viewer" {
			t.Errorf("%s has no line in libraryRoutes: hold it to its caller's libraries, or say why it need not be", name)
			return nil
		}
		if w := do(h, rt.method, rt.path, rt.body, limited); w.Code != http.StatusForbidden {
			t.Errorf("%s, limited to a library: %d, want 403", name, w.Code)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for name, d := range libraryRoutes {
		if !mounted[name] {
			t.Errorf("%s is in libraryRoutes and is not mounted", name)
		}
		if (d.open == "") == (d.seen == "") {
			t.Errorf("%s needs a proof or a reason, one of them", name)
		}
		if d.open != "" {
			continue
		}
		seen, hidden, none := do(h, http.MethodGet, d.seen, "", limited), do(h, http.MethodGet, d.hidden, "", limited),
			do(h, http.MethodGet, d.none, "", limited)
		if seen.Code != http.StatusOK || !strings.Contains(seen.Body.String(), "m12") {
			t.Errorf("%s of the person's library: %d %s", name, seen.Code, seen.Body)
		}
		if hidden.Code != none.Code || hidden.Body.String() != none.Body.String() || !reflect.DeepEqual(hidden.Header(), none.Header()) {
			t.Errorf("%s of another library: %d %q %v, want it as there is not: %d %q %v", name,
				hidden.Code, hidden.Body, hidden.Header(), none.Code, none.Body, none.Header())
		}
		if w := do(h, http.MethodGet, d.hidden, "", iss.Viewer(t)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "m16") {
			t.Errorf("%s without a limit: %d %s", name, w.Code, w.Body)
		}
		if cc := seen.Header().Get("Cache-Control"); strings.Contains(cc, "public") || seen.Header().Get("Vary") != "Authorization" {
			t.Errorf("%s: Cache-Control %q, Vary %q, want an answer of its caller's own", name, cc, seen.Header().Get("Vary"))
		}
	}
}

// On a catalog without migration 061 a person limited to some libraries is
// served nothing, one capped alone what the cap allows, and everyone else
// everything.
func TestACatalogWithoutLibrariesServesALimitedPersonNothing(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ratedTitles(t, st)
	h, iss := server(t, st, testConfig(t.TempDir()))
	for want, claims := range map[string]map[string]any{
		"as missing": {auth.LibrariesClaim: []string{"movies"}},
		"served":     {auth.MaxRatingClaim: 12},
	} {
		tok := []string{"", "Authorization", "Bearer " + iss.Token(t, personOf(claims))}
		if got := servedOf(t, h, "m12", tok)["play"]; got != want {
			t.Errorf("%v: %s, want %s", claims, got, want)
		}
	}
}
