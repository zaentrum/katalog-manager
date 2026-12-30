package library

import (
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// A title whose version failed its check keeps its original on the two other
// ways to a deletion (change K.C12): a list of originals to retire does not take
// it, though it was verified before, and an original another file took the place
// of stays where the check of the title's new version failed and it is damaged.
func TestK_C12_AListAndASupersededOriginalWaitForAFailedVersion(t *testing.T) {
	t.Run("a list", func(t *testing.T) {
		f := newRetireFixture(t)
		l := listFixtureOf(t, f)
		librarytest.Write(t, filepath.Join(f.versionDir, aSegment), []byte("another"))
		failNow(t, f, rtVersion)
		run, items := l.dry(t, rtFilm)
		if run.WouldRetire != 0 || len(items) != 1 {
			t.Errorf("a list: %+v %+v", run, items)
		}
		f.kept(t)
	})
	t.Run("a superseded original", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		f.set(t, SettingVerify, VerifyChain)
		librarytest.Write(t, filepath.Join(VersionDir(f.itemDir, rtNewVersion), aSegment), []byte("another"))
		failNow(t, f, rtNewVersion)
		if rep := f.passKeeping(t); rep.Superseded != 0 || !exists(f.original) {
			t.Errorf("the pass: %+v, the original there %t", rep, exists(f.original))
		}
		if k := checkOf(t, f, rtNewVersion); k.failed == nil {
			t.Errorf("the new version: %+v", k)
		}
	})
}
