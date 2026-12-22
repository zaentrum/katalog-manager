package itemactions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An old file another title may reach over a part of the disks that is away
// stays, and the answer names the place to look at.
func TestAnOldFileStaysWhileAPartOfTheDisksIsAway(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(t *testing.T, f *replacing)
		place string // in the fixture's folder
		says  string
	}{
		"a linked folder into a root that is empty": {func(t *testing.T, f *replacing) {
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemextras`)
			if err := os.RemoveAll(filepath.Join(f.dir, "extras")); err != nil {
				t.Fatal(err)
			}
			mkdir(t, filepath.Join(f.dir, "extras"))
			link(t, filepath.Join(f.dir, "extras"), filepath.Join(f.dir, "media", "in"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "in", "Other.mkv"))
		}, "extras", " is missing or empty"},
		"a linked folder to a mount that is gone": {func(t *testing.T, f *replacing) {
			link(t, filepath.Join(f.dir, "second"), filepath.Join(f.dir, "media", "in"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "in", filepath.Base(f.old)))
		}, "media/in", " leads nowhere"},
		"a link to a file on a mount that is gone": {func(t *testing.T, f *replacing) {
			link(t, filepath.Join(f.dir, "second", "Other.mkv"), filepath.Join(f.dir, "media", "Other.mkv"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "Other.mkv"))
		}, "second/Other.mkv", ", whose folder is not there"},
		"an empty folder below the media root": {func(t *testing.T, f *replacing) {
			mkdir(t, filepath.Join(f.dir, "media", "disk"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "disk", "Other.mkv"))
		}, "media/disk", " is empty"},
		"a file's folder below an empty one": {func(t *testing.T, f *replacing) {
			mkdir(t, filepath.Join(f.dir, "media", "disk"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "disk", "films", "Other.mkv"))
		}, "media/disk", " is empty"},
		"a link into an empty folder below the media root": {func(t *testing.T, f *replacing) {
			mkdir(t, filepath.Join(f.dir, "media", "disk"))
			link(t, filepath.Join(f.dir, "media", "disk", "Other.mkv"), filepath.Join(f.dir, "media", "Other.mkv"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "Other.mkv"))
		}, "media/disk", " is empty"},
		"a way up out of a folder that is gone": {func(t *testing.T, f *replacing) {
			f.alsoAt(t, f.dir+"/media/none/../"+filepath.Base(f.old))
		}, "media/none/../", ""},
		"a folder that may not be read": {func(t *testing.T, f *replacing) {
			if os.Geteuid() == 0 {
				t.Skip("nothing is kept from root")
			}
			p := f.write(t, "media/closed/Other.mkv", 10)
			f.alsoAt(t, p)
			if err := os.Chmod(filepath.Dir(p), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o755) })
		}, "media/closed", "permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			c.set(t, f)
			res := f.drop(t)
			_, why, ok := strings.Cut(res.Message, " cannot be told: ")
			if res.OldFileDeleted || !there(f.old) || !ok || !strings.Contains(why, f.dir+"/"+c.place) ||
				!strings.Contains(why, c.says) {
				t.Errorf("%+v; the old file is there: %v; want it kept, saying %q of %s", res, there(f.old), c.says, c.place)
			}
		})
	}
}

// A title's file deleted by hand with its folder is gone, not away.
func TestAFileGoneWithItsFolderKeepsNoOldFile(t *testing.T) {
	f := newReplacing(t)
	f.alsoAt(t, filepath.Join(f.dir, "media", "Other (2001)", "Other.mkv"))
	if res := f.drop(t); !res.OldFileDeleted || there(f.old) {
		t.Errorf("%+v; the old file is there: %v", res, there(f.old))
	}
}

// writing has another writer add a title at path, and starts the film's
// replace, which waits for it to end.
func (f *replacing) writing(t *testing.T, path string) (end func(commit bool), done chan graph.ReplaceSourceResult) {
	t.Helper()
	ctx := context.Background()
	storetest.AddItem(t, f.st, theOther, "movie", "The other", "")
	tx, err := f.beside(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a-other', $1, $2, true)`, theOther, path); err != nil {
		t.Fatal(err)
	}
	done = make(chan graph.ReplaceSourceResult, 1)
	go func() {
		res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	waits(t, f.beside(t), "relation", 1)
	return func(commit bool) {
		if commit {
			err = tx.Commit(ctx)
		} else {
			err = tx.Rollback(ctx)
		}
		if err != nil {
			t.Error(err)
		}
	}, done
}

// A disk that goes away while the replace waits is away, also where the folder
// it was mounted on holds something of its own.
func TestADiskLostWhileTheReplaceWaitsKeepsTheOldFile(t *testing.T) {
	for name, c := range map[string]struct {
		disk, by string // the disk's folder, and the other title's
		linked   bool   // the root is a link to the disk's folder
	}{
		"by its own path":                     {disk: "extras", by: "extras"},
		"through a linked folder":             {disk: "extras", by: "media/in"},
		"through a linked folder, the root's": {disk: "disk", by: "media/in", linked: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			root, disk := filepath.Join(f.dir, "extras"), filepath.Join(f.dir, c.disk)
			if c.linked {
				if err := os.Rename(root, disk); err != nil {
					t.Fatal(err)
				}
				link(t, disk, root)
			}
			if c.by != c.disk {
				link(t, disk, filepath.Join(f.dir, c.by))
			}
			link(t, f.old, filepath.Join(disk, "Other.mkv"))
			end, done := f.writing(t, filepath.Join(f.dir, c.by, "Other.mkv"))
			if err := os.Rename(disk, disk+"-away"); err != nil {
				t.Fatal(err)
			}
			f.write(t, c.disk+"/left.txt", 1)
			end(true)
			if res := <-done; res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, root+" is missing or empty") {
				t.Errorf("%+v; the old file is there: %v", res, there(f.old))
			}
		})
	}
}

