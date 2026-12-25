package library

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// unfilled takes from the package of w the numbers a packager fills in: where
// its picture and its sound start, its pictures and its cues.
func unfilled(t *testing.T, w *wholeTitle) {
	t.Helper()
	delete(w.top(t), "startMs")
	delete(w.top(t), "pictures")
	delete(obj(t, w.Package, "renditions", "audio", 0), "startMs")
	delete(obj(t, w.Package, "subtitles", 0), "cues")
}

// fill writes the numbers of a whole title's package into the finished
// package of the version folder dir: its package.json again, and its
// .complete.
func fill(t *testing.T, dir string) {
	t.Helper()
	w := wholeRecords(t, wholeSource, 0, "", "")
	b, err := os.ReadFile(filepath.Join(dir, PackageFile))
	if err != nil {
		t.Fatal(err)
	}
	var pkg map[string]any
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatal(err)
	}
	for _, at := range [][]any{{"renditions", "video", 0}, {"renditions", "audio", 0}, {"subtitles", 0}} {
		from, to := obj(t, w.Package, at...), obj(t, pkg, at...)
		for _, k := range []string{"startMs", "pictures", "cues"} {
			if v, has := from[k]; has {
				to[k] = v
			}
		}
	}
	b = librarytest.JSON(t, pkg)
	librarytest.Write(t, filepath.Join(dir, PackageFile), b)
	librarytest.Write(t, filepath.Join(dir, CompleteFile), []byte("sha256:"+SHA256(b)+"\n"))
}

// An original held as its package lacks the numbers is asked again by the
// next pass once they are filled into it, and goes. Until then it stays, and
// is not asked again.
func TestAHeldOriginalIsAskedAgainOnceItsPackageIsFilled(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	if rep := f.pass(t); rep.Held != 1 {
		t.Fatalf("the first pass: %+v; want it held", rep)
	}
	held := f.step(t, rtFilm)
	if rep := f.pass(t); rep.Held != 0 || rep.Originals != 0 || f.step(t, rtFilm) != held {
		t.Fatalf("a pass with nothing changed: %+v, %s", rep, f.step(t, rtFilm))
	}
	fill(t, f.versionDir)
	f.deletedBy(t, "filled")
}

// A hold for missing numbers from before the packages were noted is not asked
// again, and is once they are filled in.
func TestAHoldFromBeforeTheNoteForNumbersIsNotedNotAsked(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	f.pass(t)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET holdpackages = NULL WHERE id = $1`, rtSource)
	held := f.step(t, rtFilm)
	if rep := f.pass(t); rep.Held != 0 || f.step(t, rtFilm) != held {
		t.Fatalf("the pass after: %+v; want it noted, not asked", rep)
	}
	fill(t, f.versionDir)
	f.deletedBy(t, "filled")
}

// touch writes the .complete of the version folder dir again, otherwise than it
// was.
func touch(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, CompleteFile))
	if err != nil {
		t.Fatal(err)
	}
	librarytest.Write(t, filepath.Join(dir, CompleteFile), append(b, '\n'))
}

// A hold for anything but missing numbers, or for more besides, is not asked
// again, for a changed package or for want of the note.
func TestAHoldForAnotherReasonIsNotAskedAgain(t *testing.T) {
	for name, change := range map[string]func(w *wholeTitle){
		"a sound it lacks": func(w *wholeTitle) { obj(t, w.Package, "renditions", "audio", 0)["channels"] = 1 },
		"fewer pictures":   func(w *wholeTitle) { w.top(t)["pictures"] = 100 },
		"a number and fewer pictures": func(w *wholeTitle) {
			w.top(t)["pictures"] = 100
			delete(obj(t, w.Package, "subtitles", 0), "cues")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newWholeFixture(t, change)
			if rep := f.pass(t); rep.Held != 1 {
				t.Fatalf("the first pass: %+v (%s)", rep, f.step(t, rtFilm))
			}
			touch(t, f.versionDir)
			if rep := f.pass(t); rep.Held != 0 {
				t.Fatalf("after a change of the package: %+v; want it left", rep)
			}
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET holdpackages = NULL WHERE id = $1`, rtSource)
			for range 2 {
				if rep := f.pass(t); rep.Held != 0 || rep.Originals != 0 {
					t.Fatalf("a hold without the note: %+v; want it left", rep)
				}
			}
		})
	}
}

