package graph_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C48: the matches to check, as the console and zae ask for them. The
// films here are made up.

const kcChecks = `{ matchChecks(first: 10) { total nextCursor rows { item { id type title year }
	matchCheck { revision by at signs { kind file match } nameDiffers fileMinutes matchMinutes searchedYear } } } }`

func TestKC48TheMatchesToCheckAreAnswered(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 2000 WHERE id = 'm1'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('e1', 'm1', 'tmdb', '7')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, durationms)
		VALUES ('a1', 'm1', '/media/a', true, 7800000)`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET matchedat = '2026-01-02 03:04:05+00', matchminutes = 100,
		matchyear = 2000, searchname = 'Quorvex', searchyear = 1990, searched = true, namediffers = true WHERE item_id = 'm1'`)
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{}))

	resp := schema.Exec(graph.As(admin), kcChecks, "", nil)
	want := `{"matchChecks":{"total":1,"nextCursor":null,"rows":[{"item":{"id":"m1","type":"movie","title":"A Film","year":2000},` +
		`"matchCheck":{"revision":1,"by":"ENRICHMENT","at":"2026-01-02T03:04:05Z","signs":[` +
		`{"kind":"LENGTH","file":130,"match":100},{"kind":"YEAR","file":1990,"match":2000},{"kind":"NAME","file":null,"match":null}],` +
		`"nameDiffers":true,"fileMinutes":130,"matchMinutes":100,"searchedYear":1990}}]}}`
	if len(resp.Errors) > 0 || string(resp.Data) != want {
		t.Errorf("%s %v\nwant %s", resp.Data, resp.Errors, want)
	}
	// Item.matchCheck of a title, and none of one without a match.
	storetest.AddItem(t, st, "m2", "movie", "B Film", "")
	graph.WithItemView(t, st)
	resp = schema.Exec(graph.As(admin), `{ a: item(id: "m1") { matchCheck { revision nameDiffers } }
		b: item(id: "m2") { matchCheck { revision } } }`, "", nil)
	want = `{"a":{"matchCheck":{"revision":1,"nameDiffers":true}},"b":{"matchCheck":null}}`
	if len(resp.Errors) > 0 || string(resp.Data) != want {
		t.Errorf("%s %v\nwant %s", resp.Data, resp.Errors, want)
	}
	// The list is an admin's.
	for name, p := range map[string]context.Context{"a viewer": graph.As(graph.Viewer), "an addon": graph.As(graph.Addon)} {
		resp = schema.Exec(p, kcChecks, "", nil)
		if len(resp.Errors) == 0 || strings.Contains(string(resp.Data), "A Film") {
			t.Errorf("%s is answered: %s %v", name, resp.Data, resp.Errors)
		}
	}
	// A cursor of a release before counts nobody, and goes on (K.C52).
	of := base64.RawURLEncoding.EncodeToString([]byte(`{"l":"matchChecks","v":1,"n":3,"a":"2026-02-02T03:04:05Z","i":"m0"}`))
	resp = schema.Exec(graph.As(admin), `{ matchChecks(after: "`+of+`") { rows { item { id } matchCheck { viewers } } } }`, "", nil)
	if want := `{"matchChecks":{"rows":[{"item":{"id":"m1"},"matchCheck":{"viewers":0}}]}}`; len(resp.Errors) > 0 || string(resp.Data) != want {
		t.Errorf("a cursor of before: %s %v", resp.Data, resp.Errors)
	}
	// A cursor that is none is refused with its code.
	resp = schema.Exec(graph.As(admin), `{ matchChecks(after: "x") { total } }`, "", nil)
	if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "BAD_CURSOR" {
		b, _ := json.Marshal(resp.Errors)
		t.Errorf("a bad cursor: %s", b)
	}
}

// 20,000 titles, 700 with something against their match, 300 of which people say
// that they are the wrong one, as of 300 more: a page, how many there are in all
// counted, in under a fifth of a second. What is seen of each of its 50
// (MatchCheck.Seen) costs the same however many titles there are.
func TestKC48TheListOfMatchesToCheckIsAnsweredAtOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("a catalog of 20,000 titles")
	}
	st := storetest.Open(t)
	kcManyTitles(t, st, 20000)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET matchminutes = 100, matchyear = 2000,
		searched = true, searchyear = 2000`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET searchyear = 2005
		WHERE item_id IN (SELECT 't' || g FROM generate_series(1, 700) g)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_wrongcounts (item_id, count, seq, owner, revision)
		SELECT 't' || g, 1 + g % 5, 1, 't' || g, 1 FROM generate_series(401, 1000) g`)
	storetest.Exec(t, st, `ANALYZE`)
	ctx := context.Background()
	after := ""
	for page := range 3 {
		best := time.Hour
		var got store.MatchCheckPage
		for range 5 {
			began := time.Now()
			p, err := st.MatchChecks(ctx, 50, after)
			if err != nil {
				t.Fatal(err)
			}
			best, got = min(best, time.Since(began)), p
		}
		if got.Total != 1000 || len(got.Rows) != 50 || got.NextCursor == nil || got.Rows[0].Check.Viewers != 5 {
			t.Fatalf("page %d: %d rows of %d", page, len(got.Rows), got.Total)
		}
		after = *got.NextCursor
		t.Logf("page %d of 50 of 1,000 among 20,000 titles: %v", page+1, best)
		if best > 200*time.Millisecond {
			t.Errorf("page %d took %v", page+1, best)
		}
	}
}

// kcManyTitles adds n matched movies, each with a file of 100 minutes.
func kcManyTitles(t *testing.T, st *store.Store, n int) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 't' || g, 'movie', 'A Title ' || g, now(), now() FROM generate_series(1, $1::int) g`, n)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT 'e' || g, 't' || g, 'tmdb', g::text FROM generate_series(1, $1::int) g`, n)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, durationms)
		SELECT 'p' || g, 't' || g, '/media/' || g, true, 6000000 FROM generate_series(1, $1::int) g`, n)
}
