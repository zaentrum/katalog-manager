package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The fixture's movie given another file: its new source and the version
// made of it.
const (
	rtNewSource  = "1c7d8e9f-0a1b-4c2d-8e3f-4a5b6c7d8e9f"
	rtNewVersion = "2b3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b"
	rtNewPackage = "3a4b5c6d-7e8f-4a9b-8c0d-1e2f3a4b5c6d"
)

// supersede gives the fixture's movie another file, as replaceSource does
// with the library's v2 layout: its new original in the arrivals, a source
// of its own its asset names, the old original superseded by it where it
// lies. With complete, the version made of the new file is complete an hour
// ago, of a package whose essence is pkg, and the old version superseded by
// it: the title's master no longer needs the old original. The policy keeps
// originals: a superseded one goes on the replace's word alone.
func (f *retireFixture) supersede(t *testing.T, complete bool, pkg map[string]any) string {
	t.Helper()
	f.set(t, SettingOriginals, OriginalsKeep)
	f.set(t, SettingSupersededDelay, "10m") // the master below is complete an hour ago
	cur := filepath.Join(f.p.Arrivals, "Example Film 4K.mkv")
	librarytest.Write(t, cur, []byte(strings.Repeat("a better file ", 30000)))
	size, qh1, err := QH1(cur)
	if err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, librarypath, sizebytes, qh1, state)
		VALUES ($1, $2, 'Example Film 4K.mkv', $3, 'Example Film 4K.mkv', $4, $5, 'present')`, rtNewSource, rtFilm, cur, size, qh1)
	f.execSQL(t, `UPDATE com_nalet_katalog_playbackassets SET path = $2, sizebytes = $3, sourceid = $4
		WHERE item_id = $1 AND kind = 'primary'`, rtFilm, cur, size, rtNewSource)
	if err := Supersede(context.Background(), f.st.Pool(), rtSource, rtNewSource); err != nil {
		t.Fatal(err)
	}
	if complete {
		f.complete(t, pkg)
	}
	return cur
}

// complete makes the version of the new file complete, an hour ago, of a
// package whose essence is pkg, and the old version superseded by it.
func (f *retireFixture) complete(t *testing.T, pkg map[string]any) {
	t.Helper()
	f.completeRecord(t, packageRecord(pkg))
}

// completeRecord is complete of a package whose record holds record.
func (f *retireFixture) completeRecord(t *testing.T, record map[string]any) {
	t.Helper()
	dir := VersionDir(f.itemDir, rtNewVersion)
	librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: rtNewVersion, PackageID: rtNewPackage,
		SourceIDs: []string{rtNewSource}, CreatedAt: "2026-11-04T10:00:00Z", Package: record})
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE id = $1`, rtVersion, rtNewVersion)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, $5, now() - interval '1 hour')`, rtNewVersion, rtFilm, rtNewSource,
		rtNewPackage, dir)
}

// madeOfIt gives the version made of the fixture's old original, whose folder
// is there still, a package whose record holds record.
func (f *retireFixture) madeOfIt(t *testing.T, record map[string]any) {
	t.Helper()
	librarytest.WriteVersion(t, f.versionDir, librarytest.Version{VersionID: rtVersion, PackageID: rtPackage,
		SourceIDs: []string{rtSource}, CreatedAt: "2026-10-06T10:00:00Z", Package: record})
}

// superseded checks that the fixture's old original is kept, superseded:
// where it lies, its sidecars too, no event recorded, the trash empty, and
// its row superseded by the new file's source.
func (f *retireFixture) superseded(t *testing.T, what string) *Source {
	t.Helper()
	for _, path := range []string{f.original, f.en, f.de, f.nfo} {
		if !exists(path) {
			t.Errorf("%s: %s is gone", what, path)
		}
	}
	s := f.source(t, rtSource)
	if s.State != SourceSuperseded || s.RetireEventID != nil || s.TrashPath != nil || deref(s.ArrivalPath) != f.original {
		t.Errorf("%s: the old source is %s, event %v, trash %v, at %v; want superseded where it lies", what, s.State,
			s.RetireEventID, s.TrashPath, s.ArrivalPath)
	}
	if by, err := SupersededBy(context.Background(), f.st.Pool(), rtSource); err != nil || by != rtNewSource {
		t.Errorf("%s: superseded by %q, %v; want %s", what, by, err, rtNewSource)
	}
	if evs := f.originalDeletedEvents(t); len(evs) > 0 {
		t.Errorf("%s: original-deleted events recorded: %v", what, evs)
	}
	if got := files(t, filepath.Join(f.p.Work, WorkTrash)); len(got) > 0 {
		t.Errorf("%s: the trash holds %v", what, got)
	}
	return s
}

// originalDeletedEvents are the original-deleted events the fixture's
// title's folder records.
func (f *retireFixture) originalDeletedEvents(t *testing.T) []Doc {
	t.Helper()
	evs, err := ReadEvents(f.itemDir)
	if err != nil {
		t.Fatal(err)
	}
	var out []Doc
	for _, ev := range evs {
		if kind, _ := ev.Get("kind"); kind == EventOriginalDeleted {
			out = append(out, ev)
		}
	}
	return out
}

// An original another file took the place of stays, superseded, while the
// title's master is still made of it (the new file's version not complete
// yet); once the version made of the new file is complete and verified, the
// retire job retires it, whatever library.originals says: verified, its
// original-deleted event recorded — naming the version made of it, with what
// that version's package does not carry of it, by the retire job, saying the
// master took its place —, the file alone moved into the trash, its subtitle
// files staying the title's where they are, its source deleted, the title's
// retire step left alone, and the master verified in full. The new original
// and its sidecars are not touched.
func TestASupersededOriginalIsRetiredOnceItsTitlesMasterIsVerified(t *testing.T) {
	f := newRetireFixture(t)
	cur := f.supersede(t, false, withFiveOne)
	if rep := f.pass(t); rep.String() != "" {
		t.Errorf("a pass while the master is made of the old original: %+v", rep)
	}
	f.superseded(t, "the master made of it")

	f.complete(t, withFiveOne)
	if rep := f.pass(t); rep.Superseded != 1 || rep.Originals != 0 || rep.Failed != 0 {
		t.Fatalf("the pass once the master is complete: %+v", rep)
	}
	s := f.source(t, rtSource)
	if s.State != SourceDeleted || s.ArrivalPath != nil || s.DeletedAt == nil || deref(s.DeletedBy) != SupersededRetiredBy ||
		s.RetireEventAt == nil {
		t.Fatalf("the old source: %+v", s)
	}
	trash := f.p.TrashDir(*s.RetireEventAt, rtSource)
	if got := namesIn(t, trash); len(got) != 1 || got[0] != "Example Film.mkv" {
		t.Errorf("the trash holds %v, want the old original alone", got)
	}
	for _, kept := range []string{f.en, f.de, f.nfo, cur} {
		if !exists(kept) {
			t.Errorf("%s is gone", kept)
		}
	}
	if exists(f.original) {
		t.Error("the old original is still where it lay")
	}
	evs := f.originalDeletedEvents(t)
	if len(evs) != 1 {
		t.Fatalf("original-deleted events: %v", evs)
	}
	ev := evs[0]
	vid, _ := ev.Get("versionId")
	sid, _ := ev.Get("sourceId")
	by, _ := ev.Get("by")
	reason, _ := ev.Get("reason")
	acc, _ := ev.Get("accepted")
	// the read the gate let it go on, carried
	if read, _ := ev.Get("captionsRead"); read == nil {
		t.Errorf("the event carries no read: %v", ev)
	} else if ws, _ := read.(Doc).Get("windows"); len(ws.([]any)) != 6 {
		t.Errorf("the event's read: %v; want its six windows", read)
	}
	if vid != rtVersion || sid != rtSource || by != SupersededRetiredBy ||
		reason != supersededReason(rtNewSource, rtNewVersion)+"; what it gives up, more audio channels, within library.superseded.accept" ||
		strings.Join(stringsOf(acc), ",") != "maxAudioChannels" {
		t.Errorf("the event: %v", ev)
	}
	if got := string(s.Lost); got != `["maxAudioChannels"]` {
		t.Errorf("the row's lost: %s, want what it gave up against the master", got)
	}
	if step := f.step(t, rtFilm); step != "none" {
		t.Errorf("the title's retire step: %s; want it left alone", step)
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE id = $1 AND verifiedlevel = 'full'`,
		rtNewVersion); n != 1 {
		t.Error("the master was not verified in full")
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = $1 AND state = 'present'
		AND arrivalpath = $2`, rtNewSource, cur); n != 1 {
		t.Error("the new original is not present where it is")
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 AND path IN ($2, $3)`,
		rtFilm, f.en, f.de); n != 2 {
		t.Error("the subtitle files beside the old original are not the title's where they are")
	}
	// The trash keeps it for its grace, then its day goes.
	f.r.now = func() time.Time { return s.RetireEventAt.Add(49 * time.Hour) }
	f.pass(t)
	if exists(trash) {
		t.Error("the trash's day outlived its grace")
	}
}

