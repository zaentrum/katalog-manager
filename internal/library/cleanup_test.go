package library

import (
	"context"
	"errors"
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

// A trash mounted empty in which another title's move made the day's folder first
// says nothing of an original that went into it: its retirement waits, held or not, and
// the film is put back, or noted as deleted, once the trash is there.
func TestAnotherTitlesFolderInAnEmptyTrashTellsNothing(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, other := range []string{"the day's", "its own"} {
			for _, hours := range []int{0, 25} {
				t.Run(fmt.Sprintf("held %v, %s folder there, %d hours", held, other, hours), func(t *testing.T) {
					f := newRetireFixture(t)
					f.recordedBefore(t, "maxAudioChannels")
					was := content(t, f.original)
					f.diesAt(t, stepMoved, f.original)
					f.hold(t, held)
					trash, in := filepath.Join(f.p.Work, WorkTrash), f.inTheTrash(t, "Example Film.mkv")
					back := away(t, trash, true)
					theirs := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(in))), "another", "moving-01234567", "Another Film.mkv")
					if other == "its own" {
						theirs = filepath.Join(filepath.Dir(filepath.Dir(in)), "moving-76543210", "Another Film.mkv")
					}
					librarytest.Write(t, theirs, []byte("another"))
					next := f.another(t)
					next.now = func() time.Time { return time.Now().Add(time.Duration(hours) * time.Hour) }
					_, _ = next.Pass(context.Background())
					s := f.source(t, rtSource)
					if s.State == SourceDeleted {
						t.Fatal("noted as deleted, its trash away")
					}
					if hours == 0 && (s.State != SourceRetiring || !strings.Contains(deref(s.Error), "folder of the trash it went to: not there")) {
						t.Errorf("the source: %s, %q", s.State, deref(s.Error))
					}
					if hours > 0 && s.State != SourcePresent {
						t.Errorf("a day after: %s, %q", s.State, deref(s.Error))
					}
					back()
					next.now = time.Now
					f.set(t, SettingOriginals, OriginalsKeep)
					_, _ = next.Pass(context.Background())
					s = f.source(t, rtSource)
					switch {
					case s.State == SourceDeleted && content(t, f.inTheTrash(t, "Example Film.mkv")) == was && s.Error == nil:
					case s.State == SourcePresent && content(t, f.original) == was:
					default:
						t.Errorf("there again: the source %s, %q; the original at its place %v, the trash %v", s.State, deref(s.Error),
							exists(f.original), f.trashed(t))
					}
				})
			}
		}
	}
}

// An original noted as deleted that did not lie in the trash then says so in its row,
// which an admin is shown, and where its file lies once it turns up in there. One that
// lay there says nothing. So with an extra's.
func TestADeletionOutsideTheTrashIsShown(t *testing.T) {
	const nowhere = "file: not in the trash when its deletion was noted"
	f := newRetireFixture(t)
	f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted || s.Error != nil {
		t.Errorf("one in the trash: %s, %q", s.State, deref(s.Error))
	}
	days(t, f.r, 6)
	if s := f.source(t, rtSource); s.Error != nil || len(f.trashed(t)) != 0 {
		t.Errorf("one purged: %q, the trash %v", deref(s.Error), f.trashed(t))
	}

	f = newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	aside := filepath.Join(f.p.Work, "aside.mkv")
	well(t, os.Rename(f.original, aside))
	f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted || deref(s.Error) != nowhere {
		t.Errorf("one that was nowhere: %s, %q", s.State, deref(s.Error))
	}
	in := filepath.Join(f.p.TrashDir(time.Now(), rtSource), "moving-01234567", "Example Film.mkv")
	well(t, os.MkdirAll(filepath.Dir(in), 0o775))
	well(t, os.Rename(aside, in))
	days(t, f.r, 6)
	if s := f.source(t, rtSource); !exists(in) || deref(s.Error) != nowhere+"; in the trash since: "+in {
		t.Errorf("it turned up: %q; there %v", deref(s.Error), exists(in))
	}

	extra := func(g *retireFixture) string {
		var said *string
		well(t, g.st.Pool().QueryRow(context.Background(), `SELECT error FROM com_nalet_katalog_itemextras WHERE id = $1`, theExtra).Scan(&said))
		return deref(said)
	}
	g, src := goingExtra(t)
	g.pass(t)
	if !g.extraNoted(t) || extra(g) != "" {
		t.Errorf("an extra's in the trash: noted %v, %q", g.extraNoted(t), extra(g))
	}
	g, src = goingExtra(t)
	aside = filepath.Join(g.p.Work, "aside.mkv")
	well(t, os.Rename(src, aside))
	g.pass(t)
	if !g.extraNoted(t) || extra(g) != nowhere {
		t.Errorf("an extra's that was nowhere: noted %v, %q", g.extraNoted(t), extra(g))
	}
	in = filepath.Join(g.p.ExtraTrashDir(time.Now(), theExtra), "moving-01234567", "Trailer.mkv")
	well(t, os.MkdirAll(filepath.Dir(in), 0o775))
	well(t, os.Rename(aside, in))
	days(t, g.r, 6)
	if !exists(in) || extra(g) != nowhere+"; in the trash since: "+in {
		t.Errorf("the extra's turned up: %q; there %v", extra(g), exists(in))
	}
	if storetest.Count(t, g.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = $1 AND state = 'ready'`, theExtra) != 1 {
		t.Error("the extra is not ready any more")
	}
}

// An original that lay in the trash when its deletion was noted, and that the purge keeps
// for another reason, is no shown error: it never was anywhere else.
func TestAnOriginalKeptInTheTrashIsNotShown(t *testing.T) {
	f := newRetireFixture(t)
	f.pass(t)
	in := f.inTheTrash(t, "Example Film.mkv")
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET qh1 = NULL WHERE id = $1`, rtSource)
	days(t, f.r, 6)
	if s := f.source(t, rtSource); s.State != SourceDeleted || s.Error != nil || !exists(in) {
		t.Errorf("the source: %s, %q; its original there %v", s.State, deref(s.Error), exists(in))
	}
}

