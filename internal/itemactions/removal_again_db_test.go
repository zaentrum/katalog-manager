package itemactions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// staged has the episode's original where a run of the packager that died
// left it: in the folder it builds a version in, with its note of where it came
// from (from, "" for no note).
func (r *removing) staged(t *testing.T, id, from string) string {
	t.Helper()
	const vid = "77777777-0000-4000-8000-000000000077"
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state)
		VALUES ($1, $2::varchar, ARRAY['s-' || left($2::varchar, 8)], 'building')`, vid, id)
	staging := r.p.StagingDir(vid)
	at := filepath.Join(staging, "version", "original.mkv")
	librarytest.Write(t, filepath.Join(staging, ".packaging"), []byte("{}"))
	mkdir(t, filepath.Dir(at))
	if from != "" {
		librarytest.Write(t, filepath.Join(staging, ".original"), []byte(fmt.Sprintf(`{"from":%q,"to":%q}`, from, at)))
	}
	if err := os.Rename(r.original[id], at); err != nil {
		t.Fatal(err)
	}
	return at
}

// ended is staged with that run over: the folder it built the version in is put
// aside with the film and what else it held, beside what it built of the source
// and of an extra, and the run's note (from, "" for none) names the film in
// the folder noted.
func (r *removing) ended(t *testing.T, id, from, noted string) string {
	t.Helper()
	built := filepath.Dir(r.staged(t, id, ""))
	staging := filepath.Dir(built)
	aside := filepath.Join(staging, "version.ended")
	if err := os.Rename(built, aside); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"version.ended/hls/master.m3u8", "version.ended/version.json", "source.ended/source.json",
		"extra.ended/extra.json"} {
		librarytest.Write(t, filepath.Join(staging, filepath.FromSlash(name)), []byte("{}"))
	}
	if from != "" {
		librarytest.Write(t, filepath.Join(staging, ".original"),
			[]byte(fmt.Sprintf(`{"from":%q,"to":%q}`, from, filepath.Join(staging, noted, "original.mkv"))))
	}
	return filepath.Join(aside, "original.mkv")
}

// stagings are the ways a run that died leaves an original it had moved: in the
// folder it builds a version in, or in that one put aside, its note naming
// either.
var stagings = map[string]func(t *testing.T, r *removing, id, from string) string{
	"built": func(t *testing.T, r *removing, id, from string) string { return r.staged(t, id, from) },
	"put aside": func(t *testing.T, r *removing, id, from string) string {
		return r.ended(t, id, from, "version.ended")
	},
	"put aside after its note": func(t *testing.T, r *removing, id, from string) string {
		return r.ended(t, id, from, "version")
	},
}

// An original the packager had just moved into the folder it builds a version
// in is the title's, also once that folder is put aside: a removal that keeps
// the files puts it back where the packager's note says it came from, and keeps
// the folder when there is no such note, or another place in it, or the place
// is taken. One that deletes the files deletes it, whether or not the packages
// go.
func TestAnOriginalThePackagerWasMovingIsKept(t *testing.T) {
	ctx := context.Background()
	for stage, staged := range stagings {
		for name, c := range map[string]struct {
			note  func(r *removing) string
			taken bool
			says  string
		}{
			"noted":           {func(r *removing) string { return r.original[rmSeasonal] }, false, ""},
			"its place taken": {func(r *removing) string { return r.original[rmSeasonal] }, true, "may be an original"},
			"not noted":       {func(*removing) string { return "" }, false, "may be an original"},
			"another place":   {func(r *removing) string { return filepath.Join(r.root(), "elsewhere.mkv") }, false, "may be an original"},
		} {
			t.Run(stage+", "+name, func(t *testing.T) {
				r := newRemoving(t, "v2")
				at := staged(t, r, rmSeasonal, c.note(r))
				if c.taken {
					librarytest.Write(t, r.original[rmSeasonal], []byte("another file"))
				}
				res, err := r.svc.RemoveItem(ctx, series, false, true, "")
				if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 0 {
					t.Fatalf("RemoveItem: %+v, %v", res, err)
				}
				said := strings.Join(res.Errors, "\n")
				if c.says == "" {
					if said != "" || !there(r.original[rmSeasonal]) || there(filepath.Dir(filepath.Dir(at))) {
						t.Errorf("%q; the original is where it arrived: %v; the staging is there: %v", said, there(r.original[rmSeasonal]),
							there(filepath.Dir(filepath.Dir(at))))
					}
					return
				}
				if !there(at) || !strings.Contains(said, c.says) || !strings.Contains(said, "stays") {
					t.Errorf("the original is in the staging: %v; %q does not say %q", there(at), said, c.says)
				}
			})
		}
		for _, packages := range []bool{true, false} {
			r := newRemoving(t, "v2")
			at := staged(t, r, rmSeasonal, r.original[rmSeasonal])
			plan, err := r.svc.PreviewRemoval(ctx, rmSeasonal)
			if err != nil || plan.Files != 1 || len(plan.OnlyCopies) != 0 {
				t.Errorf("%s: PreviewRemoval: %+v, %v; want its file, which is an original", stage, plan, err)
			}
			res, err := r.svc.RemoveItem(ctx, rmSeasonal, true, packages, "")
			if err != nil || res.FilesRemoved != 1 || there(at) || len(res.Errors) != 0 {
				t.Errorf("%s: RemoveItem with the files, packages %v: %+v, %v; the original is there: %v", stage, packages, res, err, there(at))
			}
		}
	}
}

// deadlocksAt has the first n deletions of the item id given up as a deadlock,
// with late as they are committed.
func (r *removing) deadlocksAt(t *testing.T, id string, n int, late bool) {
	t.Helper()
	storetest.Exec(t, r.st, `CREATE SEQUENCE tries`)
	storetest.Exec(t, r.st, fmt.Sprintf(`CREATE FUNCTION give_up() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF OLD.id = '%s' AND nextval('tries') <= %d THEN RAISE EXCEPTION 'deadlock detected' USING ERRCODE = 'deadlock_detected'; END IF;
		RETURN OLD; END $$`, id, n))
	if late {
		storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER give_up AFTER DELETE ON com_nalet_katalog_items
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION give_up()`)
		return
	}
	storetest.Exec(t, r.st, `CREATE TRIGGER give_up BEFORE DELETE ON com_nalet_katalog_items FOR EACH ROW EXECUTE FUNCTION give_up()`)
}

