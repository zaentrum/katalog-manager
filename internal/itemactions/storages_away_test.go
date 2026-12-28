package itemactions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newRemovingStored is newRemoving's catalog with a second storage, which keeps
// the episodes of the series' season; the series' others are on the first.
func newRemovingStored(t *testing.T) (*removing, *storagetest.Two) {
	t.Helper()
	r := newRemoving(t, "v2")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	two := storagetest.New(t, r.st, &r.cfg, dir+"/fast")
	r.p = library.PathsOf(r.cfg)
	r.svc = New(r.st, r.cfg, processing.New(r.st.Pool()), nil).WithReencoder(r.re)
	r.svc.events = r.bus
	for _, id := range []string{rmSeasonal, rmSeasonalRetired} {
		dirs := []string{r.itemDir(id)}
		if r.original[id] != "" {
			dirs = append(dirs, filepath.Dir(r.original[id]))
			r.original[id] = two.OnFast(r.original[id])
		}
		two.KeepOnFast(t, r.st, id, dirs...)
		r.pkg[id] = two.OnFast(r.pkg[id])
	}
	r.untouched(t, "before", rmAll()...)
	return r, two
}

// bothDisks is every file of the two storages.
func bothDisks(t *testing.T, two *storagetest.Two) string {
	t.Helper()
	return storagetest.Files(t, two.Media) + "\n" + storagetest.Files(t, two.Fast)
}

// awaySays holds err to the refusal of the storage name that is away.
func awaySays(t *testing.T, what string, err error, name string) {
	t.Helper()
	var code, says string
	var extra *graph.ExtraRefused
	var source *graph.SourceRefused
	var own *storage.Refused
	switch {
	case errors.As(err, &extra):
		code, says = extra.Code, extra.Message
	case errors.As(err, &source):
		code, says = source.Code, source.Message
	case errors.As(err, &own):
		code, says = own.Code, own.Message
	}
	if want := storage.RefuseAway(name); code != want.Code || says != want.Message {
		t.Errorf("%s: %v; want %s %q", what, err, want.Code, want.Message)
	}
}

// A title is not removed while its storage is away, whatever of it is to go, and
// a series not while that of one of its episodes is: no row and no file goes. A
// title of the other storage goes meanwhile, and the rest once the storage is
// back.
func TestL_C23_ATitleOfAnAwayStorageIsNotRemoved(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			r, two := newRemovingStored(t)
			before := bothDisks(t, two)
			for _, c := range []struct {
				name, root string
				ids        []string
			}{{"fast", two.Fast, []string{rmSeasonal, rmSeasonalRetired, rmSeason, series}}, {"media", two.Media, []string{rmDirect, series}}} {
				back := way.Take(t, two, c.root)
				for _, id := range c.ids {
					for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
						what := fmt.Sprintf("%s away, %s, files %v, packages %v", c.name, id, tick.files, tick.packages)
						res, err := r.svc.RemoveItem(ctx, id, tick.files, tick.packages, "")
						awaySays(t, what, err, c.name)
						if res.Deleted || res.ItemsRemoved+res.FilesRemoved+res.PackagesRemoved != 0 {
							t.Errorf("%s: %+v", what, res)
						}
					}
				}
				back()
				if now := bothDisks(t, two); now != before {
					t.Fatalf("%s away: the files are\n%s\nwere\n%s", c.name, now, before)
				}
				r.untouched(t, c.name+" away", append(rmAll(), rmElsewhere)...)
			}

			back := way.Take(t, two, two.Fast)
			if res, err := r.svc.RemoveItem(ctx, rmElsewhere, true, true, ""); err != nil || !res.Deleted || res.FilesRemoved != 1 || len(res.Errors) > 0 {
				t.Errorf("a title of the storage that is there: %+v, %v", res, err)
			}
			back()
			res, err := r.svc.RemoveItem(ctx, series, true, true, "")
			if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 2 || len(res.Errors) > 0 {
				t.Fatalf("with both there: %+v, %v", res, err)
			}
			for _, id := range rmAll() {
				if r.has(t, id) || (r.pkg[id] != "" && there(r.pkg[id])) || (r.original[id] != "" && there(r.original[id])) {
					t.Errorf("%s is not removed whole", id)
				}
			}
		})
	}
}

