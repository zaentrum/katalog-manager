package graph

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"sync"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/zaentrum/katalog-manager/internal/languages"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// itemResolver resolves the Item GraphQL type. Computed fields reproduce the
// katalogservice_* view formulas (SPEC §1.1); relations are read lazily from
// the store.
type itemResolver struct {
	m *model.Item
	s *store.Store
	// lib is where the library lies, as the configuration says.
	lib library.Paths
	// With parentRead the parent was read with the item (a person's credit
	// reads its title's): parent, nil when there is none. Without, Parent
	// reads it.
	parent     *model.Item
	parentRead bool
	// sizes is the page the item came in, whose sizes are read at once
	// (itemSizes).
	sizes *itemSizes
	// alone is that this title was asked for by its id: what its files hold
	// is read then, and for no list (filecontents.go).
	alone     bool
	filesOnce sync.Once
	files     *titleFiles
}

func newItemResolver(m *model.Item, s *store.Store, lib library.Paths) *itemResolver {
	if m == nil {
		return nil
	}
	return &itemResolver{m: m, s: s, lib: lib, sizes: pageOf(s, m.ID)}
}

func newItemResolvers(ms []*model.ItemRow, s *store.Store, lib library.Paths) []*itemResolver {
	out := make([]*itemResolver, 0, len(ms))
	for _, r := range ms {
		out = append(out, &itemResolver{m: &r.Item, s: s, lib: lib})
	}
	return onePage(out, s)
}

// itemSizes is a page of items whose sizes on disk (store.ItemSizes) are read
// at once: the first field of them asked reads every item's, in one query,
// and the others take theirs from its answer, so a list of 200 asks the
// store once, not 200 times. The items of a list are one page (onePage); an
// item read on its own is a page of one. Its episodes and tracks are counted
// for the page in the same way, each once its field is asked.
type itemSizes struct {
	read func(ctx context.Context, ids []string) (map[string]store.ItemSizes, error)
	ids  []string
	once sync.Once
	got  map[string]store.ItemSizes
	err  error

	episodes, tracks pageCounts

	// a title's status, a series' numbers and an episode's neighbours
	views pageViews

	// the libraries of the page's titles, read once (libraryOf)
	librariesOnce sync.Once
	libraries     map[string]store.TitleLibrary
	librariesErr  error

	// the matches of the page's titles, read once (matchOf)
	matchesOnce sync.Once
	matches     map[string]string
	matchesErr  error

	// the match checks of the page's titles, read once (matchCheckOf)
	checksOnce sync.Once
	checks     map[string]*store.MatchCheck
	checksErr  error

	// the collections the page's titles are in, read once (collectionsOf)
	collectionsOnce sync.Once
	collections     map[string][]*store.Collection
	collectionsErr  error

	// the names of the storages the page's titles are on, read once (storageOf)
	storagesOnce sync.Once
	storages     map[string]string
	storagesErr  error
}

// collectionsOf are the collections the item id of the page is in; the page's
// are read once, from s. A read that panics is the page's error.
func (p *itemSizes) collectionsOf(ctx context.Context, s *store.Store, id string) ([]*store.Collection, error) {
	p.collectionsOnce.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the collections of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.collections, p.collectionsErr = nil, fmt.Errorf("the collections of the page could not be read: %v", v)
			}
		}()
		p.collections, p.collectionsErr = s.CollectionsOf(ctx, p.ids)
	})
	return p.collections[id], p.collectionsErr
}

// matchOf is the match of the item id of the page, and whether it has one; the
// page's are read once, from s. A read that panics is the page's error.
func (p *itemSizes) matchOf(ctx context.Context, s *store.Store, id string) (string, bool, error) {
	p.matchesOnce.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the matches of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.matches, p.matchesErr = nil, fmt.Errorf("the matches of the page could not be read: %v", v)
			}
		}()
		p.matches, p.matchesErr = s.MatchesOf(ctx, p.ids)
	})
	m, ok := p.matches[id]
	return m, ok, p.matchesErr
}

// libraryOf is the library of the item id of the page, and whether it has
// one; the page's are read once, from s. A read that panics is the page's
// error.
func (p *itemSizes) libraryOf(ctx context.Context, s *store.Store, id string) (store.TitleLibrary, bool, error) {
	p.librariesOnce.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the libraries of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.libraries, p.librariesErr = nil, fmt.Errorf("the libraries of the page could not be read: %v", v)
			}
		}()
		p.libraries, p.librariesErr = s.LibrariesOf(ctx, p.ids)
	})
	l, ok := p.libraries[id]
	return l, ok, p.librariesErr
}

