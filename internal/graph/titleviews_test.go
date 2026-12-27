package graph

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// viewFields are the fields the console's views ask of a title, with those of
// an episode's series and neighbours.
const viewFields = `id catalogStatus fileGone ready seasonCount episodeCount readyEpisodeCount goneEpisodeCount
	episodeBytes series { id catalogStatus seasonCount }
	previousEpisode { id ready catalogStatus } nextEpisode { id ready catalogStatus }`

// K.C33: the query answers each view's titles with their status, numbers,
// series and neighbours, null where a field is not the type's.
func TestK_C33_TheViewsFields(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	withItemView(t, st)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	ask := func(query string) string {
		t.Helper()
		res := schema.Exec(as(admin), query, "", nil)
		if len(res.Errors) != 0 {
			t.Fatalf("%s: %v", query, res.Errors)
		}
		return string(res.Data)
	}
	ids := func(args string) string {
		t.Helper()
		var a struct {
			Titles struct {
				Rows  []struct{ ID string }
				Total int
			}
		}
		if err := json.Unmarshal([]byte(ask(`{ titles(`+args+`) { rows { id } total } }`)), &a); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range a.Titles.Rows {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		if a.Titles.Total != len(out) {
			t.Errorf("%s: total %d of %d rows", args, a.Titles.Total, len(out))
		}
		return strings.Join(out, " ")
	}
	for args, want := range map[string]string{
		`view: MOVIES`:                 "m1 m2 m3 m4",
		`view: SERIES`:                 "s1 s2 s3",
		`view: OTHER`:                  "al sx tr x1 x2",
		`view: OTHER, type: "episode"`: "x1 x2",
		// The series of the episode "Second light".
		`view: SERIES, search: "second"`: "s1",
		`view: SERIES, missing: true`:    "s1",
		`view: SERIES, missing: false`:   "s2 s3",
	} {
		if got := ids(args); got != want {
			t.Errorf("titles(%s): %q, want %q", args, got, want)
		}
	}
	if got := ask(`{ titles(view: OTHER, first: 1) { total } }`); got != `{"titles":{"total":5}}` {
		t.Errorf("the count of other: %s", got)
	}

	// e12 is covered by e11's file: ready as it is. e13's file is gone and its
	// step is under way. e14 has no season: after the numbered seasons.
	for id, want := range map[string]string{
		"m1": `{"id":"m1","catalogStatus":"DONE","fileGone":false,"ready":true,"seasonCount":null,"episodeCount":null,` +
			`"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"m3": `{"id":"m3","catalogStatus":"FILE_GONE","fileGone":true,"ready":false,"seasonCount":null,` +
			`"episodeCount":null,"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"s1": `{"id":"s1","catalogStatus":"FILE_GONE","fileGone":null,"ready":null,"seasonCount":2,"episodeCount":4,` +
			`"readyEpisodeCount":2,"goneEpisodeCount":1,"episodeBytes":5000,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"s2": `{"id":"s2","catalogStatus":"FAILED","fileGone":null,"ready":null,"seasonCount":0,"episodeCount":0,` +
			`"readyEpisodeCount":0,"goneEpisodeCount":0,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"sn1": `{"id":"sn1","catalogStatus":"WAITING","fileGone":null,"ready":null,"seasonCount":null,"episodeCount":2,` +
			`"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"e12": `{"id":"e12","catalogStatus":"DONE","fileGone":false,"ready":true,"seasonCount":null,"episodeCount":null,` +
			`"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,` +
			`"series":{"id":"s1","catalogStatus":"FILE_GONE","seasonCount":2},` +
			`"previousEpisode":{"id":"e11","ready":true,"catalogStatus":"DONE"},` +
			`"nextEpisode":{"id":"e13","ready":false,"catalogStatus":"FILE_GONE"}}`,
		// Its one step is not applicable.
		"e14": `{"id":"e14","catalogStatus":"NOT_APPLICABLE","fileGone":false,"ready":false,"seasonCount":null,` +
			`"episodeCount":null,"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,` +
			`"series":{"id":"s1","catalogStatus":"FILE_GONE","seasonCount":2},` +
			`"previousEpisode":{"id":"e13","ready":false,"catalogStatus":"FILE_GONE"},"nextEpisode":null}`,
		"x1": `{"id":"x1","catalogStatus":"WAITING","fileGone":false,"ready":false,"seasonCount":null,` +
			`"episodeCount":null,"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
		"al": `{"id":"al","catalogStatus":"WAITING","fileGone":null,"ready":null,"seasonCount":null,` +
			`"episodeCount":null,"readyEpisodeCount":null,"goneEpisodeCount":null,"episodeBytes":null,"series":null,` +
			`"previousEpisode":null,"nextEpisode":null}`,
	} {
		if got := ask(`{ item(id: "` + id + `") { ` + viewFields + ` } }`); got != `{"item":`+want+`}` {
			t.Errorf("item %s:\n%s\nwant\n%s", id, got, want)
		}
	}

	// A sort by a series' number without the view of the series is refused, and
	// so is a view there is none of.
	for query, says := range map[string]string{
		`{ titles(sort: EPISODES) { total } }`:              `sort is "EPISODES": an order of the series, with view SERIES alone`,
		`{ titles(view: MOVIES, sort: SEASONS) { total } }`: `sort is "SEASONS": an order of the series, with view SERIES alone`,
		`{ titles(view: ALBUMS) { total } }`:                `TitleView`,
	} {
		res := schema.Exec(as(admin), query, "", nil)
		if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Message, says) {
			t.Errorf("%s: %v, want %q", query, res.Errors, says)
		}
	}

	// A cursor is of its view.
	var first struct{ Titles struct{ NextCursor string } }
	if err := json.Unmarshal([]byte(ask(`{ titles(view: SERIES, first: 1) { nextCursor } }`)), &first); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`view: MOVIES`, `sort: ADDED`} {
		res := schema.Exec(as(admin), `{ titles(`+args+`, after: "`+first.Titles.NextCursor+`") { total } }`, "", nil)
		if len(res.Errors) != 1 || res.Errors[0].Extensions["code"] != "BAD_CURSOR" {
			t.Errorf("the series' cursor with %s: %v", args, res.Errors)
		}
	}
}

// K.C33: a series whose numbers cannot be read answers null for each of them
// and for its status, with an error, never a number nor silence.
func TestK_C33_SeriesNumbersThatCannotBeReadAreAnError(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	withItemView(t, st)
	// The numbers hold the series' status, which is read of this view.
	storetest.Exec(t, st, `DROP VIEW katalogservice_itemoverallstatus`)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	for _, field := range []string{"seasonCount", "readyEpisodeCount", "goneEpisodeCount", "episodeBytes",
		"catalogStatus"} {
		res := schema.Exec(as(admin), `{ item(id: "s1") { `+field+` } }`, "", nil)
		if got := string(res.Data); got != `{"item":{"`+field+`":null}}` || len(res.Errors) != 1 ||
			!strings.Contains(res.Errors[0].Message, "katalogservice_itemoverallstatus") {
			t.Errorf("%s: %s %v", field, got, res.Errors)
		}
	}
}

// K.C33: what a page of titles is asked is read for the page at once: a page of
// more titles sends the database no more statements, the numbers and statuses
// of its series are one statement, and the series and neighbours of its
// episodes one each.
func TestK_C33_APageIsReadInTheSameStatementsWhateverItsSize(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	withItemView(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'more-s' || n, 'series', 'More ' || n, now(), now() FROM generate_series(1, 30) n`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, seasonnumber, episodenumber,
		createdat, modifiedat) SELECT 'more-e' || n || '-' || e, 'episode', 'More', 'more-s' || n, 1, e, now(), now()
		FROM generate_series(1, 30) n, generate_series(1, 3) e`)
	counted, queries := storetest.Counted(t, st)
	schema := MustSchema(NewResolver(counted, testConfig, Services{}))
	sent := func(query string, rows int) []string {
		t.Helper()
		queries.Take()
		res := schema.Exec(as(admin), query, "", nil)
		if len(res.Errors) != 0 {
			t.Fatalf("%s: %v", query, res.Errors)
		}
		var a struct {
			Titles *struct{ Rows []any }
			Items  []any
		}
		if err := json.Unmarshal(res.Data, &a); err != nil {
			t.Fatal(err)
		}
		got := len(a.Items)
		if a.Titles != nil {
			got = len(a.Titles.Rows)
		}
		if got != rows {
			t.Fatalf("%s: %d rows, want %d", query, got, rows)
		}
		return queries.Take()
	}
	reading := func(statements []string, what string) int {
		n := 0
		for _, s := range statements {
			if strings.Contains(s, what) {
				n++
			}
		}
		return n
	}
	// What a catalog is asked once, it is not asked again.
	series := `{ titles(view: SERIES, first: %) { rows { id catalogStatus seasonCount episodeCount readyEpisodeCount
		goneEpisodeCount episodeBytes match inLibrary { id } originalBytes hasOriginal fileGone ready } total } }`
	sent(strings.Replace(series, "%", "1", 1), 1)
	one := sent(strings.Replace(series, "%", "1", 1), 1)
	many := sent(strings.Replace(series, "%", "33", 1), 33)
	if len(one) != len(many) {
		t.Errorf("a page of 1 series sends %d statements, of 33 series %d:\n%s", len(one), len(many),
			strings.Join(many, "\n---\n"))
	}
	if n := reading(many, "WITH series_numbers AS"); n != 1 {
		t.Errorf("the numbers of a page of series are read in %d statements", n)
	}
	// The first page of the series counts in its own statement; past a cursor
	// the count is asked apart, and is of all of them still.
	const count = "SELECT count(*) FROM com_nalet_katalog_items i"
	if n := reading(many, count); n != 0 {
		t.Errorf("a first page of series sends %d counts apart", n)
	}
	var first struct {
		Titles struct {
			Total      int
			NextCursor string
		}
	}
	of := func(args string) {
		t.Helper()
		res := schema.Exec(as(admin), `{ titles(view: SERIES, `+args+`) { total nextCursor } }`, "", nil)
		if len(res.Errors) != 0 {
			t.Fatalf("%s: %v", args, res.Errors)
		}
		if err := json.Unmarshal(res.Data, &first); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{`first: 1`, `first: 200`} {
		if of(args); first.Titles.Total != 33 {
			t.Errorf("%s: total %d, want 33", args, first.Titles.Total)
		}
	}
	of(`first: 1`)
	queries.Take()
	of(`first: 1, after: "` + first.Titles.NextCursor + `"`)
	if n := reading(queries.Take(), count); n != 1 || first.Titles.Total != 33 {
		t.Errorf("the second page of series: %d counts apart, total %d", n, first.Titles.Total)
	}
	if of(`search: "no series has this"`); first.Titles.Total != 0 {
		t.Errorf("an empty first page: total %d", first.Titles.Total)
	}

	movies := `{ titles(view: MOVIES, first: %) { rows { id catalogStatus fileGone ready seasonCount series { id }
		previousEpisode { id } } } }`
	one = sent(strings.Replace(movies, "%", "1", 1), 1)
	many = sent(strings.Replace(movies, "%", "4", 1), 4)
	if len(one) != len(many) || reading(many, "WITH series_numbers AS") != 0 {
		t.Errorf("a page of 1 movie sends %d statements, of 4 movies %d:\n%s", len(one), len(many),
			strings.Join(many, "\n---\n"))
	}

	episodes := `{ items(type: "episode", limit: %) { id catalogStatus fileGone ready
		series { id title catalogStatus seasonCount } previousEpisode { id ready catalogStatus }
		nextEpisode { id ready catalogStatus } } }`
	one = sent(strings.Replace(episodes, "%", "2", 1), 2)
	many = sent(strings.Replace(episodes, "%", "90", 1), 90)
	if len(one) != len(many) {
		t.Errorf("a page of 2 episodes sends %d statements, of 90 episodes %d:\n%s", len(one), len(many),
			strings.Join(many, "\n---\n"))
	}
	// The series of the page's episodes are one statement, their neighbours one
	// (which holds it too), and the numbers of those series one.
	for what, want := range map[string]int{"SELECT i.id, CASE WHEN p.type = 'series'": 2, "lag(e.id)": 1,
		"WITH series_numbers AS": 1} {
		if n := reading(many, what); n != want {
			t.Errorf("%d statements read %q, want %d", n, what, want)
		}
	}
}
