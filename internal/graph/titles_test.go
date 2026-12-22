package graph

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// titles answers a page of items with their library, match and when they were
// first listed, the count of all and the cursor of the next page; each of its
// arguments reaches the list, and a cursor it can't take is an error with its
// sentence.
func TestTitles(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, year, createdat, modifiedat,
		parent_id) VALUES
		('m1', 'movie', 'The Harbour', 'Harbour, The', 1999, '2026-01-01', now(), NULL),
		('m2', 'movie', 'Kite', NULL, 2001, '2026-01-02', now(), NULL),
		('s1', 'series', 'Lantern', NULL, 1999, '2026-01-03', now(), NULL),
		('sn', 'season', 'Season 1', NULL, NULL, '2026-01-04', now(), 's1'),
		('e1', 'episode', 'Meadow', NULL, NULL, '2026-01-05', now(), 'sn')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', 's1', 'tmdb', '1')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
		VALUES ('o1', 'm2', 'a.mkv', 7, 'present')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g1', 'Animation')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id) VALUES ('ig1', 'm1', 'g1')`)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))

	type row struct {
		ID, CreatedAt string
		Match         *string
		InLibrary     *struct{ ID, Name string }
		OriginalBytes *float64
	}
	type answer struct {
		Titles struct {
			Rows       []row
			Total      int
			NextCursor *string
		}
	}
	const query = `query($search: String, $type: String, $genre: String, $year: Int, $hasOriginal: Boolean, $library: ID,
		$match: TitleMatch, $sort: TitleSort, $descending: Boolean, $first: Int, $after: String) {
		titles(search: $search, type: $type, genre: $genre, year: $year, hasOriginal: $hasOriginal, library: $library,
			match: $match, sort: $sort, descending: $descending, first: $first, after: $after) {
			rows { id createdAt match inLibrary { id name } originalBytes } total nextCursor } }`
	ask := func(vars map[string]any) (answer, []string) {
		t.Helper()
		res := schema.Exec(as(admin), query, "", vars)
		var errs []string
		for _, e := range res.Errors {
			errs = append(errs, e.Message)
		}
		var a answer
		if len(errs) == 0 {
			if err := json.Unmarshal(res.Data, &a); err != nil {
				t.Fatal(err)
			}
		}
		return a, errs
	}
	ids := func(vars map[string]any) string {
		t.Helper()
		a, errs := ask(vars)
		if errs != nil {
			t.Fatalf("%v: %v", vars, errs)
		}
		var out []string
		for _, r := range a.Titles.Rows {
			out = append(out, r.ID)
		}
		return strings.Join(out, " ")
	}

	all, errs := ask(map[string]any{})
	if errs != nil || all.Titles.Total != 5 || all.Titles.NextCursor != nil || len(all.Titles.Rows) != 5 {
		t.Fatalf("every title: %+v %v", all, errs)
	}
	var got []string
	for _, r := range all.Titles.Rows {
		match, in := "none", "none"
		if r.Match != nil {
			match = *r.Match
		}
		if r.InLibrary != nil {
			in = r.InLibrary.ID
		}
		got = append(got, r.ID+" "+match+" "+in+" "+r.CreatedAt)
	}
	want := []string{
		"e1 MATCHED shows 2026-01-05T00:00:00Z", "sn none shows 2026-01-04T00:00:00Z",
		"s1 MATCHED shows 2026-01-03T00:00:00Z", "m2 NOT_MATCHED movies 2026-01-02T00:00:00Z",
		"m1 NOT_MATCHED movies 2026-01-01T00:00:00Z",
	}
	if strings.Join(got, "; ") != strings.Join(want, "; ") {
		t.Errorf("the rows:\n%v\nwant\n%v", got, want)
	}

	for name, c := range map[string]struct {
		vars map[string]any
		want string
	}{
		"search":      {map[string]any{"search": "harbour, the"}, "m1"},
		"type":        {map[string]any{"type": "series"}, "s1"},
		"genre":       {map[string]any{"genre": "Animation"}, "m1"},
		"year":        {map[string]any{"year": 1999}, "s1 m1"},
		"hasOriginal": {map[string]any{"hasOriginal": true}, "m2"},
		"library":     {map[string]any{"library": "movies"}, "m2 m1"},
		"match":       {map[string]any{"match": "MATCHED"}, "e1 s1"},
		"sort":        {map[string]any{"sort": "TITLE"}, "m1 m2 s1 e1 sn"},
		"descending":  {map[string]any{"sort": "TITLE", "descending": true}, "sn e1 s1 m2 m1"},
		"first":       {map[string]any{"first": 2}, "e1 sn"},
	} {
		if got := ids(c.vars); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	first, _ := ask(map[string]any{"first": 2})
	if first.Titles.NextCursor == nil || first.Titles.Total != 5 {
		t.Fatalf("a first page: %+v", first)
	}
	if got := ids(map[string]any{"first": 2, "after": *first.Titles.NextCursor}); got != "s1 m2" {
		t.Errorf("the page after it: %q", got)
	}
	for vars, says := range map[string]string{"nonsense": "after is no cursor of the list of titles",
		*first.Titles.NextCursor: "after is a cursor of other filters or another order"} {
		_, errs := ask(map[string]any{"after": vars, "sort": "YEAR"})
		if len(errs) != 1 || !strings.Contains(errs[0], says) {
			t.Errorf("after %q: %v, want %q", vars, errs, says)
		}
	}
	// A cursor it does not take has a code; a filter it does not take has none.
	res := schema.Exec(as(admin), query, "", map[string]any{"after": "nonsense"})
	if len(res.Errors) != 1 || res.Errors[0].Extensions["code"] != "BAD_CURSOR" {
		t.Errorf("the code of a cursor it can't take: %v", res.Errors)
	}
	res = schema.Exec(as(admin), query, "", map[string]any{"library": "a\u0000b"})
	if len(res.Errors) != 1 || res.Errors[0].Extensions != nil {
		t.Errorf("a filter it can't take: %v", res.Errors)
	}
}
