package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// keptCheck is what the catalog keeps of the checks of a version.
type keptCheck struct {
	verified, level, sentence, file, how string
	failed, retry, whole                 *time.Time
	tries                                int
}

func checkOf(t *testing.T, f *retireFixture, id string) keptCheck {
	t.Helper()
	k := keptCheck{verified: verifiedOf(t, f, id)}
	var sentence, file, how, level *string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT verifiedlevel, failure, failedfile, failedhow, failedat,
			retryat, wholeat, checktries FROM com_nalet_katalog_itemversions WHERE id = $1`, id).
		Scan(&level, &sentence, &file, &how, &k.failed, &k.retry, &k.whole, &k.tries); err != nil {
		t.Fatal(err)
	}
	k.level, k.sentence, k.file, k.how = deref(level), deref(sentence), deref(file), deref(how)
	return k
}

// failNow keeps a failed check of the fixture's version id, as a check that
// ends now would.
func failNow(t *testing.T, f *retireFixture, id string) {
	t.Helper()
	var dir string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT dir FROM com_nalet_katalog_itemversions WHERE id = $1`, id).
		Scan(&dir); err != nil {
		t.Fatal(err)
	}
	if _, kept := KeepFailure(context.Background(), f.st.Pool(), id, dir, "", time.Now(), &Failure{
		Sentence: "its chain does not hold: a segment is another", File: "hls/v0/seg0.m4s", How: HowHash, Broken: true}); !kept {
		t.Fatal("the failure was not kept")
	}
}

// foundWhole notes the version id as a check of every file begun now would.
func foundWhole(t *testing.T, f *retireFixture, id string) {
	t.Helper()
	time.Sleep(2 * time.Millisecond)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full' WHERE id = $1`,
		id, time.Now())
	if k := checkOf(t, f, id); k.failed != nil {
		t.Fatalf("the check found it whole, and the failure stays: %+v", k)
	}
}

// atPurge does do at the first thing that is listed to go for good.
func atPurge(t *testing.T, step string, do func()) (came func() bool) {
	t.Helper()
	did := false
	atMove = func(s, _ string) {
		if s == step && !did {
			did = true
			do()
		}
	}
	t.Cleanup(func() { atMove = nil })
	return func() bool { return did }
}

const aSegment = "hls/v0/seg0.m4s"

// A check that found a version's files broken is kept beside it: what did not
// hold, when it is read again, how often it failed. The version counts as not
// verified, the fact is told once for each check, and a check that finds it
// whole clears it all.
func TestK_C12_AFailedCheckIsKeptBesideTheVersion(t *testing.T) {
	listed := librarytest.DefaultFiles[aSegment]
	for _, c := range []struct {
		name      string
		damage    func(t *testing.T, dir string)
		mend      func(t *testing.T, dir string)
		file, how string
		says      string
	}{
		{"a byte changed", func(t *testing.T, dir string) {
			librarytest.Write(t, filepath.Join(dir, aSegment), []byte("X"+listed[1:]))
		}, nil, aSegment, HowHash, "its hash is sha256:"},
		{"a file cut", func(t *testing.T, dir string) {
			librarytest.Write(t, filepath.Join(dir, aSegment), []byte(listed[:len(listed)-3]))
		}, nil, aSegment, HowHash, "its hash is sha256:"},
		{"a file gone", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, aSegment)); err != nil {
				t.Fatal(err)
			}
		}, nil, aSegment, HowMissing, "it is not there"},
		{"a file too many", func(t *testing.T, dir string) {
			librarytest.Write(t, filepath.Join(dir, "hls/v0/seg9.m4s"), []byte("one more"))
		}, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "hls/v0/seg9.m4s")); err != nil {
				t.Fatal(err)
			}
		}, "hls/v0/seg9.m4s", HowUnlisted, "it is not listed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			factstest.On(t, f.st)
			c.damage(t, f.versionDir)
			now := verifyClock
			v := verifierOf(f, &now)
			if rep := verifyPass(t, v); rep.Left != 1 || rep.Verified != 0 {
				t.Fatalf("the pass: %+v", rep)
			}
			k := checkOf(t, f, rtVersion)
			if k.verified != "-" || k.failed == nil || !k.failed.Equal(verifyClock) || k.file != c.file || k.how != c.how ||
				k.tries != 1 || k.retry == nil || !k.retry.Equal(verifyClock.Add(VerifyNewBackoff)) || k.whole != nil {
				t.Fatalf("kept %+v", k)
			}
			if !strings.HasPrefix(k.sentence, "its chain does not hold: "+filepath.Join(f.versionDir, c.file)+": ") ||
				!strings.Contains(k.sentence, c.says) {
				t.Errorf("the sentence %q", k.sentence)
			}
			tells(t, f.st, "the check that found it", "version.verified broken item=film version=v1")

			now = verifyClock.Add(VerifyNewBackoff + time.Minute)
			if rep := verifyPass(t, v); rep.Left != 1 {
				t.Fatalf("the check after the wait: %+v", rep)
			}
			if k := checkOf(t, f, rtVersion); k.tries != 2 || !k.retry.Equal(now.Add(2*VerifyNewBackoff)) {
				t.Errorf("after the second check: %+v", k)
			}
			tells(t, f.st, "the second check", "version.verified broken item=film version=v1")

			if c.mend != nil {
				c.mend(t, f.versionDir)
			} else {
				librarytest.Write(t, filepath.Join(f.versionDir, aSegment), []byte(listed))
			}
			now = now.Add(2*VerifyNewBackoff + time.Minute)
			if rep := verifyPass(t, v); rep.Verified != 1 {
				t.Fatalf("the check once mended: %+v", rep)
			}
			k = checkOf(t, f, rtVersion)
			if k.verified != now.Format(time.RFC3339)+" full" || k.failed != nil || k.sentence != "" || k.file != "" ||
				k.retry != nil || k.tries != 0 || k.whole == nil || !k.whole.Equal(now) {
				t.Errorf("once found whole: %+v", k)
			}
			tells(t, f.st, "found whole again", "version.verified whole item=film version=v1")
		})
	}
}

