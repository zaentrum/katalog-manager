package graph

import (
	"context"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// The catalog's list of titles (GraphQL titles): a page of the items a filter
// picks, of every item or of one view of the console (movies, series, other),
// in one of its orders, after a cursor, with how many it picks in all. items
// stays beside it for its callers.

type titlesArgs struct {
	Search      *string
	Type        *string
	Genre       *string
	Year        *int32
	HasOriginal *bool
	Missing     *bool
	Library     *graphql.ID
	Match       *string
	View        *string
	Gaps        *string
	Check       *string
	Sort        *string
	Descending  *bool
	First       *int32
	After       *string
}

type titlePageResolver struct {
	rows []*itemResolver
	page store.TitlePage
}

func (p *titlePageResolver) Rows() []*itemResolver { return p.rows }
func (p *titlePageResolver) Total() int32          { return p.page.Total }
func (p *titlePageResolver) NextCursor() *string   { return p.page.NextCursor }

func (r *Resolver) Titles(ctx context.Context, args titlesArgs) (*titlePageResolver, error) {
	if err := r.allow(ctx, "Query.titles"); err != nil {
		return nil, err
	}
	page, err := r.store.Titles(ctx, store.TitleFilter{
		Search: strDeref(args.Search), Type: strDeref(args.Type), Genre: strDeref(args.Genre), Year: args.Year,
		HasOriginal: args.HasOriginal, Missing: args.Missing, Library: strDeref(idStr(args.Library)),
		Match: strDeref(args.Match), View: strDeref(args.View), Gaps: strDeref(args.Gaps),
		Check: strDeref(args.Check),
	}, store.TitleOrder{Sort: strDeref(args.Sort), Descending: args.Descending},
		deref32(args.First), strDeref(args.After))
	if err != nil {
		return nil, err
	}
	return &titlePageResolver{rows: newItemResolvers(page.Rows, r.store, r.lib), page: page}, nil
}

// Match is the title's match: MATCHED or NOT_MATCHED, an episode's its
// series'; null for an item that is no movie, series or episode, and for an
// episode of no series. A list's matches are read at once.
func (r *itemResolver) Match(ctx context.Context) (*string, error) {
	m, ok, err := r.page().matchOf(ctx, r.s, r.m.ID)
	if err != nil || !ok {
		return nil, err
	}
	return &m, nil
}
