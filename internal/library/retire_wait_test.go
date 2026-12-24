package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// A disk may take the larger of ten minutes and three times as long as it takes
// to read what is asked of it at 50 MB/s.
func TestADisksTimeGrowsWithWhatItReads(t *testing.T) {
	for bytes, want := range map[int64]time.Duration{
		0: 10 * time.Minute, 10_000_000_000: 10 * time.Minute, 20_000_000_000: 20 * time.Minute, 100_000_000_000: 100 * time.Minute,
	} {
		if got := theLimits.of(bytes); got != want {
			t.Errorf("%d bytes: %s, want %s", bytes, got, want)
		}
	}
}

// quick gives the fixture's job a second for its disk, and has it ask one that did
// not answer again at once.
func (f *retireFixture) quick() {
	f.r.limits.least, f.r.limits.end, f.r.limits.rest = 2*time.Second, 50*time.Millisecond, 0
}

// hangsAt has the disk of the fixture's original hang when a deletion comes to
// moment, until release is called.
func (f *retireFixture) hangsAt(t *testing.T, moment string) (release func()) {
	t.Helper()
	answers := make(chan struct{})
	switch moment {
	case whileRead:
		disk := askDisk
		askDisk = func(ctx context.Context, original, record, dir string, pkg Doc) diskProblems {
			if original == f.original {
				<-answers
			}
			return disk(ctx, original, record, dir, pkg)
		}
		t.Cleanup(func() { askDisk = disk })
	case beforeMove:
		var hung atomic.Bool
		beforeOriginalMove = func() {
			if hung.CompareAndSwap(false, true) {
				<-answers
			}
		}
		t.Cleanup(func() { beforeOriginalMove = nil })
	}
	var once sync.Once
	release = func() { once.Do(func() { close(answers) }) }
	t.Cleanup(release)
	return release
}

// overWith waits until nothing of of is at the disk any more.
func (f *retireFixture) overWith(t *testing.T, of string) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); f.r.hangs(of); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s is at the disk still", of)
		}
	}
}

// A title whose disk hangs is left once its time is over, its original where it
// is and its deletion recorded still, and the titles after it have their turn. It
// is not begun again while the disk hangs, what was left does nothing once the
// disk answers, and then it goes.
func TestATitleWhoseDiskHangsStopsNoOther(t *testing.T) {
	for _, moment := range []string{whileRead, beforeMove} {
		t.Run(moment, func(t *testing.T) {
			f := newRetireFixture(t)
			f.quick()
			f.recordedBefore(t, "maxAudioChannels")
			release := f.hangsAt(t, moment)
			f.addMovie(t, ltFilm, ltSource, ltVersion, ltPackage, "Another Film")
			if rep := f.passKeeping(t); rep.Originals != 1 || rep.Failed != 1 {
				t.Errorf("the pass: %+v; want the other's original deleted", rep)
			}
			if s := f.source(t, ltSource); s.State != SourceDeleted {
				t.Errorf("the other's source: %s, %q", s.State, deref(s.Error))
			}
			waits := func(when string) {
				t.Helper()
				s := f.source(t, rtSource)
				if s.State != SourceRetiring || !exists(f.original) || len(f.originalDeletedEvents(t)) != 1 {
					t.Errorf("%s: the source %s, the original there %v", when, s.State, exists(f.original))
				}
				const says = "disk: no answer within 2s; asked again later"
				if got := f.step(t, rtFilm); deref(s.Error) != says || got != "pending 0 error=- details="+says {
					t.Errorf("%s: it says %q, its step %s", when, deref(s.Error), got)
				}
			}
			waits("its time over")
			if rep := f.pass(t); rep.String() != "" {
				t.Errorf("a pass while it hangs: %+v", rep)
			}
			waits("while it hangs")
			release()
			f.overWith(t, rtSource)
			waits("the disk there again")
			if rep := f.pass(t); rep.Originals != 1 || exists(f.original) {
				t.Errorf("the next pass: %+v; the original there %v", rep, exists(f.original))
			}
		})
	}
}

// One whose disk did not answer is left alone for a while: its turn is another's.
func TestATitleWhoseDiskDidNotAnswerRests(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	f.addMovie(t, ltFilm, ltSource, ltVersion, ltPackage, "Another Film")
	f.set(t, SettingRetireRate, "1")
	f.r.rests(rtSource)
	if rep := f.pass(t); rep.Originals != 1 || f.source(t, ltSource).State != SourceDeleted {
		t.Errorf("the pass: %+v; the other's source %s", rep, f.source(t, ltSource).State)
	}
	f.r.resting[rtSource] = time.Now().Add(-time.Second)
	if rep := f.pass(t); rep.Originals != 1 || f.source(t, rtSource).State != SourceDeleted {
		t.Errorf("its rest over: %+v; the source %s", rep, f.source(t, rtSource).State)
	}

	// one due, and a superseded one
	g := newRetireFixture(t)
	g.r.rests(rtSource)
	if rep := g.pass(t); rep.String() != "" {
		t.Errorf("one due that rests: %+v", rep)
	}
	g.supersede(t, true, withFiveOne)
	if rep := g.pass(t); rep.String() != "" {
		t.Errorf("a superseded one that rests: %+v", rep)
	}
}

