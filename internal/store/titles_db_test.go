package store_test

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// zone is far from UTC, and by 45 minutes off a whole hour: no time of the
// list may depend on it.
const zone = "Pacific/Chatham"

func openTitles(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenInTimeZone(t, zone)
}

// aTitle is a title of a test: what each order reads of it, "" and 0 for none.
type aTitle struct {
	id, typ, title, sortTitle, parent string
	year                              int
	added                             string // createdat, "" for none
	original, packaged                int64  // bytes, 0 for none
}

func addTitles(t *testing.T, st *store.Store, titles ...aTitle) {
	t.Helper()
	for _, a := range titles {
		typ := a.typ
		if typ == "" {
			typ = "movie"
		}
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, year, createdat, modifiedat,
			parent_id) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, 0), NULLIF($6, '')::timestamp, now(), NULLIF($7, ''))`,
			a.id, typ, a.title, a.sortTitle, a.year, a.added, a.parent)
		if a.original > 0 {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
				VALUES ('s-' || $1::varchar, $1, 'a.mkv', $2, 'present')`, a.id, a.original)
		}
		if a.packaged > 0 {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, sizebytes,
				isprimary, kind) VALUES ('p-' || $1::varchar, $1, '/p/' || $1::varchar, 'hvc1.2.4', $2, false, 'packaged')`,
				a.id, a.packaged)
		}
	}
}

// pageIDs are the ids of a page.
func pageIDs(p store.TitlePage) []string {
	ids := []string{}
	for _, r := range p.Rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func page(t *testing.T, st *store.Store, f store.TitleFilter, o store.TitleOrder, first int32, after string) store.TitlePage {
	t.Helper()
	p, err := st.Titles(context.Background(), f, o, first, after)
	if err != nil {
		t.Fatalf("titles %+v %+v after %q: %v", f, o, after, err)
	}
	return p
}

// walk reads every page of first rows and answers the ids in turn.
func walk(t *testing.T, st *store.Store, f store.TitleFilter, o store.TitleOrder, first int32) []string {
	t.Helper()
	ids, after := []string{}, ""
	for n := 0; ; n++ {
		p := page(t, st, f, o, first, after)
		ids = append(ids, pageIDs(p)...)
		if p.NextCursor == nil {
			return ids
		}
		if len(p.Rows) != int(first) || n > 100 {
			t.Fatalf("%+v by %d: a page of %d with a cursor, after %v", o, first, len(p.Rows), ids)
		}
		after = *p.NextCursor
	}
}

func boolPtr(b bool) *bool { return &b }

// The five orders, each both ways: a title without the value comes last
// either way, titles that tie keep the order they were added in (not that of
// their ids), and pages of any size read the same list.
func TestTitlesInFiveOrders(t *testing.T) {
	st := openTitles(t)
	const jan, feb, mar = "2026-01-01 10:00:00", "2026-02-01 10:00:00.000001", "2026-03-01 10:00:00"
	addTitles(t, st,
		// The ids run against the times, so that a tie held by the id shows.
		aTitle{id: "j", title: "Zulu", year: 2001, added: jan, original: 5, packaged: 2},
		aTitle{id: "i", title: "apple", year: 2001, added: feb, original: 9},
		aTitle{id: "h", title: "Über alles", year: 1999, added: mar, packaged: 7},
		aTitle{id: "g", title: "Undone", added: feb, original: 5, packaged: 2},
		aTitle{id: "f", title: "The Echo", sortTitle: "Echo, The", year: 2010, added: jan},
		aTitle{id: "e", title: "Éclair", year: 1999, added: "", original: 1, packaged: 9},
		aTitle{id: "d", title: "Echo", typ: "series", added: mar},
		aTitle{id: "c", title: "apple", year: 2020, added: jan, original: 5},
	)
	// The order by title: apple (c before i, added first), Echo, "Echo, The",
	// Éclair, Über alles, Undone, Zulu; byte by byte, Z would come before a
	// and É and Ü after it.
	for _, c := range []struct {
		sort string
		desc *bool
		want string
	}{
		{"", nil, "d h g i c f j e"},
		{store.TitlesByAdded, boolPtr(true), "d h g i c f j e"},
		{store.TitlesByAdded, boolPtr(false), "c f j g i d h e"},
		{store.TitlesByTitle, nil, "c i d f e h g j"},
		{store.TitlesByTitle, boolPtr(false), "c i d f e h g j"},
		{store.TitlesByTitle, boolPtr(true), "j g h e f d c i"},
		{store.TitlesByYear, nil, "c f j i h e g d"},
		{store.TitlesByYear, boolPtr(false), "h e j i f c g d"},
		{store.TitlesByOriginalSize, nil, "i c j g e f d h"},
		{store.TitlesByOriginalSize, boolPtr(false), "e c j g i f d h"},
		{store.TitlesByPackageSize, nil, "e h j g c f i d"},
		{store.TitlesByPackageSize, boolPtr(false), "j g h e c f i d"},
	} {
		o := store.TitleOrder{Sort: c.sort, Descending: c.desc}
		want := strings.Fields(c.want)
		for _, first := range []int32{1, 2, 3, 200} {
			if got := walk(t, st, store.TitleFilter{}, o, first); !slices.Equal(got, want) {
				t.Errorf("%q descending %v by %d: %v, want %v", c.sort, wayOf(c.desc), first, got, want)
			}
		}
	}
}

// wayOf says a direction as a failure prints it.
func wayOf(b *bool) any {
	if b == nil {
		return "left out"
	}
	return *b
}

// A page after a cursor goes on where the last one ended, whatever was added,
// changed or removed meanwhile, the title the cursor stands on too.
func TestTitlesCursorStaysWhereTheListChanged(t *testing.T) {
	st := openTitles(t)
	addTitles(t, st,
		aTitle{id: "b", title: "Bravo", added: "2026-01-02 00:00:00"},
		aTitle{id: "d", title: "Delta", added: "2026-01-04 00:00:00"},
		aTitle{id: "f", title: "Foxtrot", added: "2026-01-06 00:00:00"},
		aTitle{id: "h", title: "Hotel", added: "2026-01-08 00:00:00"},
	)
	for _, o := range []store.TitleOrder{{Sort: store.TitlesByTitle}, {Sort: store.TitlesByAdded, Descending: boolPtr(false)}} {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id IN ('a', 'e')`)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Delta' WHERE id = 'd'`)
		if len(page(t, st, store.TitleFilter{}, o, 200, "").Rows) == 3 {
			addTitles(t, st, aTitle{id: "d", title: "Delta", added: "2026-01-04 00:00:00"})
		}
		first := page(t, st, store.TitleFilter{}, o, 2, "")
		if got := pageIDs(first); !slices.Equal(got, []string{"b", "d"}) || first.NextCursor == nil || first.Total != 4 {
			t.Fatalf("%q, the first page: %v of %d", o.Sort, got, first.Total)
		}
		// One before the cursor, one after it; the cursor's title is renamed.
		addTitles(t, st,
			aTitle{id: "a", title: "Alfa", added: "2026-01-01 00:00:00"},
			aTitle{id: "e", title: "Echo", added: "2026-01-05 00:00:00"})
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Charlie' WHERE id = 'd'`)
		rest := page(t, st, store.TitleFilter{}, o, 200, *first.NextCursor)
		if got := pageIDs(rest); !slices.Equal(got, []string{"e", "f", "h"}) || rest.NextCursor != nil || rest.Total != 6 {
			t.Errorf("%q, after the list changed: %v of %d", o.Sort, got, rest.Total)
		}
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'd'`)
		if got := pageIDs(page(t, st, store.TitleFilter{}, o, 200, *first.NextCursor)); !slices.Equal(got, []string{"e", "f", "h"}) {
			t.Errorf("%q, after the cursor's title was removed: %v", o.Sort, got)
		}
	}
}

// A page is 1 to 200 rows, 50 where none or another number is asked, and the
// count is of all that match, on the last page too.
func TestTitlesPageSizeAndCount(t *testing.T) {
	st := openTitles(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'i' || n, 'movie', 'Film ' || n, now(), now() FROM generate_series(1, 230) n`)
	for first, want := range map[int32]int{0: 50, -1: 50, 1: 1, 51: 51, 200: 200, 201: 50} {
		p := page(t, st, store.TitleFilter{}, store.TitleOrder{}, first, "")
		if len(p.Rows) != want || p.Total != 230 || p.NextCursor == nil {
			t.Errorf("first %d: %d rows of %d, want %d", first, len(p.Rows), p.Total, want)
		}
	}
	last := page(t, st, store.TitleFilter{Search: "Film 23"}, store.TitleOrder{}, 1, "")
	if last.Total != 2 || len(last.Rows) != 1 { // Film 23 and Film 230
		t.Errorf("the count of a search: %d rows of %d", len(last.Rows), last.Total)
	}
	after := page(t, st, store.TitleFilter{Search: "Film 23"}, store.TitleOrder{}, 1, *last.NextCursor)
	if after.Total != 2 || after.NextCursor != nil {
		t.Errorf("the last page: %d of %d, cursor %v", len(after.Rows), after.Total, after.NextCursor)
	}
}

