package itemactions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// refusal is err's refusal, whose code must be code and whose message must
// hold each of says.
func refusal(t *testing.T, err error, code string, says ...string) string {
	t.Helper()
	var r *graph.ExtraRefused
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("%v; want %s", err, code)
	}
	for _, s := range says {
		if !strings.Contains(r.Message, s) {
			t.Errorf("%q does not say %q", r.Message, s)
		}
	}
	return r.Message
}

func rmAll() []string { return append([]string{series, rmSeason}, rmEpisodes...) }

// What stands under a series or a season and is no episode or season of it -
// another type, another spelling, something under an episode, a season under
// a season, a series under the series, the series under its own season -
// refuses the removal before anything is deleted, named.
func TestARemovalRefusesWhatIsNoEpisodeOrSeasonOfTheSeries(t *testing.T) {
	const child = "ab000000-0000-4000-8000-0000000000aa"
	both(t, func(t *testing.T, layout string) {
		for _, c := range []struct{ typ, parent string }{{"movie", series}, {"movie", rmSeason}, {"Episode", series}, {"Episode", rmSeason},
			{"season", rmSeason}, {"movie", rmDirect}, {"episode", rmSeasonal}} {
			r := newRemoving(t, layout)
			storetest.AddItem(t, r.st, child, c.typ, "A Child", c.parent)
			_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			refusal(t, err, codeItemHasOthers, "nothing was removed", child, fmt.Sprintf("of the type %q", c.typ), "under item "+c.parent)
			r.untouched(t, c.typ+" under "+c.parent, append(rmAll(), child)...)
		}

		r := newRemoving(t, layout)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, rmOther, series)
		_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		refusal(t, err, codeItemHasOthers, rmOther)
		r.untouched(t, "a series under the series", append(rmAll(), rmOther, rmOtherSeason, rmElsewhere)...)

		r = newRemoving(t, layout)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, series, rmSeason)
		for _, id := range []string{rmSeason, series} {
			_, err = r.svc.RemoveItem(context.Background(), id, true, true, "")
			refusal(t, err, codeItemHasOthers, id)
		}
		r.untouched(t, "a loop", rmAll()...)
	})
}