// pageOf is the page of the items ids, read from s.
func pageOf(s *store.Store, ids ...string) *itemSizes {
	return &itemSizes{read: s.SizesOf, ids: ids,
		episodes: pageCounts{what: "episode counts", read: s.EpisodeCounts},
		tracks:   pageCounts{what: "track counts", read: s.TrackCounts}}
}

// pageCounts is one count of every item of a page, read at once.
type pageCounts struct {
	what string
	read func(ctx context.Context, ids []string) (map[string]int32, error)
	once sync.Once
	got  map[string]int32
	err  error
}

// of is the count of the item id of the page ids, 0 where the read names none
// for it, and nil where the read knows of no item (a nil map) or failed; a
// read that panics is the page's error, as itemSizes.of has it.
func (c *pageCounts) of(ctx context.Context, ids []string, id string) (*int32, error) {
	c.once.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the %s of a page of %d items panicked: %v\n%s", c.what, len(ids), v, debug.Stack())
				c.got, c.err = nil, fmt.Errorf("the %s of the page could not be read: %v", c.what, v)
			}
		}()
		c.got, c.err = c.read(ctx, ids)
	})
	if c.err != nil || c.got == nil {
		return nil, c.err
	}
	n := c.got[id]
	return &n, nil
}

// of is what the item id of the page has on disk; the page is read once,
// whoever asks first (the fields of a list are resolved in parallel). A read
// that panics is the page's error, every item's, and said in the log: the
// rest of the page must not read as having nothing.
func (p *itemSizes) of(ctx context.Context, id string) (store.ItemSizes, error) {
	p.once.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the sizes of a page of %d items panicked: %v\n%s", len(p.ids), v, debug.Stack())
				p.got, p.err = nil, fmt.Errorf("the sizes of the page could not be read: %v", v)
			}
		}()
		p.got, p.err = p.read(ctx, p.ids)
	})
	return p.got[id], p.err
}

// onePage has the items rs, a list's, read their sizes as one page, from s.
func onePage(rs []*itemResolver, s *store.Store) []*itemResolver {
	ids := make([]string, 0, len(rs))
	for _, r := range rs {
		ids = append(ids, r.m.ID)
	}
	p := pageOf(s, ids...)
	for _, r := range rs {
		r.sizes = p
	}
	return rs
}

func gidptr(p *string) *graphql.ID {
	if p == nil {
		return nil
	}
	id := graphql.ID(*p)
	return &id
}

// ---- scalars ----

func (r *itemResolver) ID() graphql.ID            { return gid(r.m.ID) }
func (r *itemResolver) Type() string              { return r.m.Type }
func (r *itemResolver) Title() string             { return r.m.Title }
func (r *itemResolver) SortTitle() *string        { return r.m.SortTitle }
func (r *itemResolver) Year() *int32              { return r.m.Year }
func (r *itemResolver) Description() *string      { return r.m.Description }
func (r *itemResolver) Rating() *float64          { return r.m.Rating }
func (r *itemResolver) DurationMs() *float64      { return i64ptrToFloat(r.m.DurationMs) }
func (r *itemResolver) ParentID() *graphql.ID     { return gidptr(r.m.ParentID) }
func (r *itemResolver) SeasonNumber() *int32      { return r.m.SeasonNumber }
func (r *itemResolver) EpisodeNumber() *int32     { return r.m.EpisodeNumber }
func (r *itemResolver) Tagline() *string          { return r.m.Tagline }
func (r *itemResolver) CreatedAt() *graphql.Time  { return gtime(r.m.CreatedAt) }
func (r *itemResolver) ModifiedAt() *graphql.Time { return gtime(r.m.ModifiedAt) }

// ---- computed (view formulas) ----

func (r *itemResolver) PosterURL() *string {
	s := "/api/manage/artwork/" + r.m.ID + "/poster"
	return &s
}

func (r *itemResolver) BackdropURL() *string {
	s := "/api/manage/artwork/" + r.m.ID + "/backdrop"
	return &s
}

func (r *itemResolver) RuntimeMin() *float64 {
	if r.m.DurationMs == nil {
		return nil
	}
	v := float64(*r.m.DurationMs / 60000)
	return &v
}

func (r *itemResolver) YearText() *string {
	if r.m.Year == nil {
		return nil
	}
	s := itoa32(*r.m.Year)
	return &s
}

func (r *itemResolver) IsPackaged(ctx context.Context) (bool, error) {
	return r.s.ItemIsPackaged(ctx, r.m.ID, r.m.Type)
}
func (r *itemResolver) HasIntro(ctx context.Context) (bool, error) {
	return r.s.ItemHasSegment(ctx, r.m.ID, "intro")
}
func (r *itemResolver) HasCredits(ctx context.Context) (bool, error) {
	return r.s.ItemHasSegment(ctx, r.m.ID, "credits")
}
func (r *itemResolver) HasRecap(ctx context.Context) (bool, error) {
	return r.s.ItemHasSegment(ctx, r.m.ID, "recap")
}
func (r *itemResolver) MetadataLocked(ctx context.Context) (bool, error) {
	return r.s.ItemMetadataLocked(ctx, r.m.ID)
}