// passKeeping runs a pass that may refuse what it retires, saying why (a
// retireFailed), as it refuses an original it keeps: what it did.
func (f *retireFixture) passKeeping(t *testing.T) Report {
	t.Helper()
	rep, err := f.r.Pass(context.Background())
	var refused *retireFailed
	if err != nil && !errors.As(err, &refused) {
		t.Fatalf("the pass: %v", err)
	}
	return rep
}

// settings are the fixture's library settings as the catalog holds them.
func (f *retireFixture) settings(t *testing.T) Settings {
	t.Helper()
	set, err := ReadSettings(context.Background(), f.st.Pool())
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// countOf counts with sql on the fixture's catalog.
func countOf(t *testing.T, f *retireFixture, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A superseded original is retired only as an original is: it is kept,
// superseded, while the title holds its originals, while a step that reads
// an original runs, while its master does not verify, its file changed since
// it was recorded, its record does not verify, or a title's or an extra's
// file is the file still — each failure noted on its row, the title's retire
// step left alone — and while the master is complete for less than
// library.superseded.delay. (What it gives up against the master: the
// owner's rules, below.)
func TestASupersededOriginalWaitsForItsConditions(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		pkg    map[string]any
		before func(t *testing.T, f *retireFixture)
		says   string
		held   bool
	}{
		{name: "held", pkg: withFiveOne, before: func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
		}},
		{name: "a step reads an original", pkg: withFiveOne, before: func(t *testing.T, f *retireFixture) {
			if err := processing.New(f.st.Pool()).Upsert(ctx, rtFilm, "subtitle", processing.StatusInProgress, nil, nil); err != nil {
				t.Fatal(err)
			}
		}},

		{name: "the master does not verify", pkg: withFiveOne, says: "the title's master, version " + rtNewVersion + ", does not verify",
			before: func(t *testing.T, f *retireFixture) {
				librarytest.Write(t, filepath.Join(VersionDir(f.itemDir, rtNewVersion), "hls/v0/seg0.m4s"), []byte("damaged"))
			}},
		{name: "the file changed", pkg: withFiveOne, says: "the original changed since it was recorded",
			before: func(t *testing.T, f *retireFixture) {
				librarytest.Write(t, f.original, []byte(strings.Repeat("another file ", 30000)))
			}},
		{name: "its record does not verify", pkg: withFiveOne, says: "the source's record does not verify",
			before: func(t *testing.T, f *retireFixture) {
				librarytest.Write(t, filepath.Join(f.sourceDir, "Example Film.nfo"), []byte("<movie>changed</movie>\n"))
			}},
		{name: "a title's file still", pkg: withFiveOne, says: "is a file of item " + rtFilm + " still",
			before: func(t *testing.T, f *retireFixture) {
				f.execSQL(t, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
					VALUES ('x-old', $1, $2, false, 'original')`, rtFilm, f.original)
			}},
		{name: "an extra's file still", pkg: withFiveOne, says: "is an extra's file still",
			before: func(t *testing.T, f *retireFixture) {
				f.execSQL(t, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath)
					VALUES ('x-old', $1, 'other', 'Other', 'api', $2)`, rtFilm, f.original)
			}},
		{name: "the master complete just now", pkg: withFiveOne, before: func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET completedat = now() WHERE id = $1`, rtNewVersion)
		}},
		{name: "the master complete for less than library.superseded.delay", pkg: withFiveOne,
			before: func(t *testing.T, f *retireFixture) {
				f.set(t, SettingSupersededDelay, "7d")
				f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET completedat = now() - interval '6 days 23 hours'
					WHERE id = $1`, rtNewVersion)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixtureOf(t, sevenOne, withFiveOne)
			f.supersede(t, true, c.pkg)
			if c.before != nil {
				c.before(t, f)
			}
			rep := f.passKeeping(t)
			if rep.Superseded != 0 || (c.held && rep.Held != 1) {
				t.Errorf("the pass: %+v", rep)
			}
			s := f.superseded(t, c.name)
			if c.says != "" && !strings.Contains(deref(s.Error), c.says) {
				t.Errorf("its row says %q, want %q", deref(s.Error), c.says)
			}
			if c.says == "" && s.Error != nil {
				t.Errorf("its row says %q, want nothing", *s.Error)
			}
			if step := f.step(t, rtFilm); step != "none" {
				t.Errorf("the title's retire step: %s; want it left alone", step)
			}
			// One looked at in vain waits an hour before it is again.
			if c.says != "" {
				f.r.lockWait = 0
				if ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now(), 10); err != nil || len(ids) != 0 {
					t.Errorf("due again at once: %v, %v", ids, err)
				}
				if ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now().Add(61*time.Minute), 10); err != nil || len(ids) != 1 {
					t.Errorf("due an hour later: %v, %v", ids, err)
				}
			}
		})
	}
}