// A storage that goes away while a series is being removed keeps the episodes it
// holds, rows and files: the removal stops there, and goes on when it is asked
// again.
func TestL_C23_ARemovalStopsWhereAStorageGoesAway(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			r, two := newRemovingStored(t)
			before := storagetest.Files(t, two.Fast)
			back := func() {}
			r.re.asItGoes(rmSeasonal, func() { back = way.Take(t, two, two.Fast) })
			res, err := r.svc.RemoveItem(ctx, series, true, true, "")
			back()
			r.re.before = nil
			if err == nil || res.Deleted {
				t.Errorf("RemoveItem: %+v, %v; want it stopped", res, err)
			}
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage that went away has\n%s\nhad\n%s", now, before)
			}
			r.untouched(t, "stopped", series, rmSeasonal)
			if res, err = r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || !res.Deleted || len(res.Errors) > 0 {
				t.Fatalf("asked again: %+v, %v", res, err)
			}
			for _, id := range rmAll() {
				if r.has(t, id) || (r.pkg[id] != "" && there(r.pkg[id])) || (r.original[id] != "" && there(r.original[id])) {
					t.Errorf("asked again: %s is not removed whole", id)
				}
			}
		})
	}
}

// A deletion does not begin where the title's storage was away since the title was
// looked at, also when it is back: every access would do its work again, and what
// could not be read meanwhile is not known.
func TestL_C23_ADeletionDoesNotBeginWhereItsStorageWasAwayMeanwhile(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			r, two := newRemovingStored(t)
			m := &removal{s: r.svc, caller: ctx, on: map[string]string{rmSeasonal: storagetest.FastID}}
			if err := m.at(ctx, removedItem{id: rmSeasonal}); err != nil {
				t.Fatal(err)
			}
			f := &footprint{}
			if err := m.begin(f); err != nil || !f.begun {
				t.Fatalf("there all along: %v", err)
			}
			back := way.Take(t, two, two.Fast)
			two.Ask(t) // whoever asks finds it away
			back()
			f = &footprint{}
			if err := m.begin(f); err == nil || f.begun {
				t.Errorf("it was away meanwhile, and the deletion begins: %v", err)
			}
		})
	}
}

// newLeftStored is newLeftLibrary's with a second storage, and a removed
// title's package left on each: lfGone's on media and lfNever's on fast.
func newLeftStored(t *testing.T) (l *leftLibrary, two *storagetest.Two, media, fast string) {
	t.Helper()
	l = newLeftLibrary(t, "v2")
	two = storagetest.New(t, l.st, &l.cfg, filepath.Dir(l.cfg.LibraryRoot)+"/fast")
	l.p = library.PathsOf(l.cfg)
	bus := l.svc.events
	l.svc = New(l.st, l.cfg, processing.New(l.st.Pool()), nil).WithReencoder(retry.New(l.st, l.cfg.RetryPolicy(), nil, 0))
	l.svc.events = bus
	for _, id := range []string{lfGone, lfNever} {
		l.movie(t, id, "A Film "+id[:4])
		if id == lfNever {
			two.KeepOnFast(t, l.st, id)
		}
		l.remove(t, id)
	}
	media = l.packageFiles(t, lfGone)
	on := l.packageFiles(t, lfNever)
	fast = two.OnFast(on)
	if err := os.MkdirAll(filepath.Dir(fast), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(on, fast); err != nil {
		t.Fatal(err)
	}
	age(t, longAgo, media, fast)
	return l, two, media, fast
}

// What a removed title left on a storage is listed and deleted while the storage
// is there; of one that is away nothing is, and the list says that it was not
// looked at.
func TestL_C23_LeftoversOfAnAwayStorageStay(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			l, two, media, fast := newLeftStored(t)
			l.listed(t, "both there", "", map[string]string{media: leftRemovable, fast: leftRemovable})
			before := storagetest.Files(t, two.Fast)
			back := way.Take(t, two, two.Fast)
			page, err := l.svc.Leftovers(ctx, "", 200, 0)
			if err != nil || len(page.Rows) != 1 || page.Rows[0].Path != media || !slices.Equal(page.Unread, []string{two.Fast}) {
				t.Errorf("Leftovers: %+v, %v; want %s, and %s unread", page, err, media, two.Fast)
			}
			res, err := l.svc.RemoveLeftovers(ctx, lfNever)
			if err != nil || res.Removed != 0 || !slices.Equal(res.Unread, []string{two.Fast}) {
				t.Errorf("RemoveLeftovers on the storage that is away: %+v, %v", res, err)
			}
			if res := l.removeLeft(t, lfGone); res.Removed != 1 {
				t.Errorf("RemoveLeftovers on the other: %+v", res)
			}
			back()
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage that was away has\n%s\nhad\n%s", now, before)
			}
			if res := l.removeLeft(t, lfNever); res.Removed != 1 {
				t.Errorf("RemoveLeftovers with the storage back: %+v", res)
			}
			allGone(t, "at the end", media, fast)
		})
	}
}

