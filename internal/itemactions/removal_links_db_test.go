package itemactions

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const theOriginal = "the one original of the episode"

// lies reports whether a file with the original's content lies under root.
func lies(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		found = found || err == nil && d.Type().IsRegular() && reads(path) == theOriginal
		return nil
	})
	return found
}

// arrivesAt has the catalog say that the original of rmSeasonal arrived at
// path, where it does not lie.
func (r *removing) arrivesAt(t *testing.T, path string) {
	t.Helper()
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2 WHERE item_id = $1`, rmSeasonal, path)
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE item_id = $1 AND kind = 'primary'`, rmSeasonal, path)
}

// An original whose place, where it arrived, leads through a linked folder into
// what the library or the packager keeps is not put back there, to go with the
// folder: it stays, and the answer names it. So it is when the link leads to a
// folder that is not there, or one above the original's leads there. A linked
// folder that leads elsewhere is a place as any.
func TestAnOriginalIsNotPutBackIntoWhatGoes(t *testing.T) {
	folders := map[string]func(r *removing) string{
		"its version's folder":   func(r *removing) string { return r.pkg[rmSeasonal] },
		"its folder":             func(r *removing) string { return r.itemDir(rmSeasonal) },
		"the versions":           func(r *removing) string { return filepath.Dir(r.pkg[rmSeasonal]) },
		"hls":                    func(r *removing) string { return filepath.Join(r.pkg[rmSeasonal], "hls") },
		"subs":                   func(r *removing) string { return filepath.Join(r.pkg[rmSeasonal], "subs") },
		"its metadata":           func(r *removing) string { return filepath.Join(r.itemDir(rmSeasonal), "metadata") },
		"the series' metadata":   func(r *removing) string { return filepath.Join(r.p.SeriesDir(series), "metadata") },
		"an episode before it":   func(r *removing) string { return filepath.Join(r.pkg[rmDirect], "hls") },
		"a staging folder":       func(r *removing) string { return r.p.StagingDir("a-version") },
		"an inbox folder":        func(r *removing) string { return r.p.InboxDir(rmSeasonal) },
		"the package store":      func(r *removing) string { return packageRoot(r.cfg.PackagesRoot, "episode", rmSeasonal) },
		"another disk's folder":  func(r *removing) string { return filepath.Join(filepath.Dir(r.p.Arrivals), "elsewhere") },
		"another arrivals' path": func(r *removing) string { return filepath.Join(r.p.Arrivals, "by its name") },
	}
	for where, folder := range folders {
		for _, in := range []string{"its version's", "the staging"} {
			for _, how := range []string{"there", "not there", "above", "under two names"} {
				for _, id := range []string{rmSeasonal, series} {
					if how == "under two names" && in == "the staging" {
						continue // the catalog has it where it arrived then
					}
					t.Run(fmt.Sprintf("%s, %s, in %s, %s", where, how, in, id[:4]), func(t *testing.T) {
						r := newRemoving(t, "v2")
						librarytest.Write(t, r.original[rmSeasonal], []byte(theOriginal))
						dir, alias := folder(r), filepath.Join(r.p.Arrivals, "alias")
						if how == "not there" {
							dir = filepath.Join(dir, "none")
						} else {
							mkdir(t, dir)
						}
						link(t, dir, alias)
						arrival := filepath.Join(alias, "Title.mkv")
						if how == "above" {
							arrival = filepath.Join(alias, "a", "b", "Title.mkv")
						}
						var at string
						if in == "the staging" {
							at = r.staged(t, rmSeasonal, arrival)
							r.arrivesAt(t, arrival)
						} else {
							at = r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
							rel, _ := filepath.Rel(r.p.Arrivals, arrival)
							storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET librarypath = $2 WHERE item_id = $1`, rmSeasonal, rel)
						}
						if how == "under two names" {
							if err := os.Link(at, arrival); err != nil {
								t.Fatal(err)
							}
						}
						res, err := r.svc.RemoveItem(context.Background(), id, false, true, "")
						said := strings.Join(res.Errors, "\n")
						if strings.HasPrefix(where, "another ") {
							if how != "not there" && (err != nil || said != "" || reads(arrival) != theOriginal || there(at)) {
								t.Errorf("RemoveItem: %+v, %v; where it arrived lies %q, in the folder it is: %v", res, err, reads(arrival), there(at))
							}
							if !there(at) && reads(arrival) != theOriginal {
								t.Error("the original is gone")
							}
							return
						}
						if err != nil || !strings.Contains(said, "the original "+at+" is kept") || reads(at) != theOriginal {
							t.Errorf("RemoveItem: %+v, %v; the original reads %q", res, err, reads(at))
						}
					})
				}
			}
		}
	}
}

// An original that lies where it arrived, in a folder that is a link into a
// package that goes, its own or another's of the removal, keeps that package's
// folder, and the answer names it.
func TestAnOriginalThatLiesInAPackageThroughALinkIsKept(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, in := range []string{rmSeasonal, rmDirect, rmSeasonalRetired} {
			for _, id := range []string{rmSeasonal, series} {
				if id != series && in != rmSeasonal {
					continue
				}
				r := newRemoving(t, layout)
				librarytest.Write(t, r.original[rmSeasonal], []byte(theOriginal))
				dir := filepath.Join(r.pkg[in], "hls")
				mkdir(t, dir)
				link(t, dir, filepath.Join(r.root(), "alias"))
				r.place(t, rmSeasonal, filepath.Join(r.root(), "alias", "Title.mkv"))
				res, err := r.svc.RemoveItem(context.Background(), id, false, true, "")
				if err != nil || !res.Deleted || !lies(dir) || !strings.Contains(strings.Join(res.Errors, "\n"), r.original[rmSeasonal]) {
					t.Errorf("in the package of %s, %s removed: %+v, %v; it is there: %v", in[:4], id[:4], res, err, lies(dir))
				}
			}
		}
	})
}

// So does one that a removal that was cut off had put back into such a folder,
// before the catalog took it.
func TestAnOriginalPutBackIntoAPackageIsKept(t *testing.T) {
	for _, in := range []string{rmSeasonal, rmDirect} {
		for _, id := range []string{rmSeasonal, series} {
			if id != series && in != rmSeasonal {
				continue
			}
			r := newRemoving(t, "v2")
			librarytest.Write(t, r.original[rmSeasonal], []byte(theOriginal))
			at := r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
			dir := filepath.Join(r.pkg[in], "hls")
			mkdir(t, dir)
			link(t, dir, filepath.Join(r.p.Arrivals, "alias"))
			arrival := filepath.Join(r.p.Arrivals, "alias", "Title.mkv")
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET librarypath = $2 WHERE item_id = $1`, rmSeasonal, "alias/Title.mkv")
			if err := os.Rename(at, arrival); err != nil {
				t.Fatal(err)
			}
			res, err := r.svc.RemoveItem(context.Background(), id, false, true, "")
			if err != nil || !res.Deleted || !lies(dir) || !strings.Contains(strings.Join(res.Errors, "\n"), arrival) {
				t.Errorf("in the package of %s, %s removed: %+v, %v; it is there: %v", in[:4], id[:4], res, err, lies(dir))
			}
		}
	}
}

// A file is one under two names only when it has two: a path through a linked
// folder is none. A link that was not made, whatever its maker says, costs no
// original.
func TestAFileUnderTwoNamesHasTwo(t *testing.T) {
	dir := t.TempDir()
	one, other := filepath.Join(dir, "in", "x.mkv"), filepath.Join(dir, "in", "y.mkv")
	librarytest.Write(t, one, []byte("x"))
	link(t, filepath.Join(dir, "in"), filepath.Join(dir, "alias"))
	if oneFile(one, filepath.Join(dir, "alias", "x.mkv")) {
		t.Error("one name by two paths is taken for two")
	}
	if err := os.Link(one, other); err != nil {
		t.Fatal(err)
	}
	if !oneFile(one, other) {
		t.Error("two names of one file are not taken for it")
	}

	for name, in := range inFolders {
		r := newRemoving(t, "v2")
		at := in(t, r)
		linksBy(t, func(_, _ string) error { return nil })
		res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, false, true, "")
		if err != nil || !there(at) || !strings.Contains(strings.Join(res.Errors, "\n"), "the original "+at+" is kept") {
			t.Errorf("%s: %+v, %v; the original is there: %v", name, res, err, there(at))
		}
	}
}

// A removal cut off after it had changed the name an original has in its folder
// left it under that one: the preview counts it, a removal with the files
// deletes and counts it, one with the packages puts it back where it arrived,
// and one with neither gives it its name again and says that it stays.
func TestAnOriginalLeftUnderTheNameItGoesByIsFound(t *testing.T) {
	ctx := context.Background()
	for _, arrived := range []bool{true, false} {
		for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			r := newRemoving(t, "v2")
			at := inFolders["its version's"](t, r)
			names := int32(1)
			if arrived {
				names = 2
				if err := os.Link(at, r.original[rmSeasonal]); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(at, at+".removing"); err != nil {
				t.Fatal(err)
			}
			plan, err := r.svc.PreviewRemoval(ctx, rmSeasonal)
			if err != nil || plan.Files != names || len(plan.OnlyCopies) != 0 || !there(at+".removing") {
				t.Errorf("arrived %v: PreviewRemoval: %+v, %v; want %d files", arrived, plan, err, names)
			}
			res, err := r.svc.RemoveItem(ctx, rmSeasonal, tick.files, tick.packages, "")
			if err != nil || !res.Deleted || there(at+".removing") {
				t.Errorf("arrived %v, %+v: %+v, %v; it is under that name: %v", arrived, tick, res, err, there(at+".removing"))
			}
			if want := map[bool]int32{true: names}[tick.files]; res.FilesRemoved != want {
				t.Errorf("arrived %v, %+v: %d files removed, want %d", arrived, tick, res.FilesRemoved, want)
			}
			nothing := !tick.files && !tick.packages
			if said := strings.Join(res.Errors, "\n"); there(at) != nothing || strings.Contains(said, at) != nothing || !nothing && said != "" {
				t.Errorf("arrived %v, %+v: it is in its folder: %v; said %q", arrived, tick, there(at), said)
			}
			if want := !tick.files && (arrived || tick.packages); there(r.original[rmSeasonal]) != want {
				t.Errorf("arrived %v, %+v: it is where it arrived: %v, want %v", arrived, tick, !want, want)
			}
		}
	}
}
