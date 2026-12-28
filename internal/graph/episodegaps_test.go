package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// past and future are days that are past and to come on whatever day a test
// runs.
const (
	past   = "2021-03-01"
	future = "2200-01-01"
)

// show puts a series in the catalog, matched to tmdb ("" for none), with an
// episode for each "season episode" of has; "- -" has neither.
func show(t *testing.T, st *store.Store, id, title, tmdb string, has ...string) {
	t.Helper()
	storetest.AddItem(t, st, id, "series", title, "")
	if tmdb != "" {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2)`, id, tmdb)
	}
	for i, e := range has {
		episodeOf(t, st, fmt.Sprintf("%s-%d", id, i), id, e)
	}
}

// episodeOf puts an episode "season episode" under parent.
func episodeOf(t *testing.T, st *store.Store, id, parent, place string) {
	t.Helper()
	season, number, _ := strings.Cut(place, " ")
	storetest.AddItem(t, st, id, "episode", "Episode "+place, parent)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = NULLIF($2, '-')::int,
		episodenumber = NULLIF($3, '-')::int WHERE id = $1`, id, season, number)
}

// list keeps the list of a series as read of tmdb: "season episode day title",
// a day "-" where the list names none.
func list(t *testing.T, st *store.Store, series, tmdb string, episodes ...string) {
	t.Helper()
	var out []store.ListedEpisode
	for _, e := range episodes {
		p := strings.SplitN(e, " ", 4)
		var l store.ListedEpisode
		fmt.Sscan(p[0], &l.Season)
		fmt.Sscan(p[1], &l.Episode)
		if p[2] != "-" {
			l.AirDate = p[2]
		}
		if len(p) == 4 {
			l.Title = p[3]
		}
		out = append(out, l)
	}
	if err := st.SaveEpisodeList(context.Background(), series, tmdb, false, out, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// listedShows is a catalog of series in every state a list has.
func listedShows(t *testing.T, st *store.Store) {
	t.Helper()
	// Pellam Bay has S01E01-E02 in one file, S02E01 whose file is gone, and a
	// special; its list has six episodes of seasons 1 and 2 more.
	show(t, st, "pellam", "Pellam Bay", "20", "1 1", "1 2", "2 1", "0 9")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'pellam-0' WHERE id = 'pellam-1'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince)
		VALUES ('a', 'pellam-2', '/x', true, now())`)
	list(t, st, "pellam", "20", "1 1 "+past+" Arrival", "1 2 "+past+" Ebb", "1 3 "+past+" Slack",
		"2 1 "+past+" Flood", "2 2 "+past+" The Sluice Gate", "2 3 "+future+" Neap", "2 4 -",
		"3 1 "+past+" Spring Tide")
	// Ostrow Harbour has all there is.
	show(t, st, "ostrow", "Ostrow Harbour", "21", "1 1")
	list(t, st, "ostrow", "21", "1 1 "+past+" Lantern Tide", "1 2 "+future+" Quay")
	// An episode the list doesn't have, and one without a number.
	show(t, st, "differ", "Differ", "22", "1 1", "1 7", "2 -")
	list(t, st, "differ", "22", "1 1 "+past+" One", "1 2 "+past+" Two")
	show(t, st, "twice-a", "Twice A", "23", "1 1")
	show(t, st, "twice-b", "Twice B", "23")
	list(t, st, "twice-a", "23", "1 1 "+past+" One")
	show(t, st, "unread", "Unread", "24", "1 1")
	show(t, st, "nolist", "No List", "25", "1 1")
	list(t, st, "nolist", "25")
	show(t, st, "unmatched", "Unmatched", "", "1 1")
	// A list of an earlier match is not used.
	show(t, st, "rematched", "Rematched", "26", "1 1")
	list(t, st, "rematched", "26", "1 1 "+past+" One")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '27' WHERE item_id = 'rematched'`)
	// The reference knows no title of its details file's id: not matched.
	show(t, st, "unknownid", "Unknown Id", "28", "1 1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET setby = $1 WHERE item_id = 'unknownid'`,
		store.ByDetailsUnknown)
}

