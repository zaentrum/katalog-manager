package rest

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12 of the specification: a collection's pictures, served as a
// title's are, and given to a person who may see two or more of its titles.

func TestACollectionsPictureGoesToWhoMaySeeTwoOfItsTitles_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ratedTitles(t, st)
	h, iss := server(t, st, testConfig(t.TempDir()))
	// Rated 12, 16 by an admin; unrated films and shows are hidden from a
	// capped viewer.
	collections := map[string][]string{
		"two-at-16": {"m12", "s16"},
		"three":     {"m12", "m16", "unrated"},
		"one":       {"m12"},
		"none":      {},
	}
	for id, titles := range collections {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ($1, $1)`, id)
		for i, item := range titles {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
				VALUES ($1, $2, $3)`, id, item, i+1)
		}
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes)
			VALUES ($1::varchar, 'poster', 'image/png', convert_to('poster of ' || $1::varchar, 'UTF8')),
				($1::varchar, 'backdrop', '', convert_to('backdrop of ' || $1::varchar, 'UTF8'))`, id)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('bare', 'bare')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
		VALUES ('bare', 'm12', 1), ('bare', 'm16', 2)`)

	exp := time.Now().Add(time.Hour)
	bearer := func(claims map[string]any) []string {
		c := map[string]any{"sub": "kid-1", "azp": "zaentrum-web", "aud": "chino",
			"realm_access": map[string]any{"roles": []string{"zaentrum-user"}}}
		for k, v := range claims {
			c[k] = v
		}
		return []string{"", "Authorization", "Bearer " + iss.Token(t, c)}
	}
	admin := func(claims map[string]any) []string {
		c := map[string]any{"realm_access": map[string]any{"roles": []string{"zaentrum-admin"}}}
		for k, v := range claims {
			c[k] = v
		}
		return bearer(c)
	}
	stream := func(user string) []string { return []string{"?stream=" + streamToken(user, exp)} }
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 'm16'`)

	for _, c := range []struct {
		name   string
		auth   []string
		served string
	}{
		{"an admin", admin(nil), "none one three two-at-16"},
		{"a viewer", bearer(nil), "three two-at-16"},
		{"a stream token", stream("user-1"), "three two-at-16"},
		{"a viewer capped at 12", bearer(map[string]any{"max_rating": 12}), ""},
		{"a viewer capped at 16", bearer(map[string]any{"max_rating": 16}), "three two-at-16"},
		{"a stream token capped at 12", stream("kid-1;max_rating=12"), ""},
		{"an admin capped at 12", admin(map[string]any{"max_rating": 12}), ""},
		{"a viewer of the films", bearer(map[string]any{"libraries": []string{"movies"}}), "three"},
		{"a viewer of the films and the shows", bearer(map[string]any{"libraries": []string{"movies", "shows"}}), "three two-at-16"},
		{"a viewer of one film's library", bearer(map[string]any{"libraries": []string{"kids"}}), ""},
		{"an admin of the films", admin(map[string]any{"libraries": []string{"movies"}}), "three"},
	} {
		var served []string
		for _, id := range []string{"bare", "gone", "none", "one", "three", "two-at-16"} {
			got := map[string]bool{}
			for _, base := range []string{"/api/artwork/collection/", "/api/manage/artwork/collection/"} {
				for _, kind := range []string{"poster", "backdrop"} {
					w := get(h, base+id+"/"+kind+c.auth[0], c.auth[1:]...)
					switch {
					case w.Code == http.StatusOK && w.Body.String() == kind+" of "+id:
						got["served"] = true
						wantType := map[string]string{"poster": "image/png", "backdrop": "image/jpeg"}[kind]
						if ct, cc, vary := w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"),
							w.Header().Get("Vary"); ct != wantType || cc != artworkCaching || !strings.Contains(vary, "Authorization") {
							t.Errorf("%s of %s: %q %q %q", kind, id, ct, cc, vary)
						}
					case w.Code == http.StatusNotFound && w.Body.String() == "404 page not found\n":
						got["missing"] = true
					default:
						t.Errorf("%s: %s%s/%s: %d %s", c.name, base, id, kind, w.Code, w.Body)
					}
				}
			}
			if len(got) != 1 {
				t.Errorf("%s: %s is served in part", c.name, id)
			}
			if got["served"] {
				served = append(served, id)
			}
		}
		if s := strings.Join(served, " "); s != c.served {
			t.Errorf("%s is served %q, want %q", c.name, s, c.served)
		}
	}

	for _, path := range []string{"/api/artwork/collection/three/logo", "/api/manage/artwork/collection/three/profile"} {
		if w := get(h, path+admin(nil)[0], admin(nil)[1:]...); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := get(h, "/api/artwork/collection/three/poster"); w.Code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", w.Code)
	}
}

func TestACollectionsPictureOnACatalogWithoutCollections_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	if w := get(h, "/api/manage/artwork/collection/x/poster", "Authorization", "Bearer "+iss.Admin(t)); w.Code != http.StatusNotFound {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
