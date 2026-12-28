package graph

import (
	"context"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// The episodes a series lacks (K.C40): Item.gapCount and Item.episodeList,
// each read for a page of items at once, as a series' numbers are, and the
// list of every missing episode (episodeGaps).

// seriesGaps is a series' list in short; nil on every other type, and of a
// page that could not be read.
func (r *itemResolver) seriesGaps(ctx context.Context) (*store.SeriesGaps, error) {
	if !r.isA("series") {
		return nil, nil
	}
	p := r.page()
	g, ok, err := p.views.gaps.of("episode lists", p.ids, r.m.ID, func() (map[string]store.SeriesGaps, error) {
		return r.s.SeriesGapsOf(ctx, p.ids)
	})
	if !ok {
		return nil, err
	}
	return &g, nil
}

// GapCount is how many of a series' episodes are missing; null where the
// number is unknown.
func (r *itemResolver) GapCount(ctx context.Context) (*int32, error) {
	g, err := r.seriesGaps(ctx)
	if g == nil {
		return nil, err
	}
	return g.Gaps, nil
}

// EpisodeList is a series' list of episodes.
func (r *itemResolver) EpisodeList(ctx context.Context) (*episodeListResolver, error) {
	g, err := r.seriesGaps(ctx)
	if g == nil {
		return nil, err
	}
	return &episodeListResolver{item: r, g: *g}, nil
}

type episodeListResolver struct {
	item *itemResolver
	g    store.SeriesGaps
}

func (l *episodeListResolver) State() string { return l.g.State }

func (l *episodeListResolver) ReadAt() *graphql.Time {
	if l.g.ReadAt == nil {
		return nil
	}
	return &graphql.Time{Time: l.g.ReadAt.UTC()}
}

// episodes are the listed episodes that are not there and the episodes that
// are not listed, of every series of the page at once.
func (l *episodeListResolver) episodes(ctx context.Context) (store.EpisodeList, error) {
	p := l.item.page()
	e, _, err := p.views.lists.of("listed episodes", p.ids, l.item.m.ID, func() (map[string]store.EpisodeList, error) {
		return l.item.s.EpisodeListsOf(ctx, p.ids)
	})
	return e, err
}

func (l *episodeListResolver) Absent(ctx context.Context) ([]*absentResolver, error) {
	e, err := l.episodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*absentResolver, len(e.Absent))
	for i := range e.Absent {
		out[i] = &absentResolver{e.Absent[i]}
	}
	return out, nil
}

func (l *episodeListResolver) Unlisted(ctx context.Context) ([]graphql.ID, error) {
	e, err := l.episodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]graphql.ID, len(e.Unlisted))
	for i, id := range e.Unlisted {
		out[i] = graphql.ID(id)
	}
	return out, nil
}

type episodeGapsArgs struct {
	Search     *string
	Library    *graphql.ID
	Series     *graphql.ID
	Sort       *string
	Descending *bool
	First      *int32
	After      *string
}

type episodeGapPageResolver struct {
	rows []*episodeGapResolver
	page store.EpisodeGapPage
}

func (p *episodeGapPageResolver) Rows() []*episodeGapResolver { return p.rows }
func (p *episodeGapPageResolver) Total() int32                { return p.page.Total }
func (p *episodeGapPageResolver) UnknownSeries() int32        { return p.page.UnknownSeries }
func (p *episodeGapPageResolver) NextCursor() *string         { return p.page.NextCursor }

type episodeGapResolver struct {
	g      store.EpisodeGap
	series *itemResolver
}

func (g *episodeGapResolver) Series() *itemResolver { return g.series }
func (g *episodeGapResolver) SeasonNumber() int32   { return g.g.Season }
func (g *episodeGapResolver) EpisodeNumber() int32  { return g.g.Episode }
func (g *episodeGapResolver) Title() *string        { return g.g.Title }
func (g *episodeGapResolver) AirDate() string       { return g.g.AirDate }

// EpisodeGaps is a page of the missing episodes, their series read as one page
// of items.
func (r *Resolver) EpisodeGaps(ctx context.Context, args episodeGapsArgs) (*episodeGapPageResolver, error) {
	if err := r.allow(ctx, "Query.episodeGaps"); err != nil {
		return nil, err
	}
	page, err := r.store.EpisodeGaps(ctx, store.GapFilter{
		Search: strDeref(args.Search), Library: strDeref(idStr(args.Library)), Series: strDeref(idStr(args.Series)),
	}, store.GapOrder{Sort: strDeref(args.Sort), Descending: args.Descending}, deref32(args.First), strDeref(args.After))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, g := range page.Rows {
		ids = append(ids, g.Series)
	}
	items, err := r.store.ItemsBase(ctx, ids)
	if err != nil {
		return nil, err
	}
	series := map[string]*itemResolver{}
	var of []*itemResolver
	out := &episodeGapPageResolver{page: page, rows: make([]*episodeGapResolver, 0, len(page.Rows))}
	for _, g := range page.Rows {
		s := series[g.Series]
		if s == nil {
			m, ok := items[g.Series]
			if !ok {
				continue // removed since the page was read
			}
			s = &itemResolver{m: m, s: r.store, lib: r.lib}
			series[g.Series], of = s, append(of, s)
		}
		out.rows = append(out.rows, &episodeGapResolver{g: g, series: s})
	}
	onePage(of, r.store)
	return out, nil
}

type absentResolver struct{ e store.AbsentEpisode }

func (a *absentResolver) SeasonNumber() int32  { return a.e.Season }
func (a *absentResolver) EpisodeNumber() int32 { return a.e.Episode }
func (a *absentResolver) Title() *string       { return a.e.Title }
func (a *absentResolver) AirDate() *string     { return a.e.AirDate }
func (a *absentResolver) Aired() bool          { return a.e.Aired }