// A search is held by the title or the sort title, whatever the case, letters
// outside ASCII too, and takes every character as it is: none is a wildcard
// and none reaches the query as more than itself.
func TestTitlesSearch(t *testing.T) {
	st := openTitles(t)
	addTitles(t, st,
		aTitle{id: "a", title: "100% Wolf"},
		aTitle{id: "b", title: "snake_case"},
		aTitle{id: "c", title: `Back\Slash`},
		aTitle{id: "d", title: "It's 1000 times; DROP TABLE"},
		aTitle{id: "e", title: "ÄRGER in Zürich"},
		aTitle{id: "f", title: "The Harbour", sortTitle: "Harbour, The"},
		aTitle{id: "g", title: "ΟΔΟΣ"},
		aTitle{id: "h", title: "ΟΔΟΣΤΡΩΜΑ"},
	)
	for search, want := range map[string]string{
		// A capital sigma is another letter lowercase at the end of a word than
		// inside it: both are one to a search.
		"οδοσ": "g h", "οδος": "g h", "ΟΔΟΣ": "g h", "ΟΔΟΣΤ": "h",
		"%": "a", "100%": "a", "_": "b", "e_c": "b", `\`: "c", `k\s`: "c", "'": "d", "; drop": "d", "'; --": "",
		"ärger": "e", "zÜrich": "e", "harbour, the": "f", "THE HARBOUR": "f", "  harbour  ": "f", "e%e": "", "snake case": "",
		"100": "a d",
	} {
		p := page(t, st, store.TitleFilter{Search: search}, store.TitleOrder{Sort: store.TitlesByTitle}, 200, "")
		got := pageIDs(p)
		slices.Sort(got)
		if !slices.Equal(got, strings.Fields(want)) || p.Total != int32(len(got)) {
			t.Errorf("search %q: %v of %d, want %q", search, got, p.Total, want)
		}
	}
}

// titlesToFilter is a catalog with something for each filter.
func titlesToFilter(t *testing.T, st *store.Store) {
	t.Helper()
	const at = "2026-01-01 00:00:00"
	addTitles(t, st,
		aTitle{id: "m1", title: "Matched Film", year: 2000, added: at, original: 4, packaged: 3},
		aTitle{id: "m2", title: "=Unmatched Film", year: 2001, added: at},
		aTitle{id: "s1", typ: "series", title: "Matched Show", added: at},
		aTitle{id: "sn", typ: "season", title: "Season 1", parent: "s1", added: at},
		aTitle{id: "e1", typ: "episode", title: "Under a season", parent: "sn", added: at, original: 6, packaged: 1},
		aTitle{id: "e2", typ: "episode", title: "Under the show", parent: "s1", added: at},
		aTitle{id: "s2", typ: "series", title: "Unmatched Show", added: at},
		aTitle{id: "e3", typ: "episode", title: "Its episode", parent: "s2", added: at, original: 2, packaged: 8},
		aTitle{id: "e4", typ: "episode", title: "Of no show", added: at},
		aTitle{id: "al", typ: "album", title: "An Album", added: at},
		aTitle{id: "tr", typ: "track", title: "A Track", parent: "al", added: at},
	)
	// The episode has the id of its own in the metadata service, which says
	// nothing of its series; an id of another service matches nothing.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES
		('x1', 'm1', 'tmdb', '1'), ('x2', 's1', 'tmdb', '2'), ('x3', 'e3', 'tmdb', '3'), ('x4', 'm2', 'imdb', '4')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g1', 'Animation'), ('g2', 'Drama')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		VALUES ('ig1', 'm1', 'g1'), ('ig2', 's1', 'g2'), ('ig3', 's1', 'g1')`)
}