// The wait after a failed check is in the catalog: a service started again
// reads no version before it is over.
func TestK_C12_TheWaitAfterAFailedCheckSurvivesARestart(t *testing.T) {
	f := newRetireFixture(t)
	librarytest.Write(t, filepath.Join(f.versionDir, aSegment), []byte("another"))
	now := verifyClock
	verifyPass(t, verifierOf(f, &now))
	reads := 0
	restarted := func() VerifyReport {
		v := verifierOf(f, &now)
		v.read = func(ctx context.Context, dir string, full bool) (*Chain, error) {
			reads++
			return VerifyVersionContext(ctx, dir, full)
		}
		return verifyPass(t, v)
	}
	now = verifyClock.Add(VerifyNewBackoff - time.Minute)
	if restarted(); reads != 0 {
		t.Fatalf("read %d times before its wait is over", reads)
	}
	now = verifyClock.Add(VerifyNewBackoff)
	if restarted(); reads != 1 {
		t.Fatalf("read %d times once its wait is over", reads)
	}
}

// A storage that is away, before a check, in the middle of one or back right
// after it failed, leaves nothing: no failure kept, nothing told, and no second
// title read until it is back. Back right after it, the title waits by itself.
func TestK_C12_AStorageThatIsAwayKeepsNothingOfACheck(t *testing.T) {
	for _, when := range []string{"before the check", "in the middle of it", "back right after it"} {
		t.Run(when, func(t *testing.T) {
			f := newRetireFixture(t)
			f.addMovie(t, "7c9d0e1f-2a3b-4c5d-9e0f-1a2b3c4d5e6f", "8d0e1f2a-3b4c-4d5e-8f0a-2b3c4d5e6f7a",
				"9e1f2a3b-4c5d-4e6f-9a1b-3c4d5e6f7a8b", "af2a3b4c-5d6e-4f7a-8b2c-4d5e6f7a8b9c", "Second Film")
			factstest.On(t, f.st)
			away := f.p.Root + "-away"
			take := func() {
				if err := os.Rename(f.p.Root, away); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.p.Root, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			back := func() {
				if err := os.RemoveAll(f.p.Root); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(away, f.p.Root); err != nil {
					t.Fatal(err)
				}
			}
			now := verifyClock
			v := verifierOf(f, &now)
			reads := 0
			v.read = func(ctx context.Context, dir string, full bool) (*Chain, error) {
				reads++
				switch when {
				case "in the middle of it":
					// gone once a file of the version is being hashed
					var once sync.Once
					onHash(t, func(context.Context, string) error {
						once.Do(take)
						return nil
					})
				case "back right after it":
					take()
					defer back()
				}
				return VerifyVersionContext(ctx, dir, full)
			}
			if when == "before the check" {
				take()
			}
			rep := verifyPass(t, v)
			wantReads, tries := 1, 0
			if when == "back right after it" {
				wantReads, tries = 2, 1 // it is there: the next title is tried
			}
			if reads != wantReads || rep.Verified != 0 {
				t.Fatalf("the pass: %+v, %d reads", rep, reads)
			}
			tells(t, f.st, when)
			for _, id := range []string{rtVersion, "9e1f2a3b-4c5d-4e6f-9a1b-3c4d5e6f7a8b"} {
				if k := checkOf(t, f, id); k.failed != nil || k.verified != "-" || k.tries != tries {
					t.Errorf("%s: kept %+v", id, k)
				}
			}
			if when != "back right after it" {
				back()
			}
			v.read = VerifyVersionContext
			now = now.Add(VerifyNewBackoff + time.Minute)
			if rep := verifyPass(t, v); rep.Verified != 2 {
				t.Errorf("once it is back: %+v", rep)
			}
		})
	}
}

// A version with a failed check is verified by nothing but a check of every
// file begun after the failing one ended, whoever writes it: not a check of the
// records alone, not one begun before, and not a server of an earlier release.
func TestK_C12_AFailedVersionIsVerifiedByAFullCheckBegunAfter(t *testing.T) {
	f := newRetireFixture(t)
	failNow(t, f, rtVersion)
	failed := *checkOf(t, f, rtVersion).failed
	for _, c := range []struct {
		name string
		sql  string
		args []any
	}{
		{"the records alone", `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'chain' WHERE id = $1`,
			[]any{rtVersion, failed.Add(time.Hour)}},
		{"a check begun before", `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full' WHERE id = $1`,
			[]any{rtVersion, failed.Add(-time.Second)}},
		{"a check begun as it ended", `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full' WHERE id = $1`,
			[]any{rtVersion, failed}},
		{"a server of the release before, by the records", `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2::timestamptz,
				verifiedlevel = $3::text, modifiedat = now()
			WHERE id = $1 AND NOT ($3::text = 'chain' AND verifiedlevel = 'full'
				AND verifiedat >= $2::timestamptz - make_interval(secs => $4::float8))`,
			[]any{rtVersion, failed.Add(time.Hour), "chain", float64(3600)}},
	} {
		f.execSQL(t, c.sql, c.args...)
		if k := checkOf(t, f, rtVersion); k.verified != "-" || k.level != "" || k.failed == nil {
			t.Errorf("%s: %+v", c.name, k)
		}
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full' WHERE id = $1`,
		rtVersion, failed.Add(time.Second))
	if k := checkOf(t, f, rtVersion); k.failed != nil || k.level != "full" || k.whole == nil {
		t.Errorf("a full check begun after: %+v", k)
	}
	// a row written whole, as a title taken over is, was found whole then
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, verifiedat,
			verifiedlevel) VALUES ($1, $2, '{}', 'superseded', 'p', $3, 'full')`, rtNewVersion, rtFilm, failed)
	if k := checkOf(t, f, rtNewVersion); k.whole == nil || !k.whole.Equal(failed) {
		t.Errorf("a row written verified: %+v", k)
	}
	// a version replaced keeps no failure
	failNow(t, f, rtVersion)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded' WHERE id = $1`, rtVersion)
	if k := checkOf(t, f, rtVersion); k.failed != nil || k.tries != 0 {
		t.Errorf("replaced: %+v", k)
	}
}