// A superseded original kept for an admin, as the setting leaves out what it
// gives up, stays so when a package changes and the setting is widened since.
func TestASupersededHoldForAnAdminIsNotAskedAgain(t *testing.T) {
	f := newRetireFixture(t)
	f.set(t, SettingSupersededAccept, "surround")
	f.supersede(t, true, withFiveOne)
	if rep := f.pass(t); rep.ForAnAdmin != 1 {
		t.Fatalf("the first pass: %+v (%q)", rep, deref(f.source(t, rtSource).Error))
	}
	if hold := deref(f.supersededInfo(t).Hold); !strings.Contains(hold, "not within library.superseded.accept") {
		t.Fatalf("the hold: %q", hold)
	}
	f.set(t, SettingSupersededAccept, "surround,maxAudioChannels,losslessAudio,objectAudio,stereo3d")
	touch(t, VersionDir(f.itemDir, rtNewVersion))
	for range 2 {
		if rep := f.pass(t); rep.Superseded != 0 || !exists(f.original) {
			t.Fatalf("after the change: %+v; want it kept", rep)
		}
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET holdpackages = NULL WHERE id = $1`, rtSource)
	}
}

// The retire step is one for a title: where a second original of the version is
// held and not noted for numbers, a change of a package asks neither.
func TestAnotherOriginalOfTheVersionResetsNoStep(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	f.pass(t)
	const sibling = "ffffffff-0000-4000-8000-000000000001"
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
		VALUES ($1, $2, 'other.mkv', 1, 'present')`, sibling, rtFilm)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET sourceids = sourceids || $2::varchar WHERE id = $1`, rtVersion, sibling)
	held := f.step(t, rtFilm)
	for range 2 {
		if rep := f.pass(t); rep.Held != 0 || f.step(t, rtFilm) != held {
			t.Fatalf("a pass with nothing changed: %+v, %s", rep, f.step(t, rtFilm))
		}
	}
}

// An admin's ACCEPT of a superseded original whose own version lacks numbers
// stays, and it goes once they are filled in, as before; the hold such a
// version gives asks no one to keep it.
func TestAnAdminsAcceptStaysWhileNumbersAreMissing(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	f.supersede(t, false, nil)
	wholeMaster(t, f, nil)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET supersededdecision = 'accept', supersededaccepted = '[]',
		supersededdecidedby = 'admin', supersededdecidedat = now() WHERE id = $1`, rtSource)
	if _, err := f.r.Pass(context.Background()); err == nil {
		t.Fatal("the pass: want its retirement to fail, saying why")
	}
	x := f.supersededInfo(t)
	if deref(x.Decision) != DecisionAccept || x.Hold != nil {
		t.Fatalf("decision %q, hold %q; want the accept as it was", deref(x.Decision), deref(x.Hold))
	}
	fill(t, f.versionDir)
	now := f.r.now
	f.r.now = func() time.Time { return now().Add(2 * time.Hour) }
	if rep := f.pass(t); rep.Superseded != 1 || exists(f.original) {
		t.Fatalf("an hour later: %+v; want it retired", rep)
	}
}