func TestTitlesFilters(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	year := int32(2001)
	for name, c := range map[string]struct {
		f    store.TitleFilter
		want string
	}{
		"all":                  {store.TitleFilter{}, "al e1 e2 e3 e4 m1 m2 s1 s2 sn tr"},
		"type":                 {store.TitleFilter{Type: "series"}, "s1 s2"},
		"genre":                {store.TitleFilter{Genre: "Animation"}, "m1 s1"},
		"year":                 {store.TitleFilter{Year: &year}, "m2"},
		"an original":          {store.TitleFilter{HasOriginal: boolPtr(true)}, "e1 e3 m1"},
		"no original":          {store.TitleFilter{HasOriginal: boolPtr(false)}, "e2 e4 m2 tr"},
		"the movies' library":  {store.TitleFilter{Library: "movies"}, "m1 m2"},
		"the shows' library":   {store.TitleFilter{Library: "shows"}, "e1 e2 e3 e4 s1 s2 sn"},
		"a library of none":    {store.TitleFilter{Library: "nowhere"}, ""},
		"matched":              {store.TitleFilter{Match: store.MatchMatched}, "e1 e2 m1 s1"},
		"not matched":          {store.TitleFilter{Match: store.MatchNotMatched}, "e3 m2 s2"},
		"by hand, none yet":    {store.TitleFilter{Match: store.MatchByHand}, ""},
		"matched episodes":     {store.TitleFilter{Match: store.MatchMatched, Type: "episode"}, "e1 e2"},
		"matched, a search":    {store.TitleFilter{Match: store.MatchMatched, Search: "show"}, "e2 s1"},
		"of a genre, of shows": {store.TitleFilter{Genre: "Animation", Library: "shows"}, "s1"},
	} {
		// The count and the pages of a filter, and every title of the CSV's
		// read, are one.
		want := strings.Fields(c.want)
		p := page(t, st, c.f, store.TitleOrder{}, 200, "")
		got := pageIDs(p)
		slices.Sort(got)
		if !slices.Equal(got, want) || p.Total != int32(len(want)) {
			t.Errorf("%s: %v of %d, want %v", name, got, p.Total, want)
		}
		paged := walk(t, st, c.f, store.TitleOrder{Sort: store.TitlesByTitle}, 2)
		every := []string{}
		for _, r := range records(t, st, c.f, store.TitleOrder{Sort: store.TitlesByTitle}) {
			every = append(every, r.ID)
		}
		if !slices.Equal(paged, every) || len(every) != len(want) {
			t.Errorf("%s: pages %v, every title %v", name, paged, every)
		}
	}
}

