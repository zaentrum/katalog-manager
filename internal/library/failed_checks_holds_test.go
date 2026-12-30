package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

const (
	secondFilm    = "7c9d0e1f-2a3b-4c5d-9e0f-1a2b3c4d5e6f"
	secondSource  = "8d0e1f2a-3b4c-4d5e-8f0a-2b3c4d5e6f7a"
	secondVersion = "9e1f2a3b-4c5d-4e6f-9a1b-3c4d5e6f7a8b"
	secondPackage = "af2a3b4c-5d6e-4f7a-8b2c-4d5e6f7a8b9c"
)

// noAnswer has the question whether a check of a title failed get no answer,
// until back is called.
func (f *retireFixture) noAnswer(t *testing.T) (back func()) {
	t.Helper()
	f.execSQL(t, `ALTER TABLE com_nalet_katalog_itemversions RENAME COLUMN failure TO failure_away`)
	if _, err := KeptForCheck(context.Background(), f.st.Pool(), rtFilm); err == nil {
		t.Fatal("the question is answered")
	}
	return func() {
		t.Helper()
		f.execSQL(t, `ALTER TABLE com_nalet_katalog_itemversions RENAME COLUMN failure_away TO failure`)
	}
}

// A version of which a check misses a file that is there all the same, a folder
// in the file's place or one reached by a link, waits by itself, with no failure
// and no fact: the pass goes on with the next title (change K.C12).
func TestK_C12_AVersionNothingIsToldOfHoldsUpNoOther(t *testing.T) {
	for what, do := range map[string]func(t *testing.T, dir string) error{
		"a folder in the file's place": func(t *testing.T, dir string) error {
			if err := os.Remove(filepath.Join(dir, aSegment)); err != nil {
				return err
			}
			return os.Mkdir(filepath.Join(dir, aSegment), 0o755)
		},
		"a folder that is a link": func(t *testing.T, dir string) error {
			to := filepath.Join(t.TempDir(), "v0")
			if err := os.Rename(filepath.Join(dir, "hls/v0"), to); err != nil {
				return err
			}
			return os.Symlink(to, filepath.Join(dir, "hls/v0"))
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newRetireFixture(t)
			f.addMovie(t, secondFilm, secondSource, secondVersion, secondPackage, "Second Film")
			// the one that can't be told is asked first
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET completedat = now() - interval '2 hours' WHERE id = $1`, secondVersion)
			if err := do(t, f.versionDir); err != nil {
				t.Fatal(err)
			}
			factstest.On(t, f.st)
			now := verifyClock
			v := verifierOf(f, &now)
			if rep := verifyPass(t, v); rep.Verified != 1 || rep.Left != 1 {
				t.Fatalf("the pass: %+v", rep)
			}
			tells(t, f.st, what, "version.verified whole item="+secondFilm+" version="+secondVersion)
			k := checkOf(t, f, rtVersion)
			if k.failed != nil || k.verified != "-" || k.tries != 1 || k.retry == nil || !k.retry.Equal(now.Add(VerifyNewBackoff)) {
				t.Errorf("kept %+v", k)
			}
			now = now.Add(time.Minute)
			if rep := verifyPass(t, v); rep != (VerifyReport{}) {
				t.Errorf("a minute later: %+v", rep)
			}
		})
	}
}

// Each package folder of a day of the legacy folder is asked for right before it
// goes: a check that failed while the one before it went keeps its title's.
func TestK_C12_ADayOfTheLegacyFolderIsAskedFolderByFolder(t *testing.T) {
	f := newRetireFixture(t)
	f.addMovie(t, secondFilm, secondSource, secondVersion, secondPackage, "Second Film")
	f.set(t, SettingOriginals, OriginalsKeep)
	day := f.p.LegacyDay(time.Now())
	at := map[string]string{} // the package folder, by the version that stands for it
	for item, version := range map[string]string{rtFilm: rtVersion, secondFilm: secondVersion} {
		at[version] = filepath.Join(day, "packages", "movies", item[:2], item)
		librarytest.Write(t, filepath.Join(at[version], "manifest.json"), []byte("{}\n"))
	}
	f.r.now = func() time.Time { return time.Now().Add(60 * 24 * time.Hour) }
	var asked []string
	atMove = func(step, path string) {
		if step != stepPurging {
			return
		}
		asked = append(asked, path)
		if len(asked) != 2 {
			return
		}
		if exists(asked[0]) {
			t.Errorf("%s is there still as the next is asked for", asked[0])
		}
		for version, folder := range at {
			if folder == path {
				failNow(t, f, version)
			}
		}
	}
	t.Cleanup(func() { atMove = nil })
	f.pass(t)
	if len(asked) != 2 || exists(asked[0]) || !exists(filepath.Join(asked[1], "manifest.json")) {
		t.Fatalf("asked %q; there: %v", asked, files(t, day))
	}
	atMove = nil
	foundWhole(t, f, rtVersion)
	foundWhole(t, f, secondVersion)
	if f.pass(t); exists(day) {
		t.Error("found whole, the day stays")
	}
}

// Where the question whether a check of the title failed gets no answer,
// nothing of it goes: neither with a trash grace of 0, nor from the trash, nor
// from the legacy folder.
func TestK_C12_WithoutAnAnswerNothingGoesForGood(t *testing.T) {
	later := func() time.Time { return time.Now().Add(60 * 24 * time.Hour) }
	t.Run("a grace of 0", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingTrashGrace, "0")
		var back func()
		came := atPurge(t, stepNoted, func() { back = f.noAnswer(t) })
		_, _ = f.r.Pass(context.Background())
		if !came() || filesNamed(t, f.p.TrashTop(), filepath.Base(f.original)) == "" {
			t.Fatalf("asked: %v; the trash holds %v", came(), f.trashed(t))
		}
		back()
		f.r.now = later
		if f.pass(t); len(f.trashed(t)) != 0 {
			t.Errorf("once answered the trash holds %v", f.trashed(t))
		}
	})
	t.Run("the trash", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingTrashGrace, "1h")
		if rep := f.pass(t); rep.Originals != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		f.r.now = later
		lay := len(f.trashed(t))
		var back func()
		came := atPurge(t, stepPurging, func() { back = f.noAnswer(t) })
		if _, err := f.r.Pass(context.Background()); !came() || err == nil || len(f.trashed(t)) != lay {
			t.Fatalf("asked: %v, %v; the trash held %d files, holds %v", came(), err, lay, f.trashed(t))
		}
		back()
		if f.pass(t); len(f.trashed(t)) != 0 {
			t.Errorf("once answered the trash holds %v", f.trashed(t))
		}
	})
	t.Run("the legacy folder", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		day := f.p.LegacyDay(time.Now())
		folder := filepath.Join(day, "packages", "movies", rtFilm[:2], rtFilm)
		librarytest.Write(t, filepath.Join(folder, "manifest.json"), []byte("{}\n"))
		f.r.now = later
		var back func()
		came := atPurge(t, stepPurging, func() { back = f.noAnswer(t) })
		if _, err := f.r.Pass(context.Background()); !came() || err == nil || !exists(filepath.Join(folder, "manifest.json")) {
			t.Fatalf("asked: %v, %v; the package is there: %v", came(), err, exists(folder))
		}
		back()
		if f.pass(t); exists(day) {
			t.Error("once answered the day stays")
		}
	})
}

// A check of the title's new version that failed once the retirement of its
// superseded original had read it calls that off.
func TestK_C12_AFailedVersionCallsTheRetirementOfASupersededOriginalOff(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	was := recording
	t.Cleanup(func() { recording = was })
	came := false
	recording = func() { came = true; failNow(t, f, rtNewVersion) }
	if rep := f.passKeeping(t); !came || rep.Superseded != 0 {
		t.Fatalf("asked: %v; the pass: %+v", came, rep)
	}
	f.superseded(t, "its new version failed")
}