// A superseded original's retirement stopped by a crash resumes where it
// stopped, as a superseded original's, not a retirement by the policy: one
// claimed whose event is not recorded is checked again and retired; one whose
// event is recorded is finished, its file moved and its source deleted, by
// the retire job; and one called off meanwhile — the title holds its
// originals now — is superseded again, not present, the title's retire step
// left alone.
func TestASupersededOriginalsRetirementResumes(t *testing.T) {
	ctx := context.Background()
	claim := func(t *testing.T, f *retireFixture) *retirement {
		t.Helper()
		s := f.source(t, rtSource)
		rt := &retirement{src: s, superseded: rtNewSource, itemDir: f.itemDir}
		var err error
		if rt.ver, err = f.r.masterOf(ctx, s); err != nil || rt.ver == nil {
			t.Fatalf("the master: %v", err)
		}
		if claimed, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || !claimed {
			t.Fatalf("the claim: %v, %v", claimed, err)
		}
		return rt
	}
	t.Run("claimed", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		claim(t, f)
		if rep := f.pass(t); rep.Originals+rep.Superseded != 1 || rep.Failed != 0 {
			t.Fatalf("the pass: %+v", rep)
		}
		if s := f.source(t, rtSource); s.State != SourceDeleted || deref(s.DeletedBy) != SupersededRetiredBy {
			t.Errorf("the old source: %s by %v", s.State, s.DeletedBy)
		}
		if len(f.originalDeletedEvents(t)) != 1 || exists(f.original) {
			t.Error("not retired as a superseded original")
		}
	})
	t.Run("its event recorded", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		rt := claim(t, f)
		s := rt.src
		reason := supersededReason(rtNewSource, rtNewVersion)
		if _, err := WriteEvent(f.itemDir, Event{ID: *s.RetireEventID, At: *s.RetireEventAt, By: SupersededRetiredBy,
			Kind: EventOriginalDeleted, VersionID: rtVersion, SourceID: rtSource, Reason: &reason,
			Accepted: []string{"maxAudioChannels"}}); err != nil {
			t.Fatal(err)
		}
		// the master would not verify now: past its event, that is not asked again
		librarytest.Write(t, filepath.Join(VersionDir(f.itemDir, rtNewVersion), "hls/v0/seg0.m4s"), []byte("damaged"))
		if rep := f.pass(t); rep.Originals+rep.Superseded != 1 || rep.Failed != 0 {
			t.Fatalf("the pass: %+v", rep)
		}
		if s := f.source(t, rtSource); s.State != SourceDeleted || exists(f.original) {
			t.Errorf("the old source: %s, its file there %v", s.State, exists(f.original))
		}
		if step := f.step(t, rtFilm); step != "none" {
			t.Errorf("the title's retire step: %s", step)
		}
	})
	t.Run("called off", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		claim(t, f)
		f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
		if rep := f.pass(t); rep.Originals+rep.Superseded != 0 || rep.Failed != 0 {
			t.Errorf("the pass: %+v", rep)
		}
		f.superseded(t, "called off")
		if step := f.step(t, rtFilm); step != "none" {
			t.Errorf("the title's retire step: %s; want it left alone", step)
		}
	})
	t.Run("failed before its event", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		claim(t, f)
		librarytest.Write(t, f.original, []byte(strings.Repeat("another file ", 30000)))
		f.passKeeping(t)
		if s := f.source(t, rtSource); s.State != SourceSuperseded || s.RetireEventID != nil ||
			!strings.Contains(deref(s.Error), "the original changed since it was recorded") {
			t.Errorf("the old source: %s, event %v, %v; want superseded again, saying why", s.State, s.RetireEventID, deref(s.Error))
		}
		if step := f.step(t, rtFilm); step != "none" {
			t.Errorf("the title's retire step: %s; want it left alone", step)
		}
	})
}