// statusView makes the view the platform's chart makes of a title's steps, as
// far as a title's status goes.
func statusView(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT i.id AS item_id,
		CASE WHEN count(s.id) = 0 THEN 'pending' WHEN bool_or(s.status = 'failed') THEN 'failed' ELSE 'complete'
		END::varchar AS overallstatus
		FROM com_nalet_katalog_items i LEFT JOIN com_nalet_katalog_itemprocessingsteps s ON s.item_id = i.id GROUP BY i.id`)
}

// records are every title of a filter, as the CSV reads them.
func records(t *testing.T, st *store.Store, f store.TitleFilter, o store.TitleOrder) []store.TitleRecord {
	t.Helper()
	if storetest.Count(t, st, `SELECT count(*) FROM pg_views WHERE schemaname = current_schema()
		AND viewname = 'katalogservice_itemoverallstatus'`) == 0 {
		statusView(t, st)
	}
	var out []store.TitleRecord
	started := 0
	err := st.EachTitle(context.Background(), f, o, func() { started++ }, func(r store.TitleRecord) error {
		if started != 1 {
			t.Fatalf("a row before the start, or a start twice: %d", started)
		}
		out = append(out, r)
		return nil
	})
	if err != nil || started != 1 {
		t.Fatalf("every title of %+v: %v, started %d times", f, err, started)
	}
	return out
}

// Every title as the CSV reads it has the facts the list's items have, each
// read on its own: its library, match, sizes, whether it has an original and
// is packaged, and its status.
func TestEveryTitleHasTheFactsOfItsItem(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	// s1's two episodes are both packaged, so the series is; e2 covers none.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, isprimary, kind)
		VALUES ('p-e2', 'e2', '/p/e2', 'hev1.1', false, 'packaged')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'e1' WHERE id = 'e2'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES ('st1', 'm1', 'package', 'failed'), ('st2', 'e1', 'package', 'done')`)
	ctx := context.Background()
	all := records(t, st, store.TitleFilter{}, store.TitleOrder{})
	ids := []string{}
	for _, r := range all {
		ids = append(ids, r.ID)
	}
	if len(all) != 11 {
		t.Fatalf("every title: %v", ids)
	}
	sizes, err := st.SizesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := st.MatchesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	libraries, err := st.LibrariesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	same := func(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	packaged := []string{}
	for _, r := range all {
		z := sizes[r.ID]
		if !same(r.OriginalBytes, z.OriginalBytes) || !same(r.PackageBytes, z.PackageBytes) ||
			(r.HasOriginal == nil) != (z.HasOriginal == nil) || r.HasOriginal != nil && *r.HasOriginal != *z.HasOriginal {
			t.Errorf("%s: %+v, its item %+v", r.ID, r, z)
		}
		want, ok := matches[r.ID]
		if ok != (r.Match != nil) || ok && *r.Match != want {
			t.Errorf("%s: match %v, its item %q %v", r.ID, r.Match, want, ok)
		}
		l, ok := libraries[r.ID]
		if ok != (r.Library != nil) || ok && *r.Library != l.Name {
			t.Errorf("%s: library %v, its item %v", r.ID, r.Library, l)
		}
		is, err := st.ItemIsPackaged(ctx, r.ID, r.Type)
		if err != nil || is != r.Packaged {
			t.Errorf("%s: packaged %v, its item %v %v", r.ID, r.Packaged, is, err)
		}
		if r.Packaged {
			packaged = append(packaged, r.ID)
		}
		status := map[string]string{"m1": "failed", "e1": "complete"}[r.ID]
		if status == "" {
			status = "pending"
		}
		if r.Status == nil || *r.Status != status || r.Added == nil {
			t.Errorf("%s: status %v, added %v", r.ID, r.Status, r.Added)
		}
	}
	slices.Sort(packaged)
	if want := []string{"e1", "e2", "e3", "m1", "s1", "s2"}; !slices.Equal(packaged, want) {
		t.Errorf("packaged: %v, want %v", packaged, want)
	}
	want := map[string]string{"m1": "MATCHED", "m2": "NOT_MATCHED", "s1": "MATCHED", "s2": "NOT_MATCHED",
		"e1": "MATCHED", "e2": "MATCHED", "e3": "NOT_MATCHED"}
	for id, w := range want {
		if matches[id] != w {
			t.Errorf("%s: match %q, want %q", id, matches[id], w)
		}
	}
	if len(matches) != len(want) {
		t.Errorf("a season, an album, a track and an episode of no series have no match: %v", matches)
	}
}

