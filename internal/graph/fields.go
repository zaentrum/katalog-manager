package graph

import (
	"context"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title's fields, a source each (migration 076, change K.C6).

// OriginalTitle is Item.originalTitle.
func (r *itemResolver) OriginalTitle(ctx context.Context) (*string, error) {
	original, err := r.s.OriginalTitleOf(ctx, r.m.ID)
	if err != nil || original == "" {
		return nil, err
	}
	return &original, nil
}

// FieldSources is Item.fieldSources: nil on a catalog without migration 076.
func (r *itemResolver) FieldSources(ctx context.Context) (*fieldSourcesResolver, error) {
	of, err := r.s.FieldSourcesOf(ctx, r.m.ID)
	if err != nil || of == nil {
		return nil, err
	}
	return &fieldSourcesResolver{of}, nil
}

type fieldSourcesResolver struct{ of map[string]store.FieldSource }

func (r *fieldSourcesResolver) source(field string) *string {
	src, ok := r.of[field]
	if !ok {
		return nil
	}
	s := string(src)
	return &s
}

func (r *fieldSourcesResolver) Title() *string         { return r.source(details.Title) }
func (r *fieldSourcesResolver) SortTitle() *string     { return r.source(store.HandSortTitle) }
func (r *fieldSourcesResolver) OriginalTitle() *string { return r.source(details.OriginalTitle) }
func (r *fieldSourcesResolver) Year() *string          { return r.source(details.Year) }
func (r *fieldSourcesResolver) Tagline() *string       { return r.source(store.FieldTagline) }
func (r *fieldSourcesResolver) Description() *string   { return r.source(details.Description) }
func (r *fieldSourcesResolver) Genres() *string        { return r.source(details.Genres) }
func (r *fieldSourcesResolver) Tags() *string          { return r.source(store.FieldTags) }
func (r *fieldSourcesResolver) MinAge() *string        { return r.source(store.FieldMinAge) }
