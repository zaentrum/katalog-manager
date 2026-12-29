package graph

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The operations on the storages titles are kept on (changes L.C20 to L.C22 of
// the specification).

// Storages does what is asked of the storages (internal/storageops).
type Storages interface {
	List(ctx context.Context) ([]storageops.Shown, error)
	Add(ctx context.Context, volume string, leaveFree *int, by string) (*storageops.Shown, error)
	Update(ctx context.Context, name string, c store.StorageChange, by string) (*storageops.Shown, error)
	PassPlan(ctx context.Context, name, to string) (*storageops.PassPlan, error)
	Remove(ctx context.Context, name, by string) error
	TakePlace(ctx context.Context, w storageops.Wanted) (*storageops.Place, error)
}

// storageError is err as the API answers it: a refusal with its code and
// sentence.
func storageError(err error) error {
	var no *storage.Refused
	if errors.As(err, &no) {
		return Refused(no.Status, no.Code, "%s", no.Message)
	}
	return err
}

// ---- Storage ----

type storageResolver struct {
	m   storageops.Shown
	ops Storages
}

// of is v where the storage has its fields, null with one storage.
func of[T any](s *storageResolver, v T) *T {
	if !s.m.Fields {
		return nil
	}
	return &v
}

func (s *storageResolver) Name() string      { return s.m.Name }
func (s *storageResolver) NewTitles() *bool  { return of(s, s.m.NewTitles) }
func (s *storageResolver) LeaveFree() *int32 { return of(s, int32(s.m.LeaveFree)) }
func (s *storageResolver) WhenFull() *string { return of(s, s.m.WhenFull) }

func (s *storageResolver) FinishedTo() *string { return of(s, s.m.FinishedTo) }

// ToGo and NotMoved are null while the storage's finished titles stay.
func (s *storageResolver) ToGo() *int32 {
	if s.m.Passing == nil {
		return nil
	}
	return &s.m.Passing.ToGo
}

func (s *storageResolver) NotMoved() *int32 {
	if s.m.Passing == nil {
		return nil
	}
	return &s.m.Passing.Stay
}

type storagePassPlanResolver struct{ m storageops.PassPlan }

func (p *storagePassPlanResolver) To() string         { return p.m.To }
func (p *storagePassPlanResolver) Titles() int32      { return p.m.Titles }
func (p *storagePassPlanResolver) SizeBytes() float64 { return float64(p.m.Bytes) }
func (p *storagePassPlanResolver) FreeBytes() float64 { return float64(p.m.Free) }
func (p *storagePassPlanResolver) Fits() bool         { return p.m.Fits }

// PassPlan is what the storage's finished titles going to the storage to would come to.
func (s *storageResolver) PassPlan(ctx context.Context, args struct{ To *string }) (*storagePassPlanResolver, error) {
	if args.To == nil || !s.m.Fields {
		return nil, nil
	}
	p, err := s.ops.PassPlan(ctx, s.m.Name, *args.To)
	if err != nil || p == nil {
		return nil, storageError(err)
	}
	return &storagePassPlanResolver{*p}, nil
}

// State is the state as the enum writes it: nearly-full is NEARLY_FULL.
func (s *storageResolver) State() *string {
	return of(s, strings.ToUpper(strings.ReplaceAll(s.m.State.Word, "-", "_")))
}

func (s *storageResolver) Since() *graphql.Time {
	return of(s, graphql.Time{Time: s.m.State.Since.UTC()})
}

// known is n in bytes, null where the storage never said its size.
func (s *storageResolver) known(n int64) *float64 {
	if s.m.State.Size == 0 {
		return nil
	}
	f := float64(n)
	return &f
}

func (s *storageResolver) SizeBytes() *float64     { return s.known(s.m.State.Size) }
func (s *storageResolver) FreeBytes() *float64     { return s.known(s.m.State.Free) }
func (s *storageResolver) PromisedBytes() *float64 { return of(s, float64(s.m.Use.Promised)) }
func (s *storageResolver) Movies() int32           { return s.m.Use.Movies }
func (s *storageResolver) Series() int32           { return s.m.Use.Series }
func (s *storageResolver) Episodes() int32         { return s.m.Use.Episodes }
func (s *storageResolver) Titles() int32           { return s.m.Use.Movies + s.m.Use.Series + s.m.Use.Episodes }

// Fingerprint names what an admin set of the storage.
func (s *storageResolver) Fingerprint() string {
	return fmt.Sprintf("%t %d %s %s", s.m.NewTitles, s.m.LeaveFree, s.m.WhenFull, s.m.FinishedTo)
}

// UnchangedSince reports whether the storage still has the fingerprint.
func (s *storageResolver) UnchangedSince(args struct{ Fingerprint *string }) bool {
	return args.Fingerprint != nil && *args.Fingerprint == s.Fingerprint()
}

// ---- StoragePlace ----

type storagePlaceResolver struct {
	m   *storageops.Place
	cfg config.Config
}

func filled(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (p *storagePlaceResolver) ID() *graphql.ID {
	if p.m.ID == "" {
		return nil
	}
	id := gid(p.m.ID)
	return &id
}
func (p *storagePlaceResolver) Storage() *string { return filled(p.m.Storage) }
func (p *storagePlaceResolver) Folder(ctx context.Context) (*string, error) {
	return filenames.PathOf(ctx, "StoragePlace.folder", filled(p.m.Folder))
}

// FolderName is the folder by its name, whoever asks: an addon that mounts the
// storages elsewhere copies to its own place of it (L.C41).
func (p *storagePlaceResolver) FolderName() *string {
	if p.m.Folder == "" {
		return nil
	}
	return filled(p.cfg.NameOf(p.m.Folder))
}
func (p *storagePlaceResolver) Waits() *string {
	return filled(strings.ToUpper(strings.ReplaceAll(p.m.Waits, "-", "_")))
}

// ---- Item.storage ----

// Storage is the name of the storage the title is kept on; null with one. A
// list's are read at once.
func (r *itemResolver) Storage(ctx context.Context) (*string, error) {
	set := r.lib.Set()
	if !set.Several() {
		return nil, nil
	}
	name, err := r.page().storageOf(ctx, r.s, r.m.ID)
	return filled(name), err
}

// storageOf is the name of the storage of the item id of the page, "" for an
// item that has none; the page's are read once, from s. A read that panics is
// the page's error.
func (p *itemSizes) storageOf(ctx context.Context, s *store.Store, id string) (string, error) {
	p.storagesOnce.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the storages of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.storages, p.storagesErr = nil, fmt.Errorf("the storages of the page could not be read: %v", v)
			}
		}()
		p.storages, p.storagesErr = s.StoragesOf(ctx, p.ids)
	})
	return p.storages[id], p.storagesErr
}