// A cursor of another list, another form, other filters, another order or
// direction, and one that was written over, is refused with a sentence, as a
// filter or an order the list doesn't know.
func TestTitlesRefusals(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	year := int32(2000)
	o := store.TitleOrder{Sort: store.TitlesByYear}
	cursor := *page(t, st, store.TitleFilter{Search: "film"}, o, 1, "").NextCursor
	// The same filter and order, said another way, takes it, by any number.
	page(t, st, store.TitleFilter{Search: " film "}, store.TitleOrder{Sort: store.TitlesByYear, Descending: boolPtr(true)}, 5, cursor)

	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	with := func(old, new string) string {
		out := strings.Replace(string(b), old, new, 1)
		if out == string(b) {
			t.Fatalf("the cursor %s holds no %s", b, old)
		}
		return base64.RawURLEncoding.EncodeToString([]byte(out))
	}
	const (
		foreign = "after is no cursor of the list of titles: pass the nextCursor of a page"
		old     = "after is a cursor of another version of the list of titles: start from the first page again"
		other   = "after is a cursor of other filters or another order: pass the nextCursor of a page of these"
	)
	film := store.TitleFilter{Search: "film"}
	for name, c := range map[string]struct {
		f     store.TitleFilter
		o     store.TitleOrder
		after string
		want  string
	}{
		"no base64":       {film, o, "%%%", foreign},
		"no JSON":         {film, o, "eA", foreign},
		"another list":    {film, o, with(`"l":"titles"`, `"l":"rules"`), foreign},
		"the rules'":      {film, o, base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"s":"TITLE","d":true,"k":[]}`)), foreign},
		"another version": {film, o, with(`"v":1`, `"v":2`), old},
		"another search":  {store.TitleFilter{Search: "show"}, o, cursor, other},
		"one filter more": {store.TitleFilter{Search: "film", Year: &year}, o, cursor, other},
		"another sort":    {film, store.TitleOrder{Sort: store.TitlesByAdded}, cursor, other},
		"the other way":   {film, store.TitleOrder{Sort: store.TitlesByYear, Descending: boolPtr(false)}, cursor, other},
		"a key of words":  {film, o, with(`"k":"2001"`, `"k":"2001; drop"`), foreign},
		"a time of words": {film, o, with(`"a":"2026-01-01T00:00:00"`, `"a":"yesterday"`), foreign},
		"no id":           {film, o, with(`"i":"m2"`, `"i":""`), foreign},
		// What reads as a time here and not to the database.
		"a comma in a time": {film, o, with(`"a":"2026-01-01T00:00:00"`, `"a":"2026-01-01T00:00:00,5"`), foreign},
		"the year 0":        {film, o, with(`"a":"2026-01-01T00:00:00"`, `"a":"0000-01-01T00:00:00"`), foreign},
	} {
		_, err := st.Titles(context.Background(), c.f, c.o, 1, c.after)
		var refused *store.TitleRefused
		if !errors.As(err, &refused) || refused.Reason != c.want || refused.Extensions()["code"] != "BAD_CURSOR" {
			t.Errorf("%s: %v, want %q as BAD_CURSOR", name, err, c.want)
		}
	}
	for want, c := range map[string]struct {
		f store.TitleFilter
		o store.TitleOrder
	}{
		`sort is "SIZE": ADDED, TITLE, YEAR, ORIGINAL_SIZE or PACKAGE_SIZE`: {o: store.TitleOrder{Sort: "SIZE"}},
		`match is "NONE": MATCHED, NOT_MATCHED or BY_HAND`:                  {f: store.TitleFilter{Match: "NONE"}},
		"search holds a character that no title can hold":                   {f: store.TitleFilter{Search: "a\x00b"}},
		"genre holds a character that no title can hold":                    {f: store.TitleFilter{Genre: "\xff"}},
		"type holds a character that no title can hold":                     {f: store.TitleFilter{Type: "\x00"}},
		"library holds a character that no title can hold":                  {f: store.TitleFilter{Library: "\x00"}},
	} {
		_, err := st.Titles(context.Background(), c.f, c.o, 1, "")
		var refused *store.TitleRefused
		if !errors.As(err, &refused) || refused.Reason != want {
			t.Errorf("%+v %+v: %v, want %q", c.f, c.o, err, want)
		}
	}
}

// The count and the page are read from one view of the catalog: a title added
// between the two is in neither.
func TestTitlesCountAndPageOfOneReading(t *testing.T) {
	st := openTitles(t)
	addTitles(t, st, aTitle{id: "a", title: "First", added: "2026-01-01 00:00:00", original: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The page of a size order reads the originals and the count does not: a
	// lock on them holds the reading between the two.
	held, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	if _, err := held.Exec(ctx, `LOCK TABLE com_nalet_katalog_itemsources IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		p   store.TitlePage
		err error
	}
	read := make(chan answer, 1)
	go func() {
		p, err := st.Titles(ctx, store.TitleFilter{}, store.TitleOrder{Sort: store.TitlesByOriginalSize}, 10, "")
		read <- answer{p, err}
	}()
	for storetest.Count(t, st, `SELECT count(*) FROM pg_locks
		WHERE relation = to_regclass('com_nalet_katalog_itemsources') AND NOT granted`) == 0 {
		select {
		case a := <-read:
			t.Fatalf("the page did not wait for the originals: %+v %v", a.p, a.err)
		case <-ctx.Done():
			t.Fatal("the reading never came to the originals")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat)
		VALUES ('b', 'movie', 'Meanwhile', '2026-01-02')`); err != nil {
		t.Fatal(err)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	a := <-read
	if a.err != nil {
		t.Fatal(a.err)
	}
	if got := pageIDs(a.p); a.p.Total != 1 || !slices.Equal(got, []string{"a"}) {
		t.Errorf("a title added between the count and the page: %v of %d, want a of 1", got, a.p.Total)
	}
}

// The CSV names no library that is deleted, as an item answers none.
func TestEveryTitleOfADeletedLibraryNamesNone(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	named := func() map[string]string {
		out := map[string]string{}
		for _, r := range records(t, st, store.TitleFilter{}, store.TitleOrder{}) {
			if r.Library != nil {
				out[r.ID] = *r.Library
			}
		}
		return out
	}
	if got := named(); got["m1"] == "" || got["s1"] == "" {
		t.Fatalf("the libraries named: %v", got)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'movies'`)
	if got := named(); got["m1"] != "" || got["m2"] != "" || got["s1"] == "" {
		t.Errorf("with the movies' library deleted: %v", got)
	}
}

