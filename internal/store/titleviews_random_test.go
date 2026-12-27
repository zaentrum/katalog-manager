package store_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A random catalog and, worked out here from how it was made, what the list's
// views, sorts, filters, numbers, statuses and neighbours have to answer.

// drawn is a title of the random catalog: what was drawn for it.
type drawn struct {
	id, typ, title, parent, coveredBy string
	series                            string // of an episode: its series, "" for none
	year, season, number              int    // 0 season is the specials; -1 none
	added                             int    // the minute of 1 January 2026 it was added; -1 none
	original, packaged                int64  // 0 none
	hevc, gone                        bool
	pipeline                          string // the word a status reads for its steps
}

// pipelines are steps of each word a title's status reads of the status view:
// pending is no step at all, and not_applicable is steps none of which applies
// (which the view calls pending too) or of a status it does not count.
var pipelines = []struct {
	word  string
	steps []string
}{
	{"pending", nil},
	{"failed", []string{"failed"}},
	{"partial_failure", []string{"failed", "done"}},
	{"processing", []string{"in_progress", "done"}},
	{"queued", []string{"pending", "done"}},
	{"complete", []string{"done"}},
	{"complete", []string{"done", "not_applicable"}},
	{"not_applicable", []string{"waived"}},
	{"not_applicable", []string{"skipped", "not_applicable"}},
}

type catalog struct {
	items []*drawn
	by    map[string]*drawn
}

