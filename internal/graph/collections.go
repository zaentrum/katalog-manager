package graph

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The operations on collections (change L.C12 of the specification): every one
// an admin's, and none deletes a title or a file.

// collectionRefusals are the sentences of the refusals (the specification's
// section Words; COLLECTION_CHANGED says what LIBRARY_CHANGED says of a
// library), and the status a REST route would answer them with.
var collectionRefusals = map[string]struct {
	status   int
	sentence string
}{
	store.RefusedCollectionName: {http.StatusBadRequest, "Give the collection a name of 1 to 120 characters."},
	store.RefusedCollectionNameTaken: {http.StatusConflict,
		"A collection with this name already exists. Choose another name."},
	store.RefusedCollectionDescription: {http.StatusBadRequest, "A description has 2,000 characters at most."},
	store.RefusedCollectionTitleKind:   {http.StatusBadRequest, "A collection holds movies and shows, not single episodes."},
	store.RefusedCollectionLimit:       {http.StatusConflict, "A collection holds 500 titles at most."},
	store.RefusedCollectionNoSeries: {http.StatusConflict,
		"Only a collection the catalog made from a series of films can be handed back."},
	store.RefusedCollectionChanged: {http.StatusConflict,
		"This collection was changed meanwhile. Nothing was changed now. Look at it again."},
}

// collectionError is err as the API answers it: a refusal with its code and
// sentence.
func collectionError(err error) error {
	var no *store.CollectionRefused
	switch {
	case errors.As(err, &no) && no.Code == store.RefusedNotFound:
		return Refused(http.StatusNotFound, no.Code, "%s", no.What)
	case errors.As(err, &no):
		r := collectionRefusals[no.Code]
		return Refused(r.status, no.Code, "%s", r.sentence)
	case errors.Is(err, store.ErrNoCollections):
		log.Print(err)
		return Refused(http.StatusServiceUnavailable, "UNAVAILABLE",
			"The catalog's collections can't be changed until its database is updated.")
	case errors.Is(err, store.ErrBadCursor):
		return pageError(err)
	}
	return busyError(err)
}

// ---- Collection ----

type collectionResolver struct {
	m   *store.Collection
	s   *store.Store
	lib library.Paths
}

func (c *collectionResolver) ID() graphql.ID           { return gid(c.m.ID) }
func (c *collectionResolver) Name() string             { return c.m.Name }
func (c *collectionResolver) Description() *string     { return c.m.Description }
func (c *collectionResolver) MadeBy() string           { return strings.ToUpper(c.m.MadeBy) }
func (c *collectionResolver) Titles() int32            { return c.m.Titles }
func (c *collectionResolver) ModifiedAt() graphql.Time { return graphql.Time{Time: c.m.ModifiedAt} }
func (c *collectionResolver) Added() *int32            { return c.m.Added }
func (c *collectionResolver) PosterURL() *string       { return c.picture(c.m.Poster, "poster") }
func (c *collectionResolver) BackdropURL() *string     { return c.picture(c.m.Backdrop, "backdrop") }

// picture is the URL of the picture of the kind, nil without one.
func (c *collectionResolver) picture(has bool, kind string) *string {
	if !has {
		return nil
	}
	u := "/api/manage/artwork/collection/" + c.m.ID + "/" + kind
	return &u
}

func (c *collectionResolver) Items(ctx context.Context) ([]*itemResolver, error) {
	rows, err := c.s.CollectionTitles(ctx, c.m.ID)
	if err != nil {
		return nil, err
	}
	return newItemResolvers(rows, c.s, c.lib), nil
}

func (c *collectionResolver) Fingerprint(ctx context.Context) (string, error) {
	ids, err := c.s.CollectionTitleIDs(ctx, c.m.ID)
	if err != nil {
		return "", err
	}
	return c.m.Fingerprint(ids), nil
}

func (c *collectionResolver) UnchangedSince(ctx context.Context, args struct{ Fingerprint *string }) (bool, error) {
	if args.Fingerprint == nil {
		return false, nil
	}
	now, err := c.Fingerprint(ctx)
	return now == *args.Fingerprint, err
}

type collectionPageResolver struct {
	rows  []*collectionResolver
	total int32
	next  *string
}

func (p *collectionPageResolver) Rows() []*collectionResolver { return p.rows }
func (p *collectionPageResolver) Total() int32                { return p.total }
func (p *collectionPageResolver) NextCursor() *string         { return p.next }

func (r *Resolver) collectionOf(c *store.Collection) *collectionResolver {
	if c == nil {
		return nil
	}
	return &collectionResolver{m: c, s: r.store, lib: r.lib}
}

// ---- Queries ----

