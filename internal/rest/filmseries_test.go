package rest

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C13 of the specification: a picture of a collection the catalog made
// tells a capped or a limited viewer of no film they may not see: it is theirs
// once two of its films are.
func TestAPictureOfASeriesTellsNoOneOfAHiddenFilm_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	ratedTitles(t, st)
	h, iss := server(t, st, testConfig(t.TempDir()))
	for item, tmdb := range map[string]string{"m12": "12", "m16": "16"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ('t' || $2::text, $1, 'tmdb', $2), ('s' || $2::text, $1, 'tmdb-collection', '900')`, item, tmdb)
	}
	out, err := st.SettleFilmSeries(ctx, "900", &store.FilmSeriesDetails{Name: "The Set"})
	if err != nil || !out.Made {
		t.Fatal(out, err)
	}
	if err := st.SetCatalogsPicture(ctx, out.Collection, "poster", "image/jpeg", []byte("a poster"), "https://example.org/p.jpg"); err != nil {
		t.Fatal(err)
	}
	path := "/api/artwork/collection/" + out.Collection + "/poster"
	token := func(claims map[string]any) string {
		c := map[string]any{"sub": "u-1", "azp": "zaentrum-web", "aud": "chino",
			"realm_access": map[string]any{"roles": []string{"zaentrum-user"}}}
		for k, v := range claims {
			c[k] = v
		}
		return "Bearer " + iss.Token(t, c)
	}
	for _, c := range []struct {
		who    string
		claims map[string]any
		want   int
	}{
		{"a viewer", nil, http.StatusOK},
		{"one capped at 16", map[string]any{"max_rating": 16}, http.StatusOK},
		{"one capped at 12", map[string]any{"max_rating": 12}, http.StatusNotFound},
		{"one of the shows", map[string]any{"libraries": []string{"shows"}}, http.StatusNotFound},
	} {
		w := get(h, path, "Authorization", token(c.claims))
		if w.Code != c.want || w.Code != http.StatusOK && strings.Contains(w.Body.String(), "Set") {
			t.Errorf("%s: %d %s, want %d", c.who, w.Code, w.Body, c.want)
		}
	}
}