// A disk that is away for any part of the first look keeps the old file another
// title reaches on it: one that goes and leaves a folder with something in it,
// one that was away at the start and is back, or has another folder in its
// place, and one that is away only while the files are looked at.
func TestADiskAwayDuringTheFirstLookKeepsTheOldFile(t *testing.T) {
	rename := func(t *testing.T, from, to string) {
		if err := os.Rename(from, to); err != nil {
			t.Error(err)
		}
	}
	for name, c := range map[string]struct {
		before, toLook, looked func(t *testing.T, f *replacing, disk string)
		says                   string
	}{
		"it goes, and leaves a folder with something in it": {
			toLook: func(t *testing.T, f *replacing, disk string) {
				rename(t, disk, disk+"-away")
				f.write(t, "extras/left.txt", 1)
			}, says: "extras is missing or empty"},
		"it was missing, and is back": {
			before: func(t *testing.T, _ *replacing, disk string) { rename(t, disk, disk+"-away") },
			looked: func(t *testing.T, _ *replacing, disk string) { rename(t, disk+"-away", disk) },
			says:   "it is a file of item " + theOther + " too"},
		"it was missing, and another folder is in its place": {
			before: func(t *testing.T, _ *replacing, disk string) { rename(t, disk, disk+"-away") },
			looked: func(t *testing.T, f *replacing, _ string) { f.write(t, "extras/other disk.txt", 1) },
			says:   "extras is missing or empty"},
		"it was there, away for the look, and is back": {
			toLook: func(t *testing.T, _ *replacing, disk string) { rename(t, disk, disk+"-away") },
			looked: func(t *testing.T, _ *replacing, disk string) { rename(t, disk+"-away", disk) },
			says:   "it is a file of item " + theOther + " too"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			disk := filepath.Join(f.dir, "extras")
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemextras`)
			link(t, f.old, filepath.Join(disk, "Other.mkv"))
			f.alsoAt(t, filepath.Join(disk, "Other.mkv"))
			if c.before != nil {
				c.before(t, f, disk)
			}
			first := true
			f.svc.looking = func(stage string) {
				do := c.toLook
				if stage == "looked" {
					do = c.looked
				}
				if first && do != nil {
					do(t, f, disk)
				}
				first = first && stage != "looked"
			}
			if res := f.drop(t); res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, c.says) {
				t.Errorf("%+v; the old file is there: %v; want it kept, saying %q", res, there(f.old), c.says)
			}
		})
	}
}

// The new file going after the title was given it, while the replace waits to
// delete the old one, keeps the old: the title is not left without both.
func TestAnOldFileStaysWhereTheNewOneWent(t *testing.T) {
	f := newReplacing(t)
	end, done := f.writing(t, filepath.Join(f.dir, "media", "None.mkv"))
	if err := os.Remove(f.cur); err != nil {
		t.Fatal(err)
	}
	end(false)
	if res := <-done; res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, "the old file is kept: the title's new file is not there: ") {
		t.Errorf("%+v; the old file is there: %v", res, there(f.old))
	}
}

// What is away is asked after the files were looked at.
func TestWhatIsAwayIsAskedAfterTheFiles(t *testing.T) {
	dir := t.TempDir()
	old, by := filepath.Join(dir, "old.mkv"), filepath.Join(dir, "by.mkv")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link(t, old, by)
	fi, err := os.Lstat(old)
	if err != nil {
		t.Fatal(err)
	}
	key, err := keyOf(old, fi)
	if err != nil {
		t.Fatal(err)
	}
	why := name{old, key}.heldByPath([]catalogFile{{path: by, item: theOther}}, "", func() (outOfReach, error) {
		return outOfReach{}, os.Remove(by)
	})
	if !strings.Contains(why, "it is a file of item "+theOther) {
		t.Errorf("%q", why)
	}
}

// A replace that gives a title a link to the file another replace deletes
// meanwhile is refused: no title is left with a file that is gone.
func TestAReplaceWhoseNewFileGoesMeanwhileIsRefused(t *testing.T) {
	f := newReplacing(t)
	const third = "02020202-0000-4000-8000-000000000001"
	had := f.film(t, third, "a-third", "media/Third.mkv")
	link(t, filepath.Dir(f.old), filepath.Join(f.dir, "media", "linked"))
	p := filepath.Join(f.dir, "media", "linked", filepath.Base(f.old))
	end, done := f.writing(t, filepath.Join(f.dir, "media", "None.mkv"))
	second := make(chan error, 1)
	go func() {
		_, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: third, Path: p})
		second <- err
	}()
	waits(t, f.beside(t), "relation", 2)
	end(false)
	if res := <-done; !res.OldFileDeleted || there(f.old) {
		t.Errorf("the first: %+v; the old file is there: %v", res, there(f.old))
	}
	var refused *graph.SourceRefused
	if err := <-second; !errors.As(err, &refused) || refused.Code != codeSourceBusy || !strings.Contains(err.Error(), "went meanwhile") {
		t.Errorf("the second: %v", err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-third' AND path = $1`, had); n != 1 {
		t.Error("the second title has another file than it had")
	}
}

// Who writes an original's source and then its asset, as adopting and
// retiring do, does not lose to the deletion of an old file.
func TestTheDeletionOfAnOldFileCostsNoOtherWriterItsWork(t *testing.T) {
	ctx := context.Background()
	f := newReplacing(t)
	storetest.AddItem(t, f.st, theOther, "movie", "The other", "")
	other := f.write(t, "media/Other.mkv", 10)
	tx, err := f.beside(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes)
		VALUES ('src-other', $1, 'x.mkv', $2, 10)`, theOther, other); err != nil {
		t.Fatal(err)
	}
	done := make(chan graph.ReplaceSourceResult, 1)
	go func() {
		res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	waits(t, f.beside(t), "relation", 1)
	time.Sleep(1200 * time.Millisecond) // the replace has looked for a deadlock: the writer would be the one to lose
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, sourceid)
		VALUES ('a-other', $1, $2, true, 'src-other')`, theOther, other); err != nil {
		t.Errorf("the writer lost: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Error(err)
	}
	if res := <-done; !res.OldFileDeleted {
		t.Errorf("%+v", res)
	}
}