// A folder outside the library and another package's package.json are failures
// no fact is told of; checksums that are pending are a wait and no failure.
func TestK_C12_WhatFailsWithoutAFactAndWhatOnlyWaits(t *testing.T) {
	for _, c := range []struct {
		name   string
		setup  func(t *testing.T, f *retireFixture)
		says   string
		failed bool
	}{
		{"a folder outside the library", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET dir = $1`, t.TempDir())
		}, "lies outside the library", true},
		{"another package's package.json", func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET packageid = 'another'`)
		}, "and the catalog holds package another", true},
		{"checksums pending", func(t *testing.T, f *retireFixture) {
			if err := os.RemoveAll(f.versionDir); err != nil {
				t.Fatal(err)
			}
			librarytest.WriteVersion(t, f.versionDir, librarytest.Version{VersionID: rtVersion, PackageID: rtPackage,
				SourceIDs: []string{rtSource}, CreatedAt: "2026-10-06T10:00:00Z", Package: packageRecord(f.pkg), Pending: true})
		}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			factstest.On(t, f.st)
			c.setup(t, f)
			now := verifyClock
			if rep := verifyPass(t, verifierOf(f, &now)); rep.Left != 1 {
				t.Fatalf("the pass: %+v", rep)
			}
			k := checkOf(t, f, rtVersion)
			if (k.failed != nil) != c.failed || !strings.Contains(k.sentence, c.says) || k.tries != 1 ||
				k.retry == nil || !k.retry.Equal(now.Add(VerifyNewBackoff)) {
				t.Errorf("kept %+v", k)
			}
			tells(t, f.st, c.name)
		})
	}
}