func (r *Resolver) Collections(ctx context.Context, args struct {
	Search     *string
	By         *string
	Sort       *string
	Descending *bool
	First      *int32
	After      *string
}) (*collectionPageResolver, error) {
	if err := r.allow(ctx, "Query.collections"); err != nil {
		return nil, err
	}
	found, total, next, err := r.store.Collections(ctx, store.CollectionFilter{
		Search: strDeref(args.Search), By: strings.ToLower(strDeref(args.By)), Sort: strings.ToLower(strDeref(args.Sort)),
		Descending: args.Descending != nil && *args.Descending, First: deref32(args.First), After: strDeref(args.After),
	})
	if err != nil {
		return nil, collectionError(err)
	}
	page := &collectionPageResolver{rows: make([]*collectionResolver, 0, len(found)), total: total, next: next}
	for _, c := range found {
		page.rows = append(page.rows, r.collectionOf(c))
	}
	return page, nil
}

func (r *Resolver) Collection(ctx context.Context, args struct{ ID graphql.ID }) (*collectionResolver, error) {
	if err := r.allow(ctx, "Query.collection"); err != nil {
		return nil, err
	}
	c, err := r.store.Collection(ctx, string(args.ID))
	if err != nil {
		return nil, err
	}
	return r.collectionOf(c), nil
}

// Collections are the collections the item is in, by name; read with its page.
func (r *itemResolver) Collections(ctx context.Context) ([]*collectionResolver, error) {
	found, err := r.page().collectionsOf(ctx, r.s, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*collectionResolver, 0, len(found))
	for _, c := range found {
		out = append(out, &collectionResolver{m: c, s: r.s, lib: r.lib})
	}
	return out, nil
}

// ---- Mutations ----

// changed answers a change of a collection, and says in the log who made it.
func (r *Resolver) changed(c *store.Collection, err error, what, by string) (*collectionResolver, error) {
	if err != nil {
		return nil, collectionError(err)
	}
	log.Printf("collections: %s %s by %s", c.ID, what, by)
	return r.collectionOf(c), nil
}

func (r *Resolver) CreateCollection(ctx context.Context, args struct {
	Name        string
	Description *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.createCollection"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.CreateCollection(ctx, args.Name, args.Description, by)
	return r.changed(c, err, "made", by)
}

func (r *Resolver) UpdateCollection(ctx context.Context, args struct {
	ID          graphql.ID
	Name        *string
	Description *string
	Fingerprint *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.updateCollection"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.UpdateCollection(ctx, string(args.ID), args.Name, args.Description, by, args.Fingerprint)
	return r.changed(c, err, "saved", by)
}

func (r *Resolver) AddToCollection(ctx context.Context, args struct {
	ID          graphql.ID
	ItemIds     []graphql.ID
	Fingerprint *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.addToCollection"); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(args.ItemIds))
	for _, id := range args.ItemIds {
		ids = append(ids, string(id))
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.AddToCollection(ctx, string(args.ID), ids, by, args.Fingerprint)
	return r.changed(c, err, "had titles added", by)
}

func (r *Resolver) RemoveFromCollection(ctx context.Context, args struct {
	ID          graphql.ID
	ItemID      graphql.ID
	Fingerprint *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.removeFromCollection"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.RemoveFromCollection(ctx, string(args.ID), string(args.ItemID), by, args.Fingerprint)
	return r.changed(c, err, "had the title "+string(args.ItemID)+" removed", by)
}

func (r *Resolver) MoveInCollection(ctx context.Context, args struct {
	ID          graphql.ID
	ItemID      graphql.ID
	Position    int32
	Fingerprint *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.moveInCollection"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.MoveInCollection(ctx, string(args.ID), string(args.ItemID), args.Position, by, args.Fingerprint)
	return r.changed(c, err, "had the title "+string(args.ItemID)+" moved", by)
}

func (r *Resolver) ReleaseCollection(ctx context.Context, args struct {
	ID          graphql.ID
	Fingerprint *string
}) (*collectionResolver, error) {
	if err := r.allow(ctx, "Mutation.releaseCollection"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	c, err := r.store.ReleaseCollection(ctx, string(args.ID), by, args.Fingerprint)
	return r.changed(c, err, "handed back to the catalog", by)
}

func (r *Resolver) DeleteCollection(ctx context.Context, args struct {
	ID          graphql.ID
	Fingerprint *string
}) (bool, error) {
	if err := r.allow(ctx, "Mutation.deleteCollection"); err != nil {
		return false, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	if err := r.store.DeleteCollection(ctx, string(args.ID), args.Fingerprint); err != nil {
		return false, collectionError(err)
	}
	log.Printf("collections: %s deleted by %s", args.ID, by)
	return true, nil
}
