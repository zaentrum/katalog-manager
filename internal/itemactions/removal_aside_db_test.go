package itemactions

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// linksBy has hardLink be do until the test ends.
func linksBy(t *testing.T, do func(from, to string) error) {
	t.Helper()
	was := hardLink
	hardLink = do
	t.Cleanup(func() { hardLink = was })
}

func reads(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// inFolders are the folders a removal puts an original back from: its
// version's, and the one the packager builds a version in. Each answers where
// the original of rmSeasonal is then.
var inFolders = map[string]func(t *testing.T, r *removing) string{
	"its version's": func(t *testing.T, r *removing) string {
		return r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
	},
	"the staging": func(t *testing.T, r *removing) string { return r.staged(t, rmSeasonal, r.original[rmSeasonal]) },
	"the staging of a run that ended": func(t *testing.T, r *removing) string {
		return r.ended(t, rmSeasonal, r.original[rmSeasonal], "version.ended")
	},
}

// An original put back where it arrived takes no other file's place, also not
// that of one which lands there at that moment: both stay, and the answer says
// so.
func TestAnOriginalPutBackOverwritesNoFile(t *testing.T) {
	const arrived = "a new arrival"
	for name, in := range inFolders {
		t.Run(name, func(t *testing.T) {
			r := newRemoving(t, "v2")
			at := in(t, r)
			linksBy(t, func(from, to string) error {
				librarytest.Write(t, to, []byte(arrived))
				return os.Link(from, to)
			})
			res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, false, true, "")
			said := strings.Join(res.Errors, "\n")
			if err != nil || !strings.Contains(said, "the original "+at+" is kept") || !strings.Contains(said, r.original[rmSeasonal]) {
				t.Errorf("RemoveItem: %+v, %v", res, err)
			}
			if !there(at) || reads(r.original[rmSeasonal]) != arrived {
				t.Errorf("the original is in its folder: %v; where it arrived lies %q", there(at), reads(r.original[rmSeasonal]))
			}
		})
	}

	// One that is written at any moment of the removal.
	for range 12 {
		r := newRemoving(t, "v2")
		at := r.original[rmSeasonal]
		r.inVersion(t, rmSeasonal, at, r.pkg[rmSeasonal])
		if err := os.RemoveAll(filepath.Dir(at)); err != nil {
			t.Fatal(err)
		}
		wrote, stop := make(chan bool, 1), make(chan struct{})
		go func() {
			for {
				select {
				case <-stop:
					wrote <- false
					return
				default:
				}
				f, err := os.OpenFile(at, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
				if err == nil {
					_, _ = f.WriteString(arrived)
					_ = f.Close()
				}
				if err == nil || os.IsExist(err) {
					wrote <- err == nil
					return
				}
			}
		}()
		res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, false, true, "")
		close(stop)
		if <-wrote && reads(at) != arrived {
			t.Errorf("the new arrival is overwritten: %+v, %v", res, err)
		}
	}
}

// Where the file system gives a file no second name, an original stays in its
// folder, and the answer names it: it is not renamed, which could take
// another file's place, and not deleted.
func TestAnOriginalStaysWhereNoLinkCanBeMade(t *testing.T) {
	for name, in := range inFolders {
		for _, no := range []error{syscall.EPERM, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOSYS, syscall.EXDEV} {
			t.Run(name+", "+no.Error(), func(t *testing.T) {
				r := newRemoving(t, "v2")
				at := in(t, r)
				linksBy(t, func(from, to string) error { return &os.LinkError{Op: "link", Old: from, New: to, Err: no} })
				res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, false, true, "")
				if err != nil || !res.Deleted || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "the original "+at+" is kept") {
					t.Errorf("RemoveItem: %+v, %v", res, err)
				}
				if reads(at) != "an original" || there(r.original[rmSeasonal]) {
					t.Errorf("the original is in its folder: %q; where it arrived: %v", reads(at), there(r.original[rmSeasonal]))
				}
			})
		}
	}
}

