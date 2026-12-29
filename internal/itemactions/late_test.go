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
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C23 of the specification: a share carries out what was given up on once
// its server is back, a deletion and a second name too. What is asked for again
// comes after it.

// aReplace is a better file handed over for the film on fast, what asks for it,
// and the name it gets in the arrivals.
func aReplace(t *testing.T, f *replacing, two *storagetest.Two) (next, arrival string, ask graph.ReplaceSourceRequest) {
	t.Helper()
	next = f.write(t, "fast/.work/replace/Big Buck Bunny.mov", 5000)
	return next, filepath.Join(two.Fast, ".work/incoming/Big Buck Bunny.mov"),
		graph.ReplaceSourceRequest{ItemID: bunny, Path: next, DeleteOldFile: true}
}

// saysLeft holds err to the refusal of a replace whose storage went away and that
// may have left the new file its name at path.
func saysLeft(t *testing.T, what string, err error, path string) {
	t.Helper()
	want := "The storage “fast” is away. The title keeps its file. The new file may lie at “" + path + "” too."
	var no *graph.SourceRefused
	if !errors.As(err, &no) || no.Code != storage.RefusedAway || no.Message != want {
		t.Errorf("%s: %v; want %s %q", what, err, storage.RefusedAway, want)
	}
}

// plays is the file the film plays.
func (f *replacing) plays(t *testing.T) (path string) {
	t.Helper()
	if err := f.st.Pool().QueryRow(asOperator, `SELECT path FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

// A replace that fails takes the new file's name in the arrivals back, and that
// deletion is given up on. The replace asked for again would take the name as it is,
// and the deletion then the film with it: it has to wait until that has come back.
func TestL_C23_AReplacedFilmIsNotLostToALateDeletion(t *testing.T) {
	f, two := newStored(t)
	next, arrival, ask := aReplace(t, f, two)
	storetest.Exec(t, f.st, `CREATE FUNCTION refuses() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'not now'; END $$`)
	storetest.Exec(t, f.st, `CREATE TRIGGER refuses BEFORE INSERT OR UPDATE ON com_nalet_katalog_playbackassets FOR EACH ROW EXECUTE FUNCTION refuses()`)
	back := two.Hold(func(op, path string) bool { return op == "remove" && path == arrival })
	_, err := f.svc.ReplaceSource(asOperator, ask)
	saysLeft(t, "the catalog refuses it, and the name is not taken back", err, arrival)
	storetest.Exec(t, f.st, `DROP TRIGGER refuses ON com_nalet_katalog_playbackassets`)
	for range 3 {
		two.Ask(t) // the storage answers
		_, err = f.svc.ReplaceSource(asOperator, ask)
		awaySays(t, "asked again before the deletion has come back", err, "fast")
	}
	if gone(arrival) || gone(next) {
		t.Fatal("the deletion was carried out")
	}
	back()
	if !gone(arrival) {
		t.Fatal("the deletion was not carried out")
	}
	res, err := f.svc.ReplaceSource(asOperator, ask)
	if err != nil || !res.Replaced || f.plays(t) != arrival || gone(arrival) || gone(f.old) {
		t.Errorf("asked again after it: %+v, %v; the film plays %s, there %v", res, err, f.plays(t), !gone(f.plays(t)))
	}
}

// Whichever change of a removal is given up on and carried out later, the removal
// asked for again takes the title whole and nothing besides: it waits until that
// change has come back. An answer that nothing was changed stays true, and an
// original that is to stay is somewhere throughout.
func TestL_C23_NoLateChangeOfARemovalTakesMore(t *testing.T) {
	ctx := context.Background()
	kinds := []string{"remove", "rename", "link", "symlink", "mkdir", "write"}
	// one has the nth change on fast held, 0 for none, and answers how many there were.
	one := func(t *testing.T, files, packages bool, nth int) (n int) {
		r, two := newRemovingStored(t)
		if nth == 0 {
			two.Patient(t) // this one only counts
		}
		original, others := r.original[rmSeasonal], []string{series, rmSeason, rmDirect, rmRetired, rmSeasonalRetired, rmElsewhere}
		before, media := storagetest.Files(t, two.Fast), storagetest.Files(t, two.Media)
		held := "nothing held"
		back := two.Hold(func(op, path string) bool {
			if !slices.Contains(kinds, op) || !strings.HasPrefix(path, two.Fast+"/") {
				return false
			}
			n++
			if n == nth {
				held = op + " " + strings.TrimPrefix(path, two.Fast)
			}
			return n == nth
		})
		res, err := r.svc.RemoveItem(ctx, rmSeasonal, files, packages, "")
		what := fmt.Sprintf("files %v, packages %v, %s: %+v, %v", files, packages, held, res, err)
		if nth == 0 && (err != nil || !res.Deleted || len(res.Errors) > 0) {
			t.Fatal(what)
		}
		at := storagetest.Files(t, two.Fast)
		if n < nth {
			back() // the removal ended before its nth change: nothing of it is held
			r.untouched(t, what, others...)
			return n
		}
		if err != nil {
			two.Ask(t) // the storage answers
			again, err := r.svc.RemoveItem(ctx, rmSeasonal, files, packages, "")
			awaySays(t, "asked again before it has come back: "+what, err, "fast")
			if again.Deleted || storagetest.Files(t, two.Fast) != at {
				t.Errorf("%s: asked again before it has come back: %+v", what, again)
			}
		}
		back()
		var no *graph.ExtraRefused
		if errors.As(err, &no) && no.Code == storage.RefusedAway && storagetest.Files(t, two.Fast) != before {
			t.Errorf("%s: the storage has\n%s\nhad\n%s", what, storagetest.Files(t, two.Fast), before)
		}
		if err != nil {
			// That the removal asked for again takes the title is looked at, not how
			// soon the disk does it.
			two.Patient(t)
			if res, err := r.svc.RemoveItem(ctx, rmSeasonal, files, packages, ""); err != nil || !res.Deleted || len(res.Errors) > 0 {
				t.Errorf("%s: asked again after it: %+v, %v", what, res, err)
			}
		}
		if r.has(t, rmSeasonal) {
			t.Errorf("%s: the title is still there", what)
		}
		if there(original) == files {
			t.Errorf("%s: its original is there %v", what, there(original))
		}
		if packages && len(res.Errors) == 0 && there(r.pkg[rmSeasonal]) {
			t.Errorf("%s: its package is there", what)
		}
		r.untouched(t, what, others...)
		if storagetest.Files(t, two.Media) != media {
			t.Errorf("%s: the other storage was touched", what)
		}
		return n
	}
	for _, tick := range []struct{ files, packages bool }{{true, true}, {false, true}, {true, false}} {
		all := one(t, tick.files, tick.packages, 0)
		t.Logf("files %v, packages %v: %d changes", tick.files, tick.packages, all)
		for nth := 1; nth <= all; nth++ {
			storagetest.Reach(t, nth, func() int { return one(t, tick.files, tick.packages, nth) })
		}
	}
}

// A removal whose storage stops answering in the middle is told so once, and waits
// for nothing more there: it ends within three limits, wherever that is.
func TestL_C23_ARemovalEndsSoonWhereAStorageHangs(t *testing.T) {
	one := func(t *testing.T, nth int) int {
		r, two := newRemovingStored(t)
		h := two.HangFrom(two.Fast, nth)
		res, err := r.svc.RemoveItem(context.Background(), rmSeason, true, true, "")
		n, at, took := h.Over()
		if nth > 0 && took > 3*storagetest.Limit {
			t.Errorf("it hangs from %s on: %v; %+v, %v", at, took, res, err)
		}
		return n
	}
	all := one(t, 0)
	for nth := 1; nth <= all; nth += max(1, all/12) {
		one(t, nth)
	}
}

// scans scans the library of the films, and answers what it lists.
func (f *replacing) scans(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	if _, err := f.st.FirstLibrary(ctx, "movies"); err != nil {
		t.Fatal(err)
	}
	s := scanner.New(f.st, f.cfg, processing.New(f.st.Pool()), nil)
	defer s.Stop(10 * time.Second)
	id, err := s.TriggerLibrary(ctx, "movies", model.ScanByAdmin("anna"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2000 {
		job, err := f.st.GetScanJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status != "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	files, _, err := f.st.ScanFiles(ctx, store.ScanFileFilter{Scan: id, AtOnce: 10})
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, x := range files {
		reason := ""
		if x.Reason != nil {
			reason = *x.Reason
		}
		all += fmt.Sprintf("%s %s %s: %s\n", x.Outcome, x.Kind, filepath.Base(x.Path), reason)
	}
	return all
}

// The new file's name in the arrivals is given up on and given later. The refusal
// says where the file may lie; a scan makes no title of it, and the replace asked
// for again takes it. Another file of the arrivals with two names is a title.
func TestL_C23_AFileThatWaitsToReplaceAnotherIsNoTitle(t *testing.T) {
	f, two := newStored(t)
	next, arrival, ask := aReplace(t, f, two)
	back := two.Hold(func(op, _ string) bool { return op == "link" })
	_, err := f.svc.ReplaceSource(asOperator, ask)
	saysLeft(t, "its name is not given in time", err, arrival)
	if !gone(arrival) {
		t.Fatal("the name was given")
	}
	back()
	if gone(arrival) {
		t.Fatal("the name was not given")
	}
	sintel := f.write(t, "elsewhere/Sintel.mkv", 700)
	if err := os.Link(sintel, filepath.Join(two.Fast, ".work/incoming/Sintel (2010).mkv")); err != nil {
		t.Fatal(err)
	}
	f.write(t, "media/.work/incoming/a note.txt", 1)
	if got, want := f.scans(t), "passed replacing Big Buck Bunny.mov: This file waits to replace the file of a title.\n"+
		"added added Sintel (2010).mkv: Taken in as “Sintel”.\n"; got != want {
		t.Errorf("the scan lists\n%s\nwant\n%s", got, want)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 2 {
		t.Errorf("%d titles, want 2", n)
	}
	res, err := f.svc.ReplaceSource(asOperator, ask)
	if err != nil || !res.Replaced || f.plays(t) != arrival || gone(arrival) || !gone(next) {
		t.Errorf("asked again: %+v, %v; the film plays %s", res, err, f.plays(t))
	}
	if got, want := f.scans(t), "passed superseded Big Buck Bunny.mkv: Another file took this one's place as its title's file.\n"; got != want {
		t.Errorf("once it is the title's, the scan lists\n%s\nwant\n%s", got, want)
	}
}
