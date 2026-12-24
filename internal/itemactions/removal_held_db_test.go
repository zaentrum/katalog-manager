package itemactions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// reach gives another title the file at path by the way w.
func (r *removing) reach(t *testing.T, w librarytest.Way, path string) {
	t.Helper()
	mkdir(t, r.root())
	at := filepath.Join(r.root(), "Another name.mkv")
	switch {
	case w.Untold:
		link(t, "Another name.mkv", at)
	case w.Name == "a link of another name":
		link(t, path, at)
	default:
		at = w.To(t, path)
	}
	r.share(t, rmElsewhere, at)
}

// An original that stays for another title, in its own version's folder, where
// every original of the v2 layout lies once it is packaged, keeps that folder:
// the packages of its title go with the files, and this one does not. The
// preview says both, and so does the answer. One of which it cannot be told
// refuses the removal, and nothing goes.
func TestAnOriginalThatStaysKeepsItsVersionsFolder(t *testing.T) {
	ctx := context.Background()
	for _, target := range []string{rmDirect, series} {
		for _, w := range librarytest.Ways() {
			t.Run(target[:4]+", "+w.Name, func(t *testing.T) {
				r := newRemoving(t, "v2")
				at := r.inVersion(t, rmDirect, r.original[rmDirect], r.pkg[rmDirect])
				r.original[rmDirect] = at
				r.reach(t, w, at)
				before, err := r.svc.PreviewRemoval(ctx, target)
				if err != nil {
					t.Fatal(err)
				}
				res, err := r.svc.RemoveItem(ctx, target, true, true, "")
				if !there(at) {
					t.Fatal("the file of the other title is gone")
				}
				if w.Untold {
					refusal(t, err, codeFolderNotThere, "nothing was removed", rmElsewhere, "cannot be told", "without deleteFiles")
					if before.Refused == nil || !strings.Contains(*before.Refused, "cannot be told") {
						t.Errorf("PreviewRemoval: %+v", before)
					}
					r.untouched(t, "refused", rmAll()...)
					return
				}
				if err != nil || !res.Deleted || r.has(t, rmDirect) {
					t.Fatalf("RemoveItem: %+v, %v", res, err)
				}
				folder := filepath.Dir(filepath.Dir(r.pkg[rmDirect]))
				for what, said := range map[string]string{"the answer": strings.Join(res.Errors, "\n"), "the preview": strings.Join(before.Kept, "\n")} {
					if !strings.Contains(said, "is a file of item "+rmElsewhere) || !strings.Contains(said, folder) && !strings.Contains(said, r.p.SeriesDir(series)) {
						t.Errorf("%s says %q; want the other title and the folder %s", what, said, folder)
					}
				}
				if target == rmDirect && (before.Packages != 0 || res.PackagesRemoved != 0) {
					t.Errorf("%d packages go, says the preview; %d went, says the answer; want none", before.Packages, res.PackagesRemoved)
				}
				if target == series && (there(r.pkg[rmRetired]) || there(r.original[rmSeasonal])) {
					t.Errorf("another episode's package is there: %v; another's file: %v", there(r.pkg[rmRetired]), there(r.original[rmSeasonal]))
				}
			})
		}
	}
}

// Any file in a folder that goes keeps it while another title has it, by a link
// of another name too: also when the packages go alone, and one the catalog does
// not know as this title's.
func TestAFileInAFolderThatGoesKeepsIt(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, files := range []bool{true, false} {
			for _, name := range []string{"original.mkv", "hls/film.mp4"} {
				t.Run(fmt.Sprintf("%s, the files too: %v", name, files), func(t *testing.T) {
					r := newRemoving(t, layout)
					at := filepath.Join(r.pkg[rmDirect], name)
					librarytest.Write(t, at, []byte("the only copy of another film"))
					by := filepath.Join(r.root(), "By.mkv")
					link(t, at, by)
					r.share(t, rmElsewhere, by)
					res, err := r.svc.RemoveItem(context.Background(), rmDirect, files, true, "")
					if err != nil || res.PackagesRemoved != 0 || !there(at) || !strings.Contains(strings.Join(res.Errors, "\n"), rmElsewhere) {
						t.Errorf("RemoveItem: %+v, %v; the file is there: %v", res, err, there(at))
					}
				})
			}
		}
	})
}