// An end to the writing ends the reading.
func TestEveryTitleStopsAtTheErrorOfARow(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	records(t, st, store.TitleFilter{}, store.TitleOrder{}) // the status view
	full := errors.New("full")
	rows := 0
	err := st.EachTitle(context.Background(), store.TitleFilter{}, store.TitleOrder{}, func() {},
		func(store.TitleRecord) error {
			rows++
			return full
		})
	if !errors.Is(err, full) || rows != 1 {
		t.Errorf("after %d rows: %v", rows, err)
	}
}

// A catalog from before the libraries lists its titles, without one, and
// picks none by one.
func TestTitlesBeforeTheLibraries(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	addTitles(t, st, aTitle{id: "a", title: "A Film", added: "2026-01-01 00:00:00"})
	if p := page(t, st, store.TitleFilter{}, store.TitleOrder{}, 0, ""); p.Total != 1 {
		t.Errorf("the list: %d", p.Total)
	}
	if r := records(t, st, store.TitleFilter{}, store.TitleOrder{}); len(r) != 1 || r[0].Library != nil {
		t.Errorf("every title: %+v", r)
	}
	_, err := st.Titles(context.Background(), store.TitleFilter{Library: "movies"}, store.TitleOrder{}, 0, "")
	var refused *store.TitleRefused
	if !errors.As(err, &refused) || refused.Reason != "the catalog has no libraries yet, so no title can be picked by one" {
		t.Errorf("by a library: %v", err)
	}
}
