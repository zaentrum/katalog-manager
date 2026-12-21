package retry

import (
	"context"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A failed step says the year of its title: a movie's release year, and for a
// series, a season or an episode the first air year of the series, whichever
// form the tree has, never the episode's own; none where none is known.
func TestAFailedStepSaysItsTitlesYear(t *testing.T) {
	st := storetest.Open(t)
	add := func(id, typ, title, parent string, year any) {
		t.Helper()
		storetest.AddItem(t, st, id, typ, title, parent)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = $2 WHERE id = $1`, id, year)
		put(t, st, id, "transcode", "failed", "")
	}
	add("m1", "movie", "A Film", "", 1950)
	add("m2", "movie", "A Film", "", 2004)
	add("m3", "movie", "An Undated Film", "", nil)
	add("s1", "series", "A Series", "", 1999)
	add("e1", "episode", "Under its series", "s1", 2001)
	add("n1", "season", "Season 2", "s1", 2002)
	add("e2", "episode", "Under its season", "n1", 2003)
	add("s2", "series", "An Undated Series", "", nil)
	add("e3", "episode", "Of an undated series", "s2", 2005)
	add("e4", "episode", "Of no series", "", 2006)

	cfg := config.Config{AdminRole: "admin", RolesClaim: auth.DefaultRolesClaim}
	schema := graph.MustSchema(graph.NewResolver(st, cfg, graph.Services{Pipeline: newService(t, st, &bus{})}))
	ctx := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "u",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"admin"}}}})
	resp := schema.Exec(ctx, `{ processingOverview(limit: 20) { failed { itemId year } } }`, "", nil)
	if len(resp.Errors) > 0 {
		t.Fatal(resp.Errors)
	}
	got := string(resp.Data)
	for _, want := range []string{
		`{"itemId":"m1","year":1950}`,
		`{"itemId":"m2","year":2004}`,
		`{"itemId":"m3","year":null}`,
		`{"itemId":"s1","year":1999}`,
		`{"itemId":"e1","year":1999}`,
		`{"itemId":"n1","year":1999}`,
		`{"itemId":"e2","year":1999}`,
		`{"itemId":"s2","year":null}`,
		`{"itemId":"e3","year":null}`,
		`{"itemId":"e4","year":null}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
}