// An episode's original, in its version's folder, of which it cannot be told
// whether an episode that goes after it has it, is kept until that one is gone,
// and its folder with it: a removal that ends between has lost neither.
func TestAFileALaterEpisodeMayHaveStaysUntilThatIsGone(t *testing.T) {
	for _, ends := range []bool{false, true} {
		r := newRemoving(t, "v2")
		at := r.inVersion(t, rmDirect, r.original[rmDirect], r.pkg[rmDirect])
		circle := filepath.Join(r.root(), "circle.mkv")
		mkdir(t, r.root())
		link(t, "circle.mkv", circle)
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
			VALUES ('circle', $1, 'x', $2, 1, 'present')`, rmSeasonal, circle)
		if ends {
			r.re.asItGoes(rmRetired, func() { // the one before
				storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, rmSeasonal, rmOtherSeason)
			})
		}
		res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		if ends {
			refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed")
		} else if err != nil || res.ItemsRemoved != 6 {
			t.Errorf("RemoveItem: %+v, %v", res, err)
		}
		if there(at) != ends {
			t.Errorf("the removal ended early: %v; the file is there: %v", ends, there(at))
		}
	}
}

// A file that may be an original, which the catalog does not know, keeps the
// folder it lies in, also while it cannot be told whether another title has it.
func TestAnUnknownOriginalInAFolderThatGoesKeepsIt(t *testing.T) {
	r := newRemoving(t, "v2")
	at := filepath.Join(r.pkg[rmRetired], "original.mkv")
	librarytest.Write(t, at, []byte("the only copy of another film"))
	mkdir(t, r.root())
	circle := filepath.Join(r.root(), "circle.mkv")
	link(t, "circle.mkv", circle)
	r.share(t, rmElsewhere, circle)
	res, err := r.svc.RemoveItem(context.Background(), rmRetired, true, true, "")
	if !there(at) {
		t.Fatalf("the file is gone: %+v, %v", res, err)
	}
	if err != nil || !says(res.Errors, at) {
		t.Errorf("RemoveItem: %+v, %v", res, err)
	}
}

// A file two episodes have, which lies in the version's folder of the first,
// goes with the second, and the folder with it: under a series, and under a
// season, which has no folder of its own that would go last.
func TestAFolderKeptForAnotherEpisodeGoesWithIt(t *testing.T) {
	for _, target := range []string{series, rmSeason} {
		for _, w := range librarytest.Ways() {
			if w.Untold {
				continue
			}
			t.Run(target[:4]+", "+w.Name, func(t *testing.T) {
				r := newRemoving(t, "v2")
				at := r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
				r.reach(t, w, at)
				storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET item_id = $1 WHERE item_id = $2 AND isprimary`,
					rmSeasonalRetired, rmElsewhere)
				res, err := r.svc.RemoveItem(context.Background(), target, true, true, "")
				linked := r.pkg[rmSeasonal] + " linked" // a link in the folder, which stays with it
				if err != nil || there(linked) != says(res.Errors, linked) || !there(linked) && len(res.Errors) != 0 {
					t.Errorf("RemoveItem: %+v, %v", res, err)
				}
				if folder := filepath.Dir(filepath.Dir(r.pkg[rmSeasonal])); there(at) || there(folder) != there(linked) {
					t.Errorf("the file is there: %v; the folder: %v", there(at), there(folder))
				}
			})
		}
	}
}

