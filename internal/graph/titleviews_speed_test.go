package graph

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// bigCatalog is 60,000 episodes in 2,000 series of three seasons, and 8,000
// movies, each movie and episode with nine steps, an original and a package,
// with the indexes the service has and no other.
func bigCatalog(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.StatusView(t, st)
	withItemView(t, st)
	exec := func(sql string) { storetest.Exec(t, st, sql) }
	exec(`INSERT INTO com_nalet_katalog_items (id, type, title, year, createdat, modifiedat, description)
		SELECT 's' || n, 'series', 'Series number ' || n, 1990 + n % 35, timestamp '2026-01-01' + n * interval '1 hour',
			now(), repeat('plot ', 40) FROM generate_series(1, 2000) n`)
	exec(`INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat, parent_id, seasonnumber)
		SELECT 's' || n || '-' || k, 'season', 'Season ' || k, timestamp '2026-01-01' + n * interval '1 hour', now(),
			's' || n, k FROM generate_series(1, 2000) n, generate_series(1, 3) k`)
	exec(`INSERT INTO com_nalet_katalog_items (id, type, title, year, createdat, modifiedat, parent_id, seasonnumber,
			episodenumber, description)
		SELECT 'e' || n, 'episode', 'The crossing of the harbour, part ' || n, 1990 + n % 35,
			timestamp '2026-01-01' + n * interval '1 minute', now(),
			's' || (1 + (n - 1) / 30) || '-' || (1 + (n - 1) % 30 / 10), 1 + (n - 1) % 30 / 10, 1 + (n - 1) % 10,
			repeat('plot ', 40) FROM generate_series(1, 60000) n`)
	exec(`INSERT INTO com_nalet_katalog_items (id, type, title, year, createdat, modifiedat, description)
		SELECT 'm' || n, 'movie', 'Movie number ' || n, 1950 + n % 75, timestamp '2026-01-01' + n * interval '7 minute',
			now(), repeat('plot ', 40) FROM generate_series(1, 8000) n`)
	// A second episode of a file, here and there.
	exec(`UPDATE com_nalet_katalog_items SET coveredby = 'e' || (substr(id, 2)::int - 1)
		WHERE type = 'episode' AND substr(id, 2)::int % 100 = 2`)
	exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		SELECT i.id || '-' || k, i.id, 'step' || k,
			CASE WHEN abs(hashtext(i.id || k)::bigint) % 997 = 0 THEN 'failed'
				WHEN abs(hashtext(i.id || k)::bigint) % 1999 = 0 THEN 'in_progress' ELSE 'done' END
		FROM com_nalet_katalog_items i, generate_series(1, 9) k WHERE i.type IN ('movie', 'episode', 'series')`)
	const files = ` FROM com_nalet_katalog_items i WHERE i.type IN ('movie', 'episode') AND i.coveredby IS NULL`
	exec(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, isprimary, kind, sizebytes, missingsince)
		SELECT 'a' || i.id, i.id, '/o/' || i.id, 'h264', true, 'primary', 3000000000,
			CASE WHEN abs(hashtext(i.id)::bigint) % 500 = 0 THEN now() END` + files)
	exec(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, isprimary, kind, sizebytes)
		SELECT 'p' || i.id, i.id, '/p/' || i.id, 'hvc1.2', false, 'packaged', 1500000000` + files)
	exec(`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
		SELECT 'o' || i.id, i.id, i.id || '.mkv', 3000000000, 'present'` + files)
	exec(`INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g1', 'Animation'), ('g2', 'Drama')`)
	exec(`INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		SELECT 'g' || id, id, CASE WHEN abs(hashtext(id)::bigint) % 3 = 0 THEN 'g1' ELSE 'g2' END
		FROM com_nalet_katalog_items WHERE type IN ('movie', 'series')`)
	exec(`INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT 'x' || id, id, 'tmdb', id FROM com_nalet_katalog_items
		WHERE type IN ('movie', 'series') AND abs(hashtext(id)::bigint) % 4 > 0`)
	if err := st.EnsureTitleIndexes(context.Background(), t.Logf); err != nil {
		t.Fatal(err)
	}
	exec(`VACUUM ANALYZE`)
}

