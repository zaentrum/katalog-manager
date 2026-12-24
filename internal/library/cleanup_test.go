package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the clean-up keeps holds up nothing else, and what it can't tell an admin sees.

// aSuperseded is a superseded version of the fixture's film whose grace is over, the
// nth by its age, the oldest first: its id and its folder.
func (f *retireFixture) aSuperseded(t *testing.T, n int) (id, dir string) {
	t.Helper()
	id = fmt.Sprintf("d%07x-0000-4000-8000-000000000001", n)
	dir = VersionDir(f.itemDir, id)
	pkg := strings.Replace(id, "d", "e", 1)
	librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: id, PackageID: pkg, SourceIDs: []string{rtSource},
		CreatedAt: "2026-10-06T10:00:00Z", Package: packageRecord(f.pkg)})
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat, supersededat)
		VALUES ($1, $2, ARRAY[]::varchar[], 'superseded', $3, $4, now() - interval '9 days', now() - make_interval(hours => $5))`,
		id, rtFilm, pkg, dir, 100-n)
	return id, dir
}

// However many versions are kept, or can't be removed, the others go: at a rate of 1
// one a pass once each of those was looked at, four a pass. One that is kept no more
// goes in the very next pass.
func TestKeptVersionsHoldNoOtherUp(t *testing.T) {
	kept := func(t *testing.T, f *retireFixture, n int) (dir string, free func()) {
		_, dir = f.aSuperseded(t, n)
		put := filepath.Join(dir, "hls", "notes.txt")
		librarytest.Write(t, put, []byte("x"))
		return dir, func() { well(t, os.Remove(put)) }
	}
	failing := func(t *testing.T, f *retireFixture, n int) (string, func()) {
		id, dir := f.aSuperseded(t, n)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE id = $1`, id, filepath.Join(f.itemDir, "elsewhere", id))
		return dir, func() { f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE id = $1`, id, dir) }
	}
	for _, c := range []struct {
		name          string
		before        func(t *testing.T, f *retireFixture, n int) (string, func())
		n, inPasses   int
		failsEachPass bool
	}{
		{"kept", kept, 4, 2, false},
		{"kept, more", kept, 9, 3, false},
		{"that can't be removed", failing, 3, 4, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.set(t, SettingOriginals, OriginalsKeep)
			f.set(t, SettingSupersededGrace, "0")
			f.set(t, SettingRetireRate, "1")
			var dirs []string
			var free []func()
			for n := range c.n {
				dir, frees := c.before(t, f, n)
				dirs, free = append(dirs, dir), append(free, frees)
			}
			_, first := f.aSuperseded(t, c.n)
			_, second := f.aSuperseded(t, c.n+1)
			f.r.now = func() time.Time { return time.Now().Add(time.Minute) }
			passes := func(n int) (removed int) {
				for range n {
					rep, _ := f.r.Pass(context.Background())
					removed += rep.Versions
				}
				return removed
			}
			if passes(c.inPasses); exists(first) {
				t.Errorf("the first behind %d: there after %d passes", c.n, c.inPasses)
			}
			if passes(1); exists(second) {
				t.Errorf("the second behind %d: there a pass later", c.n)
			}
			for _, dir := range dirs {
				if !exists(dir) {
					t.Errorf("%s is removed", dir)
				}
			}
			free[len(free)-1]()
			last := dirs[len(dirs)-1]
			for range len(dirs) { // each a pass looks at four of, or one that fails
				if exists(last) {
					passes(1)
				}
			}
			if exists(last) {
				t.Errorf("%s: kept no more, and there still", last)
			}
		})
	}
}

// One version kept for a file that is gone since goes in the very next pass.
func TestAVersionKeptNoMoreGoesInTheNextPass(t *testing.T) {
	f := newRetireFixture(t)
	f.set(t, SettingOriginals, OriginalsKeep)
	f.set(t, SettingSupersededGrace, "0")
	f.r.now = func() time.Time { return time.Now().Add(time.Minute) }
	_, dir := f.aSuperseded(t, 0)
	put := filepath.Join(dir, "hls", "notes.txt")
	librarytest.Write(t, put, []byte("x"))
	if rep := f.pass(t); rep.Versions != 0 || !exists(put) {
		t.Fatalf("the pass: %+v", rep)
	}
	well(t, os.Remove(put))
	if rep := f.pass(t); rep.Versions != 1 || exists(dir) {
		t.Errorf("kept no more: %+v, there %v", rep, exists(dir))
	}
}

// A version whose folder has the hidden folder of an original in its trash's grace
// stays until the purge took what lies there, whether or not it has checksums.
func TestAVersionWithAnOriginalInItsHiddenTrashStays(t *testing.T) {
	for _, sums := range []bool{true, false} {
		f := newRetireFixture(t)
		f.supersede(t, true, withFiveOne)
		f.set(t, SettingSupersededGrace, "0")
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', deletedat = now() WHERE id = $1`, rtSource)
		in := filepath.Join(f.versionDir, besideName(rtSource), "moving-01234567", "original.mkv")
		librarytest.Write(t, in, []byte("the film"))
		if !sums {
			well(t, os.Remove(filepath.Join(f.versionDir, SumsFile)))
		}
		if rep := f.pass(t); rep.Versions != 0 || rep.Failed != 0 || !exists(in) {
			t.Fatalf("checksums %v: %+v; the film there %v", sums, rep, exists(in))
		}
		if said := f.r.said["version:"+rtVersion]; !strings.Contains(said, "its folder holds the trash of an original") ||
			!strings.Contains(said, besideName(rtSource)) {
			t.Errorf("checksums %v: the log says %q", sums, said)
		}
		well(t, os.Remove(in)) // as the purge leaves it, its folders there still
		if rep := f.pass(t); rep.Versions != 1 || exists(f.versionDir) {
			t.Errorf("checksums %v, the film gone: %+v; the folder there %v", sums, rep, exists(f.versionDir))
		}
	}
}