// An item whose removal the catalog gives up as a deadlock before a file of it
// went is taken again, three times in all: then nothing is changed, and the
// catalog is busy, or, later in a series, the removal stops there. Once a file
// went, nothing is tried again.
func TestARemovalGivenUpAsADeadlockIsTriedAgain(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, late := range []bool{false, true} {
			// The files kept, it may be tried again until the row is committed.
			r := newRemoving(t, layout)
			r.deadlocksAt(t, rmDirect, 2, late)
			if res, err := r.svc.RemoveItem(ctx, rmDirect, false, false, ""); err != nil || res.ItemsRemoved != 1 || r.has(t, rmDirect) {
				t.Errorf("late %v, given up twice: %+v, %v", late, res, err)
			}
			r = newRemoving(t, layout)
			r.deadlocksAt(t, rmDirect, 3, late)
			if _, err := r.svc.RemoveItem(ctx, rmDirect, false, false, ""); !errors.Is(err, store.ErrBusy) {
				t.Errorf("late %v, given up three times: %v; want %v", late, err, store.ErrBusy)
			}
			r.untouched(t, "given up three times", rmAll()...)
		}

		r := newRemoving(t, layout)
		r.deadlocksAt(t, rmDirect, 3, false)
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if !errors.Is(err, store.ErrBusy) {
			t.Errorf("the first of a series given up three times: %v; want %v", err, store.ErrBusy)
		}
		r.untouched(t, "the first given up", rmAll()...)
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || len(res.OnlyCopies) != 2 {
			t.Errorf("RemoveItem again: %+v, %v", res, err)
		}

		r = newRemoving(t, layout)
		r.deadlocksAt(t, rmSeasonal, 3, false)
		_, err = r.svc.RemoveItem(ctx, series, true, true, "")
		msg := refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed")
		if errors.Is(err, store.ErrBusy) || strings.Contains(msg, "may be gone") {
			t.Errorf("the third given up three times: %v", err)
		}
		r.untouched(t, "the third given up", series, rmSeason, rmSeasonal, rmSeasonalRetired)

		r = newRemoving(t, layout)
		r.deadlocksAt(t, rmDirect, 1, true)
		_, err = r.svc.RemoveItem(ctx, rmDirect, true, true, "")
		refusal(t, err, codeRemovalUnfinished, "may be gone")
		if there(r.original[rmDirect]) || !r.has(t, rmDirect) {
			t.Errorf("given up once its files went: the original is there %v, the row %v", there(r.original[rmDirect]), r.has(t, rmDirect))
		}
	})
}

