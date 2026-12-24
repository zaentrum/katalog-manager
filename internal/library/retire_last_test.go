package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// What happens to a title between its event and the move of its original counts
// until the move. The moments a test has something happen at.
const (
	onceRecorded = "once its event is recorded"
	whileRead    = "while its original and its package are read"
	beforeMove   = "right before its original is moved"
)

// inDeletion has do happen at the moment of the fixture's next deletion, once.
func inDeletion(t *testing.T, moment string, do func()) {
	t.Helper()
	once := func() {
		if do != nil {
			do()
			do = nil
		}
	}
	switch moment {
	case onceRecorded:
		once()
	case whileRead:
		disk := askDisk
		askDisk = func(ctx context.Context, original, record, dir string, pkg Doc) diskProblems {
			found := disk(ctx, original, record, dir, pkg)
			once()
			return found
		}
		t.Cleanup(func() { askDisk = disk })
	case beforeMove:
		beforeOriginalMove = once
		t.Cleanup(func() { beforeOriginalMove = nil })
	}
}

// The version the fixture's film gets meanwhile.
const (
	rtLaterVersion = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f"
	rtLaterPackage = "4d5e6f7a-8b9c-4d0e-8f1a-2b3c4d5e6f7a"
)

// A title held, the policy set back, a step that reads the original at work,
// another version complete, none complete any more: each calls the deletion off
// until the original is moved, its event recorded or not. The event is taken
// back, and the source is present, no failure.
func TestADeletionIsCalledOffUntilItsFileIsMoved(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		do   func(t *testing.T, f *retireFixture)
		says string
	}{
		{"held", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
		}, "the title holds its originals (retirehold): the original is kept"},
		{"the policy keeps originals", func(t *testing.T, f *retireFixture) { f.set(t, SettingOriginals, OriginalsKeep) },
			"library.originals is keep: the original is kept"},
		{"a step at work", func(t *testing.T, f *retireFixture) {
			if err := processing.New(f.st.Pool()).Upsert(ctx, rtFilm, "transcode", processing.StatusInProgress, nil, nil); err != nil {
				t.Fatal(err)
			}
		}, "the title's pipeline reads its original again: the retirement waits for it"},
		{"another version", func(t *testing.T, f *retireFixture) { f.newer(t, rtLaterVersion, rtLaterPackage, withFiveOne) },
			"version " + rtLaterVersion + " of the title is complete meanwhile, not version " + rtVersion + ": it is looked at again"},
		{"no version", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededat = now() WHERE id = $1`, rtVersion)
		}, "the title has no complete version any more: the original is kept"},
	} {
		for _, moment := range []string{onceRecorded, whileRead, beforeMove} {
			t.Run(c.name+" "+moment, func(t *testing.T) {
				f := newRetireFixture(t)
				if moment == onceRecorded {
					f.recordedBefore(t, "maxAudioChannels")
				}
				happened := false
				inDeletion(t, moment, func() { c.do(t, f); happened = true })
				if rep := f.pass(t); rep.Originals != 0 || rep.Failed != 0 {
					t.Errorf("the pass: %+v", rep)
				}
				if !happened {
					t.Fatal("it did not come to that moment")
				}
				f.kept(t)
				if got, want := f.step(t, rtFilm), "pending 0 error=- details="+c.says; got != want {
					t.Errorf("the retire step: %s\nwant %s", got, want)
				}
			})
		}
	}
}

// Once what called it off is over, the deletion is the next pass's.
func TestADeletionCalledOffIsDoneOnceItsTitleIsReleased(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
	f.pass(t)
	f.kept(t)
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = false WHERE id = $1`, rtFilm)
	if rep := f.pass(t); rep.Originals != 1 || exists(f.original) || len(f.originalDeletedEvents(t)) != 1 {
		t.Errorf("the pass: %+v; the original there %v", rep, exists(f.original))
	}
}

// A version complete meanwhile is judged itself: the event names it where it
// carries the original, and where it does not the original stays.
func TestTheVersionCompleteMeanwhileIsJudgedItself(t *testing.T) {
	t.Run("it carries the original", func(t *testing.T) {
		f := newRetireFixture(t)
		inDeletion(t, beforeMove, func() { f.newer(t, rtLaterVersion, rtLaterPackage, withFiveOne) })
		f.pass(t)
		f.kept(t)
		if rep := f.pass(t); rep.Originals != 1 || exists(f.original) {
			t.Fatalf("the next pass: %+v; the original there %v", rep, exists(f.original))
		}
		evs := f.originalDeletedEvents(t)
		if len(evs) != 1 {
			t.Fatalf("events: %v", evs)
		}
		if vid, _ := evs[0].Get("versionId"); vid != rtLaterVersion {
			t.Errorf("the event names version %v, want %s", vid, rtLaterVersion)
		}
	})
	t.Run("it lacks its surround", func(t *testing.T) {
		f := newRetireFixture(t)
		inDeletion(t, beforeMove, func() { f.newer(t, rtLaterVersion, rtLaterPackage, stereo) })
		f.pass(t)
		f.kept(t)
		if rep := f.passKeeping(t); rep.Originals != 0 || rep.Held != 1 {
			t.Errorf("the next pass: %+v; want it held", rep)
		}
		f.kept(t)
	})
}

