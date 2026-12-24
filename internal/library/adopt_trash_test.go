package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// retired adopts the fixture's film and has the retire job delete its original, and
// its extra's.
func (f *migrationFixture) retired(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if rep, err := f.migration(t).Adopt(ctx, []string{mgFilm}); err != nil || rep.Adopted != 1 {
		t.Fatalf("Adopt: %+v, %v", rep, err)
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES
		('s1', 'library.layout', 'v2'), ('s2', 'library.originals', 'delete-after-package'), ('s3', 'library.retire.delay', '0')`)
	settleAll(t, f.st)
	r := NewRetirer(f.st.Pool(), f.cfg, processing.New(f.st.Pool()))
	r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	if rep, err := r.Pass(ctx); err != nil || rep.Originals != 1 || rep.Extras != 1 {
		t.Fatalf("the retire pass: %+v, %v", rep, err)
	}
	if exists(filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv")) || exists(filepath.Join(f.p.Extras, "film", "trailer.mov")) {
		t.Fatal("an original was not retired")
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_settings`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
}

// revert reverts the film's adoption and answers what became of it, and why.
func (f *migrationFixture) revert(t *testing.T) (state, why string) {
	t.Helper()
	rep, err := f.migration(t).Revert(context.Background(), []string{mgFilm})
	if err != nil || len(rep.Units) != 1 {
		t.Fatalf("Revert: %+v, %v", rep, err)
	}
	return rep.Units[0].State, rep.Units[0].Reason
}

// A revert finds a retired original, and an extra's, wherever the retire job put it: in
// the folder of its move in the trash, or in the one beside its place where the trash is
// on another filesystem. Nothing of the trash is left of them then.
func TestARevertFindsARetiredOriginalWhereItLies(t *testing.T) {
	for _, other := range []bool{false, true} {
		t.Run(map[bool]string{false: "in the trash", true: "beside its place"}[other], func(t *testing.T) {
			f := newMigrationFixture(t)
			before, tree := f.state(t), f.tree(t)
			if other {
				otherDisk(t, f.p)
			}
			f.retired(t)
			beside := filepath.Join(f.p.Arrivals, "Film (2020)", besideName(IDOf(mgFilm+":source")))
			if exists(beside) != other {
				t.Fatalf("the folder beside its place there: %v", exists(beside))
			}
			// one of its name that is another file is not taken for it
			trash := filepath.Join(f.p.Work, WorkTrash)
			theirs := filepath.Join(trash, "20260101", IDOf(mgFilm+":source"), "moving-01234567", "Film.mkv")
			librarytest.Write(t, theirs, []byte("another film"))
			if state, why := f.revert(t); state != StateReverted {
				t.Fatalf("Revert: %s, %s", state, why)
			}
			if !exists(theirs) {
				t.Fatal("another file is put back")
			}
			well(t, os.RemoveAll(filepath.Join(trash, "20260101")))
			if got := f.state(t); got != before {
				t.Errorf("the database after the revert:\n%s\nbefore the adopt:\n%s", got, before)
			}
			if got := f.tree(t); got != tree {
				t.Errorf("the tree after the revert:\n%s\nbefore the adopt:\n%s", got, tree)
			}
			if days, _ := os.ReadDir(trash); len(days) != 0 || exists(beside) {
				t.Errorf("the trash has %d days left, the folder beside its place there %v", len(days), exists(beside))
			}
		})
	}
}

// Why an original does not come back is said as far as it was looked for: it was deleted
// for good only where its trash was looked into. The original comes back once it is there.
func TestARevertSaysOfAnOriginalWhatItKnows(t *testing.T) {
	for _, c := range []struct {
		name   string
		extras bool // the extra's original is the one asked for
		away   func(t *testing.T, f *migrationFixture) (back func())
		says   string
		never  bool // it does not come back
	}{
		{"the trash away", false, func(t *testing.T, f *migrationFixture) func() {
			return away(t, filepath.Join(f.p.Work, WorkTrash), false)
		}, "in the trash cannot be told: ", false},
		{"the trash mounted empty", false, func(t *testing.T, f *migrationFixture) func() {
			return away(t, filepath.Join(f.p.Work, WorkTrash), true)
		}, "is not in the trash, which is empty: it was deleted for good, or the disk of ", false},
		{"not in the trash as its deletion was noted", false, func(t *testing.T, f *migrationFixture) func() {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET trashpath = NULL`)
			well(t, os.RemoveAll(filepath.Join(f.p.Work, WorkTrash)))
			well(t, os.MkdirAll(filepath.Join(f.p.Work, WorkTrash), 0o775))
			return nil
		}, "is in no trash: it was not there any more when its deletion was noted", true},
		{"purged", false, func(t *testing.T, f *migrationFixture) func() {
			well(t, os.RemoveAll(filepath.Join(f.p.Work, WorkTrash)))
			well(t, os.MkdirAll(filepath.Join(f.p.Work, WorkTrash, "20261008", "another"), 0o775))
			return nil
		}, "was deleted for good: the trash's grace is over", true},
		{"an extra's, out of the trash", true, func(t *testing.T, f *migrationFixture) func() {
			dirs, _ := filepath.Glob(filepath.Join(f.p.Work, WorkTrash, "*", extraPrefix+mgExtra))
			if len(dirs) != 1 {
				t.Fatalf("the extra's folders: %v", dirs)
			}
			to := filepath.Join(f.dir, "aside")
			well(t, os.Rename(dirs[0], to))
			return func() { well(t, os.Rename(to, dirs[0])) }
		}, "the original of extra " + mgExtra + " was deleted for good", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			f.retired(t)
			back := c.away(t, f)
			state, why := f.revert(t)
			if state != StateRefused || !strings.Contains(why, c.says) || strings.Contains(why, "extra") != c.extras {
				t.Errorf("Revert: %s, %q; want it to say %q", state, why, c.says)
			}
			if strings.HasPrefix(c.says, "in the trash cannot") && strings.Contains(why, "for good") {
				t.Errorf("Revert says %q, and the trash was not looked into", why)
			}
			if c.never {
				return
			}
			back()
			if state, why := f.revert(t); state != StateReverted {
				t.Errorf("once it is there: %s, %s", state, why)
			}
		})
	}
}