// What a series is removed with stands under it, whatever library each item
// names: a series put into another library before migration 063, which left its
// season and episodes where they were, goes whole, and one of the same name in
// the library they were left in stays whole.
func TestASeriesIsRemovedWholeAcrossLibraries(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind, deletedat) VALUES
			('kids', 'Kids', 'shows', NULL), ('gone', 'Gone', 'shows', now())`)
		// The catalog refuses such rows now, and keeps those it has.
		storetest.Exec(t, r.st, `ALTER TABLE com_nalet_katalog_items DISABLE TRIGGER USER`)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = $1`, series)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET library_id = 'gone' WHERE id = $1`, rmSeasonal)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET library_id = NULL WHERE id = $1`, rmRetired)
		storetest.Exec(t, r.st, `ALTER TABLE com_nalet_katalog_items ENABLE TRIGGER USER`)
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET title = 'A Series', sorttitle = 'a series' WHERE id IN ($1, $2)`, series, rmOther)
		if n := storetest.Count(t, r.st, `SELECT count(DISTINCT COALESCE(library_id, '')) FROM com_nalet_katalog_items`); n != 4 {
			t.Fatalf("the items name %d libraries, want 4: shows, kids, gone and none", n)
		}
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil || plan.Refused != nil || plan.Items != 6 || plan.Episodes != 4 || plan.Files != 2 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 2 || len(res.Errors) != 0 {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		for _, id := range rmAll() {
			if r.has(t, id) || there(r.pkg[id]) || there(r.original[id]) {
				t.Errorf("%s: its row, its package or its original is there", id)
			}
		}
		r.untouched(t, "the series of the same name", rmOther, rmOtherSeason, rmElsewhere)
	})
}

// The transcode or the package of an extra of a title refuses its removal as
// the title's own do; an extra that waits, or one removed, does not.
func TestAnExtraInWorkRefusesTheRemoval(t *testing.T) {
	const extra = "a1aaaaaa-0000-4000-8000-000000000001"
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		src := filepath.Join(r.cfg.NFSRoot, "A Series", "trailer.mkv")
		librarytest.Write(t, src, []byte("x"))
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, heartbeatat)
			VALUES ($1, $2, 'trailer', 'A Trailer', 'api', $3, 'transcoding', now())`, extra, series, src)
		for state, says := range map[string]string{"transcoding": "the transcode of its extra A Trailer", "packaging": "the package of its extra A Trailer"} {
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemextras SET state = $1`, state)
			_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			refusal(t, err, codeItemBusy, "nothing was removed", series, says, extra)
			r.untouched(t, state, rmAll()...)
		}
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemextras SET state = 'queued'`)
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, removedat)
			VALUES ('a2aaaaaa-0000-4000-8000-000000000002', $1, 'trailer', 'Gone', 'api', 'packaging', now())`, series)
		if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || res.ItemsRemoved != 6 || there(src) {
			t.Errorf("RemoveItem, an extra waiting: %+v, %v; its file is there: %v", res, err, there(src))
		}
	})
}

// Each episode goes in a transaction of its own: as the third is about to go,
// the first two are gone for everyone, and no one waits for the lock of the
// fourth. A second removal of the series, of its season or of an episode of
// it is refused meanwhile, one of another series is not.
func TestASeriesGoesOneEpisodeAtATime(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		second := New(r.st, r.cfg, r.svc.steps, nil)
		second.events = &fakeBus{}
		looked := false
		r.re.asItGoes(rmSeasonal, func() {
			looked = true
			for id, want := range map[string]bool{rmDirect: false, rmRetired: false, rmSeasonal: true, rmSeasonalRetired: true, rmSeason: true, series: true} {
				if r.has(t, id) != want {
					t.Errorf("as the third episode goes, the row of %s is there: %v", id, !want)
				}
			}
			var free bool
			if err := r.st.Pool().QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('com_nalet_katalog_library:' || $1))`,
				rmSeasonalRetired).Scan(&free); err != nil || !free {
				t.Errorf("the lock of an episode that waits its turn is free: %v, %v", free, err)
			}
			for _, id := range []string{series, rmSeason, rmSeasonalRetired} {
				soon, cancel := context.WithTimeout(ctx, 5*time.Second) // it waits for no one
				_, err := second.RemoveItem(soon, id, true, true, "")
				cancel()
				refusal(t, err, codeItemBusy, "being removed already", id)
			}
			if res, err := second.RemoveItem(ctx, rmElsewhere, false, false, ""); err != nil || !res.Deleted {
				t.Errorf("another series' episode, removed meanwhile: %+v, %v", res, err)
			}
		})
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || !looked {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		if _, err := second.RemoveItem(ctx, series, true, true, ""); !errors.Is(err, ErrUnknownItem) {
			t.Errorf("removed again: %v; the first removal's lock is gone with it", err)
		}
	})
}

// What changes about an episode while those before it go stops the removal at
// it: its package started, its original being retired, or its place in
// another season. Nothing of it is touched, the answer says what is gone and
// what is left, and asked again the removal finishes.
func TestAnEpisodeThatChangesMeanwhileStopsTheRemoval(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for name, c := range map[string]struct {
			change func(r *removing)
			back   func(r *removing)
			says   string
		}{
			"started": {func(r *removing) { r.re.runs[rmSeasonal] = "its package is running" },
				func(r *removing) { delete(r.re.runs, rmSeasonal) }, "its package is running"},
			"moved": {func(r *removing) {
				storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, rmSeasonal, rmOtherSeason)
			}, func(r *removing) {
				storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, rmSeasonal, rmSeason)
			}, "changed meanwhile"},
		} {
			r := newRemoving(t, layout)
			// as the second goes, so that the third is changed before its turn
			r.re.asItGoes(rmRetired, func() { c.change(r) })
			_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			msg := refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed; stopped at ", rmSeasonal, c.says,
				"; gone: A Series · S01E01 ", "; 4 left: A Series · S01E03", "remove it again")
			if strings.Contains(msg, "may be gone") {
				t.Errorf("%s: %q; no file of it was touched", name, msg)
			}
			r.untouched(t, name, series, rmSeason, rmSeasonal, rmSeasonalRetired)
			r.re.before = nil
			c.back(r)
			if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || res.ItemsRemoved != 4 {
				t.Errorf("%s: RemoveItem again: %+v, %v", name, res, err)
			}
		}
	})
}

