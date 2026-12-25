package graph

import (
	"context"
	"errors"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/export"
)

// A title as one file (L.C17): what can be had of it, and the link a browser
// downloads it by. The file itself is the route's (rest, export.Path).

var errNoExports = errors.New("exports are not set up")

// ExportOptions says what can be had of a movie or an episode.
func (r *Resolver) ExportOptions(ctx context.Context, args struct{ ItemID graphql.ID }) (*exportOptionsResolver, error) {
	if err := r.allow(ctx, "Query.exportOptions"); err != nil {
		return nil, err
	}
	if r.svc.Export == nil {
		return nil, errNoExports
	}
	o, err := r.svc.Export.Options(ctx, string(args.ItemID))
	if err != nil {
		return nil, err
	}
	return &exportOptionsResolver{o}, nil
}

// RequestExport makes a link to a title's export with a ticket.
func (r *Resolver) RequestExport(ctx context.Context, args struct {
	ItemID graphql.ID
	Source string
}) (*exportLinkResolver, error) {
	if err := r.allow(ctx, "Mutation.requestExport"); err != nil {
		return nil, err
	}
	if r.svc.Export == nil {
		return nil, errNoExports
	}
	source := export.FromPackage
	if args.Source == "ORIGINAL" {
		source = export.FromOriginal
	}
	link, err := r.svc.Export.Request(ctx, string(args.ItemID), source, auth.Actor(ctx, "unknown"))
	if err != nil {
		return nil, err
	}
	return &exportLinkResolver{link}, nil
}

type exportLinkResolver struct{ l export.Link }

func (r *exportLinkResolver) URL() string             { return r.l.URL }
func (r *exportLinkResolver) ExpiresAt() graphql.Time { return graphql.Time{Time: r.l.ExpiresAt} }

type exportOptionsResolver struct{ o *export.Options }

func (r *exportOptionsResolver) ItemID() graphql.ID { return gid(r.o.Title.ItemID) }
func (r *exportOptionsResolver) Name() string       { return r.o.Title.Name }

func (r *exportOptionsResolver) Package() *exportPackageResolver {
	return &exportPackageResolver{r.o.Package, r.o.PackageRefused}
}

func (r *exportOptionsResolver) Original() *exportOriginalResolver {
	return &exportOriginalResolver{r.o.Original, r.o.OriginalRefused}
}

func (r *exportOptionsResolver) Lacks() *[]string {
	if r.o.Lacks == nil {
		return nil
	}
	return &r.o.Lacks
}

// refused is a source's refusal, its code and its sentence, none when it can
// be had.
type refused struct{ no *export.Refusal }

func (r refused) Available() bool { return r.no == nil }

func (r refused) Code() *string {
	if r.no == nil {
		return nil
	}
	return &r.no.Code
}

func (r refused) Reason() *string {
	if r.no == nil {
		return nil
	}
	return &r.no.Message
}

type exportPackageResolver struct {
	p  *export.Plan
	no *export.Refusal
}

func (r *exportPackageResolver) Available() bool { return refused{r.no}.Available() }
func (r *exportPackageResolver) Code() *string   { return refused{r.no}.Code() }
func (r *exportPackageResolver) Reason() *string { return refused{r.no}.Reason() }

func (r *exportPackageResolver) SizeBytes() *float64 {
	if r.p == nil {
		return nil
	}
	return i64ptrToFloat(&r.p.Size)
}

func (r *exportPackageResolver) Picture() *string {
	if r.p == nil {
		return nil
	}
	return &r.p.Picture
}

func (r *exportPackageResolver) AudioTracks() *int32 {
	return r.count(func() int { return r.p.AudioTracks })
}
func (r *exportPackageResolver) Subtitles() *int32 {
	return r.count(func() int { return r.p.Subtitles })
}
func (r *exportPackageResolver) Chapters() *int32 {
	return r.count(func() int { return r.p.Chapters })
}

func (r *exportPackageResolver) count(of func() int) *int32 {
	if r.p == nil {
		return nil
	}
	n := int32(of())
	return &n
}

func (r *exportPackageResolver) Cover() *bool {
	if r.p == nil {
		return nil
	}
	return &r.p.Cover
}

type exportOriginalResolver struct {
	o  *export.Original
	no *export.Refusal
}

func (r *exportOriginalResolver) Available() bool { return refused{r.no}.Available() }
func (r *exportOriginalResolver) Code() *string   { return refused{r.no}.Code() }
func (r *exportOriginalResolver) Reason() *string { return refused{r.no}.Reason() }

func (r *exportOriginalResolver) SizeBytes() *float64 {
	if r.o == nil {
		return nil
	}
	return i64ptrToFloat(&r.o.Size)
}