// draw makes a catalog of the seed: series of no, few and several episodes,
// directly under them or under a season, with season and episode numbers that
// are missing, repeated or with gaps, specials, episodes one file of another
// covers; movies; and what is of no series. Titles, years, sizes and times are
// drawn from few values, so that titles tie, and some have none.
func draw(t *testing.T, st *store.Store, seed uint64) *catalog {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 7))
	c := &catalog{by: map[string]*drawn{}}
	words := []string{"amber", "birch", "cedar", "delta", "ember"}
	add := func(d *drawn) *drawn {
		if d.title == "" {
			d.title = words[r.IntN(len(words))]
		}
		if r.IntN(3) > 0 {
			d.year = 2000 + r.IntN(3)
		}
		d.added = -1
		if r.IntN(6) > 0 {
			d.added = r.IntN(5)
		}
		p := pipelines[r.IntN(len(pipelines))]
		d.pipeline = p.word
		c.items = append(c.items, d)
		c.by[d.id] = d
		var parent *string
		if d.parent != "" {
			parent = &d.parent
		}
		var season, number, year, added any
		if d.season >= 0 && (d.typ == "episode" || d.typ == "season") {
			season = d.season
		}
		if d.number > 0 {
			number = d.number
		}
		if d.year > 0 {
			year = d.year
		}
		if d.added >= 0 {
			added = fmt.Sprintf("2026-01-01 00:%02d:00", d.added)
		}
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, seasonnumber,
			episodenumber, year, createdat, modifiedat) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text::timestamp, now())`,
			d.id, d.typ, d.title, parent, season, number, year, added)
		for i, status := range p.steps {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
				VALUES ($1, $2, $3, $4)`, fmt.Sprintf("%s-%d", d.id, i), d.id, fmt.Sprint("step", i), status)
		}
		return d
	}
	// file gives a title its own file.
	file := func(d *drawn) {
		if r.IntN(3) > 0 {
			d.original = int64(100 * (1 + r.IntN(3)))
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
				VALUES ('o-' || $1::varchar, $1, 'a.mkv', $2, 'present')`, d.id, d.original)
		}
		if r.IntN(3) == 0 {
			d.packaged, d.hevc = int64(10*(1+r.IntN(3))), true
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, sizebytes,
				isprimary, kind) VALUES ('p-' || $1::varchar, $1, '/p/' || $1::varchar, 'hvc1.2', $2, false, 'packaged')`,
				d.id, d.packaged)
		}
		if r.IntN(6) == 0 {
			d.gone = true
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince)
				VALUES ('a-' || $1::varchar, $1, '/o/' || $1::varchar, true, now())`, d.id)
		}
		// A file beside the title's own that is gone makes no title gone.
		if r.IntN(5) == 0 {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince)
				VALUES ('b-' || $1::varchar, $1, '/b/' || $1::varchar, false, now())`, d.id)
		}
	}
	episode := func(series, parent, id string) *drawn {
		d := &drawn{id: id, typ: "episode", series: series, parent: parent,
			season: []int{-1, 0, 1, 1, 2, 4}[r.IntN(6)], number: []int{0, 1, 2, 2, 3, 7}[r.IntN(6)]}
		// A word no series has, which the search finds a series by.
		if r.IntN(9) == 0 {
			d.title = "quartz " + words[r.IntN(len(words))]
		}
		return add(d)
	}
	for n := range 24 {
		s := add(&drawn{id: fmt.Sprintf("s%02d", n), typ: "series"})
		var under []string
		if r.IntN(2) == 0 {
			under = append(under, add(&drawn{id: s.id + "-sn", typ: "season", parent: s.id, season: 1}).id)
		}
		var holder *drawn
		count := []int{0, 1, 2, 3, 5, 8}[r.IntN(6)]
		if n == 0 {
			count = 0
		}
		for e := range count {
			parent := s.id
			if len(under) > 0 && r.IntN(2) == 0 {
				parent = under[0]
			}
			d := episode(s.id, parent, fmt.Sprintf("%s-e%d", s.id, e))
			if holder != nil && r.IntN(4) == 0 {
				d.coveredBy = holder.id
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = $2 WHERE id = $1`, d.id, holder.id)
				continue
			}
			file(d)
			holder = d
		}
	}
	for n := range 20 {
		file(add(&drawn{id: fmt.Sprintf("m%02d", n), typ: "movie"}))
	}
	add(&drawn{id: "lost", typ: "season", season: 1})
	file(add(&drawn{id: "stray", typ: "episode", season: 1, number: 1}))
	file(add(&drawn{id: "lost-e", typ: "episode", parent: "lost", season: 1, number: 2}))
	add(&drawn{id: "al", typ: "album"})
	file(add(&drawn{id: "tr", typ: "track", parent: "al"}))
	return c
}

// holder is the title whose file the title d plays.
func (c *catalog) holder(d *drawn) *drawn {
	if d.coveredBy != "" {
		return c.by[d.coveredBy]
	}
	return d
}

// rank is the rank of the status of a title by its own steps and file, in the
// order of the specification's "A title's status".
func rank(pipeline string, gone bool) int {
	switch {
	case pipeline == "failed":
		return 0
	case pipeline == "partial_failure":
		return 1
	case gone:
		return 2
	case pipeline == "processing":
		return 3
	case pipeline == "queued" || pipeline == "pending":
		return 4
	case pipeline == "complete":
		return 5
	}
	return 6
}

var statusNames = []string{"FAILED", "PARTLY_FAILED", "FILE_GONE", "RUNNING", "WAITING", "DONE", "NOT_APPLICABLE"}

func (c *catalog) episodesOf(series string) []*drawn {
	var out []*drawn
	for _, d := range c.items {
		if d.typ == "episode" && d.series == series {
			out = append(out, d)
		}
	}
	return out
}

func (c *catalog) numbers(series *drawn) store.SeriesNumbers {
	var n store.SeriesNumbers
	seasons := map[int]bool{}
	best := len(statusNames)
	for _, e := range c.episodesOf(series.id) {
		h := c.holder(e)
		n.Episodes++
		if e.season >= 1 {
			seasons[e.season] = true
		}
		if h.hevc {
			n.Ready++
		}
		if h.gone {
			n.Gone++
		}
		if e.original+e.packaged > 0 {
			if n.Bytes == nil {
				n.Bytes = new(int64)
			}
			*n.Bytes += e.original + e.packaged
		}
		best = min(best, rank(e.pipeline, h.gone))
	}
	n.Seasons = int32(len(seasons))
	if n.Episodes == 0 {
		best = rank(series.pipeline, false)
	}
	n.Status = statusNames[best]
	return n
}

// walkOrder are the episodes of a series in the order its page lists them.
func (c *catalog) walkOrder(series string) []string {
	eps := c.episodesOf(series)
	group := func(d *drawn) int {
		switch d.season {
		case 0:
			return 2
		case -1:
			return 1
		}
		return 0
	}
	last := func(n, none int) int {
		if n == none {
			return 1 << 30
		}
		return n
	}
	slices.SortFunc(eps, func(a, b *drawn) int {
		return cmp.Or(cmp.Compare(group(a), group(b)), cmp.Compare(a.season, b.season),
			cmp.Compare(last(a.number, 0), last(b.number, 0)), cmp.Compare(last(a.added, -1), last(b.added, -1)),
			cmp.Compare(a.id, b.id))
	})
	var out []string
	for _, e := range eps {
		out = append(out, e.id)
	}
	return out
}

// picked are the titles of the view and the filter, unordered.
func (c *catalog) picked(f store.TitleFilter) []*drawn {
	var out []*drawn
	for _, d := range c.items {
		inSeries := d.typ == "episode" && d.series != "" || d.typ == "season" && d.parent != ""
		switch f.View {
		case store.ViewMovies:
			if d.typ != "movie" {
				continue
			}
		case store.ViewSeries:
			if d.typ != "series" {
				continue
			}
		case store.ViewOther:
			if d.typ == "movie" || d.typ == "series" || inSeries {
				continue
			}
		}
		if f.Type != "" && d.typ != f.Type {
			continue
		}
		held := func(d *drawn) bool { return strings.Contains(d.title, strings.ToLower(f.Search)) }
		if f.Search != "" && !held(d) && !(f.View == store.ViewSeries && slices.ContainsFunc(c.episodesOf(d.id), held)) {
			continue
		}
		if f.Missing != nil {
			gone := d.gone
			if f.View == store.ViewSeries {
				gone = c.numbers(d).Gone > 0
			}
			if gone != *f.Missing {
				continue
			}
		}
		if f.Year != nil && d.year != int(*f.Year) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// value is what the sort orders the title by, and whether it has it.
func (c *catalog) value(d *drawn, sort string) (int64, string, bool) {
	number := func(n int32) (int64, string, bool) { return int64(n), "", true }
	switch sort {
	case store.TitlesByAdded:
		return int64(d.added), "", d.added >= 0
	case store.TitlesByTitle:
		return 0, d.title, true
	case store.TitlesByYear:
		return int64(d.year), "", d.year > 0
	case store.TitlesByOriginalSize:
		return d.original, "", d.original > 0 && d.typ != "series"
	case store.TitlesByPackageSize:
		return d.packaged, "", d.packaged > 0 && d.typ != "series"
	}
	n := c.numbers(d)
	switch sort {
	case store.TitlesBySeasons:
		return number(n.Seasons)
	case store.TitlesByEpisodes:
		return number(n.Episodes)
	case store.TitlesByReadyEpisodes:
		return number(n.Ready)
	case store.TitlesByGoneEpisodes:
		return number(n.Gone)
	}
	if n.Bytes == nil {
		return 0, "", false
	}
	return *n.Bytes, "", true
}

// ordered are the picked titles as the list orders them: those without the
// value last either way, ties in the order they were added in.
func (c *catalog) ordered(f store.TitleFilter, sort string, descending bool) []string {
	picked := c.picked(f)
	added := func(d *drawn) int {
		if d.added < 0 {
			return 1 << 30
		}
		return d.added
	}
	slices.SortFunc(picked, func(a, b *drawn) int {
		av, as, aok := c.value(a, sort)
		bv, bs, bok := c.value(b, sort)
		if aok != bok {
			if aok {
				return -1
			}
			return 1
		}
		by := 0
		if aok {
			by = cmp.Or(cmp.Compare(av, bv), cmp.Compare(as, bs))
			if descending {
				by = -by
			}
		}
		if sort == store.TitlesByAdded {
			return cmp.Or(by, cmp.Compare(a.id, b.id))
		}
		return cmp.Or(by, cmp.Compare(added(a), added(b)), cmp.Compare(a.id, b.id))
	})
	out := []string{}
	for _, d := range picked {
		out = append(out, d.id)
	}
	return out
}

func openRandom(t *testing.T, seed uint64) (*store.Store, *catalog) {
	t.Helper()
	st := openTitles(t)
	storetest.StatusView(t, st)
	return st, draw(t, st, seed)
}

// K.C33: every sort of every view, both ways, pages every title once, in the
// order the catalog was drawn to have, whatever ties and whatever has no
// value, in pages of any size.
func TestK_C33_EveryViewAndSortPagesEveryTitleOnce(t *testing.T) {
	every := []string{store.TitlesByAdded, store.TitlesByTitle, store.TitlesByYear}
	sizes := []string{store.TitlesByOriginalSize, store.TitlesByPackageSize}
	numbers := []string{store.TitlesBySeasons, store.TitlesByEpisodes, store.TitlesByReadyEpisodes,
		store.TitlesByGoneEpisodes, store.TitlesByEpisodesSize}
	for seed := uint64(1); seed <= 3; seed++ {
		st, c := openRandom(t, seed)
		for view, sorts := range map[string][]string{
			"":               append(slices.Clone(every), sizes...),
			store.ViewMovies: append(slices.Clone(every), sizes...),
			store.ViewOther:  append(slices.Clone(every), sizes...),
			store.ViewSeries: slices.Concat(every, sizes, numbers),
		} {
			for _, sort := range sorts {
				for _, descending := range []bool{false, true} {
					f := store.TitleFilter{View: view}
					o := store.TitleOrder{Sort: sort, Descending: &descending}
					want := c.ordered(f, sort, descending)
					for _, first := range []int32{3, 7, 200} {
						if view == "" && first == 3 {
							continue // more pages than walk reads
						}
						if got := walk(t, st, f, o, first); !slices.Equal(got, want) {
							t.Errorf("seed %d view %q sort %s descending %v by %d:\n%v\nwant\n%v",
								seed, view, sort, descending, first, got, want)
						}
					}
				}
			}
		}
	}
}

// K.C33: the filters of each view, the series view's search by an episode's
// title and its filter by a gone file over the episodes among them; the count
// is of all that match, and a page after a cursor goes on within the filter.
func TestK_C33_TheViewsFilters(t *testing.T) {
	st, c := openRandom(t, 4)
	year := int32(2001)
	yes, no := true, false
	searched := 0
	for _, f := range []store.TitleFilter{
		{View: store.ViewMovies}, {View: store.ViewSeries}, {View: store.ViewOther},
		{View: store.ViewMovies, Search: "amber"}, {View: store.ViewSeries, Search: "quartz"},
		{View: store.ViewSeries, Search: "QUARTZ"}, {View: store.ViewSeries, Search: "cedar"},
		{View: store.ViewOther, Search: "a"}, {Search: "quartz"},
		{View: store.ViewMovies, Missing: &yes}, {View: store.ViewMovies, Missing: &no},
		{View: store.ViewSeries, Missing: &yes}, {View: store.ViewSeries, Missing: &no},
		{View: store.ViewSeries, Missing: &yes, Search: "a"}, {View: store.ViewOther, Missing: &yes},
		{Missing: &yes},
		{View: store.ViewSeries, Year: &year}, {View: store.ViewMovies, Year: &year},
		{View: store.ViewOther, Type: "episode"}, {View: store.ViewOther, Type: "season"},
		{View: store.ViewOther, Type: "movie"}, {View: store.ViewMovies, Type: "movie"},
	} {
		sort := store.TitlesByTitle
		want := c.ordered(f, sort, false)
		asc := false
		got := walk(t, st, f, store.TitleOrder{Sort: sort, Descending: &asc}, 4)
		p := page(t, st, f, store.TitleOrder{Sort: sort, Descending: &asc}, 1, "")
		if !slices.Equal(got, want) || p.Total != int32(len(want)) {
			t.Errorf("%+v: %v of %d, want %v", f, got, p.Total, want)
		}
		if f.Search == "quartz" && f.View == store.ViewSeries {
			searched = len(want)
		}
	}
	// The word is in episodes' titles alone, so the search found series by them.
	if searched == 0 {
		t.Fatal("the drawn catalog has no series with an episode of the word searched")
	}
}

// K.C33: a series' numbers, the status of every title and whether a file is
// gone or a title packaged, an episode another's file covers by that one.
func TestK_C33_StatusesAndSeriesNumbers(t *testing.T) {
	// Every word of the pipeline with a file that is gone, so that the order of
	// the statuses is held wherever two hold.
	goneWith := map[string]bool{}
	for seed := uint64(5); seed <= 10; seed++ {
		st, c := openRandom(t, seed)
		for _, d := range c.items {
			if c.holder(d).gone {
				goneWith[d.pipeline] = true
			}
		}
		statusesAndNumbers(t, st, c)
	}
	if len(goneWith) != 7 {
		t.Fatalf("a file that is gone is drawn with %v alone", goneWith)
	}
}

func statusesAndNumbers(t *testing.T, st *store.Store, c *catalog) {
	t.Helper()
	ctx := context.Background()
	ids := slices.Sorted(maps.Keys(c.by))
	numbers, err := st.SeriesNumbersOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := st.StatusesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := st.FileFactsOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	series, covered := 0, 0
	seen := map[string]bool{}
	for _, id := range ids {
		d := c.by[id]
		h := c.holder(d)
		if got, want := statuses[id], statusNames[rank(d.pipeline, h.gone)]; got != want {
			t.Errorf("%s: status %q, want %q (%s, gone %v)", id, got, want, d.pipeline, h.gone)
		}
		if want := (store.FileFacts{Gone: h.gone, Ready: h.hevc}); facts[id] != want {
			t.Errorf("%s: %+v, want %+v", id, facts[id], want)
		}
		if d.coveredBy != "" {
			covered++
		}
		n, ok := numbers[id]
		if ok != (d.typ == "series") {
			t.Errorf("%s, a %s, has numbers: %v", id, d.typ, ok)
		}
		if !ok {
			continue
		}
		series++
		seen[n.Status] = true
		want := c.numbers(d)
		same := n.Bytes == nil && want.Bytes == nil || n.Bytes != nil && want.Bytes != nil && *n.Bytes == *want.Bytes
		a, b := n, want
		a.Bytes, b.Bytes = nil, nil
		if a != b || !same {
			t.Errorf("%s: %+v (bytes %v), want %+v (bytes %v)", id, n, bytesOf(n.Bytes), want, bytesOf(want.Bytes))
		}
		// Its episodes are those Item.episodeCount counts.
		counts, err := st.EpisodeCounts(ctx, []string{id})
		if err != nil || counts[id] != n.Episodes {
			t.Errorf("%s: %d episodes, episodeCount %d %v", id, n.Episodes, counts[id], err)
		}
	}
	if series != 24 || covered == 0 || len(seen) < 4 {
		t.Fatalf("the drawn catalog shows too little: %d series, %d covered episodes, statuses %v", series, covered, seen)
	}
}

func bytesOf(n *int64) any {
	if n == nil {
		return "none"
	}
	return *n
}

// K.C33: the episodes before and after each, over season gaps, missing numbers,
// numbers used twice and specials; the series of each; nothing for an episode
// of no series. Walked from its first, a series gives every episode once.
func TestK_C33_AnEpisodesSeriesAndNeighbours(t *testing.T) {
	for seed := uint64(1); seed <= 4; seed++ {
		st, c := openRandom(t, seed)
		ctx := context.Background()
		ids := slices.Sorted(maps.Keys(c.by))
		of, err := st.SeriesOf(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		around, err := st.NeighboursOf(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		episodes := 0
		for _, id := range ids {
			d := c.by[id]
			want := ""
			if d.typ == "episode" {
				want = d.series
			}
			if of[id] != want {
				t.Errorf("seed %d %s: series %q, want %q", seed, id, of[id], want)
			}
			if _, ok := around[id]; ok != (want != "") {
				t.Errorf("seed %d %s: neighbours %v", seed, id, ok)
			}
		}
		for _, id := range ids {
			if c.by[id].typ != "series" {
				continue
			}
			want := c.walkOrder(id)
			for i, e := range want {
				n := store.Neighbours{}
				if i > 0 {
					n.Previous = want[i-1]
				}
				if i < len(want)-1 {
					n.Next = want[i+1]
				}
				if around[e] != n {
					t.Errorf("seed %d %s of %v: %+v, want %+v", seed, e, want, around[e], n)
				}
				// Asked alone, an episode has the same neighbours.
				alone, err := st.NeighboursOf(ctx, []string{e})
				if err != nil || alone[e] != n || len(alone) != 1 {
					t.Errorf("seed %d %s alone: %+v %v, want %+v", seed, e, alone, err, n)
				}
				episodes++
			}
		}
		if episodes == 0 {
			t.Fatal("the drawn catalog has no episodes")
		}
	}
}
