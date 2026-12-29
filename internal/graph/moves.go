package graph

import (
	"context"
	"strings"
	"sync"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/moves"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The operations on the titles that move to another storage (change L.C27 of the
// specification).

// Moves orders the moves (internal/moves).
type Moves interface {
	Plan(ctx context.Context, id, storage string) (*moves.Plan, error)
	Order(ctx context.Context, id, storage, by string) ([]store.StorageMove, error)
	End(ctx context.Context, id string) error
	List(ctx context.Context, item, storage string, f store.MoveFilter) ([]store.StorageMove, int32, *string, error)
	State(ctx context.Context, id, storage string) (state, over string, err error)
}

func moveError(err error) error { return storageError(busyError(pageError(err))) }

// word is a word of a move as its enum writes it: no-room is NO_ROOM.
func word(s string) string { return strings.ToUpper(strings.ReplaceAll(s, "-", "_")) }

type storageMoveResolver struct{ m store.StorageMove }

func moveRows(all []store.StorageMove) []*storageMoveResolver {
	out := make([]*storageMoveResolver, 0, len(all))
	for _, m := range all {
		out = append(out, &storageMoveResolver{m})
	}
	return out
}

func (m *storageMoveResolver) ID() graphql.ID         { return gid(m.m.ID) }
func (m *storageMoveResolver) ItemID() graphql.ID     { return gid(m.m.ItemID) }
func (m *storageMoveResolver) Title() *string         { return m.m.Title }
func (m *storageMoveResolver) From() *string          { return filled(m.m.FromName) }
func (m *storageMoveResolver) To() *string            { return filled(m.m.ToName) }
func (m *storageMoveResolver) State() string          { return word(m.m.State) }
func (m *storageMoveResolver) Reason() *string        { return filled(word(m.m.Reason)) }
func (m *storageMoveResolver) File() *string          { return filled(m.m.File) }
func (m *storageMoveResolver) WaitsFor() *string      { return filled(moves.WaitsFor(m.m)) }
func (m *storageMoveResolver) Done() *string          { return filled(moves.Done(m.m)) }
func (m *storageMoveResolver) Since() graphql.Time    { return graphql.Time{Time: m.m.Since.UTC()} }
func (m *storageMoveResolver) SizeBytes() float64     { return float64(m.m.Bytes) }
func (m *storageMoveResolver) CopiedBytes() float64   { return float64(m.m.Copied) }
func (m *storageMoveResolver) ReadBackBytes() float64 { return float64(m.m.ReadBack) }
func (m *storageMoveResolver) AskedBy() *string       { return filled(m.m.AskedBy) }
func (m *storageMoveResolver) Until() *graphql.Time {
	until := moves.Until(m.m)
	if until == nil {
		return nil
	}
	return &graphql.Time{Time: until.UTC()}
}

type storageMovePageResolver struct {
	rows  []*storageMoveResolver
	total int32
	next  *string
	// what the page was asked with, "" for none
	moves         Moves
	item, storage string

	once        sync.Once // state and over are of one moment
	state, over string
	err         error
}

// stands asks where the title's way to the storage stands, once, and only where the
// query wants it.
func (p *storageMovePageResolver) stands(ctx context.Context) error {
	p.once.Do(func() {
		if p.item != "" && p.storage != "" {
			p.state, p.over, p.err = p.moves.State(ctx, p.item, p.storage)
		}
	})
	return moveError(p.err)
}

func (p *storageMovePageResolver) State(ctx context.Context) (*string, error) {
	err := p.stands(ctx)
	return filled(word(p.state)), err
}

func (p *storageMovePageResolver) Over(ctx context.Context) (*string, error) {
	err := p.stands(ctx)
	return filled(p.over), err
}

func (p *storageMovePageResolver) Rows() []*storageMoveResolver { return p.rows }
func (p *storageMovePageResolver) Total() int32                 { return p.total }
func (p *storageMovePageResolver) NextCursor() *string          { return p.next }

type storageMovePlanResolver struct{ m moves.Plan }

func (p *storageMovePlanResolver) ItemID() graphql.ID { return gid(p.m.ItemID) }
func (p *storageMovePlanResolver) Title() string      { return p.m.Title }
func (p *storageMovePlanResolver) From() *string      { return filled(p.m.From) }
func (p *storageMovePlanResolver) To() string         { return p.m.To }
func (p *storageMovePlanResolver) SizeBytes() float64 { return float64(p.m.Bytes) }
func (p *storageMovePlanResolver) Episodes() int32    { return p.m.Episodes }

type moveArgs struct {
	ItemID  graphql.ID
	Storage string
}

func (r *Resolver) MovePlan(ctx context.Context, args moveArgs) (*storageMovePlanResolver, error) {
	if err := r.allow(ctx, "Query.movePlan"); err != nil {
		return nil, err
	}
	if r.svc.Moves == nil {
		return nil, errNotConfigured
	}
	p, err := r.svc.Moves.Plan(ctx, string(args.ItemID), args.Storage)
	if err != nil {
		return nil, moveError(err)
	}
	return &storageMovePlanResolver{*p}, nil
}

func (r *Resolver) StorageMoves(ctx context.Context, args struct {
	ItemID  *graphql.ID
	Storage *string
	State   *string
	First   *int32
	After   *string
}) (*storageMovePageResolver, error) {
	if err := r.allow(ctx, "Query.storageMoves"); err != nil {
		return nil, err
	}
	if r.svc.Moves == nil {
		return nil, errNotConfigured
	}
	item, on := strDeref(idStr(args.ItemID)), strDeref(args.Storage)
	rows, total, next, err := r.svc.Moves.List(ctx, item, on,
		store.MoveFilter{State: strDeref(lower(args.State)), First: deref32(args.First), After: strDeref(args.After)})
	if err != nil {
		return nil, moveError(err)
	}
	return &storageMovePageResolver{rows: moveRows(rows), total: total, next: next, moves: r.svc.Moves, item: item, storage: on}, nil
}

func (r *Resolver) MoveTitle(ctx context.Context, args moveArgs) ([]*storageMoveResolver, error) {
	if err := r.allow(ctx, "Mutation.moveTitle"); err != nil {
		return nil, err
	}
	if r.svc.Moves == nil {
		return nil, errNotConfigured
	}
	all, err := r.svc.Moves.Order(ctx, string(args.ItemID), args.Storage, auth.Actor(ctx, "katalog-manager"))
	if err != nil {
		return nil, moveError(err)
	}
	return moveRows(all), nil
}

func (r *Resolver) EndMove(ctx context.Context, args struct{ ItemID graphql.ID }) (bool, error) {
	if err := r.allow(ctx, "Mutation.endMove"); err != nil {
		return false, err
	}
	if r.svc.Moves == nil {
		return false, errNotConfigured
	}
	if err := r.svc.Moves.End(ctx, string(args.ItemID)); err != nil {
		return false, moveError(err)
	}
	return true, nil
}