// Reading a large original and its package may take longer than a small one:
// what they weigh counts.
func TestALargeTitleHasTheTimeItsBytesTake(t *testing.T) {
	const slow = 1500 * time.Millisecond
	for _, c := range []struct {
		name  string
		speed func(f *retireFixture) float64
		slows func(t *testing.T, f *retireFixture)
	}{
		{"its original", func(f *retireFixture) float64 { return 50_000 }, func(t *testing.T, f *retireFixture) {
			inDeletion(t, whileRead, func() { time.Sleep(slow) })
		}},
		{"its package", func(f *retireFixture) float64 { return float64(bytesOf(f.versionDir)) / 10 }, func(t *testing.T, f *retireFixture) {
			verify := verifyVersion
			verifyVersion = func(ctx context.Context, dir string, full bool) (*Chain, error) {
				time.Sleep(slow)
				return verify(ctx, dir, full)
			}
			t.Cleanup(func() { verifyVersion = verify })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.quick()
			f.r.limits.least, f.r.limits.speed = time.Second, c.speed(f)
			c.slows(t, f)
			if rep := f.passKeeping(t); rep.Originals != 1 {
				t.Errorf("the pass: %+v; it says %q", rep, deref(f.source(t, rtSource).Error))
			}
		})
	}
}

// A file that hangs, as a share does: a pipe in its place answers no reader until
// it is written. mend puts the file back and answers who reads it.
func aHangingFile(t *testing.T, path string) (mend func()) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o664); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	mend = func() {
		once.Do(func() {
			w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0) // none reads it: an error
			_ = os.Remove(path)
			librarytest.Write(t, path, b)
			if err == nil {
				_, _ = w.Write(b)
				_ = w.Close()
			}
		})
	}
	t.Cleanup(mend)
	return mend
}

// A disk that hangs before anything is claimed: the title is left present, and
// the job and a list go on.
func TestARecordThatHangsHoldsNobodyUp(t *testing.T) {
	const says = "disk: no answer within 2s"
	t.Run("the job", func(t *testing.T) {
		f := newRetireFixture(t)
		f.quick()
		mend := aHangingFile(t, filepath.Join(f.sourceDir, "source.json"))
		if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
			t.Errorf("the pass: %+v", rep)
		}
		f.kept(t)
		if got, want := f.step(t, rtFilm), "pending 0 error=- details="+says+"; asked again later"; got != want {
			t.Errorf("the retire step: %s\nwant %s", got, want)
		}
		mend()
		f.overWith(t, rtSource)
		f.kept(t)
		if rep := f.pass(t); rep.Originals != 1 {
			t.Errorf("the next pass: %+v", rep)
		}
	})
	t.Run("a list's check", func(t *testing.T) {
		f := newListFixture(t)
		f.l.r.limits.least, f.l.r.limits.end = 2*time.Second, 50*time.Millisecond
		mend := aHangingFile(t, filepath.Join(f.sourceDir, "source.json"))
		if _, items := f.dry(t, rtFilm); onlySaid(items) != "failed: "+says {
			t.Errorf("the dry run: %s", onlySaid(items))
		}
		mend()
		f.overWith(t, "check:"+rtFilm)
		if _, items := f.dry(t, rtFilm); len(items) != 1 || !wouldRetire(items[0]) {
			t.Errorf("the dry run after: %s", onlySaid(items))
		}
	})
	t.Run("a list's run", func(t *testing.T) {
		f := newListFixture(t)
		f.l.r.limits.least, f.l.r.limits.end = 2*time.Second, 50*time.Millisecond
		dry, _ := f.dry(t, rtFilm)
		release := f.hangsAt(t, whileRead)
		if _, items := f.retire(t, dry.ID); onlySaid(items) != "failed: "+says+"; asked again later" {
			t.Errorf("the run: %s", onlySaid(items))
		}
		if !exists(f.original) {
			t.Error("the original is gone")
		}
		release()
		f.overWith(t, rtSource)
	})
}