// ---- operations ----

func (r *Resolver) Storages(ctx context.Context) ([]*storageResolver, error) {
	if err := r.allow(ctx, "Query.storages"); err != nil {
		return nil, err
	}
	if r.svc.Storages == nil {
		return nil, errNotConfigured
	}
	all, err := r.svc.Storages.List(ctx)
	if err != nil {
		return nil, storageError(err)
	}
	out := make([]*storageResolver, 0, len(all))
	for _, s := range all {
		out = append(out, &storageResolver{s, r.svc.Storages})
	}
	return out, nil
}

// Storage is the storage of the name; null for none.
func (r *Resolver) Storage(ctx context.Context, args struct{ Name string }) (*storageResolver, error) {
	if err := r.allow(ctx, "Query.storage"); err != nil {
		return nil, err
	}
	all, err := r.Storages(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range all {
		if s.m.Name == args.Name {
			return s, nil
		}
	}
	return nil, nil
}

func (r *Resolver) AddStorage(ctx context.Context, args struct {
	Volume    string
	LeaveFree *int32
}) (*storageResolver, error) {
	if err := r.allow(ctx, "Mutation.addStorage"); err != nil {
		return nil, err
	}
	if r.svc.Storages == nil {
		return nil, errNotConfigured
	}
	s, err := r.svc.Storages.Add(ctx, args.Volume, intOf(args.LeaveFree), auth.Actor(ctx, "katalog-manager"))
	if err != nil {
		return nil, storageError(err)
	}
	return &storageResolver{*s, r.svc.Storages}, nil
}

func (r *Resolver) UpdateStorage(ctx context.Context, args struct {
	Name       string
	NewTitles  *bool
	LeaveFree  *int32
	WhenFull   *string
	FinishedTo *string
}) (*storageResolver, error) {
	if err := r.allow(ctx, "Mutation.updateStorage"); err != nil {
		return nil, err
	}
	if r.svc.Storages == nil {
		return nil, errNotConfigured
	}
	if args.NewTitles != nil && !*args.NewTitles {
		return nil, Refused(400, storage.RefusedBadInput, "newTitles is true alone: give the new titles to another storage.")
	}
	s, err := r.svc.Storages.Update(ctx, args.Name, store.StorageChange{NewTitles: args.NewTitles != nil,
		LeaveFree: intOf(args.LeaveFree), WhenFull: args.WhenFull, FinishedTo: args.FinishedTo}, auth.Actor(ctx, "katalog-manager"))
	if err != nil {
		return nil, storageError(busyError(err))
	}
	return &storageResolver{*s, r.svc.Storages}, nil
}

func (r *Resolver) RemoveStorage(ctx context.Context, args struct{ Name string }) (bool, error) {
	if err := r.allow(ctx, "Mutation.removeStorage"); err != nil {
		return false, err
	}
	if r.svc.Storages == nil {
		return false, errNotConfigured
	}
	if err := r.svc.Storages.Remove(ctx, args.Name, auth.Actor(ctx, "katalog-manager")); err != nil {
		return false, storageError(err)
	}
	return true, nil
}

func (r *Resolver) TakePlace(ctx context.Context, args struct {
	Kind    *string
	ItemID  *graphql.ID
	Use     string
	Bytes   float64
	Promise *bool
	Renew   *graphql.ID
}) (*storagePlaceResolver, error) {
	if err := r.allow(ctx, "Mutation.takePlace"); err != nil {
		return nil, err
	}
	if r.svc.Storages == nil {
		return nil, errNotConfigured
	}
	size := int64(-1) // none, which is refused
	if args.Bytes >= 0 && args.Bytes < 1<<62 {
		size = int64(args.Bytes)
	}
	p, err := r.svc.Storages.TakePlace(ctx, storageops.Wanted{Kind: strings.ToLower(strDeref(args.Kind)),
		ItemID: strDeref(idStr(args.ItemID)), Use: strings.ToLower(args.Use), Bytes: size,
		Promise: args.Promise == nil || *args.Promise, Renew: strDeref(idStr(args.Renew)), By: auth.Actor(ctx, "")})
	if err != nil {
		return nil, storageError(err)
	}
	return &storagePlaceResolver{p, r.cfg}, nil
}

func intOf(n *int32) *int {
	if n == nil {
		return nil
	}
	i := int(*n)
	return &i
}