// A removal whose connection to the catalog is lost on its way says what the
// catalog holds then, and asked again it finishes; one whose caller stops
// waiting goes on.
func TestARemovalCutOnTheWay(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		r.re.asItGoes(rmSeasonal, func() {
			storetest.Exec(t, r.st, `SELECT pg_terminate_backend($1)`, r.re.pid)
		})
		_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed", "; 4 left: ")
		r.untouched(t, "cut off", series, rmSeason, rmSeasonal, rmSeasonalRetired)
		r.re.before = nil
		if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || res.ItemsRemoved != 4 {
			t.Errorf("RemoveItem again: %+v, %v", res, err)
		}

		r = newRemoving(t, layout)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.re.asItGoes(rmSeasonal, cancel)
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 {
			t.Errorf("RemoveItem, its caller gone: %+v, %v", res, err)
		}
	})
}

// stuck puts a folder nobody may write in into the package folder dir, which
// so cannot be deleted whole; the answer lets it go.
func stuck(t *testing.T, dir string) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root may write anywhere")
	}
	locked := filepath.Join(dir, "hls", "v9")
	librarytest.Write(t, filepath.Join(locked, "seg-00001.m4s"), []byte("x"))
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	free := func() { _ = os.Chmod(locked, 0o755) }
	t.Cleanup(free)
	return free
}

// A package that cannot be deleted stops the removal after the title's
// original went: the answer says that the original, or a part of the package,
// may be gone.
func TestARemovalStoppedInAnItemSaysWhatOfItMayBeGone(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		free := stuck(t, r.pkg[rmSeasonal])
		_, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		refusal(t, err, codeRemovalUnfinished, "2 of 6 items were removed", "the original of A Series · S01E03",
			"or a part of its package, may be gone", "gone with its package, the only copy: A Series · S01E02")
		if !r.has(t, rmSeasonal) || there(r.original[rmSeasonal]) {
			t.Errorf("the row is there: %v; the original is there: %v", r.has(t, rmSeasonal), there(r.original[rmSeasonal]))
		}
		free()
		if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err != nil || res.ItemsRemoved != 4 || there(r.pkg[rmSeasonal]) {
			t.Errorf("RemoveItem again: %+v, %v; the package is there: %v", res, err, there(r.pkg[rmSeasonal]))
		}
	})
}

