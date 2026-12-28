package graph

import (
	"context"
	"time"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/zaentrum/katalog-manager/internal/config"
)

// LeftoverKeeper lists and removes what lies on disk of titles and extras the
// catalog has no more. Implemented by itemactions.
type LeftoverKeeper interface {
	// Leftovers is a page of them, of the id titleID alone unless that is "".
	// It changes nothing.
	Leftovers(ctx context.Context, titleID string, first, offset int32) (LeftoverPage, error)
	// RemoveLeftovers deletes the removable ones of the id titleID.
	RemoveLeftovers(ctx context.Context, titleID string) (LeftoverRemoval, error)
}

// Leftover is a handoff or a package folder on disk of a title or an extra the
// catalog has no more, in the state State (the enum LeftoverState). Title and
// RemovedAt are of its removal, nil when the catalog has none; SizeBytes is
// nil where the folder could not be read whole.
type Leftover struct {
	TitleID, Kind, Path, State string
	Title, Detail              *string
	RemovedAt                  *time.Time
	SizeBytes                  *int64
}

// LeftoverPage is a page of the leftovers, of Total, with the folders that
// could not be read.
type LeftoverPage struct {
	Rows   []Leftover
	Total  int32
	Unread []string
}

// LeftoverRemoval is what removing an id's leftovers did, with the folders that
// could not be read: what they hold of the id is neither removed nor kept.
type LeftoverRemoval struct {
	Removed int32
	Bytes   int64
	Kept    []Leftover
	Unread  []string
}

// Leftovers is Query.leftovers.
func (r *Resolver) Leftovers(ctx context.Context, args struct {
	TitleID *graphql.ID
	First   *int32
	Offset  *int32
}) (*leftoverPageResolver, error) {
	if err := r.allow(ctx, "Query.leftovers"); err != nil {
		return nil, err
	}
	if r.svc.Leftovers == nil {
		return nil, errNotConfigured
	}
	id := ""
	if args.TitleID != nil {
		id = string(*args.TitleID)
	}
	p, err := r.svc.Leftovers.Leftovers(ctx, id, deref32(args.First), deref32(args.Offset))
	if err != nil {
		return nil, err
	}
	return &leftoverPageResolver{m: p, cfg: r.cfg}, nil
}

// RemoveLeftovers is Mutation.removeLeftovers.
func (r *Resolver) RemoveLeftovers(ctx context.Context, args struct{ TitleID graphql.ID }) (*leftoverRemovalResolver, error) {
	if err := r.allow(ctx, "Mutation.removeLeftovers"); err != nil {
		return nil, err
	}
	if r.svc.Leftovers == nil {
		return nil, errNotConfigured
	}
	res, err := r.svc.Leftovers.RemoveLeftovers(ctx, string(args.TitleID))
	if err != nil {
		return nil, busyError(err)
	}
	return &leftoverRemovalResolver{m: res, cfg: r.cfg}, nil
}

type leftoverResolver struct {
	m   Leftover
	cfg config.Config
}

func (r *leftoverResolver) Storage() *string {
	on, _ := onStorage(r.cfg, r.m.Path)
	return on
}

func (r *leftoverResolver) StoragePath() string {
	_, within := onStorage(r.cfg, r.m.Path)
	return within
}

func (r *leftoverResolver) TitleID() graphql.ID { return graphql.ID(r.m.TitleID) }
func (r *leftoverResolver) Title() *string      { return r.m.Title }
func (r *leftoverResolver) Kind() string        { return r.m.Kind }
func (r *leftoverResolver) Path() string        { return r.m.Path }
func (r *leftoverResolver) State() string       { return r.m.State }
func (r *leftoverResolver) Detail() *string     { return sentenceOf(r.cfg, r.m.Detail) }

func (r *leftoverResolver) RemovedAt() *graphql.Time {
	if r.m.RemovedAt == nil {
		return nil
	}
	return &graphql.Time{Time: r.m.RemovedAt.UTC()}
}

func (r *leftoverResolver) SizeBytes() *float64 {
	if r.m.SizeBytes == nil {
		return nil
	}
	b := float64(*r.m.SizeBytes)
	return &b
}

func leftoverResolvers(cfg config.Config, of []Leftover) []*leftoverResolver {
	out := make([]*leftoverResolver, len(of))
	for i, l := range of {
		out[i] = &leftoverResolver{m: l, cfg: cfg}
	}
	return out
}

// writtenAll are folders, each in one text.
func writtenAll(cfg config.Config, paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, inOneText(cfg, p))
	}
	return out
}

type leftoverPageResolver struct {
	m   LeftoverPage
	cfg config.Config
}

func (r *leftoverPageResolver) Rows() []*leftoverResolver { return leftoverResolvers(r.cfg, r.m.Rows) }
func (r *leftoverPageResolver) Total() int32              { return r.m.Total }
func (r *leftoverPageResolver) Unread() []string          { return append([]string{}, r.m.Unread...) }
func (r *leftoverPageResolver) UnreadFolders() []string   { return writtenAll(r.cfg, r.m.Unread) }

type leftoverRemovalResolver struct {
	m   LeftoverRemoval
	cfg config.Config
}

func (r *leftoverRemovalResolver) Removed() int32 { return r.m.Removed }
func (r *leftoverRemovalResolver) Bytes() float64 { return float64(r.m.Bytes) }
func (r *leftoverRemovalResolver) Kept() []*leftoverResolver {
	return leftoverResolvers(r.cfg, r.m.Kept)
}
func (r *leftoverRemovalResolver) Unread() []string        { return append([]string{}, r.m.Unread...) }
func (r *leftoverRemovalResolver) UnreadFolders() []string { return writtenAll(r.cfg, r.m.Unread) }