// A storage that goes away once the leftovers are judged keeps them.
func TestL_C23_LeftoversStayWhereTheStorageGoesAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			l, two, _, _ := newLeftStored(t)
			before := storagetest.Files(t, two.Fast)
			back := func() {}
			seams(t, func() { back = way.Take(t, two, two.Fast) }, func(string) {})
			res, err := l.svc.RemoveLeftovers(context.Background(), lfNever)
			back()
			if res.Removed != 0 {
				t.Errorf("RemoveLeftovers: %+v, %v", res, err)
			}
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage that went away has\n%s\nhad\n%s", now, before)
			}
		})
	}
}

// A title's file is not replaced while its storage is away: the title keeps its
// file, the old one is not deleted, and the new one stays where it was put.
func TestL_C23_AFileIsNotReplacedWhileItsStorageIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f, two := newStored(t)
			next := f.write(t, "fast/.work/replace/Big Buck Bunny.mov", 5000)
			before := storagetest.Files(t, two.Fast)
			ask := graph.ReplaceSourceRequest{ItemID: bunny, Path: next, DeleteOldFile: true}
			back := way.Take(t, two, two.Fast)
			res, err := f.svc.ReplaceSource(asOperator, ask)
			back()
			awaySays(t, "ReplaceSource", err, "fast")
			if res.Replaced {
				t.Errorf("ReplaceSource: %+v", res)
			}
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage that was away has other files now")
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, f.old); n != 1 {
				t.Error("the film plays another file")
			}
			// The old file is the retire job's to take, which never takes one there.
			if res, err = f.svc.ReplaceSource(asOperator, ask); err != nil || !res.Replaced || !res.OldFileSuperseded || gone(f.old) {
				t.Errorf("with the storage back: %+v, %v, the old file gone: %v", res, err, gone(f.old))
			}
		})
	}
}

// A title is not checked while its storage is away, and no file of it said to be
// missing; that of a title of the other storage is.
func TestL_C23_ATitleIsNotValidatedWhileItsStorageIsAway(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			r, two := newRemovingStored(t)
			back := way.Take(t, two, two.Fast)
			_, err := r.svc.ValidateItem(ctx, rmSeasonal)
			awaySays(t, "ValidateItem", err, "fast")
			if res, err := r.svc.ValidateItem(ctx, rmDirect); err != nil || strings.Contains(res.Code, "missing") {
				t.Errorf("a title of the other storage: %+v, %v", res, err)
			}
			back()
			if res, err := r.svc.ValidateItem(ctx, rmSeasonal); err != nil || strings.Contains(res.Code, "missing") {
				t.Errorf("with the storage back: %+v, %v", res, err)
			}
		})
	}
}
