package itemactions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// root is where the originals lie: the media root, or the arrivals.
func (r *removing) root() string {
	if r.layout == "v2" {
		return r.p.Arrivals
	}
	return r.cfg.NFSRoot
}

// place moves the episode's original to path, in the rows and on disk.
func (r *removing) place(t *testing.T, id, path string) {
	t.Helper()
	old := r.original[id]
	mkdir(t, filepath.Dir(path))
	if err := os.Rename(old, path); err != nil {
		t.Fatal(err)
	}
	r.original[id] = path
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE path = $1`, old, path)
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2 WHERE arrivalpath = $1`, old, path)
}

// libraryFolder adds the folder dir, under the root, to a library.
func (r *removing) libraryFolder(t *testing.T, dir string) {
	t.Helper()
	share := filepath.Dir(r.cfg.NFSRoot)
	r.svc.cfg.Share = share
	rel, err := filepath.Rel(share, dir)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f', 'kids', 'media', $1)`, rel)
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, to, name string) {
	t.Helper()
	mkdir(t, filepath.Dir(name))
	if err := os.Symlink(to, name); err != nil {
		t.Fatal(err)
	}
}

// A package is the only copy also when something looks like an original: the
// row of a trailer, a link that leads nowhere, or, with the v2 layout, another
// file where the original arrived. The preview and the removal name the title.
// One whose original is there is not named, nor one whose original a stopped
// removal put back.
func TestAnOnlyCopyIsNamedWhateverLooksLikeAnOriginal(t *testing.T) {
	ask := func(t *testing.T, r *removing, id, want string) {
		t.Helper()
		plan, err := r.svc.PreviewRemoval(context.Background(), id)
		if err != nil || strings.Join(plan.OnlyCopies, ", ") != want {
			t.Errorf("PreviewRemoval: only copies %q, %v; want %q", plan.OnlyCopies, err, want)
		}
		res, err := r.svc.RemoveItem(context.Background(), id, false, true, "")
		if err != nil || !res.Deleted || strings.Join(res.OnlyCopies, ", ") != want {
			t.Errorf("RemoveItem: only copies %q, %v; want %q", res.OnlyCopies, err, want)
		}
	}
	const direct, retired = "A Series · S01E01 · Title a1a1", "A Series · S01E02 · Title b2b2"
	both(t, func(t *testing.T, layout string) {
		t.Run("a trailer", func(t *testing.T) {
			r := newRemoving(t, layout)
			trailer := filepath.Join(r.root(), "A Series", "x-trailer.mkv")
			librarytest.Write(t, trailer, []byte("t"))
			storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
				VALUES ('tr', $1, $2, false, 'trailer')`, rmRetired, trailer)
			ask(t, r, rmRetired, retired)
		})
		t.Run("a link to nothing", func(t *testing.T) {
			r := newRemoving(t, layout)
			if err := os.Remove(r.original[rmDirect]); err != nil {
				t.Fatal(err)
			}
			link(t, "/nowhere/at/all.mkv", r.original[rmDirect])
			ask(t, r, rmDirect, direct)
		})
		t.Run("the original", func(t *testing.T) {
			r := newRemoving(t, layout)
			ask(t, r, rmDirect, "")
		})
	})
	t.Run("another file where it arrived", func(t *testing.T) {
		r := newRemoving(t, "v2")
		if err := os.Remove(r.inVersion(t, rmDirect, r.original[rmDirect], r.pkg[rmDirect])); err != nil {
			t.Fatal(err)
		}
		librarytest.Write(t, r.original[rmDirect], []byte("a file of something else altogether"))
		ask(t, r, rmDirect, direct)
		if !there(r.original[rmDirect]) {
			t.Error("the other file is gone")
		}
	})
	t.Run("the original put back", func(t *testing.T) {
		r := newRemoving(t, "v2")
		size, qh1, err := library.QH1(r.original[rmDirect])
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $2, qh1 = $3 WHERE item_id = $1`, rmDirect, size, qh1)
		if err := os.Rename(r.inVersion(t, rmDirect, r.original[rmDirect], r.pkg[rmDirect]), r.original[rmDirect]); err != nil {
			t.Fatal(err)
		}
		ask(t, r, rmDirect, "")
	})
}

// A package that was the only copy and went is named also when the removal
// stops after it, by its row that cannot be committed or by a part of it that
// cannot be deleted, and again when the removal asked once more finishes.
func TestAnOnlyCopyThatWentIsNamedWhenTheRemovalStops(t *testing.T) {
	const only = "the only copy: A Series · S01E02 · Title b2b2"
	both(t, func(t *testing.T, layout string) {
		for name, stop := range map[string]func(t *testing.T, r *removing) func(){
			"not committed": func(t *testing.T, r *removing) func() {
				storetest.Exec(t, r.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'no commit'; END $$`)
				storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER refuse AFTER DELETE ON com_nalet_katalog_items
					DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`)
				return func() { storetest.Exec(t, r.st, `DROP TRIGGER refuse ON com_nalet_katalog_items`) }
			},
			"not deleted whole": func(t *testing.T, r *removing) func() { return stuck(t, r.pkg[rmRetired]) },
		} {
			t.Run(name, func(t *testing.T) {
				r := newRemoving(t, layout)
				free := stop(t, r)
				_, err := r.svc.RemoveItem(context.Background(), rmRetired, false, true, "")
				refusal(t, err, codeRemovalUnfinished, only)
				free()
				res, err := r.svc.RemoveItem(context.Background(), rmRetired, false, true, "")
				if err != nil || !res.Deleted || len(res.OnlyCopies) != 1 || !strings.HasSuffix(only, res.OnlyCopies[0]) {
					t.Errorf("RemoveItem again: %+v, %v", res, err)
				}
			})
		}
	})
}

// A file a title that is kept has by a path through a linked folder stays, and
// so does a package folder it has a file in that way; one two episodes of the
// series reach by two paths goes with them.
func TestAFileReachedThroughALinkedFolderIsShared(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		linked := func(t *testing.T, id string) *removing {
			r := newRemoving(t, layout)
			r.place(t, rmDirect, filepath.Join(r.root(), "shows", "A Series", "e1.mkv"))
			link(t, filepath.Join(r.root(), "shows"), filepath.Join(r.root(), "tv"))
			r.share(t, id, filepath.Join(r.root(), "tv", "A Series", "e1.mkv"))
			return r
		}
		r := linked(t, rmElsewhere)
		file := r.original[rmDirect]
		if plan, err := r.svc.PreviewRemoval(context.Background(), series); err != nil || plan.Files != 1 {
			t.Errorf("PreviewRemoval: %+v, %v; want 1 file, the other being kept", plan, err)
		}
		res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		if err != nil || res.FilesRemoved != 1 || !strings.Contains(strings.Join(res.Errors, "\n"), file+" is a file of item "+rmElsewhere+" too") {
			t.Errorf("RemoveItem: %+v, %v", res, err)
		}
		if !there(file) {
			t.Error("the file of an episode that is kept is gone")
		}

		// One of which it cannot be told where it leads may lead to any file: each stays.
		r = newRemoving(t, layout)
		file = r.original[rmDirect]
		link(t, filepath.Join(r.root(), "loop"), filepath.Join(r.root(), "loop"))
		r.share(t, rmElsewhere, filepath.Join(r.root(), "loop", filepath.Base(file)))
		if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || res.FilesRemoved != 0 || !there(file) {
			t.Errorf("RemoveItem, a path that cannot be read: %+v, %v; the file is there: %v", res, err, there(file))
		}

		r = linked(t, rmSeasonal)
		file = r.original[rmDirect]
		if plan, err := r.svc.PreviewRemoval(context.Background(), series); err != nil || plan.Files != 1 {
			t.Errorf("PreviewRemoval of both: %+v, %v; want 1 file", plan, err)
		}
		res, err = r.svc.RemoveItem(context.Background(), series, true, true, "")
		if err != nil || res.FilesRemoved != 1 || len(res.Errors) != 0 || there(file) {
			t.Errorf("RemoveItem of both: %+v, %v; the file is there: %v", res, err, there(file))
		}

		r = newRemoving(t, layout)
		packages := filepath.Join(r.cfg.PackagesRoot, "shows")
		if layout == "v2" {
			packages = filepath.Join(r.p.Root, library.SeriesDir)
		}
		subtitle := filepath.Join(r.pkg[rmDirect], "subs", "en.vtt")
		librarytest.Write(t, subtitle, []byte("x"))
		link(t, packages, filepath.Join(filepath.Dir(packages), "old"))
		rel, err := filepath.Rel(packages, subtitle)
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path) VALUES ('sub', $1, $2)`, rmElsewhere,
			filepath.Join(filepath.Dir(packages), "old", rel))
		res, err = r.svc.RemoveItem(context.Background(), series, false, true, "")
		if err != nil || !strings.Contains(strings.Join(res.Errors, "\n"), "holds files of item "+rmElsewhere) || !there(subtitle) {
			t.Errorf("RemoveItem of a package with another's file: %+v, %v; the file is there: %v", res, err, there(subtitle))
		}
	})
}

// The empty folders a removal prunes end at a linked folder, which is no
// folder of its own, at a library's added folder, and at a folder above one.
func TestPruningKeepsLinksAndLibraryFolders(t *testing.T) {
	remove := func(t *testing.T, r *removing) {
		t.Helper()
		res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, "")
		if err != nil || res.FilesRemoved != 1 || len(res.Errors) != 0 || there(r.original[rmDirect]) {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
	}
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		disk, tv := filepath.Join(r.root(), "disk"), filepath.Join(r.root(), "tv")
		mkdir(t, disk)
		link(t, disk, tv)
		r.place(t, rmDirect, filepath.Join(tv, "A Series", "e1.mkv"))
		remove(t, r)
		if !there(tv) || !there(disk) || there(filepath.Join(disk, "A Series")) {
			t.Errorf("the link is there: %v; its folder: %v; the empty one in it: %v", there(tv), there(disk), there(filepath.Join(disk, "A Series")))
		}

		r = newRemoving(t, layout)
		folder := filepath.Join(r.root(), "kids", "shows")
		r.libraryFolder(t, folder)
		r.place(t, rmDirect, filepath.Join(folder, "A Series", "e1.mkv"))
		remove(t, r)
		if !there(folder) || there(filepath.Join(folder, "A Series")) {
			t.Errorf("the library's folder is there: %v; the empty one in it: %v", there(folder), there(filepath.Join(folder, "A Series")))
		}

		r = newRemoving(t, layout)
		folder = filepath.Join(r.root(), "kids", "shows")
		r.libraryFolder(t, folder) // not made yet
		r.place(t, rmDirect, filepath.Join(r.root(), "kids", "A Series", "e1.mkv"))
		remove(t, r)
		if above := filepath.Dir(folder); !there(above) || there(filepath.Join(above, "A Series")) {
			t.Errorf("the folder above the library's is there: %v; the empty one in it: %v", there(above), there(filepath.Join(above, "A Series")))
		}
	})
}

// What is deleted is what was checked: a path that leads out of its root, by a
// linked folder or by one and "..", deletes nothing, there or where it reads,
// and the answer says so.
func TestAPathThatLeadsOutOfItsRootDeletesNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "legacy")
	disk := t.TempDir()
	outside, inside := filepath.Join(disk, "victim.mkv"), filepath.Join(r.root(), "victim.mkv")
	librarytest.Write(t, outside, []byte("x"))
	librarytest.Write(t, inside, []byte("x"))
	mkdir(t, filepath.Join(disk, "shows"))
	link(t, filepath.Join(disk, "shows"), filepath.Join(r.root(), "link"))
	odd := r.root() + "/link/../victim.mkv"
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('odd', $1, $2, false)`, rmDirect, odd)
	res, err := r.svc.RemoveItem(ctx, rmDirect, true, false, "")
	if err != nil || res.FilesRemoved != 1 || !strings.Contains(strings.Join(res.Errors, "\n"), odd+" leads out of") {
		t.Errorf("RemoveItem: %+v, %v", res, err)
	}
	if !there(outside) || !there(inside) {
		t.Errorf("the file it leads to is there: %v; the one it reads as: %v", there(outside), there(inside))
	}

	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		disk := t.TempDir()
		linked := filepath.Join(r.root(), "Disk2")
		link(t, disk, linked)
		r.place(t, rmDirect, filepath.Join(linked, "A Series", "e1.mkv"))
		if plan, err := r.svc.PreviewRemoval(ctx, rmDirect); err != nil || plan.Files != 0 {
			t.Errorf("PreviewRemoval: %+v, %v; want no file", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, rmDirect, true, false, "")
		if err != nil || res.FilesRemoved != 0 || !strings.Contains(strings.Join(res.Errors, "\n"), r.original[rmDirect]+" leads out of") {
			t.Errorf("RemoveItem: %+v, %v", res, err)
		}
		if !there(r.original[rmDirect]) || !there(linked) {
			t.Errorf("the file is there: %v; the link: %v", there(r.original[rmDirect]), there(linked))
		}
	})

	r = newRemoving(t, "legacy")
	shard, moved := filepath.Dir(r.pkg[rmDirect]), filepath.Join(t.TempDir(), "shard")
	if err := os.Rename(shard, moved); err != nil {
		t.Fatal(err)
	}
	link(t, moved, shard)
	res, err = r.svc.RemoveItem(ctx, rmDirect, false, true, "")
	if err != nil || res.PackagesRemoved != 0 || !strings.Contains(strings.Join(res.Errors, "\n"), "leads out of") || !there(r.pkg[rmDirect]) {
		t.Errorf("RemoveItem of a package that leads out: %+v, %v; it is there: %v", res, err, there(r.pkg[rmDirect]))
	}

	// The episodes of a series' folder that is a link are no part of it.
	r = newRemoving(t, "v2")
	episodes, elsewhere := filepath.Join(r.p.SeriesDir(rmOther), "episodes"), filepath.Join(t.TempDir(), "episodes")
	if err := os.Rename(episodes, elsewhere); err != nil {
		t.Fatal(err)
	}
	link(t, elsewhere, episodes)
	res, err = r.svc.RemoveItem(ctx, rmOther, false, true, "")
	if err != nil || res.PackagesRemoved != 0 || !strings.Contains(strings.Join(res.Errors, "\n"), "is no folder of its own") ||
		!there(filepath.Join(elsewhere, rmElsewhere)) {
		t.Errorf("RemoveItem of a series whose episodes lie elsewhere: %+v, %v; they are there: %v", res, err,
			there(filepath.Join(elsewhere, rmElsewhere)))
	}

	// a replace deletes the old file by the same rule
	r = newRemoving(t, "legacy")
	r.svc.cfg.PackagesRoot = filepath.Join(r.root(), "packages")
	inStore := filepath.Join(r.svc.cfg.PackagesRoot, "old.mkv")
	librarytest.Write(t, inStore, []byte("x"))
	link(t, r.svc.cfg.PackagesRoot, filepath.Join(r.root(), "store"))
	if gone, said := r.svc.dropOldFile(ctx, r.st.Pool(), source{path: filepath.Join(r.root(), "store", "old.mkv")},
		r.original[rmDirect], true, nil); gone || !there(inStore) {
		t.Errorf("dropOldFile into the package store: %v, %q; the file is there: %v", gone, said, there(inStore))
	}
	link(t, disk, filepath.Join(r.root(), "Disk2"))
	librarytest.Write(t, filepath.Join(disk, "old.mkv"), []byte("x"))
	old := filepath.Join(r.root(), "Disk2", "old.mkv")
	if gone, said := r.svc.dropOldFile(ctx, r.st.Pool(), source{path: old}, r.original[rmDirect], true, nil); gone || !there(old) || !strings.Contains(said, "leads out of") {
		t.Errorf("dropOldFile: %v, %q; the file is there: %v", gone, said, there(old))
	}
}