// The check of a removal the catalog gives up as a deadlock is made again, and
// a removal whose check is given up three times changes nothing: the catalog is
// busy.
func TestACheckGivenUpAsADeadlockIsMadeAgain(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, n := range []int{2, 3} {
			r := newRemoving(t, layout)
			asked := 0
			r.re.gives = func(id string) error {
				if id != rmSeasonal {
					return nil
				}
				if asked++; asked > n {
					return nil
				}
				_, err := r.st.Pool().Exec(context.Background(), `DO $$ BEGIN RAISE EXCEPTION 'deadlock detected' USING ERRCODE = 'deadlock_detected'; END $$`)
				return err
			}
			res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			if n == 3 {
				if !errors.Is(err, store.ErrBusy) {
					t.Errorf("a check given up three times: %v; want %v", err, store.ErrBusy)
				}
				r.untouched(t, "a check given up", rmAll()...)
				continue
			}
			if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 2 || len(res.OnlyCopies) != 2 {
				t.Errorf("a check given up twice: %+v, %v", res, err)
			}
		}
	})
}

// A folder the removal itself emptied is not one whose disk is away: stopped
// after the last file of a library's folder, or of the root, the removal asked
// again finishes. The folder put in another's place is one that is away.
func TestARemovalAskedAgainFindsTheFolderItEmptied(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, swapped := range []bool{false, true} {
			r := newRemoving(t, layout)
			folder := filepath.Join(r.root(), "kids", "shows")
			r.libraryFolder(t, folder)
			r.place(t, rmDirect, filepath.Join(folder, "A Series", "e1.mkv"))
			storetest.Exec(t, r.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'no commit'; END $$`)
			storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER refuse AFTER DELETE ON com_nalet_katalog_items
				DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`)
			_, err := r.svc.RemoveItem(ctx, series, true, true, "")
			refusal(t, err, codeRemovalUnfinished, "0 of 6 items were removed", "remove it again")
			storetest.Exec(t, r.st, `DROP TRIGGER refuse ON com_nalet_katalog_items`)
			if swapped {
				away(t, folder, true)
				_, err := r.svc.RemoveItem(ctx, series, true, true, "")
				refusal(t, err, codeFolderNotThere, folder, "without deleteFiles")
				continue
			}
			if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || !there(folder) {
				t.Errorf("RemoveItem again: %+v, %v; the library's folder is there: %v", res, err, there(folder))
			}
		}
	})
}

// A title whose package was gone before the removal, with no original of it,
// is not said to have lost its only copy by it.
func TestAnOnlyCopyGoneLongAgoIsNotNamed(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		if err := os.RemoveAll(r.pkg[rmRetired]); err != nil {
			t.Fatal(err)
		}
		plan, err := r.svc.PreviewRemoval(context.Background(), rmRetired)
		if err != nil || len(plan.OnlyCopies) != 0 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
		if res, err := r.svc.RemoveItem(context.Background(), rmRetired, true, true, ""); err != nil || !res.Deleted || len(res.OnlyCopies) != 0 {
			t.Errorf("RemoveItem: %+v, %v; want no only copy named", res, err)
		}
	})
}

