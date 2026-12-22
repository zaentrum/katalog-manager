package graph

import (
	"context"
	"sync"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What the library takes on disk, added up from what the catalog has recorded
// (internal/store/storage.go).

// LibraryStorage resolves Query.libraryStorage. Nothing is added up until a
// field asks for it.
func (r *Resolver) LibraryStorage(ctx context.Context) (*libraryStorageResolver, error) {
	if err := r.allow(ctx, "Query.libraryStorage"); err != nil {
		return nil, err
	}
	return &libraryStorageResolver{s: r.store}, nil
}

type libraryStorageResolver struct {
	s    *store.Store
	once sync.Once
	m    store.LibraryStorage
	err  error
}

// sums adds the library up, once, for the fields that say it: a request for a
// further page of the titles alone doesn't.
func (r *libraryStorageResolver) sums(ctx context.Context) (store.LibraryStorage, error) {
	r.once.Do(func() { r.m, r.err = r.s.LibraryStorage(ctx) })
	return r.m, r.err
}

func (r *libraryStorageResolver) PackagesBytes(ctx context.Context) (float64, error) {
	m, err := r.sums(ctx)
	return float64(m.PackagesBytes), err
}

func (r *libraryStorageResolver) OriginalsBytes(ctx context.Context) (float64, error) {
	m, err := r.sums(ctx)
	return float64(m.OriginalsBytes), err
}

func (r *libraryStorageResolver) ExtrasBytes(ctx context.Context) (float64, error) {
	m, err := r.sums(ctx)
	return float64(m.ExtrasBytes), err
}

func (r *libraryStorageResolver) Titles(ctx context.Context) (int32, error) {
	m, err := r.sums(ctx)
	return int32(m.Titles), err
}

func (r *libraryStorageResolver) Unsized(ctx context.Context) (int32, error) {
	m, err := r.sums(ctx)
	return int32(m.Unsized), err
}

// Largest reads a page of the movies and shows by what they take.
func (r *libraryStorageResolver) Largest(ctx context.Context, args struct{ Limit, Offset *int32 }) ([]*storageTitleResolver, error) {
	titles, err := r.s.LargestTitles(ctx, deref32(args.Limit), deref32(args.Offset))
	if err != nil {
		return nil, err
	}
	out := make([]*storageTitleResolver, len(titles))
	for i, t := range titles {
		out[i] = &storageTitleResolver{m: t}
	}
	return out, nil
}

type storageTitleResolver struct{ m store.StorageTitle }

func (r *storageTitleResolver) ID() graphql.ID        { return graphql.ID(r.m.ID) }
func (r *storageTitleResolver) Title() string         { return r.m.Title }
func (r *storageTitleResolver) Type() string          { return r.m.Type }
func (r *storageTitleResolver) Year() *int32          { return r.m.Year }
func (r *storageTitleResolver) PackageBytes() float64 { return float64(r.m.PackageBytes) }
func (r *storageTitleResolver) OriginalBytes() float64 {
	return float64(r.m.OriginalBytes)
}
func (r *storageTitleResolver) TotalBytes() float64 {
	return float64(r.m.PackageBytes + r.m.OriginalBytes)
}
func (r *storageTitleResolver) Unsized() int32 { return int32(r.m.Unsized) }
