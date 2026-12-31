package graph

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// What each match of a movie or a series was made by and what speaks against it
// (change K.C48): Item.matchCheck, and the list of the titles to check. The
// name a title was searched by is in no answer: nameDiffers says that it does
// not match.

// The signs that speak against a match, in the order they are answered in.
const (
	signLength = "LENGTH"
	signYear   = "YEAR"
	signName   = "NAME"
)

type matchCheckResolver struct{ c store.MatchCheck }

func (r *matchCheckResolver) Seen() string         { return r.c.Seen }
func (r *matchCheckResolver) Revision() int32      { return r.c.Revision }
func (r *matchCheckResolver) By() *string          { return r.c.By }
func (r *matchCheckResolver) NameDiffers() bool    { return r.c.Name }
func (r *matchCheckResolver) Viewers() int32       { return r.c.Viewers }
func (r *matchCheckResolver) FileMinutes() *int32  { return r.c.FileMinutes }
func (r *matchCheckResolver) MatchMinutes() *int32 { return r.c.MatchMinutes }
func (r *matchCheckResolver) SearchedYear() *int32 { return r.c.SearchedYear }

func (r *matchCheckResolver) At() *graphql.Time {
	if r.c.At == nil {
		return nil
	}
	return &graphql.Time{Time: r.c.At.UTC()}
}

func (r *matchCheckResolver) Answer() *matchAnswerResolver {
	if r.c.Answer == nil {
		return nil
	}
	return &matchAnswerResolver{*r.c.Answer}
}

type matchAnswerResolver struct{ a store.MatchAnswer }

func (r *matchAnswerResolver) Answer() string   { return r.a.Answer }
func (r *matchAnswerResolver) At() graphql.Time { return graphql.Time{Time: r.a.At.UTC()} }

func (r *matchCheckResolver) Signs() []*matchSignResolver {
	out := []*matchSignResolver{}
	if r.c.Length {
		out = append(out, &matchSignResolver{kind: signLength, file: r.c.FileMinutes, match: r.c.MatchMinutes})
	}
	if r.c.Year {
		out = append(out, &matchSignResolver{kind: signYear, file: r.c.SearchedYear, match: r.c.MatchYear})
	}
	if r.c.Name {
		out = append(out, &matchSignResolver{kind: signName})
	}
	return out
}

type matchSignResolver struct {
	kind        string
	file, match *int32
}

func (r *matchSignResolver) Kind() string  { return r.kind }
func (r *matchSignResolver) File() *int32  { return r.file }
func (r *matchSignResolver) Match() *int32 { return r.match }

type matchCheckRowResolver struct {
	item  *itemResolver
	check *matchCheckResolver
}

func (r *matchCheckRowResolver) Item() *itemResolver             { return r.item }
func (r *matchCheckRowResolver) MatchCheck() *matchCheckResolver { return r.check }

type matchCheckPageResolver struct {
	rows []*matchCheckRowResolver
	page store.MatchCheckPage
}

func (p *matchCheckPageResolver) Rows() []*matchCheckRowResolver { return p.rows }
func (p *matchCheckPageResolver) Total() int32                   { return p.page.Total }
func (p *matchCheckPageResolver) NextCursor() *string            { return p.page.NextCursor }

func (r *Resolver) MatchChecks(ctx context.Context, args struct {
	First *int32
	After *string
}) (*matchCheckPageResolver, error) {
	if err := r.allow(ctx, "Query.matchChecks"); err != nil {
		return nil, err
	}
	page, err := r.store.MatchChecks(ctx, deref32(args.First), strDeref(args.After))
	if err != nil {
		return nil, err
	}
	items := make([]*itemResolver, 0, len(page.Rows))
	for _, row := range page.Rows {
		items = append(items, &itemResolver{m: &row.Item.Item, s: r.store, lib: r.lib})
	}
	onePage(items, r.store)
	out := &matchCheckPageResolver{rows: make([]*matchCheckRowResolver, 0, len(items)), page: page}
	for i, row := range page.Rows {
		out.rows = append(out.rows, &matchCheckRowResolver{item: items[i], check: &matchCheckResolver{row.Check}})
	}
	return out, nil
}

// MatchCheck is the title's match with what speaks against it and an admin's
// answer to it; null for a title without one. A list's are read at once.
func (r *itemResolver) MatchCheck(ctx context.Context) (*matchCheckResolver, error) {
	c, err := r.page().matchCheckOf(ctx, r.s, r.m.ID)
	if err != nil || c == nil {
		return nil, err
	}
	return &matchCheckResolver{*c}, nil
}

// matchCheckOf is the match check of the item id of the page, nil without one;
// the page's are read once, from s. A read that panics is the page's error.
func (p *itemSizes) matchCheckOf(ctx context.Context, s *store.Store, id string) (*store.MatchCheck, error) {
	p.checksOnce.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the match checks of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.checks, p.checksErr = nil, fmt.Errorf("the match checks of the page could not be read: %v", v)
			}
		}()
		p.checks, p.checksErr = s.MatchChecksOf(ctx, p.ids)
	})
	return p.checks[id], p.checksErr
}
