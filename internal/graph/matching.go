package graph

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What an admin does about a title's match beside identify: the titles it may be
// matched to, describing it by hand (change K.C8), and answering it (K.C50).

// Matcher finds the titles one may be matched to, and has one described by hand
// (implemented by tmdb).
type Matcher interface {
	// MatchCandidates are at most ten, the best first. words is a title or an
	// id, "" for the title's own names.
	MatchCandidates(ctx context.Context, id, words string, year *int) ([]MatchCandidate, error)
	// DescribeByHand: seen is what the caller saw of the match, nil for one who
	// says nothing of it.
	DescribeByHand(ctx context.Context, id string, on bool, seen *string) error
}

// MatchCandidate is a title of the reference database another may be matched to.
// InLibrary are the ids of the other titles of the catalog matched to it.
type MatchCandidate struct {
	TmdbID               int64
	Title, OriginalTitle string
	Year, Minutes        *int
	Description          string
	PosterURL            string
	InLibrary            []string
}

type matchCandidateResolver struct {
	c  MatchCandidate
	in []*itemResolver
}

func (r *matchCandidateResolver) TmdbID() int32              { return int32(r.c.TmdbID) }
func (r *matchCandidateResolver) Title() string              { return r.c.Title }
func (r *matchCandidateResolver) OriginalTitle() *string     { return orNull(r.c.OriginalTitle) }
func (r *matchCandidateResolver) Year() *int32               { return int32Of(r.c.Year) }
func (r *matchCandidateResolver) Minutes() *int32            { return int32Of(r.c.Minutes) }
func (r *matchCandidateResolver) Description() *string       { return orNull(r.c.Description) }
func (r *matchCandidateResolver) PosterURL() *string         { return orNull(r.c.PosterURL) }
func (r *matchCandidateResolver) InLibrary() []*itemResolver { return r.in }

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func int32Of(n *int) *int32 {
	if n == nil {
		return nil
	}
	v := int32(*n)
	return &v
}

// MatchCandidates is Query.matchCandidates.
func (r *Resolver) MatchCandidates(ctx context.Context, args struct {
	ID    graphql.ID
	Title *string
	Year  *int32
}) ([]*matchCandidateResolver, error) {
	if err := r.allow(ctx, "Query.matchCandidates"); err != nil {
		return nil, err
	}
	if r.svc.Matches == nil {
		return nil, errNotConfigured
	}
	var year *int
	if args.Year != nil {
		y := int(*args.Year)
		year = &y
	}
	found, err := r.svc.Matches.MatchCandidates(ctx, string(args.ID), strDeref(args.Title), year)
	if errors.Is(err, store.ErrEnrichmentUnavailable) {
		log.Printf("graph: the titles %s may be matched to could not be asked for: %v", args.ID, err)
		return nil, enrichmentUnavailable()
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, c := range found {
		ids = append(ids, c.InLibrary...)
	}
	items := map[string]*itemResolver{}
	if len(ids) > 0 {
		list, err := r.listItems(ctx, store.ItemFilter{IDs: ids})
		if err != nil {
			return nil, err
		}
		for _, it := range list {
			items[it.m.ID] = it
		}
	}
	out := make([]*matchCandidateResolver, 0, len(found))
	for _, c := range found {
		n := &matchCandidateResolver{c: c, in: []*itemResolver{}}
		for _, id := range c.InLibrary {
			if it := items[id]; it != nil {
				n.in = append(n.in, it)
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// adminAnswers refuses what says something of a title's file or its match, where
// says is true, to a run of an automation: an automation answers for nobody,
// whatever its commands ask for. Asked before allow, which knows no more than
// whether a command asks for the field.
func adminAnswers(ctx context.Context, what string, says bool) error {
	if p, _ := auth.PrincipalFrom(ctx); says && p != nil && p.Automation != nil {
		return Refused(http.StatusForbidden, "ADMIN_ONLY", "%s is an admin's: an automation answers for nobody. Nothing was changed.", what)
	}
	return nil
}

// AnswerMatch is Mutation.answerMatch.
func (r *Resolver) AnswerMatch(ctx context.Context, args struct {
	ID     graphql.ID
	Seen   string
	Answer string
}) (*matchCheckResolver, error) {
	if err := adminAnswers(ctx, "answerMatch", true); err != nil {
		return nil, err
	}
	if err := r.allow(ctx, "Mutation.answerMatch"); err != nil {
		return nil, err
	}
	id := string(args.ID)
	if err := r.store.AnswerMatch(ctx, id, args.Seen, args.Answer); err != nil {
		return nil, busyError(err)
	}
	checks, err := r.store.MatchChecksOf(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	if checks[id] == nil {
		return nil, fmt.Errorf("the match of %s is answered, and went since", id)
	}
	return &matchCheckResolver{*checks[id]}, nil
}

// DescribeByHand is Mutation.describeByHand.
func (r *Resolver) DescribeByHand(ctx context.Context, args struct {
	ID   graphql.ID
	On   bool
	Seen *string
}) (*itemResolver, error) {
	if err := r.allow(ctx, "Mutation.describeByHand"); err != nil {
		return nil, err
	}
	if r.svc.Matches == nil {
		return nil, errNotConfigured
	}
	if err := r.svc.Matches.DescribeByHand(ctx, string(args.ID), args.On, args.Seen); err != nil {
		return nil, busyError(err)
	}
	it, err := r.store.GetItemBase(ctx, string(args.ID))
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, noSuchItem(string(args.ID))
	}
	return newItemResolver(it, r.store, r.lib), nil
}
