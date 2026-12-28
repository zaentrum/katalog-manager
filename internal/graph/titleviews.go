package graph

import (
	"context"
	"fmt"
	"log"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title's status, a series' numbers and an episode's series and neighbours
// (K.C33), each read for a page of items at once, as their sizes on disk are
// (itemSizes).

// pageViews are what the console's views ask of a page of items, each read
// once, when its first field is asked.
type pageViews struct {
	statuses   pageRead[string]
	files      pageRead[store.FileFacts]
	numbers    pageRead[store.SeriesNumbers]
	series     pageRead[*itemResolver]
	neighbours pageRead[neighbourResolvers]
	gaps       pageRead[store.SeriesGaps]
	lists      pageRead[store.EpisodeList]
}

// neighbourResolvers are the episodes before and after one, nil at an end.
type neighbourResolvers struct{ previous, next *itemResolver }

// pageRead is one read of every item of a page, asked at once.
type pageRead[V any] struct {
	once sync.Once
	got  map[string]V
	err  error
}

// of is what the read answers for the item id of the page ids, and whether it
// names it; read is called once. A read that panics is the page's error, as
// itemSizes.of has it.
func (p *pageRead[V]) of(what string, ids []string, id string, read func() (map[string]V, error)) (V, bool, error) {
	p.once.Do(func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("graph: reading the %s of a page of %d items panicked: %v\n%s", what, len(ids), v, debug.Stack())
				p.got, p.err = nil, fmt.Errorf("the %s of the page could not be read: %v", what, v)
			}
		}()
		p.got, p.err = read()
	})
	v, ok := p.got[id]
	return v, ok && p.err == nil, p.err
}

// isA says whether the item is of one of the types.
func (r *itemResolver) isA(types ...string) bool {
	return slices.Contains(types, strings.ToLower(r.m.Type))
}

// CatalogStatus is the title's status; a series' follows its episodes.
func (r *itemResolver) CatalogStatus(ctx context.Context) (*string, error) {
	if r.isA("series") {
		n, err := r.seriesNumbers(ctx)
		if n == nil || n.Status == "" {
			return nil, err
		}
		return &n.Status, nil
	}
	p := r.page()
	status, ok, err := p.views.statuses.of("statuses", p.ids, r.m.ID, func() (map[string]string, error) {
		return r.s.StatusesOf(ctx, p.ids)
	})
	if !ok || status == "" {
		return nil, err
	}
	return &status, nil
}

// fileFacts are whether the file of a movie or an episode is gone and whether
// it is packaged; nil on every other type.
func (r *itemResolver) fileFacts(ctx context.Context) (*store.FileFacts, error) {
	if !r.isA("movie", "episode") {
		return nil, nil
	}
	p := r.page()
	f, ok, err := p.views.files.of("files", p.ids, r.m.ID, func() (map[string]store.FileFacts, error) {
		return r.s.FileFactsOf(ctx, p.ids)
	})
	if !ok {
		return nil, err
	}
	return &f, nil
}

// FileGone is whether the title's file is gone, an episode another's file
// covers that one's.
func (r *itemResolver) FileGone(ctx context.Context) (*bool, error) {
	f, err := r.fileFacts(ctx)
	if f == nil {
		return nil, err
	}
	return &f.Gone, nil
}

// Ready is whether the title is packaged, an episode another's file covers
// that one.
func (r *itemResolver) Ready(ctx context.Context) (*bool, error) {
	f, err := r.fileFacts(ctx)
	if f == nil {
		return nil, err
	}
	return &f.Ready, nil
}

// seriesNumbers are the numbers of a series; nil on every other type, and of a
// page that could not be read.
func (r *itemResolver) seriesNumbers(ctx context.Context) (*store.SeriesNumbers, error) {
	if !r.isA("series") {
		return nil, nil
	}
	p := r.page()
	n, ok, err := p.views.numbers.of("series numbers", p.ids, r.m.ID, func() (map[string]store.SeriesNumbers, error) {
		return r.s.SeriesNumbersOf(ctx, p.ids)
	})
	if !ok {
		return nil, err
	}
	return &n, nil
}