// A title whose disk hangs holds up no other's re-ask.
func TestAHungTitleHoldsUpNoOthersReAsk(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	f.pass(t)
	const item, source, version = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002",
		"00000000-0000-4000-8000-000000000003"
	storetest.AddItem(t, f.st, item, "movie", "Hung Film", "")
	dir := VersionDir(f.p.MovieDir(item), version)
	librarytest.Write(t, filepath.Join(dir, "x"), []byte("x"))
	pipe := filepath.Join(dir, CompleteFile)
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	})
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, error, holdpackages)
		VALUES ($1, $2, 'hung.mkv', 1, 'present', 'held', 'before')`, source, item)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, now())`, version, item, source, dir)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status,
		attempts, error, details) VALUES (gen_random_uuid()::varchar, now(), now(), $1, 'retire', 'failed', 1, 'held', $2)`,
		item, HeldDetails(version))
	f.r.limits.least, f.r.limits.end = 3*time.Second, 100*time.Millisecond
	fill(t, f.versionDir)
	f.pass(t) // waits for the hung title as long as it may
	f.pass(t)
	if exists(f.original) {
		t.Fatalf("the other title's original was not asked again: %s", f.step(t, rtFilm))
	}
}

// wholeMaster makes the version of the new file complete, of a whole package,
// with the files of the old version's, as change leaves its record.
func wholeMaster(t *testing.T, f *retireFixture, change func(w *wholeTitle)) string {
	t.Helper()
	w := wholeRecords(t, wholeSource, 0, "", "")
	if change != nil {
		change(w)
	}
	files := map[string]string{}
	err := filepath.WalkDir(f.versionDir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(f.versionDir, path)
		if err != nil {
			return err
		}
		if strings.HasPrefix(rel, "hls") || strings.HasPrefix(rel, "subs") {
			b, err := os.ReadFile(path)
			files[filepath.ToSlash(rel)] = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"sizeBytes", "checksums", "packageId"} {
		delete(w.Package, k)
	}
	dir := VersionDir(f.itemDir, rtNewVersion)
	librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: rtNewVersion, PackageID: rtNewPackage,
		SourceIDs: []string{rtNewSource}, CreatedAt: "2026-11-04T10:00:00Z", Package: w.Package, Version: w.Version, Files: files})
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE id = $1`, rtVersion, rtNewVersion)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, $5, now() - interval '1 hour')`, rtNewVersion, rtFilm, rtNewSource,
		rtNewPackage, dir)
	return dir
}

// held is the hold of the superseded original, "" for none.
func (f *retireFixture) holdOf(t *testing.T) string {
	t.Helper()
	return deref(f.supersededInfo(t).Hold)
}

// A superseded original whose own version, still there, has a package without
// the numbers waits for an admin, who is told so by the hold, and goes, with
// that version's folder no longer needed, at the next pass once they are filled
// into it.
func TestASupersededOriginalGoesOnceItsVersionIsFilled(t *testing.T) {
	f, _ := newWholeFixture(t, func(w *wholeTitle) { unfilled(t, w) })
	f.supersede(t, false, nil)
	wholeMaster(t, f, nil)
	if rep := f.pass(t); rep.ForAnAdmin != 1 || !exists(f.original) {
		t.Fatalf("the first pass: %+v; want it held for an admin", rep)
	}
	hold := deref(f.supersededInfo(t).Hold)
	if !strings.HasPrefix(hold, "kept: against version "+rtVersion+", made of it and there still: ") {
		t.Fatalf("the hold: %q", hold)
	}
	if rep := f.pass(t); rep.ForAnAdmin != 0 || rep.Superseded != 0 {
		t.Fatalf("a pass with nothing changed: %+v", rep)
	}
	fill(t, f.versionDir)
	if rep := f.pass(t); rep.Superseded != 1 || exists(f.original) {
		t.Fatalf("the pass after the fill: %+v (error %q); want it retired", rep, deref(f.source(t, rtSource).Error))
	}
	if s := f.source(t, rtSource); s.State != SourceDeleted {
		t.Errorf("the source is %s", s.State)
	}
}

// A read or a scan of an original that lands between the gate's read and the
// write of its hold has the hold not written, whatever it is for.
func TestAScanThatLandsBeforeTheHoldIsReadAgain(t *testing.T) {
	var scanned map[string]any
	f, w := newWholeFixture(t, func(w *wholeTitle) {
		w.unscanned(t)
		scanned, _ = w.Read["scan"].(map[string]any)
		delete(w.Read, "scan")
	})
	landed := false
	beforeHeld = func() {
		if !landed {
			landed = true
			w.Read["scan"] = scanned
			f.readOf(t, w)
		}
	}
	t.Cleanup(func() { beforeHeld = nil })
	rep := f.pass(t)
	if !landed {
		t.Fatalf("no hold was to be written: %+v, %s", rep, f.step(t, rtFilm))
	}
	if rep.Held != 0 || f.step(t, rtFilm) != "none" {
		t.Fatalf("the pass: %+v, the step %s; want no hold written", rep, f.step(t, rtFilm))
	}
	f.deletedBy(t, "the next pass")
}
