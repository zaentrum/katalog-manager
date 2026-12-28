package graph

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// listedBigCatalog is bigCatalog with an episode list for each matched series,
// three in four of them: its thirty episodes and, for four series in five, two
// more a season, the last of them not aired. A tenth of the listed episodes of
// the series are gone from the library.
func listedBigCatalog(t *testing.T, st *store.Store) {
	t.Helper()
	bigCatalog(t, st)
	exec := func(sql string) { storetest.Exec(t, st, sql) }
	exec(`INSERT INTO com_nalet_katalog_episodelists (series_id, tmdbid, readat, ended)
		SELECT i.id, x.externalid, now(), false FROM com_nalet_katalog_items i
		JOIN com_nalet_katalog_itemexternalids x ON x.item_id = i.id AND x.source = 'tmdb' WHERE i.type = 'series'`)
	exec(`INSERT INTO com_nalet_katalog_listedepisodes (series_id, season, episode, title, airdate)
		SELECT l.series_id, k, e, 'The tide at ' || l.series_id || ', part ' || k || '-' || e,
			CASE WHEN k = 3 AND e = 12 THEN date '2200-01-01' ELSE date '2000-01-01' + (substr(l.series_id, 2)::int * 3 + k * 40 + e) % 7000 END
		FROM com_nalet_katalog_episodelists l, generate_series(1, 3) k, generate_series(1, 12) e
		WHERE e <= 10 OR substr(l.series_id, 2)::int % 5 > 0`)
	// Every fifth series keeps all it has, and is missing none.
	exec(`DELETE FROM com_nalet_katalog_items WHERE type = 'episode' AND substr(id, 2)::int % 10 = 7
		AND (1 + (substr(id, 2)::int - 1) / 30) % 5 > 0`)
	exec(`VACUUM ANALYZE`)
}