// An original a removal that keeps the files put back where it arrived before
// it stopped is the title's still: asked again with the files, it is deleted.
// Another file that lies there is not, which the answer says.
func TestAnOriginalPutBackByAStoppedRemovalIsDeletedWithTheFiles(t *testing.T) {
	for _, same := range []bool{true, false} {
		r := newRemoving(t, "v2")
		size, qh1, err := library.QH1(r.original[rmSeasonal])
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $2, qh1 = $3 WHERE item_id = $1`, rmSeasonal, size, qh1)
		r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
		free := stuck(t, r.pkg[rmSeasonal])
		_, err = r.svc.RemoveItem(context.Background(), series, false, true, "")
		refusal(t, err, codeRemovalUnfinished, "may be gone")
		if !there(r.original[rmSeasonal]) {
			t.Fatal("the original was not put back")
		}
		free()
		if !same {
			librarytest.Write(t, r.original[rmSeasonal], []byte("another one"))
		}
		res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		if err != nil || !res.Deleted {
			t.Fatalf("RemoveItem again, with the files: %+v, %v", res, err)
		}
		if there(r.original[rmSeasonal]) == same {
			t.Errorf("the original's own file %v: it is there: %v", same, !same)
		}
		if said := strings.Join(res.Errors, "\n"); strings.Contains(said, "is not known to be it: it stays") == same {
			t.Errorf("the original's own file %v: %q", same, said)
		}
	}
}

// A row that names a folder of many packages as one title's package deletes
// none of them, and the answer says so; the title's own folder goes. A row
// that names a place outside the media root deletes nothing.
func TestARowThatNamesAnotherFolderDeletesNoPackage(t *testing.T) {
	r := newRemoving(t, "legacy")
	shows := filepath.Join(r.cfg.PackagesRoot, "shows")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE item_id = $1 AND kind = 'packaged'`,
		rmSeasonalRetired, filepath.Join(shows, "manifest.json"))
	// As this episode, the last, goes, the catalog has no row of another
	// package there: the folder's name alone says that it is not the title's.
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND kind = 'packaged'`, rmElsewhere)
	outside := filepath.Join(filepath.Dir(r.cfg.NFSRoot), "outside.mkv")
	librarytest.Write(t, outside, []byte("x"))
	for i, p := range []string{"", "/", r.cfg.NFSRoot, r.cfg.NFSRoot + "/", r.cfg.NFSRoot + "/../outside.mkv",
		r.cfg.NFSRoot + "/A Series/../../outside.mkv", outside} {
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ($1, $2, $3, false)`,
			fmt.Sprintf("bad-%d", i), rmDirect, p)
	}
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || res.ItemsRemoved != 6 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], shows+" stays") {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	r.untouched(t, "another series", rmOther, rmOtherSeason, rmElsewhere)
	if !there(outside) || !there(r.cfg.NFSRoot) || there(r.pkg[rmSeasonalRetired]) {
		t.Errorf("the file outside is there: %v; the media root: %v; the title's own package: %v", there(outside), there(r.cfg.NFSRoot),
			there(r.pkg[rmSeasonalRetired]))
	}
}