// As many removals at once as the pool has connections, each with a file that
// another title keeps, all end.
func TestAsManyRemovalsAsThePoolHasConnectionsEnd(t *testing.T) {
	r := newRemoving(t, "legacy")
	n := int(r.st.Pool().Config().MaxConns)
	r.svc.places = make(chan struct{}, n) // else half as many hold one at once
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%07d-0000-4000-8000-000000000001", i)
		p := filepath.Join(r.root(), "many", ids[i]+".mkv")
		librarytest.Write(t, p, []byte("x"))
		storetest.AddItem(t, r.st, ids[i], "movie", "T"+ids[i], "")
		file(t, r.st, ids[i], p)
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ($1, $2, $3, false)`,
			"of-"+ids[i][:8], rmElsewhere, p)
	}
	// each has its connection before the first goes on
	var begun sync.WaitGroup
	begun.Add(n)
	var mu sync.Mutex
	looks := 0
	r.svc.looking = func(stage string) {
		mu.Lock()
		looks++
		first := looks <= n
		mu.Unlock()
		if first {
			begun.Done()
			begun.Wait()
		}
	}
	// A title's file by its own path is told without a look: one more by a link.
	for i, id := range ids {
		by := filepath.Join(r.root(), "many", fmt.Sprintf("by-%d.mkv", i))
		p := filepath.Join(r.root(), "many", id+".mkv")
		link(t, p, by)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE id = $1`, "of-"+id[:8], by)
	}
	type end struct {
		res graph.RemoveResult
		err error
	}
	done := make(chan end, n)
	for _, id := range ids {
		go func() {
			res, err := r.svc.RemoveItem(context.Background(), id, true, false, "")
			done <- end{res, err}
		}()
	}
	limit := time.After(90 * time.Second)
	for i := range n {
		select {
		case e := <-done:
			if e.err != nil || !e.res.Deleted || len(e.res.Errors) != 1 {
				t.Errorf("RemoveItem: %+v, %v", e.res, e.err)
			}
		case <-limit:
			t.Fatalf("%d of %d removals still wait", n-i, n)
		}
	}
}