// The retry sweep waits a moment for a pass and no longer: one that takes its time
// goes on beside it, no other begins, and what it did is said once it is over.
func TestTheSweepWaitsForNoDisk(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.r.limits.sweep = 50 * time.Millisecond
	release := f.hangsAt(t, whileRead)
	f.r.every = 0
	for range 3 {
		begun := time.Now()
		if did, err := f.r.Sweep(ctx); err != nil || did != "" {
			t.Fatalf("the sweep while a disk hangs: %q, %v", did, err)
		}
		if took := time.Since(begun); took > 20*time.Second {
			t.Errorf("the sweep waited %s", took)
		}
	}
	release()
	f.r.every = time.Hour // no other pass
	did := ""
	for end := time.Now().Add(30 * time.Second); did == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		var err error
		if did, err = f.r.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if did != "1 originals deleted" {
		t.Errorf("the pass did %q", did)
	}
}

// A stop waits for no disk either, and notes nothing.
func TestAStopWaitsForNoDisk(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.end = 50 * time.Millisecond
	release := f.hangsAt(t, whileRead)
	asked, disk := make(chan struct{}), askDisk
	askDisk = func(ctx context.Context, original, record, dir string, pkg Doc) diskProblems {
		close(asked)
		return disk(ctx, original, record, dir, pkg)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	over := make(chan struct{})
	go func() {
		defer close(over)
		_, _ = f.r.Pass(ctx)
	}()
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the disk was not asked")
	}
	stop()
	select {
	case <-over:
	case <-time.After(30 * time.Second):
		t.Fatal("the pass goes on")
	}
	if s := f.source(t, rtSource); s.State != SourceRetiring || s.Error != nil {
		t.Errorf("the source: %s, %q", s.State, deref(s.Error))
	}
	release()
	f.overWith(t, rtSource)
	if !exists(f.original) {
		t.Error("the original is gone")
	}
}

// A deletion whose disk hangs while it keeps the catalog's files still lets them
// go again after a while, and the file stays.
func TestADeletionThatHangsLetsTheCatalogGo(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.r.limits.idle = 200 * time.Millisecond
	look, err := f.r.lookOf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wrote error
	_, err = f.r.takeAway(ctx, look, f.original, filepath.Join(f.versionDir, PackageFile), func(Holder) bool { return true }, nil,
		func() error {
			tx, err := f.st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
				t.Fatal(err)
			}
			_, wrote = tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET modifiedat = now()`)
			return errors.New("it did not go")
		})
	if err == nil || wrote != nil {
		t.Errorf("the deletion: %v; who writes the catalog meanwhile: %v", err, wrote)
	}
}

// An extra's original, a version's folder and the clean-ups hold nobody up.
func TestTheOtherDeletionsWaitForNoDisk(t *testing.T) {
	ctx := context.Background()
	t.Run("an extra's original", func(t *testing.T) {
		f := newRetireFixture(t)
		f.quick()
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted'`)
		f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
		const extra = "e3e3e3e3-0000-4000-8000-000000000003"
		src := anExtra(t, f, extra)
		answers := make(chan struct{})
		beforeExtraMove = func() { <-answers }
		t.Cleanup(func() { beforeExtraMove = nil })
		rep, err := f.r.Pass(ctx)
		if rep.Extras != 0 || err == nil || !strings.Contains(err.Error(), "disk: no answer within 2s") {
			t.Errorf("the pass: %+v, %v", rep, err)
		}
		close(answers)
		f.overWith(t, "extra:"+extra)
		if !exists(src) {
			t.Error("the extra's original is gone")
		}
		beforeExtraMove = nil
		if rep := f.pass(t); rep.Extras != 1 || exists(src) {
			t.Errorf("the next pass: %+v; the extra's original there %v", rep, exists(src))
		}
	})
	t.Run("a version's folder", func(t *testing.T) {
		f := newRetireFixture(t)
		f.newer(t, rtLaterVersion, rtLaterPackage, withFiveOne)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL`)
		key := hangingKey{f.r.pool, "version:" + rtVersion}
		hanging.Store(key, true)
		if rep := f.pass(t); rep.String() != "" || !exists(f.versionDir) {
			t.Errorf("the pass while its disk hangs: %+v", rep)
		}
		hanging.Delete(key)
		if rep := f.pass(t); rep.Versions != 1 || exists(f.versionDir) {
			t.Errorf("the next pass: %+v", rep)
		}
	})
	t.Run("the clean-ups", func(t *testing.T) {
		f := newRetireFixture(t)
		f.quick()
		f.r.limits.least = 100 * time.Millisecond
		answers, begun := make(chan struct{}), 0
		clean := func(context.Context) (int, error) {
			begun++
			<-answers
			return 1, nil
		}
		for range 2 {
			if n, err := f.r.cleaned(ctx, "the trash", clean); n != 0 || err != nil {
				t.Errorf("a clean-up whose disk hangs: %d, %v", n, err)
			}
		}
		close(answers)
		f.overWith(t, "the trash")
		if begun != 1 {
			t.Errorf("begun %d times beside itself", begun)
		}
		if n, err := f.r.cleaned(ctx, "the trash", clean); n != 1 || err != nil {
			t.Errorf("the disk there again: %d, %v", n, err)
		}
	})
}