// A retirement reads a version whose last check failed whole, whatever
// library.verify says: found whole, the failure is cleared and the original
// goes; else it is kept, and the failure with it.
func TestK_C12_ARetirementReadsAFailedVersionWhole(t *testing.T) {
	for _, mended := range []bool{true, false} {
		t.Run(map[bool]string{true: "mended", false: "damaged still"}[mended], func(t *testing.T) {
			f := newRetireFixture(t)
			f.set(t, SettingVerify, VerifyChain)
			f.set(t, SettingVerifyNew, "false")
			if !mended {
				librarytest.Write(t, filepath.Join(f.versionDir, aSegment), []byte("another"))
			}
			failNow(t, f, rtVersion)
			read := 0
			onHash(t, func(_ context.Context, path string) error {
				if strings.HasSuffix(path, "seg0.m4s") {
					read++
				}
				return nil
			})
			rep, err := f.r.Pass(context.Background())
			if read == 0 {
				t.Error("the version is read for its records alone")
			}
			if mended {
				if err != nil || rep.Originals != 1 {
					t.Fatalf("the pass: %+v, %v", rep, err)
				}
				if k := checkOf(t, f, rtVersion); k.failed != nil || k.level != VerifyFull {
					t.Errorf("after it: %+v", k)
				}
				return
			}
			if rep.Originals != 0 {
				t.Fatalf("the pass: %+v, %v", rep, err)
			}
			f.kept(t)
			if k := checkOf(t, f, rtVersion); k.failed == nil || k.tries != 2 {
				t.Errorf("after it: %+v", k)
			}
			if s := f.source(t, rtSource); !strings.Contains(deref(s.Error), "does not verify") {
				t.Errorf("the original says %q", deref(s.Error))
			}
		})
	}
}