// An original replaced before any version was made of it has no record, which
// would tell what deleting it gives up: it is kept, and an admin's word
// doesn't let it go either (what it gives up can't be told to be nothing but
// what the master spec drops). One whose retirement was claimed before, and
// stopped once its file left its place, is finished with no event — nothing
// in the title's folder names it —, its row saying it is deleted.
func TestASupersededOriginalWithNoRecordIsRetiredWithoutAnEvent(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET recordedat = NULL WHERE id = $1`, rtSource)
		if err := os.RemoveAll(f.sourceDir); err != nil {
			t.Fatal(err)
		}
		if stopped {
			ctx := context.Background()
			s := f.source(t, rtSource)
			rt := &retirement{src: s, superseded: rtNewSource, itemDir: f.itemDir}
			rt.ver, _ = f.r.masterOf(ctx, s)
			if claimed, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || !claimed {
				t.Fatalf("the claim: %v, %v", claimed, err)
			}
			librarytest.Write(t, filepath.Join(*rt.src.TrashPath, "Example Film.mkv"), []byte("moved"))
			if err := os.Remove(f.original); err != nil {
				t.Fatal(err)
			}
		}
		if !stopped {
			rep := f.pass(t)
			if rep.ForAnAdmin != 1 || rep.Superseded != 0 {
				t.Fatalf("the pass: %+v; want it kept for an admin", rep)
			}
			// the pass names it, saying why
			if len(rep.Kept) != 1 || rep.Kept[0].SourceID != rtSource || rep.Kept[0].For != KeptNoRecord ||
				!strings.Contains(rep.Kept[0].Why, "no record of it tells what it carries") ||
				!strings.Contains(rep.String(), "1 superseded originals kept for want of a record") {
				t.Errorf("the pass's report: %+v, %s", rep.Kept, rep.String())
			}
			x := f.supersededInfo(t)
			if x.Hold == nil || !strings.Contains(*x.Hold, "no record of it tells what it carries") || x.Losses != nil ||
				deref(x.HoldFor) != rtNewVersion {
				t.Fatalf("the hold: %+v", x)
			}
			if _, err := DecideSuperseded(context.Background(), f.st.Pool(), rtSource, DecisionAccept, "admin-1"); err != nil {
				t.Fatal(err)
			}
			if rep := f.pass(t); rep.Originals+rep.Superseded != 0 {
				t.Fatalf("the pass once an admin accepted it: %+v; want it kept", rep)
			}
			f.superseded(t, "no record, accepted by an admin")
			continue
		}
		if rep := f.pass(t); rep.Originals+rep.Superseded != 1 || rep.Failed != 0 {
			t.Fatalf("stopped %v: the pass: %+v", stopped, rep)
		}
		if s := f.source(t, rtSource); s.State != SourceDeleted || s.ArrivalPath != nil {
			t.Errorf("stopped %v: the old source: %+v", stopped, s)
		}
		if evs, _ := ReadEvents(f.itemDir); len(evs) > 0 {
			t.Errorf("stopped %v: events recorded: %v", stopped, evs)
		}
		if exists(f.original) {
			t.Errorf("stopped %v: the old original is still where it lay", stopped)
		}
	}
}

// A superseded original in the folder of its version is retired so, its
// event naming that version; the version, superseded, is removed after its
// grace once its folder holds no original any more — in the pass that
// retires it —, as it is not before.
func TestASupersededOriginalInItsVersionsFolderIsRetired(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	inVersion := filepath.Join(f.versionDir, "original.mkv")
	if err := os.Rename(f.original, inVersion); err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, filename = 'original.mkv' WHERE id = $1`, rtSource, inVersion)
	f.set(t, SettingSupersededGrace, "0")
	// the old version waits while its folder holds the superseded original
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
	if rep := f.pass(t); rep.Versions != 0 || rep.Superseded != 0 {
		t.Errorf("a pass while the title is held: %+v", rep)
	}
	if !exists(inVersion) {
		t.Fatal("the superseded original left its version's folder")
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = false WHERE id = $1`, rtFilm)
	if rep := f.pass(t); rep.Superseded != 1 || rep.Versions != 1 {
		t.Fatalf("the pass: %+v; want the superseded original retired, then its version removed", rep)
	}
	evs := f.originalDeletedEvents(t)
	if len(evs) != 1 {
		t.Fatalf("events: %v", evs)
	}
	if vid, _ := evs[0].Get("versionId"); vid != rtVersion {
		t.Errorf("the event names version %v, want %s", vid, rtVersion)
	}
	if exists(inVersion) || exists(f.versionDir) {
		t.Error("the superseded original's version's folder is still there")
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE id = $1 AND state = 'removed'`, rtVersion); n != 1 {
		t.Error("the old version is not removed")
	}
}

// What makes a superseded original due, and what its claim holds it to,
// each on its own: a superseded source, of a title that does not hold its
// originals, none of whose steps that read an original runs, whose master —
// the title's own complete version — is not made of it and complete for the
// delay. A version of another title is no master of it.
func TestWhatIsDueAndClaimedOfASupersededOriginal(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(t *testing.T, f *retireFixture)
	}{
		{"present, not superseded", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'present' WHERE id = $1`, rtSource)
		}},
		{"held", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
		}},
		{"a step reads an original", func(t *testing.T, f *retireFixture) {
			if err := processing.New(f.st.Pool()).Upsert(ctx, rtFilm, "chapter", processing.StatusPending, nil, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"its master made of it", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET sourceids = sourceids || $2::varchar WHERE id = $1`,
				rtNewVersion, rtSource)
		}},
		{"its master another title's", func(t *testing.T, f *retireFixture) {
			storetest.AddItem(t, f.st, "7c7c7c7c-1111-4222-8333-444444444444", "movie", "Another Film", "")
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET item_id = '7c7c7c7c-1111-4222-8333-444444444444' WHERE id = $1`,
				rtNewVersion)
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'complete' WHERE id = $1`, rtVersion)
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET sourceids = '{}' WHERE id = $1`, rtVersion)
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded' WHERE id = $1`, rtVersion)
		}},
		{"its master not complete", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded' WHERE id = $1`, rtNewVersion)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.supersede(t, true, withFiveOne)
			master, err := Current(ctx, f.st.Pool(), rtFilm)
			if err != nil || master == nil {
				t.Fatalf("the master: %v", err)
			}
			c.change(t, f)
			if ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now(), 10); err != nil || len(ids) != 0 {
				t.Errorf("due: %v, %v; want none", ids, err)
			}
			rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir, ver: master}
			if claimed, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || claimed {
				t.Errorf("claimed: %v, %v; want it not", claimed, err)
			}
		})
	}
	// all of it holding, it is due and claimed
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	if ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now(), 10); err != nil || len(ids) != 1 || ids[0] != rtSource {
		t.Fatalf("due: %v, %v", ids, err)
	}
	master, _ := Current(ctx, f.st.Pool(), rtFilm)
	rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir, ver: master}
	if claimed, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || !claimed || rt.src.State != SourceRetiring {
		t.Fatalf("claimed: %v, %v", claimed, err)
	}
	if by, _ := SupersededBy(ctx, f.st.Pool(), rtSource); by != rtNewSource {
		t.Errorf("claimed, it is superseded by %q still; want %s", by, rtNewSource)
	}
}

