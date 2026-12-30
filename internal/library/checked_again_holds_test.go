package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An original that can't be told while the storage is there, its version's folder
// taken away by hand and versions/ left empty, waits by itself: the other titles'
// files are read again all the same. With the storage away nothing is kept of it.
func TestL_C33_AnOriginalNothingIsToldOfHoldsUpNoOther(t *testing.T) {
	f := newRetireFixture(t)
	f.set(t, SettingVerifyAgain, "1")
	f.addMovie(t, secondFilm, secondSource, secondVersion, secondPackage, "Second Film")
	dir := VersionDir(f.p.MovieDir(secondFilm), secondVersion)
	// it is the longest unchecked
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, recordedat = now() - interval '300 days' WHERE id = $1`,
		secondSource, filepath.Join(dir, "original.mkv"))
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'taken' WHERE id = $1`, secondVersion)
	now := time.Now()
	f.set(t, SettingVerifyAgain, "0")
	v := rereader(f, &now)
	verifyPass(t, v)
	f.set(t, SettingVerifyAgain, "1")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 0, 2)

	away := f.p.Root + "-away"
	for _, step := range []func() error{
		func() error { return os.Rename(f.p.Root, away) },
		func() error { return os.Mkdir(f.p.Root, 0o755) }, // the empty mount point
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if rep := verifyPass(t, v); rep != (VerifyReport{}) {
		t.Fatalf("while the storage is away: %+v", rep)
	}
	if err := os.Remove(f.p.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, f.p.Root); err != nil {
		t.Fatal(err)
	}
	if k := originalOf(t, f, secondSource); k.tries != 0 || k.failed != nil || k.retry != nil {
		t.Fatalf("while the storage was away it kept %+v", k)
	}

	if rep := verifyPass(t, v); rep.Left != 1 || rep.Originals != 1 || rep.Verified != 1 {
		t.Fatalf("the pass: %+v", rep)
	}
	k := originalOf(t, f, secondSource)
	if k.failed != nil || k.whole != nil || k.tries != 1 || k.retry == nil || !k.retry.Equal(now.Add(VerifyNewBackoff).Truncate(time.Microsecond)) {
		t.Errorf("kept %+v", k)
	}
	now = now.Add(time.Minute)
	if rep := verifyPass(t, v); rep != (VerifyReport{}) {
		t.Errorf("a minute later: %+v", rep)
	}
}

// library.verify.again set to 0 ends a reading at the next look, though
// library.verify.new is on: that one has a failed version read again, and no
// other.
func TestL_C33_SetToZeroTheReadingEnds(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "of an old check", true: "of a failed version"}[failed], func(t *testing.T) {
			f := newRetireFixture(t)
			f.set(t, SettingVerifyNew, "on")
			f.set(t, SettingVerifyAgain, "1")
			now := time.Now()
			v := rereader(f, &now)
			verifyPass(t, v)
			if failed {
				failNow(t, f, rtVersion)
				f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET retryat = now() WHERE id = $1`, rtVersion)
			}
			now = now.AddDate(0, 0, 2)
			// the version alone is due
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET wholeat = $1`, now)
			off := false
			read := countedReads(t, 4, func(string, int) {
				if !off {
					off = true
					f.execSQL(t, `UPDATE com_nalet_katalog_settings SET valuetext = '0' WHERE key = $1`, SettingVerifyAgain)
					time.Sleep(2 * v.look) // it looks before the next part
				}
			})
			rep := verifyPass(t, v)
			if !off {
				t.Fatal("nothing was read")
			}
			if failed {
				if k := checkOf(t, f, rtVersion); rep.Verified != 1 || k.failed != nil {
					t.Errorf("the failed version: %+v, %+v", rep, k)
				}
			} else if rep != (VerifyReport{}) || read.parts() != 1 {
				t.Errorf("%+v, %d parts read", rep, read.parts())
			}
		})
	}
}

// Whatever its state, an original that lies there still and whose check failed
// keeps what is its title's: one another took the place of, and one being
// retired, too.
func TestL_C33_AFailedOriginalOfEachStateHoldsItsTitle(t *testing.T) {
	f := newRetireFixture(t)
	for state, holds := range map[string]bool{SourcePresent: true, SourceSuperseded: true, SourceRetiring: true,
		SourceDeleted: false, SourceRemoved: false} {
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = $2 WHERE id = $1`, rtSource, state)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET failedat = now(), failure = 'x' WHERE id = $1`, rtSource)
		why, err := KeptForCheck(context.Background(), f.st.Pool(), rtFilm)
		if err != nil || (why != "") != holds {
			t.Errorf("%s: %q, %v", state, why, err)
		}
	}
}

// A check of an original that failed once its retirement had read it calls that
// off, of one another took the place of too.
func TestL_C33_AFailedOriginalCallsItsRetirementOff(t *testing.T) {
	for _, superseded := range []bool{false, true} {
		t.Run(map[bool]string{false: "the title's", true: "a superseded one"}[superseded], func(t *testing.T) {
			f := newRetireFixture(t)
			if superseded {
				f.supersede(t, true, withFiveOne)
			}
			was := recording
			t.Cleanup(func() { recording = was })
			came := false
			recording = func() {
				came = true
				if _, kept := keepSourceFailure(context.Background(), f.st.Pool(), f.source(t, rtSource), time.Now(),
					&Failure{Sentence: "x", How: HowHash, Broken: true}); !kept {
					t.Fatal("not kept")
				}
			}
			rep := f.passKeeping(t)
			if !came || rep.Originals != 0 || rep.Superseded != 0 {
				t.Fatalf("asked: %v; the pass: %+v", came, rep)
			}
			if superseded {
				f.superseded(t, "its check failed")
			} else {
				f.kept(t)
			}
			if k := originalOf(t, f, rtSource); k.failed == nil {
				t.Errorf("%+v", k)
			}
		})
	}
}