// The folder of one move that lies beside the original's place, as where the trash is on
// another disk, tells as much as one in the trash: a file that is in neither left it.
func TestTheFolderOfAMoveIsLookedForBesideThePlaceToo(t *testing.T) {
	dir := t.TempDir()
	to := filepath.Join(dir, "trash", "20261224", "source", "moving-01234567")
	a := aside{trash: filepath.Dir(to), beside: filepath.Join(dir, "arrivals", "aside")}
	if err := movedThere(a, to); !errors.As(err, new(*unanswered)) {
		t.Errorf("in neither: %v", err)
	}
	well(t, os.MkdirAll(filepath.Join(a.beside, filepath.Base(to)), 0o775))
	if err := movedThere(a, to); err != nil {
		t.Errorf("beside its place: %v", err)
	}
}

// What a pass has of the versions that stayed it forgets once they are not due any more.
func TestVersionsNotDueAnyMoreAreForgotten(t *testing.T) {
	r := &Retirer{stay: map[string]int{"a": 1, "b": 2}}
	if got := r.inTurn([]*Version{{ID: "b"}, {ID: "c"}}, 4); len(got) != 2 {
		t.Errorf("due: %d", len(got))
	}
	if _, is := r.stay["a"]; is || len(r.stay) != 1 {
		t.Errorf("it has %v", r.stay)
	}
}

// The folder of a deleted original in the trash that names no folder beside its place,
// where its marker can't be read, stays: its files may lie there.
func TestATrashWhoseMarkerNamesNothingIsKept(t *testing.T) {
	for _, c := range []struct {
		name string
		mark func(t *testing.T, mark string)
	}{
		{"half written", func(t *testing.T, mark string) { librarytest.Write(t, mark, []byte("/arriv")) }},
		{"empty", func(t *testing.T, mark string) { librarytest.Write(t, mark, nil) }},
		{"not to be read", func(t *testing.T, mark string) {
			if os.Geteuid() == 0 {
				t.Skip("this user reads every file")
			}
			well(t, os.Chmod(mark, 0))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			otherDisk(t, f.p)
			f.pass(t)
			mark := f.inTheTrash(t, besideMark)
			in := fileOf(t, f.folder, "Example Film.mkv")
			if !exists(mark) || !exists(in) {
				t.Fatalf("the trash %v, the film beside its place %v", f.trashed(t), exists(in))
			}
			c.mark(t, mark)
			days(t, f.r, 6)
			if !exists(mark) || !exists(in) {
				t.Errorf("the marker there %v, the film %v", exists(mark), exists(in))
			}
			if said := f.r.said["trash:"+filepath.Dir(mark)]; !strings.Contains(said, mark+": names no folder of its original") {
				t.Errorf("the log says %q", said)
			}
		})
	}
}