// The original and its version's folder are looked at once more right before the
// move: what changed since they were read keeps the original, its event taken
// back.
func TestWhatChangedSinceItWasReadKeepsTheOriginal(t *testing.T) {
	const original, pkg = "original on the disk: changed since it was read", "package on the disk: changed since it was read"
	remove := func(name string) func(t *testing.T, f *retireFixture) {
		return func(t *testing.T, f *retireFixture) {
			if err := os.Remove(filepath.Join(f.versionDir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name string
		do   func(t *testing.T, f *retireFixture)
		says string
	}{
		{"the original touched", func(t *testing.T, f *retireFixture) {
			when := time.Now().Add(-time.Hour)
			if err := os.Chtimes(f.original, when, when); err != nil {
				t.Fatal(err)
			}
		}, original},
		{"another file of the same bytes in its place", func(t *testing.T, f *retireFixture) {
			b, err := os.ReadFile(f.original)
			if err != nil {
				t.Fatal(err)
			}
			librarytest.Write(t, f.original+".new", b)
			if err := os.Rename(f.original+".new", f.original); err != nil {
				t.Fatal(err)
			}
		}, original},
		{"a segment gone", remove("hls/v0/seg0.m4s"), pkg},
		{"its .complete gone", remove(CompleteFile), pkg},
		{"its version.json gone", remove(VersionFile), pkg},
		{"its package.json written again", func(t *testing.T, f *retireFixture) {
			path := filepath.Join(f.versionDir, PackageFile)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			librarytest.Write(t, path, append(b, '\n'))
		}, pkg},
	} {
		for _, moment := range []string{whileRead, beforeMove} {
			t.Run(c.name+" "+moment, func(t *testing.T) {
				f := newRetireFixture(t)
				inDeletion(t, moment, func() { c.do(t, f) })
				steps := stepsOf(t, f.original, func() {})
				if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
					t.Errorf("the pass: %+v", rep)
				}
				f.kept(t)
				if came := steps(); len(came) != 0 {
					t.Errorf("it left its place before that was asked: %v", came)
				}
				if said := deref(f.source(t, rtSource).Error); !strings.HasSuffix(said, " stays: "+c.says) {
					t.Errorf("kept for %q; want %q", said, c.says)
				}
			})
		}
	}
}

// A superseded original's deletion is called off the same way, and it is
// superseded again: its title held at any moment, its master another than the
// one whose package was read for it.
func TestASupersededDeletionIsCalledOffUntilItsFileIsMoved(t *testing.T) {
	hold := func(t *testing.T, f *retireFixture) {
		f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
	}
	another := func(t *testing.T, f *retireFixture) { f.complete2(t, withFiveOne) }
	for _, c := range []struct {
		name, moment string
		do           func(t *testing.T, f *retireFixture)
	}{
		{"held", onceRecorded, hold}, {"held", whileRead, hold}, {"held", beforeMove, hold},
		{"another master", whileRead, another}, {"another master", beforeMove, another},
	} {
		t.Run(c.name+" "+c.moment, func(t *testing.T) {
			f := newRetireFixture(t)
			f.supersede(t, true, withFiveOne)
			if c.moment == onceRecorded {
				f.supersededRecorded(t)
			}
			inDeletion(t, c.moment, func() { c.do(t, f) })
			if rep := f.pass(t); rep.Originals+rep.Superseded != 0 || rep.Failed != 0 {
				t.Errorf("the pass: %+v", rep)
			}
			says := "the title holds its originals (retirehold): the superseded original is kept"
			if c.name == "another master" {
				says = "the title's master changed meanwhile, to version "
			}
			f.superseded(t, c.name)
			if said := f.r.said["source:"+rtSource]; !strings.Contains(said, says) {
				t.Errorf("the log says %q; want %q", said, says)
			}
			if step := f.step(t, rtFilm); step != "none" {
				t.Errorf("the title's retire step: %s; want it left alone", step)
			}
		})
	}
}

// supersededRecorded claims the fixture's superseded original and records its
// deletion, and stops there.
func (f *retireFixture) supersededRecorded(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir}
	var err error
	if rt.ver, err = f.r.masterOf(ctx, rt.src); err != nil || rt.ver == nil {
		t.Fatalf("the master: %v", err)
	}
	if ok, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || !ok {
		t.Fatalf("the claim: %v, %v", ok, err)
	}
	reason := supersededReason(rtNewSource, rtNewVersion)
	if _, err := WriteEvent(f.itemDir, Event{ID: *rt.src.RetireEventID, At: *rt.src.RetireEventAt, By: SupersededRetiredBy,
		Kind: EventOriginalDeleted, VersionID: rtVersion, SourceID: rtSource, Reason: &reason,
		Accepted: []string{"maxAudioChannels"}}); err != nil {
		t.Fatal(err)
	}
}

// A deletion an admin's list recorded goes on whatever the policy, and is called
// off for a hold as any other.
func TestADeletionOnAnAdminsWordIsCalledOffForAHoldAlone(t *testing.T) {
	for _, held := range []bool{false, true} {
		f := newRetireFixture(t)
		rt := f.claimed(t)
		reason := "an admin's list"
		if _, err := WriteEvent(f.itemDir, Event{ID: *rt.src.RetireEventID, At: *rt.src.RetireEventAt, By: "admin-1",
			Kind: EventOriginalDeleted, VersionID: rtVersion, SourceID: rtSource, Reason: &reason,
			Accepted: []string{"maxAudioChannels"}}); err != nil {
			t.Fatal(err)
		}
		f.set(t, SettingOriginals, OriginalsKeep)
		if held {
			f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
		}
		rep := f.pass(t)
		if held {
			f.kept(t)
			continue
		}
		if s := f.source(t, rtSource); rep.Originals != 1 || s.State != SourceDeleted || deref(s.DeletedBy) != "admin-1" {
			t.Errorf("the pass: %+v; the source %s by %s; want it deleted", rep, s.State, deref(s.DeletedBy))
		}
	}
}

// The original is moved for the claim and from the place that were asked about,
// no other.
func TestAnOriginalClaimedOrMovedByAnotherMeanwhileStays(t *testing.T) {
	t.Run("claimed by another", func(t *testing.T) {
		f := newRetireFixture(t)
		inDeletion(t, beforeMove, func() {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET retireeventid = $2 WHERE id = $1`, rtSource, NewID())
		})
		if rep := f.passKeeping(t); rep.Originals != 0 {
			t.Errorf("the pass: %+v", rep)
		}
		if s := f.source(t, rtSource); s.State != SourceRetiring || !exists(f.original) {
			t.Errorf("the source: %s; the original there %v", s.State, exists(f.original))
		}
	})
	t.Run("in another place", func(t *testing.T) {
		f := newRetireFixture(t)
		inDeletion(t, beforeMove, func() {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2 WHERE id = $1`, rtSource,
				filepath.Join(f.versionDir, "original.mkv"))
		})
		f.pass(t)
		f.kept(t)
		if got, want := f.step(t, rtFilm), "pending 0 error=- details=the original lies elsewhere now: it is looked at again"; got != want {
			t.Errorf("the retire step: %s\nwant %s", got, want)
		}
	})
}