// While the packager has a title's original in the folder it makes a version in,
// the folder it arrived in is empty, and no disk is away for it: another title
// is removed with its file. A title that has the original by a link keeps it
// where it is now. Where the original is not known to be there, the removal is
// refused before a row goes.
func TestARemovalWhileAnotherTitleIsPackaged(t *testing.T) {
	ctx := context.Background()
	t.Run("another's file goes", func(t *testing.T) {
		r := newRemoving(t, "v2")
		r.staged(t, rmSeasonal, r.original[rmSeasonal])
		if plan, err := r.svc.PreviewRemoval(ctx, rmElsewhere); err != nil || plan.Refused != nil || plan.Files != 1 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, rmElsewhere, true, false, "")
		if err != nil || res.FilesRemoved != 1 || len(res.Errors) != 0 || there(r.original[rmElsewhere]) {
			t.Errorf("RemoveItem: %+v, %v; its file is there: %v", res, err, there(r.original[rmElsewhere]))
		}
	})
	t.Run("the file it has goes not", func(t *testing.T) {
		r := newRemoving(t, "v2")
		at := r.staged(t, rmSeasonal, r.original[rmSeasonal])
		r.share(t, rmElsewhere, at)
		// the title that is packaged has it too
		res, err := r.svc.RemoveItem(ctx, rmSeasonal, true, false, "")
		if err != nil || !there(at) || !strings.Contains(strings.Join(res.Errors, "\n"), rmElsewhere) {
			t.Errorf("RemoveItem: %+v, %v; the file is there: %v", res, err, there(at))
		}
	})
	t.Run("in a version's folder the catalog does not know yet", func(t *testing.T) {
		r := newRemoving(t, "v2")
		place, err := library.PlaceOf(ctx, r.st.Pool(), rmSeasonal)
		if err != nil {
			t.Fatal(err)
		}
		at := filepath.Join(r.p.ItemDir(place), "versions", "77777777-0000-4000-8000-000000000077", "original.mkv")
		mkdir(t, filepath.Dir(at))
		if err := os.Rename(r.original[rmSeasonal], at); err != nil {
			t.Fatal(err)
		}
		size, qh1, err := library.QH1(at)
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $2, qh1 = $3 WHERE item_id = $1`, rmSeasonal, size, qh1)
		res, err := r.svc.RemoveItem(ctx, rmElsewhere, true, false, "")
		if err != nil || res.FilesRemoved != 1 || len(res.Errors) != 0 {
			t.Errorf("RemoveItem: %+v, %v", res, err)
		}
	})
	t.Run("not known to be there", func(t *testing.T) {
		r := newRemoving(t, "v2")
		r.staged(t, rmSeasonal, "")
		plan, err := r.svc.PreviewRemoval(ctx, rmElsewhere)
		if err != nil || plan.Refused == nil || plan.Files != 0 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
		_, err = r.svc.RemoveItem(ctx, rmElsewhere, true, false, "")
		refusal(t, err, codeFolderNotThere, "nothing was removed", rmSeasonal, "cannot be told")
		r.untouched(t, "refused", rmElsewhere)
		if res, err := r.svc.RemoveItem(ctx, rmElsewhere, false, false, ""); err != nil || !res.Deleted || !there(r.original[rmElsewhere]) {
			t.Errorf("RemoveItem without the files: %+v, %v", res, err)
		}
	})
}

// What comes up once the removal was checked is asked again before anything of
// the item goes: it stays, whole, and so do those after it.
func TestAFileOfWhichNothingCanBeToldAnyMoreEndsARemoval(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, at := range []string{rmDirect, rmSeasonal} {
			r := newRemoving(t, layout)
			r.re.asItGoes(at, func() {
				mkdir(t, r.root())
				circle := filepath.Join(r.root(), "circle.mkv")
				link(t, "circle.mkv", circle)
				r.share(t, rmElsewhere, circle)
			})
			_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			if at == rmDirect {
				refusal(t, err, codeFolderNotThere, "nothing was removed", "cannot be told")
				r.untouched(t, "the first", rmAll()...)
				continue
			}
			refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed", "cannot be told")
			r.untouched(t, "a later one", rmSeasonal, rmSeasonalRetired, rmSeason, series)
		}
	})
}

// Two titles of one file removed at once: both go, and the file with them, or an
// answer says that it stays.
func TestTwoTitlesOfOneFileRemovedAtOnce(t *testing.T) {
	for range 6 {
		r := newRemoving(t, "legacy")
		f, by := r.original[rmDirect], filepath.Join(r.root(), "By.mkv")
		link(t, f, by)
		r.share(t, rmElsewhere, by)
		var all sync.WaitGroup
		var said [2]string
		for k, id := range []string{rmDirect, rmElsewhere} {
			all.Add(1)
			go func() {
				defer all.Done()
				res, err := r.svc.RemoveItem(context.Background(), id, true, false, "")
				if said[k] = strings.Join(res.Errors, "\n"); err != nil || !res.Deleted {
					t.Errorf("RemoveItem: %+v, %v", res, err)
				}
			}()
		}
		all.Wait()
		for _, p := range []string{f, by} {
			if there(p) && !strings.Contains(said[0]+said[1], p) {
				t.Errorf("%s stays, and no answer says so: %q", p, said)
			}
		}
	}
}

// The file of an item whose removal did not end is its own still: it is not
// asked for again, nor said to stay.
func TestTheFileOfAnItemThatStaysIsNotAskedForAgain(t *testing.T) {
	r := newRemoving(t, "legacy")
	r.share(t, rmElsewhere, r.original[rmDirect])
	storetest.Exec(t, r.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'no commit'; END $$`)
	storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER refuse AFTER DELETE ON com_nalet_katalog_items
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`)
	_, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, "")
	if msg := refusal(t, err, codeRemovalUnfinished, "0 of 1 items were removed"); strings.Contains(msg, "media: ") {
		t.Errorf("%q", msg)
	}
	r.untouched(t, "no commit", rmDirect)
}