// K.C40: at 60,000 episodes in 2,000 series a page of the missing episodes,
// with its counts, and a page of the series filtered or sorted by their gaps,
// with each series' number and list, are answered in under a second.
func TestK_C40_TheMissingEpisodesAreAnsweredWithinASecond(t *testing.T) {
	if testing.Short() {
		t.Skip("makes a catalog of 60,000 episodes")
	}
	st := storetest.Open(t)
	listedBigCatalog(t, st)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	const limit = time.Second
	worst, worstOf := time.Duration(0), ""
	// ask asks query with vars, which answers rows rows at least, and answers
	// the next cursor.
	ask := func(query string, vars map[string]any, rows int) string {
		t.Helper()
		asked, err := json.Marshal(vars)
		if err != nil {
			t.Fatal(err)
		}
		type answer struct {
			Page struct {
				Rows       []any
				Total      int
				NextCursor string
			}
		}
		timed := func() (a answer, took time.Duration) {
			t.Helper()
			began := time.Now()
			res := schema.Exec(as(admin), query, "", vars)
			took = time.Since(began)
			if len(res.Errors) != 0 {
				t.Fatalf("%s: %v", asked, res.Errors)
			}
			if err := json.Unmarshal(res.Data, &a); err != nil {
				t.Fatal(err)
			}
			if len(a.Page.Rows) < rows {
				t.Fatalf("%s: %d rows of %d", asked, len(a.Page.Rows), a.Page.Total)
			}
			return a, took
		}
		a, took := timed()
		// As the speed test of the list of titles: a runner that stalls once is
		// no slow statement.
		for again := 0; again < 2 && took >= limit; again++ {
			t.Logf("%6.0f ms  over the limit, asked again: %s", took.Seconds()*1000, asked)
			_, next := timed()
			took = min(took, next)
		}
		t.Logf("%6.0f ms  %5d in all  %s", took.Seconds()*1000, a.Page.Total, asked)
		if took > worst {
			worst, worstOf = took, string(asked)
		}
		if took >= limit {
			t.Errorf("%s: %v, want under a second", asked, took)
		}
		return a.Page.NextCursor
	}
	with := func(vars map[string]any, more ...any) map[string]any {
		out := map[string]any{}
		for k, v := range vars {
			out[k] = v
		}
		for i := 0; i < len(more); i += 2 {
			out[more[i].(string)] = more[i+1]
		}
		return out
	}

	const gaps = `query($search: String, $library: ID, $series: ID, $sort: EpisodeGapSort, $descending: Boolean,
		$after: String) { page: episodeGaps(search: $search, library: $library, series: $series, sort: $sort,
		descending: $descending, first: 50, after: $after) { total unknownSeries nextCursor
		rows { series { id title gapCount } seasonNumber episodeNumber title airDate } } }`
	for _, sort := range []string{"AIRED", "SERIES"} {
		for _, descending := range []bool{true, false} {
			vars := map[string]any{"sort": sort, "descending": descending}
			ask(gaps, with(vars, "after", ask(gaps, vars, 50)), 50)
		}
	}
	ask(gaps, map[string]any{"search": "number 19"}, 50)
	ask(gaps, map[string]any{"search": "tide at s19"}, 50)
	ask(gaps, map[string]any{"library": "shows"}, 50)
	var one string
	if err := st.Pool().QueryRow(context.Background(), `SELECT series_id FROM com_nalet_katalog_episodelists
		WHERE substr(series_id, 2)::int % 5 > 0 ORDER BY series_id LIMIT 1`).Scan(&one); err != nil {
		t.Fatal(err)
	}
	ask(gaps, map[string]any{"series": one}, 1)

	const series = `query($search: String, $genre: String, $gaps: GapsFilter, $sort: TitleSort, $descending: Boolean,
		$after: String) { page: titles(view: SERIES, search: $search, genre: $genre, gaps: $gaps, sort: $sort,
		descending: $descending, first: 50, after: $after) { total nextCursor rows { id title year seasonCount
		episodeCount gapCount episodeList { state readAt } readyEpisodeCount goneEpisodeCount episodeBytes match
		catalogStatus } } }`
	// The list as it opens, with each series' number.
	ask(series, map[string]any{}, 50)
	ask(series, map[string]any{"sort": "TITLE"}, 50)
	for _, descending := range []bool{true, false} {
		vars := map[string]any{"sort": "GAPS", "descending": descending}
		ask(series, with(vars, "after", ask(series, vars, 50)), 50)
	}
	for _, picked := range []string{"SOME", "NONE", "UNKNOWN"} {
		for _, sort := range []string{"ADDED", "GAPS", "EPISODES_SIZE"} {
			vars := map[string]any{"gaps": picked, "sort": sort}
			ask(series, with(vars, "after", ask(series, vars, 50)), 50)
		}
	}
	ask(series, map[string]any{"gaps": "SOME", "sort": "GAPS", "search": "harbour"}, 50)
	ask(series, map[string]any{"gaps": "SOME", "sort": "GAPS", "genre": "Animation"}, 50)

	// Each CSV is every row, not a page: no second is promised for them.
	for _, c := range []struct {
		name string
		read func(rows *int) error
	}{
		{"missing episodes", func(rows *int) error {
			return st.EachEpisodeGap(context.Background(), store.GapFilter{}, store.GapOrder{}, func() {},
				func(store.EpisodeGapRecord) error { *rows++; return nil })
		}},
		{"series", func(rows *int) error {
			return st.EachTitle(context.Background(), store.TitleFilter{View: store.ViewSeries},
				store.TitleOrder{Sort: store.TitlesByGaps}, func() {},
				func(store.TitleRecord) error { *rows++; return nil })
		}},
	} {
		began, rows := time.Now(), 0
		if err := c.read(&rows); err != nil {
			t.Fatal(err)
		}
		took := time.Since(began)
		t.Logf("%6.0f ms  %5d rows of CSV  %s", took.Seconds()*1000, rows, c.name)
		if rows == 0 || took >= 15*time.Second {
			t.Errorf("the CSV of %s: %d rows in %v", c.name, rows, took)
		}
	}
	t.Logf("the slowest: %v, %s", worst, worstOf)
}