// SeasonCount is how many season numbers of 1 or more a series' episodes have.
func (r *itemResolver) SeasonCount(ctx context.Context) (*int32, error) {
	n, err := r.seriesNumbers(ctx)
	if n == nil {
		return nil, err
	}
	return &n.Seasons, nil
}

// ReadyEpisodeCount is how many of a series' episodes are ready.
func (r *itemResolver) ReadyEpisodeCount(ctx context.Context) (*int32, error) {
	n, err := r.seriesNumbers(ctx)
	if n == nil {
		return nil, err
	}
	return &n.Ready, nil
}

// GoneEpisodeCount is how many of a series' episodes have a file that is gone.
func (r *itemResolver) GoneEpisodeCount(ctx context.Context) (*int32, error) {
	n, err := r.seriesNumbers(ctx)
	if n == nil {
		return nil, err
	}
	return &n.Gone, nil
}

// EpisodeBytes is what a series' episodes take on disk, originals and packages
// together; nil where nothing is recorded.
func (r *itemResolver) EpisodeBytes(ctx context.Context) (*float64, error) {
	n, err := r.seriesNumbers(ctx)
	if n == nil {
		return nil, err
	}
	return i64ptrToFloat(n.Bytes), nil
}

// Series is the series an episode is of, directly or through a season.
func (r *itemResolver) Series(ctx context.Context) (*itemResolver, error) {
	if !r.isA("episode") {
		return nil, nil
	}
	p := r.page()
	s, _, err := p.views.series.of("series", p.ids, r.m.ID, func() (map[string]*itemResolver, error) {
		of, err := r.s.SeriesOf(ctx, p.ids)
		if err != nil {
			return nil, err
		}
		series, err := r.pageOfItems(ctx, slices.Sorted(maps.Values(of)))
		if err != nil {
			return nil, err
		}
		out := make(map[string]*itemResolver, len(of))
		for episode, id := range of {
			out[episode] = series[id]
		}
		return out, nil
	})
	return s, err
}

// neighbours are the episodes before and after an episode of a series.
func (r *itemResolver) neighbours(ctx context.Context) (neighbourResolvers, error) {
	if !r.isA("episode") {
		return neighbourResolvers{}, nil
	}
	p := r.page()
	n, _, err := p.views.neighbours.of("neighbours", p.ids, r.m.ID, func() (map[string]neighbourResolvers, error) {
		of, err := r.s.NeighboursOf(ctx, p.ids)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, n := range of {
			ids = append(ids, n.Previous, n.Next)
		}
		items, err := r.pageOfItems(ctx, ids)
		if err != nil {
			return nil, err
		}
		out := make(map[string]neighbourResolvers, len(of))
		for episode, n := range of {
			out[episode] = neighbourResolvers{previous: items[n.Previous], next: items[n.Next]}
		}
		return out, nil
	})
	return n, err
}

// PreviousEpisode is the episode of the same series before this one.
func (r *itemResolver) PreviousEpisode(ctx context.Context) (*itemResolver, error) {
	n, err := r.neighbours(ctx)
	return n.previous, err
}

// NextEpisode is the episode of the same series after this one.
func (r *itemResolver) NextEpisode(ctx context.Context) (*itemResolver, error) {
	n, err := r.neighbours(ctx)
	return n.next, err
}

// pageOfItems reads the items ids, each once, and makes them one page, so that
// what is asked of them is read at once too. "" is no item's id.
func (r *itemResolver) pageOfItems(ctx context.Context, ids []string) (map[string]*itemResolver, error) {
	ids = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(ids))), func(id string) bool { return id == "" })
	items, err := r.s.ItemsBase(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*itemResolver, len(items))
	page := make([]*itemResolver, 0, len(items))
	for _, id := range ids {
		if m, ok := items[id]; ok {
			out[id] = &itemResolver{m: m, s: r.s, lib: r.lib}
			page = append(page, out[id])
		}
	}
	onePage(page, r.s)
	return out, nil
}