// Whoever changes the title in the moment the original would be moved, not done
// yet, keeps it where it is: a hold being set, and a version being taken, under
// the title's lock. The next pass sees what they did.
func TestAnOriginalWaitsForWhoChangesItsTitle(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		does func(t *testing.T, tx pgx.Tx)
	}{
		{"a hold being set", func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm); err != nil {
				t.Fatal(err)
			}
		}},
		{"its lock held", func(t *testing.T, tx pgx.Tx) {
			if err := LockItem(ctx, tx, rtFilm); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.r.fileWait = 200 * time.Millisecond
			var tx pgx.Tx
			inDeletion(t, beforeMove, func() {
				var err error
				if tx, err = f.st.Pool().Begin(ctx); err != nil {
					t.Fatal(err)
				}
				c.does(t, tx)
				// what fails the retirement then waits for the title too: let go
				time.AfterFunc(2*time.Second, func() { _ = tx.Commit(ctx) })
			})
			if rep, _ := f.r.Pass(ctx); rep.Originals != 0 || rep.Failed != 1 {
				t.Errorf("the pass: %+v", rep)
			}
			if !exists(f.original) {
				t.Fatal("the original is gone")
			}
			if s := f.source(t, rtSource); s.State != SourceRetiring || s.Error == nil {
				t.Errorf("the source: %s, %q; want it retiring still, saying why", s.State, deref(s.Error))
			}
			_ = tx.Commit(ctx)
			rep := f.pass(t)
			if c.name == "a hold being set" {
				f.kept(t)
			} else if rep.Originals != 1 || exists(f.original) {
				t.Errorf("the next pass: %+v; the original there %v", rep, exists(f.original))
			}
		})
	}
}