// ---- what it has on disk (store.ItemSizes), read with its page ----

// OriginalBytes is the size of the title's originals on disk; nil when it
// has none.
func (r *itemResolver) OriginalBytes(ctx context.Context) (*float64, error) {
	z, err := r.onDisk(ctx)
	if err != nil {
		return nil, err
	}
	return i64ptrToFloat(z.OriginalBytes), nil
}

// PackageBytes is the size of the title's package; nil when it has none.
func (r *itemResolver) PackageBytes(ctx context.Context) (*float64, error) {
	z, err := r.onDisk(ctx)
	if err != nil {
		return nil, err
	}
	return i64ptrToFloat(z.PackageBytes), nil
}

// HasOriginal is whether the title has an original on disk; an episode
// another's file covers, whether its holder has; nil for a container (a
// series, a season, an album), and where its page could not be read.
func (r *itemResolver) HasOriginal(ctx context.Context) (*bool, error) {
	z, err := r.onDisk(ctx)
	if err != nil {
		return nil, err
	}
	return z.HasOriginal, nil
}

// onDisk is what the item has on disk, read with its page; an item made
// without one reads it on its own.
func (r *itemResolver) onDisk(ctx context.Context) (store.ItemSizes, error) {
	return r.page().of(ctx, r.m.ID)
}

// page is the page the item came in; a page of one for an item made without.
func (r *itemResolver) page() *itemSizes {
	if r.sizes == nil {
		return pageOf(r.s, r.m.ID)
	}
	return r.sizes
}

// ---- how many it has, counted with its page ----

// EpisodeCount is how many episodes a series or a season has; nil on every
// other type.
func (r *itemResolver) EpisodeCount(ctx context.Context) (*int32, error) {
	switch strings.ToLower(r.m.Type) {
	case "series", "season":
		p := r.page()
		return p.episodes.of(ctx, p.ids, r.m.ID)
	}
	return nil, nil
}

// TrackCount is how many tracks Tracks lists of the title; nil on a series, a
// season and an album, which have no file of their own, and on a catalog
// without migration 037.
func (r *itemResolver) TrackCount(ctx context.Context) (*int32, error) {
	switch strings.ToLower(r.m.Type) {
	case "series", "season", "album":
		return nil, nil
	}
	p := r.page()
	return p.tracks.of(ctx, p.ids, r.m.ID)
}

// ---- relations ----

func (r *itemResolver) Parent(ctx context.Context) (*itemResolver, error) {
	if r.m.ParentID == nil {
		return nil, nil
	}
	if r.parentRead {
		return newItemResolver(r.parent, r.s, r.lib), nil
	}
	p, err := r.s.GetItemBase(ctx, *r.m.ParentID)
	if err != nil || p == nil {
		return nil, err
	}
	return newItemResolver(p, r.s, r.lib), nil
}

func (r *itemResolver) Children(ctx context.Context) ([]*itemResolver, error) {
	kids, err := r.s.ChildrenByParent(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*itemResolver, 0, len(kids))
	for _, k := range kids {
		out = append(out, newItemResolver(k, r.s, r.lib))
	}
	return onePage(out, r.s), nil
}

func (r *itemResolver) ExternalIds(ctx context.Context) ([]*externalIDResolver, error) {
	rows, err := r.s.ExternalIDsByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*externalIDResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &externalIDResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) Artwork(ctx context.Context) ([]*artworkResolver, error) {
	rows, err := r.s.ArtworkByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*artworkResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &artworkResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) Assets(ctx context.Context) ([]*playbackAssetResolver, error) {
	rows, err := r.s.AssetsByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*playbackAssetResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &playbackAssetResolver{m: x, s: r.s, cfg: r.lib.Config(), files: r.titleFiles()})
	}
	return out, nil
}

func (r *itemResolver) Subtitles(ctx context.Context) ([]*subtitleAssetResolver, error) {
	rows, err := r.s.SubtitlesByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*subtitleAssetResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &subtitleAssetResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) Segments(ctx context.Context) ([]*mediaSegmentResolver, error) {
	rows, err := r.s.SegmentsByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*mediaSegmentResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &mediaSegmentResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) Chapters(ctx context.Context) ([]*itemChapterResolver, error) {
	rows, err := r.s.ChaptersByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*itemChapterResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &itemChapterResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) TrailerLinks(ctx context.Context) ([]*trailerLinkResolver, error) {
	rows, err := r.s.TrailerLinksByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*trailerLinkResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &trailerLinkResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) Diagnostics(ctx context.Context) (*diagnosticsResolver, error) {
	d, err := r.s.DiagnosticsByItem(ctx, r.m.ID)
	if err != nil || d == nil {
		return nil, err
	}
	return &diagnosticsResolver{m: d, cfg: r.lib.Config()}, nil
}