// K.C33: at 60,000 episodes in 2,000 series and 8,000 movies a page of 50 of
// each view, with its count, its numbers and its statuses, sorted by any of its
// sorts and filtered by any of its filters, is answered in under a second, and
// so is the count of other.
func TestK_C33_APageOfEveryViewIsAnsweredWithinASecond(t *testing.T) {
	if testing.Short() {
		t.Skip("makes a catalog of 60,000 episodes")
	}
	st := storetest.Open(t)
	bigCatalog(t, st)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	const fields = `rows { id type title year posterUrl match inLibrary { id name } createdAt originalBytes packageBytes
		hasOriginal ready fileGone catalogStatus seasonCount episodeCount readyEpisodeCount goneEpisodeCount episodeBytes }
		total nextCursor`
	const query = `query($view: TitleView, $search: String, $genre: String, $year: Int, $library: ID, $match: TitleMatch,
		$hasOriginal: Boolean, $missing: Boolean, $type: String, $sort: TitleSort, $descending: Boolean, $after: String) {
		titles(view: $view, search: $search, genre: $genre, year: $year, library: $library, match: $match,
			hasOriginal: $hasOriginal, missing: $missing, type: $type, sort: $sort, descending: $descending, first: 50,
			after: $after) { ` + fields + ` } }`
	const limit = time.Second
	worst, worstOf := time.Duration(0), ""
	ask := func(vars map[string]any, rows int) string {
		t.Helper()
		asked, err := json.Marshal(vars)
		if err != nil {
			t.Fatal(err)
		}
		type answer struct {
			Titles struct {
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
			// A page that answers nothing is no measure.
			if len(a.Titles.Rows) < rows {
				t.Fatalf("%s: %d rows of %d", asked, len(a.Titles.Rows), a.Titles.Total)
			}
			return a, took
		}
		a, took := timed()
		// One over the limit is asked up to twice more and judged by its best
		// time: a runner that stalls once is no slow statement, which is slow
		// every time.
		for again := 0; again < 2 && took >= limit; again++ {
			t.Logf("%6.0f ms  over the limit, asked again: %s", took.Seconds()*1000, asked)
			_, next := timed()
			took = min(took, next)
		}
		t.Logf("%6.0f ms  %5d titles  %s", took.Seconds()*1000, a.Titles.Total, asked)
		if took > worst {
			worst, worstOf = took, string(asked)
		}
		if took >= limit {
			t.Errorf("%s: %v, want under a second", asked, took)
		}
		return a.Titles.NextCursor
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
	byEvery := []string{"ADDED", "TITLE", "YEAR", "ORIGINAL_SIZE", "PACKAGE_SIZE"}
	for view, sorts := range map[string][]string{
		"MOVIES": byEvery,
		"SERIES": {"ADDED", "TITLE", "YEAR", "SEASONS", "EPISODES", "READY_EPISODES", "GONE_EPISODES", "EPISODES_SIZE"},
	} {
		base := map[string]any{"view": view}
		for _, sort := range sorts {
			for _, descending := range []bool{true, false} {
				vars := with(base, "sort", sort, "descending", descending)
				after := ask(vars, 50)
				ask(with(vars, "after", after), 50)
			}
		}
		// Each filter, on the view as it opens and on its costliest sort.
		filters := []map[string]any{
			{"search": "number 19"}, {"genre": "Animation"}, {"year": 2001}, {"match": "MATCHED"},
			{"match": "NOT_MATCHED"}, {"library": map[string]string{"MOVIES": "movies", "SERIES": "shows"}[view]},
			{"missing": true}, {"missing": false},
		}
		costliest := "PACKAGE_SIZE"
		if view == "MOVIES" {
			filters = append(filters, map[string]any{"hasOriginal": true})
		} else {
			// The search by an episode's title.
			filters = append(filters, map[string]any{"search": "harbour"}, map[string]any{"search": "part 5999"})
			costliest = "EPISODES_SIZE"
		}
		for _, f := range filters {
			vars := with(base)
			for k, v := range f {
				vars[k] = v
			}
			ask(vars, 1)
			ask(with(vars, "sort", costliest), 1)
		}
		if view == "SERIES" {
			ask(with(base, "search", "harbour", "missing", false, "sort", "EPISODES_SIZE"), 50)
			ask(with(base, "search", "harbour", "sort", "READY_EPISODES"), 50)
			// A search past a cursor, where the count is asked apart.
			vars := with(base, "search", "harbour", "sort", "EPISODES_SIZE")
			ask(with(vars, "after", ask(vars, 50)), 50)
		}
	}
	// The CSV is every series, not a page: no second is promised for it, and it
	// must not take each series' numbers anew.
	gone := true
	for _, f := range []store.TitleFilter{{View: store.ViewSeries}, {View: store.ViewSeries, Missing: &gone},
		{View: store.ViewSeries, Search: "part 5999"}} {
		began, rows := time.Now(), 0
		if err := st.EachTitle(context.Background(), f, store.TitleOrder{Sort: store.TitlesByEpisodesSize}, func() {},
			func(store.TitleRecord) error { rows++; return nil }); err != nil {
			t.Fatal(err)
		}
		took := time.Since(began)
		t.Logf("%6.0f ms  %5d rows of CSV  %+v", took.Seconds()*1000, rows, f)
		if rows == 0 || took >= 15*time.Second {
			t.Errorf("the CSV of %+v: %d rows in %v", f, rows, took)
		}
	}
	other := map[string]any{"view": "OTHER"}
	// The count of other, which the console asks to know whether to show it: in
	// this catalog there is nothing else.
	ask(other, 0)
	ask(with(other, "search", "harbour"), 0)
	t.Logf("the slowest: %v, %s", worst, worstOf)
}