// A superseded original that lies outside every root the retire job deletes
// under (the arrivals, the extras' arrivals, the media root) and outside its
// version's folder, or under the package store — one inside the media root
// too —, is kept, its row saying why.
func TestASupersededOriginalOutsideTheRootsIsKept(t *testing.T) {
	for _, where := range []string{"elsewhere", "packages"} {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		moved := filepath.Join(f.cfg.LibraryRoot, where, "Example Film.mkv")
		if where == "packages" {
			f.cfg.PackagesRoot = filepath.Join(f.cfg.NFSRoot, "packages")
			f.r = NewRetirer(f.st.Pool(), f.cfg, processing.New(f.st.Pool()))
			moved = filepath.Join(f.cfg.PackagesRoot, "Example Film.mkv")
		}
		if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(f.original, moved); err != nil {
			t.Fatal(err)
		}
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2 WHERE id = $1`, rtSource, moved)
		if rep := f.passKeeping(t); rep.Superseded != 0 {
			t.Errorf("%s: the pass: %+v", where, rep)
		}
		s := f.source(t, rtSource)
		if s.State != SourceSuperseded || !exists(moved) || !strings.Contains(deref(s.Error), "nothing is deleted") {
			t.Errorf("%s: the old source: %s, its file there %v, %q", where, s.State, exists(moved), deref(s.Error))
		}
	}
}

// The master of a superseded original is its title's complete version while
// that is not made of it; none while it is, or while the title has none.
func TestTheMasterOfASupersededOriginal(t *testing.T) {
	f := newRetireFixture(t)
	ctx := context.Background()
	f.supersede(t, false, withFiveOne)
	s := f.source(t, rtSource)
	if v, err := f.r.masterOf(ctx, s); err != nil || v != nil {
		t.Errorf("while the complete version is made of it: %+v, %v", v, err)
	}
	f.complete(t, withFiveOne)
	if v, err := f.r.masterOf(ctx, s); err != nil || v == nil || v.ID != rtNewVersion {
		t.Errorf("once the new version is complete: %+v, %v", v, err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded' WHERE id = $1`, rtNewVersion)
	if v, err := f.r.masterOf(ctx, s); err != nil || v != nil {
		t.Errorf("with no complete version: %+v, %v", v, err)
	}
}

// rtThirdSource is a third file the fixture's movie is given, in place of the
// second.
const (
	rtThirdSource  = "4d8e9f0a-1b2c-4d3e-8f4a-5b6c7d8e9f0a"
	rtThirdVersion = "5e9f0a1b-2c3d-4e4f-8a5b-6c7d8e9f0a1b"
	rtThirdPackage = "6f0a1b2c-3d4e-4f5a-8b6c-7d8e9f0a1b2c"
)