// listOfSeries asks a series' numbers of its list, in short.
func listOfSeries(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	res := MustSchema(NewResolver(st, testConfig, Services{})).Exec(as(admin), `query($id: ID!) { item(id: $id) {
		gapCount episodeList { state readAt absent { seasonNumber episodeNumber title airDate aired } unlisted } } }`,
		"", map[string]any{"id": id})
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	var a struct {
		Item struct {
			GapCount    *int
			EpisodeList *struct {
				State  string
				ReadAt *string
				Absent []struct {
					SeasonNumber, EpisodeNumber int
					Title, AirDate              *string
					Aired                       bool
				}
				Unlisted []string
			}
		}
	}
	if err := json.Unmarshal(res.Data, &a); err != nil {
		t.Fatal(err)
	}
	gaps, l := "—", a.Item.EpisodeList
	if a.Item.GapCount != nil {
		gaps = fmt.Sprint(*a.Item.GapCount)
	}
	if l == nil {
		return gaps + " no list field"
	}
	out := gaps + " " + l.State
	if l.ReadAt != nil {
		out += " read"
	}
	str := func(s *string) string {
		if s == nil {
			return "null"
		}
		return *s
	}
	for _, e := range l.Absent {
		out += fmt.Sprintf("; S%02dE%02d %s %s %t", e.SeasonNumber, e.EpisodeNumber, str(e.Title), str(e.AirDate), e.Aired)
	}
	if len(l.Unlisted) > 0 {
		out += "; unlisted " + strings.Join(l.Unlisted, " ")
	}
	return out
}

// gapsOf asks a page of the missing episodes, in short: the counts, the rows
// as "Series S01E02 title day", and the next cursor.
func gapsOf(t *testing.T, st *store.Store, args string) (string, []string, string, []string) {
	t.Helper()
	res := MustSchema(NewResolver(st, testConfig, Services{})).Exec(as(admin), `{ episodeGaps`+args+` {
		total unknownSeries nextCursor rows { series { title gapCount } seasonNumber episodeNumber title airDate } } }`,
		"", nil)
	var codes []string
	for _, e := range res.Errors {
		codes = append(codes, fmt.Sprint(e.Extensions["code"], " ", e.Message))
	}
	var a struct {
		EpisodeGaps *struct {
			Total, UnknownSeries int
			NextCursor           *string
			Rows                 []struct {
				Series struct {
					Title    string
					GapCount int
				}
				SeasonNumber, EpisodeNumber int
				Title                       *string
				AirDate                     string
			}
		}
	}
	if len(res.Errors) == 0 {
		if err := json.Unmarshal(res.Data, &a); err != nil {
			t.Fatal(err)
		}
	}
	if a.EpisodeGaps == nil {
		return "", nil, "", codes
	}
	var rows []string
	for _, r := range a.EpisodeGaps.Rows {
		title := "-"
		if r.Title != nil {
			title = *r.Title
		}
		rows = append(rows, fmt.Sprintf("%s S%02dE%02d %s %s", r.Series.Title, r.SeasonNumber, r.EpisodeNumber, title,
			r.AirDate))
	}
	next := ""
	if a.EpisodeGaps.NextCursor != nil {
		next = *a.EpisodeGaps.NextCursor
	}
	return fmt.Sprintf("%d, %d unknown", a.EpisodeGaps.Total, a.EpisodeGaps.UnknownSeries), rows, next, codes
}