func (r *itemResolver) ProcessingSteps(ctx context.Context) ([]*processingStepResolver, error) {
	rows, err := r.s.StepsByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*processingStepResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &processingStepResolver{m: x, cfg: r.lib.Config()})
	}
	return out, nil
}

func (r *itemResolver) OverallStatus(ctx context.Context) (*overallStatusResolver, error) {
	o, err := r.s.OverallStatusByItem(ctx, r.m.ID)
	if err != nil || o == nil {
		return nil, err
	}
	return &overallStatusResolver{m: o}, nil
}

func (r *itemResolver) Genres(ctx context.Context) ([]*genreResolver, error) {
	rows, err := r.s.GenresByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*genreResolver, 0, len(rows))
	for _, x := range rows {
		out = append(out, &genreResolver{m: x})
	}
	return out, nil
}

func (r *itemResolver) People(ctx context.Context) ([]*itemPersonResolver, error) {
	rows, people, err := r.s.PeopleByItem(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*itemPersonResolver, 0, len(rows))
	for i, x := range rows {
		var p *model.Person
		if i < len(people) {
			p = people[i]
		}
		out = append(out, &itemPersonResolver{m: x, person: p, s: r.s, lib: r.lib})
	}
	return out, nil
}

func (r *itemResolver) Tags(ctx context.Context) ([]string, error) {
	return r.s.TagsByItem(ctx, r.m.ID)
}

// AgeRating is the title's age rating, in one read of the item and its
// parent.
func (r *itemResolver) AgeRating(ctx context.Context) (*ageRatingResolver, error) {
	m, err := r.s.ItemRating(ctx, r.m.ID)
	if err != nil || m == nil {
		return nil, err
	}
	return &ageRatingResolver{m: m}, nil
}

// Tracks are the tracks of the title's source, with the language each plays
// as.
func (r *itemResolver) Tracks(ctx context.Context) ([]*trackResolver, error) {
	ts, err := r.s.Tracks(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*trackResolver, 0, len(ts))
	for _, t := range ts {
		out = append(out, &trackResolver{m: t})
	}
	return out, nil
}

// CoveredBy is the episode whose file covers this one; nil when no other's
// does.
func (r *itemResolver) CoveredBy(ctx context.Context) (*itemResolver, error) {
	holder, err := library.HolderOf(ctx, r.s.Pool(), r.m.ID)
	if err != nil || holder == "" {
		return nil, err
	}
	h, err := r.s.GetItemBase(ctx, holder)
	if err != nil || h == nil {
		return nil, err
	}
	return newItemResolver(h, r.s, r.lib), nil
}

// Covers are the other episodes this episode's file covers, in episode order.
func (r *itemResolver) Covers(ctx context.Context) ([]*itemResolver, error) {
	covered, err := library.CoveredOf(ctx, r.s.Pool(), r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*itemResolver, 0, len(covered))
	for _, c := range covered {
		it, err := r.s.GetItemBase(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if it != nil {
			out = append(out, newItemResolver(it, r.s, r.lib))
		}
	}
	return onePage(out, r.s), nil
}

// ---- Track ----

type trackResolver struct{ m *model.Track }

func (r *trackResolver) Kind() string              { return r.m.Kind }
func (r *trackResolver) Ordinal() int32            { return r.m.Ordinal }
func (r *trackResolver) SourceLanguage() *string   { return r.m.Language }
func (r *trackResolver) LanguageOverride() *string { return r.m.Override }
func (r *trackResolver) EffectiveLanguage() string {
	return languages.Effective(r.m.Override, r.m.Language)
}
func (r *trackResolver) Title() *string  { return r.m.Title }
func (r *trackResolver) Format() *string { return r.m.Format }
func (r *trackResolver) Forced() bool    { return r.m.Forced }
func (r *trackResolver) Reported() bool  { return r.m.Reported }

// ---- AgeRating ----

type ageRatingResolver struct{ m *model.ItemRating }

func (r *ageRatingResolver) Certification() *string   { return r.m.Certification }
func (r *ageRatingResolver) Country() *string         { return r.m.Country }
func (r *ageRatingResolver) MinAge() *int32           { return r.m.MinAge }
func (r *ageRatingResolver) MinAgeOverride() *int32   { return r.m.MinAgeOverride }
func (r *ageRatingResolver) EffectiveMinAge() *int32  { return r.m.Effective }
func (r *ageRatingResolver) FetchedAt() *graphql.Time { return gtime(r.m.FetchedAt) }