// A version whose id is no folder's name deletes nothing of the work folder.
func TestAVersionThatNamesNoFolderOfItsOwnDeletesNone(t *testing.T) {
	r := newRemoving(t, "v2")
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state) VALUES ('..', $1, '{}', 'removed')`, rmDirect)
	other := filepath.Join(r.p.StagingDir(rmElsewhere), ".packaging")
	librarytest.Write(t, other, []byte("x"))
	if _, err := r.svc.RemoveItem(context.Background(), series, false, true, ""); err != nil {
		t.Fatal(err)
	}
	if !there(other) || !there(r.original[rmDirect]) {
		t.Errorf("another title's staging is there: %v; the original: %v", there(other), there(r.original[rmDirect]))
	}
}

// share has the item id name the file at path as its own too: with the v2
// layout by an asset of no source, as a place is one source's alone.
func (r *removing) share(t *testing.T, id, path string) {
	t.Helper()
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_itemsources WHERE item_id = $1`, id)
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2, sourceid = NULL WHERE item_id = $1 AND isprimary`, id, path)
}

// A file the catalog has for a title that is kept stays, and the answer says
// so; one two episodes of the series have goes with the second, and nothing
// is said of it.
func TestAFileOfTwoTitlesStaysWhileOneStands(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		file := r.original[rmSeasonal]
		r.share(t, rmElsewhere, file)
		plan, err := r.svc.PreviewRemoval(context.Background(), series)
		if err != nil || plan.Files != 1 {
			t.Errorf("PreviewRemoval: %+v, %v; want 1 file, the other being kept", plan, err)
		}
		res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 1 || len(res.Errors) != 1 ||
			!strings.Contains(res.Errors[0], file+" is a file of item "+rmElsewhere+" too") {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		if !there(file) {
			t.Error("the file of an episode that is kept is gone")
		}

		r = newRemoving(t, layout)
		file = r.original[rmSeasonal]
		r.share(t, rmDirect, file)
		res, err = r.svc.RemoveItem(context.Background(), series, true, true, "")
		if err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 1 || len(res.Errors) != 0 || there(file) {
			t.Errorf("RemoveItem of both: %+v, %v; the file is there: %v", res, err, there(file))
		}
	})
}

// A title's folder that holds a file of a title that is kept stays too, with
// the files and without.
func TestATitlesFolderStaysWithAnothersFileInIt(t *testing.T) {
	for _, files := range []bool{true, false} {
		r := newRemoving(t, "v2")
		moved := r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
		r.share(t, rmElsewhere, moved)
		res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, files, true, "")
		if err != nil || !res.Deleted || !strings.Contains(strings.Join(res.Errors, "\n"), "holds files of item "+rmElsewhere) || !there(moved) {
			t.Errorf("files %v: %+v, %v; the other title's file is there: %v", files, res, err, there(moved))
		}
	}
}

// What a removal would take is asked before it, and changes nothing: the
// items, the files and the package folders there are, and the titles whose
// package is the only copy. The removal says the same of what went, the only
// copies alone when the packages were asked for, and its log says it before
// the first file goes.
func TestTheRemovalPreviewSaysWhatTheRemovalTakes(t *testing.T) {
	const only = "A Series · S01E02 · Title b2b2, A Series · S01E04 · Title d4d4"
	both(t, func(t *testing.T, layout string) {
		for _, packages := range []bool{true, false} {
			r := newRemoving(t, layout)
			ctx := context.Background()
			plan, err := r.svc.PreviewRemoval(ctx, series)
			if err != nil || plan.Refused != nil || plan.Items != 6 || plan.Seasons != 1 || plan.Episodes != 4 || plan.Files != 2 ||
				strings.Join(plan.OnlyCopies, ", ") != only {
				t.Fatalf("PreviewRemoval: %+v, %v", plan, err)
			}
			r.untouched(t, "a preview", rmAll()...)

			var said bytes.Buffer
			log.SetOutput(&said)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			var before string
			r.re.asItGoes(rmDirect, func() {
				before = said.String()
				r.untouched(t, "as the first item goes", rmAll()...)
			})
			res, err := r.svc.RemoveItem(ctx, series, true, packages, "")
			log.SetOutput(os.Stderr)
			if err != nil || res.ItemsRemoved != plan.Items || res.FilesRemoved != plan.Files {
				t.Fatalf("RemoveItem: %+v, %v; want %+v", res, err, plan)
			}
			counts := fmt.Sprintf("deleteFiles true, deletePackages %v: items=6 files=2 packages=%d onlyCopies=", packages, res.PackagesRemoved)
			if packages && (res.PackagesRemoved != plan.Packages || strings.Join(res.OnlyCopies, ", ") != only) {
				t.Errorf("RemoveItem: %+v; want %+v", res, plan)
			}
			if !packages && len(res.OnlyCopies) != 0 {
				t.Errorf("the packages kept, the only copies gone: %v", res.OnlyCopies)
			}
			if !strings.Contains(before, "remove: "+series) || !strings.Contains(before, counts) {
				t.Errorf("before the first file the log says %q; want %q", before, counts)
			}
		}
		r := newRemoving(t, layout)
		r.re.runs[rmDirect] = "its package is running"
		plan, err := r.svc.PreviewRemoval(context.Background(), series)
		if err != nil || plan.Refused == nil || !strings.Contains(*plan.Refused, "its package is running") || plan.Items != 6 {
			t.Errorf("PreviewRemoval of a busy series: %+v, %v", plan, err)
		}
		if _, err := r.svc.PreviewRemoval(context.Background(), "nothing"); !errors.Is(err, ErrUnknownItem) {
			t.Errorf("PreviewRemoval of no item: %v", err)
		}
	})
}

// An episode another's file covers goes before the holder: the holder's
// removal unlinks none that goes with it.
func TestTheEpisodesOfOneFileGoBeforeTheirHolder(t *testing.T) {
	r := newRemoving(t, "legacy")
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, rmSeasonal)
	if _, err := library.Link(context.Background(), r.st.Pool(), rmDirect, rmSeasonal); err != nil {
		t.Fatal(err)
	}
	res, err := r.svc.RemoveItem(context.Background(), series, false, false, "")
	if err != nil || res.ItemsRemoved != 6 || len(res.Unlinked) != 0 {
		t.Errorf("RemoveItem: %+v, %v", res, err)
	}
}