// K.C40: the list of every missing episode, the newest first or by series,
// searched and filtered, a page at a time.
func TestK_C40_TheMissingEpisodesInOneList(t *testing.T) {
	st := storetest.Open(t)
	show(t, st, "pellam", "Pellam Bay", "20", "1 1")
	list(t, st, "pellam", "20", "1 1 2021-03-01 Arrival", "1 2 2021-03-08 Ebb", "1 3 2021-03-15",
		"1 4 2021-05-01 Lantern", "1 5 "+future+" Neap")
	show(t, st, "ostrow", "Ostrow Harbour", "21", "1 1")
	list(t, st, "ostrow", "21", "1 1 2021-03-01 Quay", "1 2 2021-03-08 Lantern Tide", "1 3 2021-04-02 Slack")
	show(t, st, "unread", "Unread", "22", "1 1")
	show(t, st, "unmatched", "Unmatched", "", "1 1")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id IN ('ostrow', 'unmatched')`)

	byAired := []string{
		"Pellam Bay S01E04 Lantern 2021-05-01",
		"Ostrow Harbour S01E03 Slack 2021-04-02",
		"Pellam Bay S01E03 - 2021-03-15",
		"Ostrow Harbour S01E02 Lantern Tide 2021-03-08",
		"Pellam Bay S01E02 Ebb 2021-03-08",
	}
	bySeries := []string{byAired[3], byAired[1], byAired[4], byAired[2], byAired[0]}
	check := func(args, wantCounts string, want []string) {
		t.Helper()
		counts, rows, _, errs := gapsOf(t, st, args)
		if counts != wantCounts || !slices.Equal(rows, want) || errs != nil {
			t.Errorf("%s: %q %v %v\nwant %q %v", args, counts, rows, errs, wantCounts, want)
		}
	}
	check("", "5, 2 unknown", byAired)
	check("(sort: SERIES)", "5, 2 unknown", bySeries)
	reversed := slices.Clone(byAired)
	slices.Reverse(reversed)
	// Turned round, the oldest day is first and A first among one day's.
	check("(descending: false)", "5, 2 unknown", []string{byAired[3], byAired[4], byAired[2], byAired[1], byAired[0]})
	check("(sort: SERIES, descending: true)", "5, 2 unknown",
		[]string{byAired[4], byAired[2], byAired[0], byAired[3], byAired[1]})
	check(`(search: "lantern")`, "2, 2 unknown", []string{byAired[0], byAired[3]})
	check(`(search: "OSTROW")`, "2, 2 unknown", []string{byAired[1], byAired[3]})
	check(`(search: "nothing")`, "0, 2 unknown", nil)
	check(`(library: "kids")`, "2, 1 unknown", []string{byAired[1], byAired[3]})
	check(`(series: "ostrow")`, "2, 0 unknown", []string{byAired[1], byAired[3]})
	check(`(series: "unread")`, "0, 1 unknown", nil)

	// A page at a time, in each order: every episode once.
	for _, order := range []string{"sort: AIRED", "sort: AIRED, descending: false", "sort: SERIES",
		"sort: SERIES, descending: true"} {
		_, all, _, _ := gapsOf(t, st, "("+order+")")
		var paged []string
		after := ""
		for page := 0; page < 9; page++ {
			args := "(" + order + ", first: 2"
			if after != "" {
				args += fmt.Sprintf(", after: %q", after)
			}
			counts, rows, next, errs := gapsOf(t, st, args+")")
			if counts != "5, 2 unknown" || errs != nil {
				t.Fatalf("%s page %d: %q %v", order, page, counts, errs)
			}
			paged = append(paged, rows...)
			if after = next; next == "" {
				break
			}
		}
		if !slices.Equal(paged, all) {
			t.Errorf("%s paged %v\nwant %v", order, paged, all)
		}
	}
	_, _, next, _ := gapsOf(t, st, "(first: 1)")
	for _, args := range []string{fmt.Sprintf("(sort: SERIES, after: %q)", next), `(after: "x")`} {
		if _, _, _, errs := gapsOf(t, st, args); len(errs) != 1 || !strings.HasPrefix(errs[0], "BAD_CURSOR ") {
			t.Errorf("%s: %v, want BAD_CURSOR", args, errs)
		}
	}
}

// titlesOf asks a page of the list of titles: how many match, the ids in
// order, the next cursor and the refusals.
func titlesOf(t *testing.T, st *store.Store, args string) (int, []string, string, []string) {
	t.Helper()
	res := MustSchema(NewResolver(st, testConfig, Services{})).Exec(as(admin), `{ titles(`+args+`) {
		total nextCursor rows { id } } }`, "", nil)
	var errs []string
	for _, e := range res.Errors {
		errs = append(errs, e.Message)
	}
	if len(errs) != 0 {
		return 0, nil, "", errs
	}
	var a struct {
		Titles struct {
			Total      int
			NextCursor *string
			Rows       []struct{ ID string }
		}
	}
	if err := json.Unmarshal(res.Data, &a); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range a.Titles.Rows {
		ids = append(ids, r.ID)
	}
	next := ""
	if a.Titles.NextCursor != nil {
		next = *a.Titles.NextCursor
	}
	return a.Titles.Total, ids, next, nil
}

// K.C40: the view of the series is filtered by its missing episodes and
// sorted by their number, the unknown last either way.
func TestK_C40_TheSeriesByTheirMissingEpisodes(t *testing.T) {
	st := storetest.Open(t)
	listedShows(t, st)
	show(t, st, "short", "Short", "29", "1 1")
	list(t, st, "short", "29", "1 1 "+past+" One", "1 2 "+past+" Two")

	// Those unknown, the first added first.
	unknown := []string{"differ", "twice-a", "twice-b", "unread", "nolist", "unmatched", "rematched", "unknownid"}
	most := append([]string{"pellam", "short", "ostrow"}, unknown...)
	fewest := append([]string{"ostrow", "short", "pellam"}, unknown...)
	check := func(args string, want []string) {
		t.Helper()
		total, ids, _, errs := titlesOf(t, st, "view: SERIES, "+args)
		if total != len(want) || !slices.Equal(ids, want) || errs != nil {
			t.Errorf("%s: %d %v %v\nwant %v", args, total, ids, errs, want)
		}
	}
	check("sort: GAPS", most)
	check("sort: GAPS, descending: false", fewest)
	check("gaps: SOME, sort: GAPS", []string{"pellam", "short"})
	check("gaps: SOME, sort: TITLE", []string{"pellam", "short"})
	check("gaps: NONE", []string{"ostrow"})
	check("gaps: UNKNOWN, sort: TITLE", []string{"differ", "nolist", "rematched", "twice-a", "twice-b",
		"unknownid", "unmatched", "unread"})

	// A page at a time, with a filter and without: every series once.
	for _, args := range []string{"sort: GAPS", "sort: GAPS, descending: false", "gaps: UNKNOWN, sort: GAPS",
		"gaps: SOME, sort: TITLE"} {
		total, all, _, _ := titlesOf(t, st, "view: SERIES, "+args)
		var paged []string
		after := ""
		for page := 0; page < 9; page++ {
			asked := "view: SERIES, first: 2, " + args
			if after != "" {
				asked += fmt.Sprintf(", after: %q", after)
			}
			n, ids, next, errs := titlesOf(t, st, asked)
			if n != total || errs != nil {
				t.Fatalf("%s page %d: %d %v, want %d", args, page, n, errs, total)
			}
			paged = append(paged, ids...)
			if after = next; next == "" {
				break
			}
		}
		if !slices.Equal(paged, all) {
			t.Errorf("%s paged %v\nwant %v", args, paged, all)
		}
	}

	_, _, next, _ := titlesOf(t, st, "view: SERIES, gaps: UNKNOWN, first: 1")
	const alone, ordered = ": with view SERIES alone", ": an order of the series, with view SERIES alone"
	for _, c := range [][2]string{
		{"gaps: SOME", `gaps is "SOME"` + alone},
		{"view: MOVIES, gaps: NONE", `gaps is "NONE"` + alone},
		{"sort: GAPS", `sort is "GAPS"` + ordered},
		{"view: OTHER, sort: GAPS", `sort is "GAPS"` + ordered},
		{fmt.Sprintf("view: SERIES, gaps: SOME, after: %q", next),
			"after is a cursor of other filters or another order: pass the nextCursor of a page of these"},
	} {
		if _, _, _, errs := titlesOf(t, st, c[0]); len(errs) != 1 || errs[0] != c[1] {
			t.Errorf("%s: %v, want %q", c[0], errs, c[1])
		}
	}
}

// K.C40: a series says which of its episodes are missing and which are
// not aired, or why the number is unknown; the first reason of the order is
// said.
func TestK_C40_ASeriesSaysWhichEpisodesItLacks(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	listedShows(t, st)
	for id, want := range map[string]string{
		"pellam": "3 READ read; S01E03 Slack " + past + " true; S02E02 The Sluice Gate " + past + " true; " +
			"S02E03 Neap " + future + " false; S02E04 null null false; S03E01 Spring Tide " + past + " true",
		"ostrow":    "0 READ read; S01E02 Quay " + future + " false",
		"differ":    "— NUMBERS_DIFFER read; unlisted differ-1 differ-2",
		"twice-a":   "— MATCHED_TWICE read",
		"twice-b":   "— MATCHED_TWICE",
		"unread":    "— NOT_READ",
		"nolist":    "— NO_LIST read",
		"unmatched": "— NOT_MATCHED",
		"rematched": "— NOT_READ",
		"unknownid": "— NOT_MATCHED",
		"pellam-0":  "— no list field",
	} {
		if got := listOfSeries(t, st, id); got != want {
			t.Errorf("%s: %q\nwant %q", id, got, want)
		}
	}
	// An episode added: one fewer at once. One removed: one more.
	episodeOf(t, st, "slack", "pellam", "1 3")
	if got := listOfSeries(t, st, "pellam"); !strings.HasPrefix(got, "2 READ read; S02E02") {
		t.Errorf("an episode added: %q", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id IN ('slack', 'pellam-2')`)
	if got := listOfSeries(t, st, "pellam"); !strings.HasPrefix(got, "4 READ read; S01E03") {
		t.Errorf("two episodes removed: %q", got)
	}
	// An episode under a season counts as one under the series.
	storetest.AddItem(t, st, "season", "season", "Season 3", "pellam")
	episodeOf(t, st, "spring", "season", "3 1")
	if got := listOfSeries(t, st, "pellam"); !strings.HasPrefix(got, "3 READ") || strings.Contains(got, "Spring") {
		t.Errorf("an episode under a season: %q", got)
	}
	// Without the episodes there are, a series' list is all absent.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE parent_id IN ('ostrow')`)
	if got, want := listOfSeries(t, st, "ostrow"),
		"1 READ read; S01E01 Lantern Tide "+past+" true; S01E02 Quay "+future+" false"; got != want {
		t.Errorf("a series without an episode: %q, want %q", got, want)
	}
}