// supersedeAgain gives the fixture's movie a third file in place of the
// second, as a second replace does: the second superseded by it where it
// lies. It answers the third file's path.
func (f *retireFixture) supersedeAgain(t *testing.T) string {
	t.Helper()
	cur := filepath.Join(f.p.Arrivals, "Example Film REMUX.mkv")
	librarytest.Write(t, cur, []byte(strings.Repeat("a third file ", 30000)))
	size, qh1, err := QH1(cur)
	if err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, librarypath, sizebytes, qh1, state)
		VALUES ($1, $2, 'Example Film REMUX.mkv', $3, 'Example Film REMUX.mkv', $4, $5, 'present')`, rtThirdSource, rtFilm, cur, size, qh1)
	f.execSQL(t, `UPDATE com_nalet_katalog_playbackassets SET path = $2, sizebytes = $3, sourceid = $4
		WHERE item_id = $1 AND kind = 'primary'`, rtFilm, cur, size, rtThirdSource)
	if err := Supersede(context.Background(), f.st.Pool(), rtNewSource, rtThirdSource); err != nil {
		t.Fatal(err)
	}
	return cur
}

// The master of a superseded original is a complete version made of the
// latest file that took its place, the chain of files followed: a title given
// a file that was never encoded (a replace without a re-encode, or one whose
// re-encode failed), then another, keeps every file the latest took the place
// of while the latest has no complete version — whatever complete version it
// has, of an older file or of none of them —, and retires them once one made
// of the latest is complete.
func TestTheMasterIsMadeOfTheLatestFileThatTookItsPlace(t *testing.T) {
	ctx := context.Background()
	t.Run("the second file never encoded", func(t *testing.T) {
		f := newRetireFixture(t)
		second := f.supersede(t, false, withFiveOne)
		third := f.supersedeAgain(t)
		if latest, err := LatestOf(ctx, f.st.Pool(), rtSource); err != nil || latest != rtThirdSource {
			t.Fatalf("the latest file of the first: %q, %v", latest, err)
		}
		if rep := f.passKeeping(t); rep.Superseded != 0 {
			t.Errorf("a pass while the latest file has no version: %+v", rep)
		}
		for id, path := range map[string]string{rtSource: f.original, rtNewSource: second} {
			if s := f.source(t, id); s.State != SourceSuperseded || !exists(path) {
				t.Errorf("source %s: %s, its file there %v; want superseded, kept", id, s.State, exists(path))
			}
		}
		dir := VersionDir(f.itemDir, rtThirdVersion)
		librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: rtThirdVersion, PackageID: rtThirdPackage,
			SourceIDs: []string{rtThirdSource}, CreatedAt: "2026-11-04T12:00:00Z", Package: packageRecord(withFiveOne)})
		f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
			WHERE id = $1`, rtVersion, rtThirdVersion)
		f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
			VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, $5, now() - interval '1 hour')`, rtThirdVersion, rtFilm,
			rtThirdSource, rtThirdPackage, dir)
		f.passKeeping(t)
		if s := f.source(t, rtSource); s.State != SourceDeleted || exists(f.original) {
			t.Errorf("the first original once the third file's version is complete: %s, there %v", s.State, exists(f.original))
		}
		if !exists(third) {
			t.Error("the latest file went")
		}
	})
	t.Run("the second file encoded, the third not", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne) // the second file's version complete: the master of the first, until the third
		f.supersedeAgain(t)
		if ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now(), 10); err != nil || len(ids) != 0 {
			t.Errorf("due while the latest file has no version: %v, %v; want none", ids, err)
		}
		if rep := f.passKeeping(t); rep.Superseded != 0 {
			t.Errorf("a pass while the latest file has no version: %+v", rep)
		}
		f.superseded(t, "the latest file not encoded")
		master, _ := Current(ctx, f.st.Pool(), rtFilm)
		rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir, ver: master}
		if claimed, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || claimed {
			t.Errorf("claimed against a version of the second file: %v, %v; want it not", claimed, err)
		}
		if v, err := f.r.masterOf(ctx, f.source(t, rtSource)); err != nil || v != nil {
			t.Errorf("the master of the first: %+v, %v; want none", v, err)
		}
	})
}

// supersededInfo is what the catalog holds of the fixture's superseded
// original.
func (f *retireFixture) supersededInfo(t *testing.T) *Superseded {
	t.Helper()
	all, err := SupersededOf(context.Background(), f.st.Pool(), rtFilm)
	if err != nil || all[rtSource] == nil {
		t.Fatalf("the superseded original: %v, %v", all, err)
	}
	return all[rtSource]
}

// The owner's rules: a superseded original goes on its own only when what
// deleting it gives up against its master is nothing but what the master spec
// drops by design (ADR-0015) and lies within library.superseded.accept — by
// default all of that: maxAudioChannels (while the master keeps a stereo
// track), surround, losslessAudio, objectAudio, dolbyVision (while the master
// keeps the HDR) and stereo3d. What the setting leaves out of it holds it for
// an admin, superseded, its row saying what it gives up and against which
// master: accepted, it is retired, its event saying on whose word; kept,
// never. Anything beyond the spec — Dolby Vision of a master that keeps no
// HDR, a subtitle language, the channels of a master that keeps no stereo,
// interlacing — keeps it, whatever an admin says, until a master carries it.
func TestTheOwnersRulesForASupersededOriginal(t *testing.T) {
	with := func(base map[string]any, kv ...any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	dolby := with(sevenOne, "dolbyVision", true, "losslessAudio", true, "objectAudio", true, "stereo3d", true)
	hdr10 := packageRecord(stereo)
	hdr10["renditions"] = map[string]any{"video": []any{map[string]any{"id": "v0", "codec": "hvc1.2.4.L150", "videoRange": "PQ"}}}
	// what a read of the superseded original's frames found of its closed
	// captions: every planned window read, captions at 10 % or none
	captionsAt10 := func(captions bool) func(t *testing.T, f *retireFixture) {
		return func(t *testing.T, f *retireFixture) {
			ws := strings.Replace(noCaptionsWindows, `"start": 60, "end": 61.88, "frames": 48, "captions": false`,
				`"start": 60, "end": 61.88, "frames": 48, "captions": `+strconv.FormatBool(captions), 1)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_sourcecaptions SET captions = $2, captionwindows = $3,
				readreport = NULL
				WHERE source_id = $1`, rtSource, captions, ws)
		}
	}
	for _, c := range []struct {
		name        string
		src, master map[string]any
		record      map[string]any // the master's package record; packageRecord(master) when nil
		old         map[string]any // the package record of the version made of it; one of withFiveOne when nil
		accept      string         // library.superseded.accept; "" its default
		held        string         // what the hold says is not accepted; "" retired
		final       bool           // no admin's word lets it go
		kept        string         // what the version made of it, there still, lacks, which keeps it
		change      func(t *testing.T, f *retireFixture)
	}{
		{name: "surround, channels, lossless and object audio, 3D", src: with(sevenOne, "losslessAudio", true, "objectAudio", true,
			"stereo3d", true), master: stereo},
		{name: "Dolby Vision, the master keeping HDR10", src: dolby, record: hdr10, old: hdr10},
		{name: "Dolby Vision, the version made of it keeping no HDR", src: dolby, record: hdr10, kept: "Dolby Vision"},
		{name: "Dolby Vision, the master keeping no HDR", src: dolby, master: stereo, final: true,
			held: "Dolby Vision is more than the master spec drops by design; Dolby Vision is given up only while the master keeps the HDR"},
		{name: "a subtitle language", src: sevenOne, master: with(withFiveOne, "subtitleLanguages", []string{"en"}), final: true,
			held: "subtitles (de) is more than the master spec drops by design"},
		{name: "the channels, the master keeping no stereo", src: sevenOne, master: with(stereo, "maxAudioChannels", 1), final: true,
			held: "the audio channels are given up only while the master keeps a stereo track"},
		{name: "interlacing, the master progressive", src: with(sevenOne, "interlaced", true), master: with(stereo, "interlaced", false),
			final: true, held: "(" + FieldsKept + ": its record says interlaced); fields is more than the master spec " +
				"drops by design"},
		{name: "interlacing, the master's scan deinterlaced-frame", src: with(sevenOne, "interlaced", true),
			record: scannedAs(packageRecord(stereo), "deinterlaced-frame"), final: true,
			held: FieldsKept + ": its record says interlaced"},
		{name: "interlacing, the master's scan inverse-telecine", src: with(sevenOne, "interlaced", true),
			record: scannedAs(packageRecord(stereo), "inverse-telecine"), final: true,
			held: FieldsKept + ": its record says interlaced"},
		{name: "closed captions in no window of the original", src: sevenOne, master: stereo, change: captionsAt10(false)},
		{name: "closed captions in a window of the original", src: sevenOne, master: stereo, change: captionsAt10(true),
			final: true, held: "(its original carries closed captions at 10%; an original that carries closed captions is " +
				"not retired); closed captions is more than the master spec drops by design"},
		{name: "what the setting leaves out", src: sevenOne, master: stereo, accept: "maxAudioChannels",
			held: "surround is not within library.superseded.accept (maxAudioChannels)"},
		{name: "Dolby Vision the setting leaves out", src: dolby, record: hdr10, old: hdr10,
			accept: "maxAudioChannels surround losslessAudio objectAudio stereo3d",
			held:   "Dolby Vision is not within library.superseded.accept"},
		{name: "nothing accepted", src: sevenOne, master: withFiveOne, accept: "none",
			held: "more audio channels is not within library.superseded.accept (none)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixtureOf(t, c.src, withFiveOne)
			if c.old != nil {
				f.madeOfIt(t, c.old)
			}
			f.supersede(t, false, nil)
			if c.record == nil {
				c.record = packageRecord(c.master)
			}
			f.completeRecord(t, c.record)
			if c.change != nil {
				c.change(t, f)
			}
			if c.accept != "" {
				f.set(t, SettingSupersededAccept, c.accept)
			}
			if c.kept != "" {
				if rep := f.passKeeping(t); rep.Superseded != 0 {
					t.Errorf("the pass: %+v; want it kept", rep)
				}
				want := "against version " + rtVersion + ", made of it and there still: not in the package: " + c.kept
				if s := f.superseded(t, c.name); !strings.Contains(deref(s.Error), want) {
					t.Errorf("its row says %q, want %q", deref(s.Error), want)
				}
				return
			}
			rep := f.pass(t)
			if c.held == "" {
				if rep.Superseded != 1 {
					t.Fatalf("the pass: %+v; want it retired", rep)
				}
				// its event accepts what the version it names lacks too, its
				// reason all it gives up against the master
				evs := f.originalDeletedEvents(t)
				if len(evs) != 1 {
					t.Fatalf("events: %v", evs)
				}
				named, _ := evs[0].Get("versionId")
				old, err := GateOf(f.itemDir, named.(string), rtSource)
				if err != nil {
					t.Fatal(err)
				}
				acc, _ := evs[0].Get("accepted")
				for _, a := range stringsOf(acc) {
					if !slices.Contains(old, a) {
						t.Errorf("the event accepts %s, which version %v's package does not lack (%v)", a, named, old)
					}
				}
				if reason, _ := evs[0].Get("reason"); !strings.Contains(reason.(string), "surround") {
					t.Errorf("the event's reason says nothing of the surround the master gives up: %v", reason)
				}
				return
			}
			if rep.ForAnAdmin != 1 || rep.Superseded != 0 {
				t.Fatalf("the pass: %+v; want it kept", rep)
			}
			f.superseded(t, c.name)
			x := f.supersededInfo(t)
			prefix := "kept for an admin: "
			if c.final {
				prefix = "kept: "
			}
			if x.Hold == nil || !strings.Contains(*x.Hold, c.held) || !strings.HasPrefix(*x.Hold, prefix+"deleting it gives up, "+
				"against version "+rtNewVersion+": ") || deref(x.HoldFor) != rtNewVersion || len(x.Losses) == 0 {
				t.Fatalf("the hold: %v %+v; want it saying %q", deref(x.Hold), x, c.held)
			}
			if rep := f.pass(t); rep.ForAnAdmin+rep.Superseded != 0 {
				t.Errorf("a pass again: %+v; want it left for the admin", rep)
			}
			if _, err := DecideSuperseded(context.Background(), f.st.Pool(), rtSource, DecisionAccept, "admin-1"); err != nil {
				t.Fatal(err)
			}
			rep = f.pass(t)
			if c.final {
				if rep.Superseded != 0 {
					t.Fatalf("the pass once an admin accepted what the spec keeps: %+v; want it kept", rep)
				}
				f.superseded(t, c.name+", accepted by an admin")
				return
			}
			if rep.Superseded != 1 {
				t.Fatalf("the pass once an admin accepted it: %+v", rep)
			}
			evs := f.originalDeletedEvents(t)
			if len(evs) != 1 {
				t.Fatalf("events: %v", evs)
			}
			if reason, _ := evs[0].Get("reason"); !strings.Contains(reason.(string), "accepted by library.superseded.accept and by admin-1") {
				t.Errorf("the event's reason: %v", reason)
			}
		})
	}
	t.Run("kept by an admin", func(t *testing.T) {
		f := newRetireFixtureOf(t, dolby, withFiveOne)
		f.supersede(t, true, stereo)
		f.pass(t)
		if _, err := DecideSuperseded(context.Background(), f.st.Pool(), rtSource, DecisionKeep, "admin-1"); err != nil {
			t.Fatal(err)
		}
		f.complete2(t, with(dolby, "maxAudioChannels", 6)) // a new master that carries all of it
		if rep := f.pass(t); rep.Superseded+rep.ForAnAdmin != 0 {
			t.Errorf("a pass of one an admin keeps: %+v", rep)
		}
		f.superseded(t, "kept by an admin")
		if x := f.supersededInfo(t); deref(x.Decision) != DecisionKeep || deref(x.DecidedBy) != "admin-1" || x.DecidedAt == nil {
			t.Errorf("the decision: %+v", x)
		}
	})
	t.Run("accepted, then a master that gives up more", func(t *testing.T) {
		f := newRetireFixtureOf(t, dolby, withFiveOne)
		f.supersede(t, true, stereo)
		if rep := f.pass(t); rep.ForAnAdmin != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		if _, err := DecideSuperseded(context.Background(), f.st.Pool(), rtSource, DecisionAccept, "admin-1"); err != nil {
			t.Fatal(err)
		}
		// before its turn, another master, which gives up a subtitle language besides
		f.complete2(t, with(stereo, "subtitleLanguages", []string{"en"}))
		if rep := f.pass(t); rep.Superseded != 0 || rep.ForAnAdmin != 1 {
			t.Fatalf("the pass: %+v; want it kept for an admin again, the admin having accepted less", rep)
		}
		if x := f.supersededInfo(t); x.Hold == nil || !strings.Contains(*x.Hold, "subtitles (de)") || x.Decision != nil {
			t.Errorf("the hold: %v, decision %v", deref(x.Hold), deref(x.Decision))
		}
	})
	t.Run("a new master", func(t *testing.T) {
		f := newRetireFixtureOf(t, dolby, withFiveOne)
		f.madeOfIt(t, packageRecord(with(dolby, "maxAudioChannels", 6)))
		f.supersede(t, true, stereo)
		if rep := f.pass(t); rep.ForAnAdmin != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		f.complete2(t, with(dolby, "maxAudioChannels", 6))
		if rep := f.pass(t); rep.Superseded != 1 {
			t.Errorf("the pass once a master carries what the first lacked: %+v", rep)
		}
	})
	if _, err := DecideSuperseded(context.Background(), newRetireFixture(t).st.Pool(), rtSource, DecisionAccept, "admin-1"); err == nil ||
		!strings.Contains(err.Error(), "no superseded original") {
		t.Errorf("a decision of a present source: %v", err)
	}
}