// A title's row goes while what lies on another disk stays, where the folder of
// all shows' packages is a link: the preview says so, and does not count or
// name what stays. It says the same of a file another title has.
func TestTheRemovalPreviewSaysWhatStays(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		dir, disk := filepath.Join(r.cfg.PackagesRoot, "shows"), filepath.Join(t.TempDir(), "disk")
		if layout == "v2" {
			dir = filepath.Join(r.p.Root, library.SeriesDir)
		}
		if err := os.Rename(dir, disk); err != nil {
			t.Fatal(err)
		}
		link(t, disk, dir)
		plan, err := r.svc.PreviewRemoval(ctx, rmRetired)
		if err != nil || plan.Refused != nil || plan.Packages != 0 || len(plan.OnlyCopies) != 0 || len(plan.Kept) != 1 ||
			!strings.Contains(plan.Kept[0], "leads out of") {
			t.Errorf("PreviewRemoval, the shows' folder a link: %+v, %v", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, rmRetired, true, true, "")
		if err != nil || strings.Join(res.Errors, "\n") != strings.Join(plan.Kept, "\n") || !there(r.pkg[rmRetired]) {
			t.Errorf("RemoveItem: %+v, %v; the preview said %q; the package is there: %v", res, err, plan.Kept, there(r.pkg[rmRetired]))
		}

		r = newRemoving(t, layout)
		if plan, err := r.svc.PreviewRemoval(ctx, series); err != nil || len(plan.Kept) != 0 {
			t.Errorf("PreviewRemoval of a series of which nothing stays: %+v, %v", plan, err)
		}
		r.share(t, rmElsewhere, r.original[rmDirect])
		plan, err = r.svc.PreviewRemoval(ctx, series)
		if err != nil || len(plan.Kept) != 1 || !strings.Contains(plan.Kept[0], "is a file of item "+rmElsewhere+" too") {
			t.Errorf("PreviewRemoval, a file shared: %+v, %v", plan, err)
		}
	})
}

// A folder that goes is taken out of its place first and looked at again: what
// a worker put into it since it was looked at, and may be an original, keeps
// it, in its place. So does what is left of one that cannot be deleted whole,
// until the removal is asked again.
func TestAFolderIsLookedAtAgainOutOfItsPlace(t *testing.T) {
	r := newRemoving(t, "v2")
	rm := &removal{s: r.svc, v2: true, parts: map[string]bool{partOf(rmSeasonal, "versions", filepath.Base(r.pkg[rmSeasonal])): true}}
	dir := filepath.Dir(filepath.Dir(r.pkg[rmSeasonal]))
	at, aside := spot{path: dir, real: dir}, asideOf(dir)
	placed := filepath.Join(dir, "versions", "77777777-0000-4000-8000-000000000077", "original.mkv")
	librarytest.Write(t, placed, []byte("an original"))
	clear := func() ([]note, error) {
		return rm.clear(context.Background(), r.st.Pool(), at, rm.ownedIn(&footprint{removedItem: removedItem{id: rmSeasonal}}, at))
	}
	if stays, err := clear(); err != nil || len(stays) != 1 || !strings.Contains(stays[0].text, filepath.Dir(placed)) || !there(placed) || there(aside) {
		t.Errorf("clear with an original placed: %+v, %v; it is there: %v", stays, err, there(placed))
	}
	if err := os.RemoveAll(filepath.Dir(placed)); err != nil {
		t.Fatal(err)
	}
	free := stuck(t, r.pkg[rmSeasonal])
	if stays, err := clear(); err == nil || len(stays) != 0 || !there(r.pkg[rmSeasonal]) || there(aside) {
		t.Errorf("clear of what cannot be deleted: %+v, %v; the rest is in its place: %v", stays, err, there(r.pkg[rmSeasonal]))
	}
	free()
	if stays, err := clear(); err != nil || len(stays) != 0 || there(dir) || there(aside) {
		t.Errorf("clear: %+v, %v; the folder is there: %v, or aside: %v", stays, err, there(dir), there(aside))
	}
}

// A package a removal was deleting when the service ended is deleted by the
// removal asked again, and named: it was the only copy.
func TestAFolderSetAsideByARemovalThatWasCutOffGoes(t *testing.T) {
	for _, files := range []bool{true, false} {
		r := newRemoving(t, "v2")
		dir := filepath.Dir(filepath.Dir(r.pkg[rmRetired]))
		if err := os.Rename(dir, asideOf(dir)); err != nil {
			t.Fatal(err)
		}
		res, err := r.svc.RemoveItem(context.Background(), series, files, true, "")
		if err != nil || res.ItemsRemoved != 6 || len(res.Errors) != 0 || len(res.OnlyCopies) != 2 || there(dir) || there(asideOf(dir)) {
			t.Errorf("files %v: %+v, %v; the folder is there: %v, or aside: %v", files, res, err, there(dir), there(asideOf(dir)))
		}
	}
}