// A removal cut off between the two steps of putting an original back leaves
// it under both names: asked again, it takes the one in the folder away, and
// with the files both.
func TestAnOriginalLeftUnderBothNamesIsOne(t *testing.T) {
	for _, files := range []bool{false, true} {
		r := newRemoving(t, "v2")
		at := inFolders["its version's"](t, r)
		if err := os.Link(at, r.original[rmSeasonal]); err != nil {
			t.Fatal(err)
		}
		res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, files, true, "")
		if err != nil || !res.Deleted || len(res.Errors) != 0 || there(at) || there(r.original[rmSeasonal]) == files {
			t.Errorf("files %v: %+v, %v; it is in the folder: %v, where it arrived: %v", files, res, err, there(at), there(r.original[rmSeasonal]))
		}
	}
}

// An original whose place is the folder it lies in, reached through a linked
// folder, has one name, not two: it stays.
func TestAnOriginalReachedByTwoPathsIsNotTakenForTwoNames(t *testing.T) {
	r := newRemoving(t, "v2")
	at := inFolders["its version's"](t, r)
	link(t, filepath.Dir(at), filepath.Join(r.p.Arrivals, "alias"))
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET librarypath = 'alias/original.mkv' WHERE item_id = $1`, rmSeasonal)
	res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, false, true, "")
	if err != nil || !res.Deleted || !strings.Contains(strings.Join(res.Errors, "\n"), "the original "+at+" is kept") || reads(at) != "an original" {
		t.Errorf("RemoveItem: %+v, %v; the original reads %q", res, err, reads(at))
	}
}

// A removal that is not asked for the packages does not need them read.
func TestARemovalWithoutThePackagesGoesOnWhenTheyCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read anything")
	}
	r := newRemoving(t, "v2")
	dir := filepath.Join(r.cfg.PackagesRoot, "shows")
	mkdir(t, filepath.Join(dir, rmDirect[:2]))
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, true, ""); err == nil {
		t.Errorf("RemoveItem with the packages: %+v", res)
	}
	r.untouched(t, "the packages not read", rmDirect)
	if res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, ""); err != nil || !res.Deleted || res.FilesRemoved != 1 {
		t.Errorf("RemoveItem without the packages: %+v, %v", res, err)
	}
}

// itemDir is the episode's folder in the record.
func (r *removing) itemDir(id string) string { return filepath.Dir(filepath.Dir(r.pkg[id])) }

// setAside has the folder dir where a removal that was cut off left it.
func setAside(t *testing.T, dir string) string {
	t.Helper()
	if err := os.Rename(dir, asideOf(dir)); err != nil {
		t.Fatal(err)
	}
	return asideOf(dir)
}

// A folder a removal that was cut off left aside is a package of its title: the
// preview counts it, an original in it, and says when it is the only copy, and
// changes nothing. A removal without the packages puts it back in its place and
// says that it stays; one with them deletes it, an original in it put back
// where it arrived, or deleted and counted with the files.
func TestAFolderLeftAsideIsSaid(t *testing.T) {
	ctx := context.Background()
	const stray = "versions/77777777-0000-4000-8000-000000000077/original.mkv"
	for _, c := range []struct {
		name string
		id   string
		// aside makes it, and answers the folder's place and that of an original
		// in it, "" for none. known says that the catalog knows the original.
		aside func(t *testing.T, r *removing) (dir, original string)
		known bool
	}{
		{"the only copy", rmRetired, func(t *testing.T, r *removing) (string, string) {
			setAside(t, r.itemDir(rmRetired))
			return r.itemDir(rmRetired), ""
		}, false},
		{"with its original", rmSeasonal, func(t *testing.T, r *removing) (string, string) {
			at := inFolders["its version's"](t, r)
			setAside(t, r.itemDir(rmSeasonal))
			return r.itemDir(rmSeasonal), at
		}, true},
		{"the staging, with its original", rmSeasonal, func(t *testing.T, r *removing) (string, string) {
			at := inFolders["the staging"](t, r)
			setAside(t, filepath.Dir(filepath.Dir(at)))
			return filepath.Dir(filepath.Dir(at)), at
		}, true},
		{"the staging of a run that ended, with its original", rmSeasonal, func(t *testing.T, r *removing) (string, string) {
			at := inFolders["the staging of a run that ended"](t, r)
			setAside(t, filepath.Dir(filepath.Dir(at)))
			return filepath.Dir(filepath.Dir(at)), at
		}, true},
		{"with a file that may be an original", rmRetired, func(t *testing.T, r *removing) (string, string) {
			at := filepath.Join(r.itemDir(rmRetired), stray)
			librarytest.Write(t, at, []byte("a stray"))
			setAside(t, r.itemDir(rmRetired))
			return r.itemDir(rmRetired), at
		}, false},
	} {
		for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			t.Run(c.name, func(t *testing.T) {
				r := newRemoving(t, "v2")
				dir, original := c.aside(t, r)
				only, files, packages := 0, int32(0), int32(1)
				if original == "" {
					only = 1
				} else if c.known {
					files = 1
				} else {
					packages = 0 // it stays with a file the catalog does not know
				}
				if strings.HasPrefix(c.name, "the staging") {
					packages = 2 // and the title's folder
				}
				plan, err := r.svc.PreviewRemoval(ctx, c.id)
				if err != nil || plan.Refused != nil || plan.Packages != packages || plan.Files != files || len(plan.OnlyCopies) != only {
					t.Errorf("PreviewRemoval: %+v, %v; want %d packages, %d files, %d only copies", plan, err, packages, files, only)
				}
				if !there(asideOf(dir)) || there(dir) {
					t.Error("the preview moved the folder")
				}

				res, err := r.svc.RemoveItem(ctx, c.id, tick.files, tick.packages, "")
				if err != nil || !res.Deleted || there(asideOf(dir)) {
					t.Fatalf("%+v: %+v, %v; it is aside: %v", tick, res, err, there(asideOf(dir)))
				}
				said := strings.Join(res.Errors, "\n")
				stays := !tick.packages || original != "" && !c.known
				if there(dir) != stays || strings.Contains(said, dir) != stays || !stays && said != "" {
					t.Errorf("%+v: the folder is there: %v, want %v; said %q", tick, there(dir), stays, said)
				}
				if tick.packages && !stays && len(res.OnlyCopies) != only {
					t.Errorf("%+v: only copies %q, want %d", tick, res.OnlyCopies, only)
				}
				if original == "" {
					return
				}
				goes := tick.files && c.known
				if want := map[bool]int32{true: 1}[goes]; res.FilesRemoved != want {
					t.Errorf("%+v: %d files removed, want %d", tick, res.FilesRemoved, want)
				}
				if back := c.known && !tick.files && tick.packages; back && !there(r.original[c.id]) || !back && there(original) == goes {
					t.Errorf("%+v: the original is in its folder: %v, where it arrived: %v", tick, there(original), there(r.original[c.id]))
				}
			})
		}
	}
}

// A removal the catalog gives up as a deadlock once it had put a folder back
// says and counts of it, taken again, what it does at once.
func TestAFolderPutBackIsSaidWhenTheRemovalIsTriedAgain(t *testing.T) {
	for _, all := range []bool{false, true} {
		r := newRemoving(t, "v2")
		dir := r.itemDir(rmSeasonal)
		inFolders["its version's"](t, r)
		setAside(t, dir)
		r.deadlocksAt(t, rmSeasonal, 1, false)
		res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, all, all, "")
		if err != nil || !res.Deleted || there(dir) == all || (len(res.Errors) == 1) == all {
			t.Errorf("all %v: %+v, %v; the folder is there: %v", all, res, err, there(dir))
		}
		if want := map[bool]int32{true: 1}[all]; res.FilesRemoved != want {
			t.Errorf("all %v: %d files removed, want %d", all, res.FilesRemoved, want)
		}
	}
}

// A folder left aside whose place another has taken since stays there, and the
// preview and the removal say so.
func TestAFolderLeftAsideWhosePlaceIsTakenStays(t *testing.T) {
	ctx := context.Background()
	for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		r := newRemoving(t, "v2")
		at := inFolders["its version's"](t, r)
		aside := setAside(t, r.itemDir(rmSeasonal))
		librarytest.Write(t, filepath.Join(r.pkg[rmSeasonal], "manifest.json"), []byte("{}"))
		plan, err := r.svc.PreviewRemoval(ctx, rmSeasonal)
		if err != nil || !strings.Contains(strings.Join(plan.Kept, "\n"), aside) {
			t.Errorf("PreviewRemoval: %+v, %v; want %s kept", plan, err, aside)
		}
		res, err := r.svc.RemoveItem(ctx, rmSeasonal, tick.files, tick.packages, "")
		if err != nil || !strings.Contains(strings.Join(res.Errors, "\n"), aside) {
			t.Errorf("%+v: %+v, %v; want %s said", tick, res, err, aside)
		}
		if in := filepath.Join(aside, strings.TrimPrefix(at, r.itemDir(rmSeasonal))); !there(in) {
			t.Errorf("%+v: the original in the folder left aside is gone", tick)
		}
	}
}

// A folder of no item, left aside among a series' episodes, is back in its place
// and stays with the series' folder, whatever is asked to go: the preview counts
// nothing of it, and names it.
func TestAFolderLeftAsideInASeriesIsSaid(t *testing.T) {
	ctx := context.Background()
	for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		r := newRemoving(t, "v2")
		dir := filepath.Join(filepath.Dir(r.itemDir(rmDirect)), "99999999-0000-4000-8000-000000000099")
		at := filepath.Join(dir, "versions", "77777777-0000-4000-8000-000000000077", "original.mkv")
		librarytest.Write(t, at, []byte("a stray"))
		setAside(t, dir)
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil || plan.Files != 2 || plan.Packages != 4 || !says(plan.Kept, asideOf(dir)) {
			t.Errorf("PreviewRemoval: %+v, %v; want 2 files and 4 packages, and it named", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, series, tick.files, tick.packages, "")
		if err != nil || res.ItemsRemoved != 6 || there(asideOf(dir)) {
			t.Fatalf("%+v: %+v, %v; it is aside: %v", tick, res, err, there(asideOf(dir)))
		}
		if !there(at) || !says(res.Errors, dir) {
			t.Errorf("%+v: the original is there: %v; said %q", tick, there(at), res.Errors)
		}
		if want := map[bool]int32{true: 2}[tick.files]; res.FilesRemoved != want {
			t.Errorf("%+v: %d files removed, want %d", tick, res.FilesRemoved, want)
		}
	}
}

// The lock of a removal is its catalog's: another catalog of the same database
// removes an item of the same id meanwhile, and this one does not.
func TestARemovalsLockIsTheCatalogs(t *testing.T) {
	ctx := context.Background()
	r, other := newRemoving(t, "legacy"), newRemoving(t, "legacy")
	_, release, err := r.svc.newRemoval(ctx, series, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if res, err := other.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 {
		t.Errorf("RemoveItem in another catalog meanwhile: %+v, %v", res, err)
	}
	_, err = r.svc.RemoveItem(ctx, rmSeasonal, true, true, "")
	refusal(t, err, codeItemBusy, "removed already")
	r.untouched(t, "removed already", rmAll()...)
}

// watchedLog is a log that notes the lines written while there answers true.
type watchedLog struct {
	there func() bool
	lines []string
}

func (w *watchedLog) Write(p []byte) (int, error) {
	if w.there() {
		w.lines = append(w.lines, string(p))
	}
	return len(p), nil
}

// A title is logged, by its id and its name, before its package, the only copy,
// goes: a service that ends then leaves word of it. One that has its original
// is not.
func TestAnOnlyCopyIsLoggedBeforeItGoes(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		w := &watchedLog{there: func() bool { return there(r.pkg[rmRetired]) }}
		was := log.Writer()
		log.SetOutput(w)
		defer log.SetOutput(was)
		if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || len(res.OnlyCopies) != 2 {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		log.SetOutput(was)
		said := false
		for _, line := range w.lines {
			if !strings.Contains(line, "only copy") {
				continue
			}
			said = said || strings.Contains(line, rmRetired) && strings.Contains(line, "A Series · S01E02 · Title b2b2")
			if strings.Contains(line, rmDirect) {
				t.Errorf("a title whose original is there is logged: %s", line)
			}
		}
		if !said {
			t.Errorf("before the only copy went the log had %q", w.lines)
		}
	})
}