// The preview names the episodes that stay and lose their file with an item
// that goes; one that goes too is not named.
func TestTheRemovalPreviewNamesTheEpisodesLeftWithNoFile(t *testing.T) {
	r := newRemoving(t, "legacy")
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, rmDirect)
	if _, err := library.Link(context.Background(), r.st.Pool(), rmSeasonal, rmDirect); err != nil {
		t.Fatal(err)
	}
	plan, err := r.svc.PreviewRemoval(context.Background(), series)
	if err != nil || len(plan.Unlinked) != 0 {
		t.Errorf("PreviewRemoval of the series: %+v, %v", plan, err)
	}
	plan, err = r.svc.PreviewRemoval(context.Background(), rmSeason)
	if err != nil || strings.Join(plan.Unlinked, ", ") != "A Series · S01E01 · Title a1a1" {
		t.Errorf("PreviewRemoval of the season: %+v, %v", plan, err)
	}
	res, err := r.svc.RemoveItem(context.Background(), rmSeason, true, true, "")
	if err != nil || strings.Join(res.Unlinked, ", ") != rmDirect {
		t.Errorf("RemoveItem of the season: %+v, %v", res, err)
	}
}

// A worker's report of a title that goes waits until it is gone and is
// refused: no step of an item there is not is left.
func TestALateReportLeavesNoStepOfARemovedItem(t *testing.T) {
	r := newRemoving(t, "legacy")
	ctx := context.Background()
	steps := processing.New(r.st.Pool())
	report := func() error { return steps.Upsert(ctx, rmSeasonal, "package", processing.StatusInProgress, nil, nil) }
	said := make(chan error, 1)
	r.re.asItGoes(rmSeasonal, func() {
		go func() { said <- report() }()
		select {
		case err := <-said:
			t.Errorf("the report was answered while the title goes: %v", err)
			said <- err
		case <-time.After(300 * time.Millisecond):
		}
	})
	if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	for when, err := range map[string]error{"as it goes": <-said, "once it is gone": report()} {
		if err == nil || !strings.Contains(err.Error(), "no such item") {
			t.Errorf("the report %s: %v", when, err)
		}
	}
	if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`, rmSeasonal); n != 0 {
		t.Errorf("%d steps of the title removed", n)
	}
}

// A preview waits for no one who has an extra of the title.
func TestTheRemovalPreviewWaitsForNoExtra(t *testing.T) {
	r := newRemoving(t, "legacy")
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state)
		VALUES ('a1aaaaaa-0000-4000-8000-000000000001', $1, 'trailer', 'A Trailer', 'api', 'transcoding')`, series)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := r.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_itemextras FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	plan, err := r.svc.PreviewRemoval(ctx, series)
	if err != nil || plan.Refused == nil || !strings.Contains(*plan.Refused, "the transcode of its extra A Trailer") {
		t.Errorf("PreviewRemoval, the extra locked: %+v, %v", plan, err)
	}
}