// A check that failed once the retirement had read its version calls it off:
// the next one reads it whole again.
func TestK_C12_AFailureKeptAfterTheReadingCallsTheRetirementOff(t *testing.T) {
	f := newRetireFixture(t)
	was := recording
	t.Cleanup(func() { recording = was })
	recording = func() { failNow(t, f, rtVersion) }
	if rep := f.pass(t); rep.Originals != 0 {
		t.Fatalf("the pass: %+v", rep)
	}
	f.kept(t)
	if evs := f.originalDeletedEvents(t); len(evs) != 0 {
		t.Errorf("its event stays: %v", evs)
	}
	recording = was
	f.execSQL(t, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE step = $1`, processing.StepRetire)
	if rep := f.pass(t); rep.Originals != 1 {
		t.Fatalf("the pass after it: %+v", rep)
	}
}

// A retirement gone on with from its event reads the version whose check
// failed meanwhile: whole, the original goes; not, it is kept and its event
// taken back.
func TestK_C12_ARetirementGoneOnWithReadsAFailedVersion(t *testing.T) {
	for _, mended := range []bool{true, false} {
		t.Run(map[bool]string{true: "whole", false: "damaged"}[mended], func(t *testing.T) {
			f := newRetireFixture(t)
			ctx, stop := context.WithCancel(context.Background())
			came := atStep(t, stepMoving, f.original, stop)
			_, _ = f.r.Pass(ctx)
			if s := f.source(t, rtSource); !came() || s.State != SourceRetiring {
				t.Fatalf("the retirement did not stop once recorded: %s", s.State)
			}
			atMove = nil
			if !mended {
				librarytest.Write(t, filepath.Join(f.versionDir, aSegment), []byte("another"))
			}
			failNow(t, f, rtVersion)
			rep, err := f.r.Pass(context.Background())
			if mended {
				if err != nil || rep.Originals != 1 {
					t.Fatalf("the pass: %+v, %v", rep, err)
				}
				return
			}
			f.kept(t)
			if evs := f.originalDeletedEvents(t); rep.Originals != 0 || len(evs) != 0 {
				t.Errorf("the pass: %+v, events %v", rep, evs)
			}
		})
	}
}

// Nothing of a title goes for good while a check of its version failed, a
// failure kept after what goes was listed neither: an original in the trash,
// the folder a move left, a superseded version, the package before the
// library, and that package's day of the legacy folder.
func TestK_C12_NothingGoesForGoodWhileACheckFailed(t *testing.T) {
	later := func() time.Time { return time.Now().Add(96 * time.Hour) }
	t.Run("an original in the trash", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingTrashGrace, "1h")
		if rep := f.pass(t); rep.Originals != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		at := filesNamed(t, f.p.TrashTop(), filepath.Base(f.original))
		f.r.now = later
		came := atPurge(t, stepPurging, func() { failNow(t, f, rtVersion) })
		f.pass(t)
		if !came() || !exists(at) {
			t.Fatalf("asked: %v; the original in the trash is there: %v", came(), exists(at))
		}
		foundWhole(t, f, rtVersion)
		if f.pass(t); exists(at) {
			t.Error("found whole, it stays")
		}
	})
	t.Run("an original with no grace", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingTrashGrace, "0")
		came := atPurge(t, stepNoted, func() { failNow(t, f, rtVersion) })
		if rep := f.pass(t); rep.Originals != 1 {
			t.Fatalf("the pass: %+v", rep)
		}
		if !came() || filesNamed(t, f.p.TrashTop(), filepath.Base(f.original)) == "" {
			t.Fatal("the original does not lie in the trash")
		}
	})
	t.Run("the folder a move left", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		old := time.Now().Add(-96 * time.Hour)
		dir := f.p.MovedDir(old, rtFilm, NewID())
		librarytest.Write(t, filepath.Join(dir, "file"), []byte("the only whole copy"))
		// a folder a move left goes once its title stands elsewhere, its record there
		librarytest.Write(t, filepath.Join(f.itemDir, ItemFile), []byte("{}\n"))
		came := atPurge(t, stepPurging, func() { failNow(t, f, rtVersion) })
		if f.pass(t); !came() || !exists(dir) {
			t.Fatalf("asked: %v; the folder is there: %v", came(), exists(dir))
		}
		foundWhole(t, f, rtVersion)
		if f.pass(t); exists(dir) {
			t.Error("found whole, it stays")
		}
	})
	t.Run("a superseded version", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		const old = "bf3a4b5c-6d7e-4f8a-9b0c-5d6e7f8a9b0c"
		dir := VersionDir(f.itemDir, old)
		librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: old, PackageID: NewID(), SourceIDs: []string{rtSource},
			CreatedAt: "2026-10-01T10:00:00Z"})
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir,
				completedat, supersededby, supersededat)
			VALUES ($1, $2, '{}', 'superseded', 'p-old', $3, now() - interval '30 days', $4, now() - interval '20 days')`,
			old, rtFilm, dir, rtVersion)
		came := atStep(t, stepRemoving, dir, func() { failNow(t, f, rtVersion) })
		if rep := f.pass(t); !came() || rep.Versions != 0 || !exists(dir) {
			t.Fatalf("the pass: %+v; asked: %v; the old version is there: %v", rep, came(), exists(dir))
		}
		foundWhole(t, f, rtVersion)
		if rep := f.pass(t); rep.Versions != 1 || exists(dir) {
			t.Errorf("found whole: %+v; there: %v", rep, exists(dir))
		}
	})
	t.Run("the package before the library", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET completedat = now() - interval '30 days'`)
		legacy := LegacyPackageDir(f.cfg.PackagesRoot, "movie", rtFilm)
		librarytest.Write(t, filepath.Join(legacy, "manifest.json"), []byte("{}\n"))
		came := atStep(t, stepLegacy, legacy, func() { failNow(t, f, rtVersion) })
		if rep := f.pass(t); !came() || rep.Legacy != 0 || !exists(legacy) {
			t.Fatalf("the pass: %+v; asked: %v; the folder is there: %v", rep, came(), exists(legacy))
		}
		foundWhole(t, f, rtVersion)
		if rep := f.pass(t); rep.Legacy != 1 || exists(legacy) {
			t.Fatalf("found whole, it is not looked at again: %+v", rep)
		}
		day := f.p.LegacyDay(time.Now())
		moved := filepath.Join(day, "packages", "movies", rtFilm[:2], rtFilm, "manifest.json")
		other := filepath.Join(day, "refused", "x", "file")
		librarytest.Write(t, other, []byte("x"))
		f.r.now = func() time.Time { return time.Now().Add(60 * 24 * time.Hour) }
		came = atPurge(t, stepPurging, func() { failNow(t, f, rtVersion) })
		if f.pass(t); !came() || !exists(moved) || exists(other) {
			t.Fatalf("asked: %v; the package is there: %v, another thing of the day: %v", came(), exists(moved), exists(other))
		}
		foundWhole(t, f, rtVersion)
		if f.pass(t); exists(day) {
			t.Error("found whole, the day stays")
		}
	})
}

// filesNamed is the path of the one file named name under dir, "" for none.
func filesNamed(t *testing.T, dir, name string) string {
	t.Helper()
	for _, path := range files(t, dir) {
		if filepath.Base(path) == name {
			return filepath.Join(dir, path)
		}
	}
	return ""
}