// complete2 makes another version of the new file the title's master, of a
// package whose essence is pkg: the one before superseded by it.
func (f *retireFixture) complete2(t *testing.T, pkg map[string]any) {
	t.Helper()
	const id, pid = "7a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d", "8b2c3d4e-5f6a-4b7c-8d8e-9f0a1b2c3d4e"
	dir := VersionDir(f.itemDir, id)
	librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: id, PackageID: pid, SourceIDs: []string{rtNewSource},
		CreatedAt: "2026-11-04T14:00:00Z", Package: packageRecord(pkg)})
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE item_id = $1 AND state = 'complete'`, rtFilm, id)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, $5, now() - interval '1 hour')`, id, rtFilm, rtNewSource, pid, dir)
}

// Superseded versions whose folders hold a superseded original are no
// versions the cleanup takes a turn of, however many there are: one whose
// folder holds none is removed past them in the same pass, never left
// behind them for a later one.
func TestVersionsHoldingASupersededOriginalTakeNoOthersTurn(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	f.set(t, SettingSupersededGrace, "0")
	f.set(t, SettingRetireRate, "1")
	// the superseded originals stay where they lie; the fixture's own was
	// retired before (a version made of one still there waits)
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted' WHERE id = $1`, rtSource)
	var holding []string
	for i := range 4 {
		vid, sid := fmt.Sprintf("9d%06d-0000-4000-8000-00000000000%d", i, i), fmt.Sprintf("9e%06d-0000-4000-8000-00000000000%d", i, i)
		dir := VersionDir(f.itemDir, vid)
		librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: vid, PackageID: NewID(), SourceIDs: []string{sid},
			CreatedAt: "2026-10-01T10:00:00Z"})
		orig := filepath.Join(dir, "original.mkv")
		librarytest.Write(t, orig, []byte(fmt.Sprintf("an older original %d", i)))
		f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, supersededby,
			supersededat) VALUES ($1, $2, 'original.mkv', $3, 20, 'superseded', $4, now() - interval '3 days')`, sid, rtFilm, orig, rtNewSource)
		f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat,
			supersededby, supersededat) VALUES ($1, $2, ARRAY[$3::varchar], 'superseded', $4, $5, now() - interval '4 days', $6,
			now() - interval '3 days' + make_interval(secs => $7::float8))`, vid, rtFilm, sid, NewID(), dir, rtNewVersion, i)
		holding = append(holding, dir)
	}
	rep := f.pass(t)
	if rep.Versions != 1 || rep.Failed != 0 {
		t.Errorf("the pass: %+v; want the old version whose folder holds no original removed", rep)
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE id = $1 AND state = 'removed'`, rtVersion); n != 1 {
		t.Error("the old version whose folder holds no original is not removed")
	}
	for _, dir := range holding {
		if !exists(filepath.Join(dir, "original.mkv")) || !exists(filepath.Join(dir, VersionFile)) {
			t.Errorf("%s, which holds a superseded original, was removed", dir)
		}
	}
}

// A superseded original's retirement whose master changed while it was
// checked - the new file encoded again, its newer version the master now -
// is called off: it is looked at again against the new master, never
// retired on the word of the one before.
func TestASupersededRetirementIsCalledOffWhenItsMasterChanged(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	ctx := context.Background()
	before, err := Current(ctx, f.st.Pool(), rtFilm)
	if err != nil || before == nil || before.ID != rtNewVersion {
		t.Fatalf("the master: %+v, %v", before, err)
	}
	rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir, ver: before}
	if why, err := f.r.supersededCalledOff(ctx, f.st.Pool(), rt); err != nil || why != "" {
		t.Fatalf("with its master as it was: %q, %v", why, err)
	}
	f.complete2(t, withFiveOne)
	now, err := Current(ctx, f.st.Pool(), rtFilm)
	if err != nil || now == nil || now.ID == before.ID {
		t.Fatalf("the new master: %+v, %v", now, err)
	}
	why, err := f.r.supersededCalledOff(ctx, f.st.Pool(), rt)
	if err != nil || !strings.Contains(why, "the title's master changed meanwhile, to version "+now.ID) {
		t.Errorf("with its master changed: %q, %v", why, err)
	}
}

// A superseded original whose master's package record says nothing about its
// subtitles is kept: what deleting it gives up is not known, so neither
// library.superseded.accept nor an admin accepts anything of it. Its
// retirement fails, its row saying why, and once the master's record lists
// them it is retired as before.
func TestASupersededOriginalIsKeptWhileItsMastersRecordSaysNothingOfItsSubtitles(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	write := func(record map[string]any) {
		librarytest.WriteVersion(t, VersionDir(f.itemDir, rtNewVersion), librarytest.Version{VersionID: rtNewVersion,
			PackageID: rtNewPackage, SourceIDs: []string{rtNewSource}, CreatedAt: "2026-11-04T10:00:00Z", Package: record})
	}
	write(map[string]any{"essence": withFiveOne})
	const want = "what deleting it gives up against version " + rtNewVersion + " is not known: its package's record says " +
		"nothing about its subtitles (its original has subtitles): what its package carries of them can't be told; " +
		"nothing is deleted"
	if rep := f.passKeeping(t); rep.Superseded != 0 || rep.Failed != 1 {
		t.Fatalf("the pass: %+v", rep)
	}
	if s := f.superseded(t, "its master's record silent"); deref(s.Error) != want {
		t.Errorf("the row's error: %q\nwant %q", deref(s.Error), want)
	}
	// an admin's word accepts no more than the hold names: nothing it can't tell
	if _, err := DecideSuperseded(ctx, f.st.Pool(), rtSource, DecisionAccept, "an-admin"); err != nil {
		t.Fatal(err)
	}
	f.r.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if rep := f.passKeeping(t); rep.Superseded != 0 || rep.Failed != 1 {
		t.Fatalf("the pass on an admin's word: %+v", rep)
	}
	f.superseded(t, "accepted by an admin, its master's record silent")

	write(packageRecord(withFiveOne))
	f.r.now = func() time.Time { return time.Now().Add(4 * time.Hour) }
	if rep := f.pass(t); rep.Superseded != 1 {
		t.Fatalf("the pass once the master's record lists its subtitles: %+v", rep)
	}
	if s := f.source(t, rtSource); s.State != SourceDeleted || string(s.Lost) != `["maxAudioChannels"]` {
		t.Errorf("the old source: %s, lost %s", s.State, s.Lost)
	}
}

// scannedAs is the package record rec with the scan kind, as the packager
// copies it from the transcoder's renditions contract.
func scannedAs(rec map[string]any, done string) map[string]any {
	rec["scan"] = map[string]any{"done": done, "frameRate": "25"}
	return rec
}