// away takes the folder dir away, as a disk that is not mounted: nothing is
// there, or with empty the folder it is mounted on. The answer brings it back.
func away(t *testing.T, dir string, empty bool) func() {
	t.Helper()
	to := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-away")
	if err := os.Rename(dir, to); err != nil {
		t.Fatal(err)
	}
	if empty {
		mkdir(t, dir)
	}
	return func() {
		t.Helper()
		if empty {
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(to, dir); err != nil {
			t.Fatal(err)
		}
	}
}

// A folder that is missing or empty while the catalog has files in it is one
// whose disk is not mounted: the removal that would delete them is refused,
// not told that they are gone already. One that leaves them alone is not.
func TestAFolderThatIsNotMountedRefusesTheRemoval(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, empty := range []bool{false, true} {
			r := newRemoving(t, layout)
			folder := filepath.Join(r.root(), "kids", "shows")
			r.libraryFolder(t, folder)
			r.place(t, rmSeasonal, filepath.Join(folder, "A Series", "e3.mkv"))
			for _, dir := range []string{folder, r.root()} {
				back := away(t, dir, empty)
				plan, err := r.svc.PreviewRemoval(ctx, series)
				if err != nil || plan.Refused == nil || !strings.Contains(*plan.Refused, dir) {
					t.Errorf("PreviewRemoval, %s away: %+v, %v", dir, plan, err)
				}
				_, err = r.svc.RemoveItem(ctx, series, true, true, "")
				back()
				refusal(t, err, codeFolderNotThere, "nothing was removed", dir)
				r.untouched(t, dir+" away", rmAll()...)
			}

			// it goes away as the third is about to go
			r.re.asItGoes(rmSeasonal, func() { away(t, r.root(), empty) })
			_, err := r.svc.RemoveItem(ctx, series, true, true, "")
			refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed", r.root())
			r.re.before = nil
			if !r.has(t, rmSeasonal) || !there(r.pkg[rmSeasonal]) {
				t.Errorf("the episode it stopped at: its row is there %v, its package %v", r.has(t, rmSeasonal), there(r.pkg[rmSeasonal]))
			}
			if res, err := r.svc.RemoveItem(ctx, rmSeasonal, false, false, ""); err != nil || !res.Deleted {
				t.Errorf("RemoveItem that keeps the files: %+v, %v", res, err)
			}
		}
	})

	r := newRemoving(t, "legacy")
	back := away(t, r.cfg.PackagesRoot, true)
	_, err := r.svc.RemoveItem(ctx, series, false, true, "")
	back()
	refusal(t, err, codeFolderNotThere, "nothing was removed", r.cfg.PackagesRoot)
	r.untouched(t, "the packages away", rmAll()...)
}

// A removal asked with the number of episodes the preview said is refused when
// another number would go.
func TestARemovalOfAnotherNumberOfEpisodesIsRefused(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		for _, n := range []int32{0, 3, 5} {
			_, err := r.svc.RemoveExpecting(ctx, series, true, true, "", n)
			refusal(t, err, codeEpisodesChanged, "nothing was removed", "4 episodes")
			r.untouched(t, "another number expected", rmAll()...)
		}
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := r.svc.RemoveExpecting(ctx, series, true, true, "", plan.Episodes); err != nil || res.ItemsRemoved != 6 {
			t.Errorf("RemoveExpecting what the preview said: %+v, %v", res, err)
		}
	})
}
