package library

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A revert that stopped, wherever it did, is gone on with to its end; one that could not
// come to it is refused before anything moves (adopt_back.go).

// adopts adopts the unit id.
func (f *migrationFixture) adopts(t *testing.T, id string) {
	t.Helper()
	if rep, err := f.migration(t).Adopt(context.Background(), []string{id}); err != nil || rep.Adopted != 1 {
		t.Fatalf("Adopt: %+v, %v", rep, err)
	}
}

// policy has originals deleted after packaging, or takes that back.
func (f *migrationFixture) policy(t *testing.T, on bool) {
	t.Helper()
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_settings`)
	if on {
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES
			('s1', 'library.layout', 'v2'), ('s2', 'library.originals', 'delete-after-package'), ('s3', 'library.retire.delay', '0')`)
	} else {
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	}
}

// retires has the retire job delete the one original that is due.
func (f *migrationFixture) retires(t *testing.T) {
	t.Helper()
	f.policy(t, true)
	settleAll(t, f.st)
	if rep, err := f.retirer().Pass(context.Background()); err != nil || rep.Originals != 1 {
		t.Fatalf("the retire pass: %+v, %v", rep, err)
	}
	f.policy(t, false)
}

func (f *migrationFixture) retirer() *Retirer {
	r := NewRetirer(f.st.Pool(), f.cfg, processing.New(f.st.Pool()))
	r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	return r
}

// reverts reverts the unit id and answers what became of it, and why.
func (f *migrationFixture) reverts(t *testing.T, id string) (state, why string) {
	t.Helper()
	rep, err := f.migration(t).Revert(context.Background(), []string{id})
	if err != nil || len(rep.Units) != 1 {
		t.Fatalf("Revert: %+v, %v", rep, err)
	}
	return rep.Units[0].State, rep.Units[0].Reason
}

// revertDies reverts the unit id by a process that ends at the step n of it, counted
// from 0: nothing after it is done. It answers the steps it came to; all of them, the
// revert at its end, where there is no step n.
func (f *migrationFixture) revertDies(t *testing.T, id string, n int) (steps []string) {
	t.Helper()
	m, ended := f.migration(t), make(chan struct{})
	atRevert = func(step, path string) {
		steps = append(steps, step+" "+filepath.Base(path))
		if len(steps) == n+1 {
			runtime.Goexit()
		}
	}
	defer func() { atRevert = nil }()
	go func() {
		defer close(ended)
		_, _ = m.Revert(context.Background(), []string{id})
	}()
	<-ended
	return steps
}

// copies is how many files under the fixture's folder have the content was.
func (f *migrationFixture) copies(t *testing.T, was string) int {
	t.Helper()
	n := 0
	for _, path := range files(t, f.dir) {
		if fi, err := os.Stat(filepath.Join(f.dir, path)); err == nil && fi.Size() == int64(len(was)) && content(t, filepath.Join(f.dir, path)) == was {
			n++
		}
	}
	return n
}

// theUnits are units as a revert finds them, each with the item and where its original
// was before the library.
var theUnits = []struct {
	name, item, old string
	of              func(t *testing.T) *migrationFixture
	adopted         func(t *testing.T, f *migrationFixture)
}{
	{"its original at its place", mgFilm, "media/Film (2020)/Film.mkv", newMigrationFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgFilm)
	}},
	{"its original and its extra's retired", mgFilm, "media/Film (2020)/Film.mkv", newMigrationFixture, func(t *testing.T, f *migrationFixture) {
		f.retired(t)
	}},
	{"the same, beside its place", mgFilm, "media/Film (2020)/Film.mkv", newMigrationFixture, func(t *testing.T, f *migrationFixture) {
		otherDisk(t, f.p)
		f.retired(t)
	}},
	{"retired from its version's folder", mgInto, "media/Into (2021)/Into (2021) Bluray-1080p.MKV", newVersionsFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgInto)
		f.retires(t)
	}},
	{"taken in, no package", mgTaken, "media/Taken (2022)/Taken (2022).m2ts", newVersionsFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgTaken)
	}},
	{"linked, at its place", mgBeside, mgBesideOld, newBesideFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgBeside)
	}},
	{"linked, its second name retired", mgBeside, mgBesideOld, newBesideFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgBeside)
		vid := IDOf(mgBeside + ":version")
		librarytest.Fill(t, VersionDir(f.itemDir(mgBeside), vid))
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET verifiedat = now(), verifiedlevel = 'full' WHERE id = $1`, vid)
		f.retires(t)
	}},
	{"a series, no file of its own", mgShow, "", newMigrationFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgShow)
	}},
	{"its original gone before the library", mgGone, "", newMigrationFixture, func(t *testing.T, f *migrationFixture) {
		f.adopts(t, mgGone)
	}},
}

// A stop at each step of a revert, and then another try, ends as a revert that nothing
// stopped: the database and the tree as they were before the adoption. So do stops one
// after another, a pass of the retire job in between. The film is there throughout.
func TestARevertStoppedAtAnyStepIsGoneOnWith(t *testing.T) {
	for _, c := range theUnits {
		t.Run(c.name, func(t *testing.T) {
			type start struct {
				f                *migrationFixture
				before, was, dir string
			}
			begin := func(t *testing.T) start {
				f := c.of(t)
				s := start{f: f, before: f.state(t) + f.stateOf(t, c.item)}
				if c.old != "" {
					s.was = content(t, filepath.Join(f.dir, c.old))
				}
				c.adopted(t, f)
				return s
			}
			there := func(t *testing.T, s start, when string) {
				t.Helper()
				if c.old != "" && s.f.copies(t, s.was) == 0 {
					t.Fatalf("%s: the film is nowhere", when)
				}
			}
			whole := begin(t)
			steps := whole.f.revertDies(t, c.item, -1)
			tree := whole.f.tree(t)
			if len(steps) < 6 || whole.f.state(t)+whole.f.stateOf(t, c.item) != whole.before {
				t.Fatalf("a revert that nothing stops came to %q; the database as before %v", steps, whole.f.state(t) == whole.before)
			}
			ends := func(t *testing.T, s start, when string) {
				t.Helper()
				if state, why := s.f.reverts(t, c.item); state != StateReverted || why != "" {
					t.Fatalf("%s, again: %s, %q", when, state, why)
				}
				if got := s.f.state(t) + s.f.stateOf(t, c.item); got != s.before {
					t.Errorf("%s, again: the database\n%s\nbefore the adoption\n%s", when, got, s.before)
				}
				if got := s.f.tree(t); got != tree {
					t.Errorf("%s, again: the tree\n%s\nof a revert nothing stopped\n%s", when, got, tree)
				}
				if c.old != "" && content(t, filepath.Join(s.f.dir, c.old)) != s.was {
					t.Errorf("%s, again: another file at the film's old place", when)
				}
				if exists(s.f.itemDir(c.item)) {
					t.Errorf("%s, again: the item's folder is in the library still", when)
				}
			}
			for n, step := range steps {
				s := begin(t)
				if got := s.f.revertDies(t, c.item, n); !slices.Equal(got, steps[:n+1]) {
					t.Fatalf("it came to %q, want %q", got, steps[:n+1])
				}
				there(t, s, step)
				ends(t, s, "stopped at "+step)
			}
			s := begin(t)
			for n := range steps {
				if got := s.f.revertDies(t, c.item, n); len(got) <= n {
					break // it came to its end
				}
				there(t, s, "stop after stop")
				s.f.policy(t, true)
				_, _ = s.f.retirer().Pass(context.Background())
				s.f.policy(t, false)
				there(t, s, "a pass of the retire job after a stop")
			}
			if ij := s.f.journal(t)[c.item]; ij.state() == StateAdopted {
				ends(t, s, "stop after stop")
			} else if got := s.f.state(t) + s.f.stateOf(t, c.item); got != s.before || s.f.tree(t) != tree {
				t.Errorf("stop after stop: the database\n%s\nbefore\n%s\nthe tree\n%s\nwant\n%s", got, s.before, s.f.tree(t), tree)
			}
		})
	}
}

// journal is what the run's journal says of its items.
func (f *migrationFixture) journal(t *testing.T) map[string]*itemJournal {
	t.Helper()
	j, err := OpenJournal(filepath.Join(f.runDir, "journal.jsonl"), f.migration(t).now)
	well(t, err)
	defer j.Close()
	return j.items()
}

// The database going away as a revert comes to it, all files at their old places by
// then, leaves nothing a person has to move: the revert goes through once it is there.
func TestARevertWhoseDatabaseWentAwayIsGoneOnWith(t *testing.T) {
	for _, retired := range []bool{false, true} {
		f := newMigrationFixture(t)
		before, tree := f.state(t), f.tree(t)
		if retired {
			f.retired(t)
		} else {
			f.adopts(t, mgFilm)
		}
		storetest.Exec(t, f.st, `CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the database went away'; END $$`)
		storetest.Exec(t, f.st, `CREATE TRIGGER no BEFORE DELETE ON com_nalet_katalog_itemversions FOR EACH ROW EXECUTE FUNCTION no()`)
		if state, why := f.reverts(t, mgFilm); state != StateFailed || !strings.Contains(why, "the database went away") {
			t.Fatalf("retired %v: %s, %q", retired, state, why)
		}
		storetest.Exec(t, f.st, `DROP TRIGGER no ON com_nalet_katalog_itemversions`)
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || f.state(t) != before || f.tree(t) != tree {
			t.Errorf("retired %v, again: %s, %q; the database as before %v, the tree %v", retired, state, why, f.state(t) == before, f.tree(t) == tree)
		}
	}
}

// inTrash is where the file name lies in the trash.
func (f *migrationFixture) inTrash(t *testing.T, name string) string {
	t.Helper()
	path := fileOf(t, filepath.Join(f.p.Work, WorkTrash), name)
	if !exists(path) {
		t.Fatalf("no %s in the trash", name)
	}
	return path
}

// What a revert could not come to its end with is said at its start, naming the file:
// nothing has moved, and once a person put it right the revert goes through.
func TestARevertThatCannotEndIsNotBegun(t *testing.T) {
	const theirs = "another film, put here by a person"
	place := func(f *migrationFixture) string { return filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv") }
	sub := func(f *migrationFixture) string { return filepath.Join(f.p.Arrivals, "Film (2020)", "Film.en.srt") }
	trailer := func(f *migrationFixture) string { return filepath.Join(f.p.Extras, "film", "trailer.mov") }
	put := func(path func(f *migrationFixture) string) func(t *testing.T, f *migrationFixture) func() {
		return func(t *testing.T, f *migrationFixture) func() {
			at := path(f)
			librarytest.Write(t, at, []byte(theirs))
			return func() { well(t, os.Remove(at)) }
		}
	}
	old := func(rel string) func(f *migrationFixture) string {
		return func(f *migrationFixture) string { return filepath.Join(f.dir, rel) }
	}
	// strays has a late move take the file at path into the trash's folder id
	strays := func(path func(f *migrationFixture) string, id string) func(t *testing.T, f *migrationFixture) func() {
		return func(t *testing.T, f *migrationFixture) func() {
			at := path(f)
			in := filepath.Join(f.p.Work, WorkTrash, "20261224", id, "moving-01234567", filepath.Base(at))
			move(t, at, in)
			return func() {
				well(t, os.Rename(in, at))
				well(t, os.RemoveAll(filepath.Join(f.p.Work, WorkTrash, "20261224")))
			}
		}
	}
	sid := IDOf(mgFilm + ":source")
	for _, c := range []struct {
		name    string
		retired bool
		wrong   func(t *testing.T, f *migrationFixture) (right func())
		says    []string
	}{
		{"another file at the film's place", true, put(place), []string{"its original", "lies in the trash: ", "at its place: another file: ", "Film.mkv"}},
		{"another file at the extra's place", true, put(trailer), []string{"the original of extra " + mgExtra, "lies in the trash: ", "at its place: another file: "}},
		{"another file at the subtitle file's place", true, put(sub), []string{"lies in the trash: ", "at its place: another file: ", "Film.en.srt"}},
		{"another file at the film's place, the film purged", true, func(t *testing.T, f *migrationFixture) func() {
			in, aside := f.inTrash(t, "Film.mkv"), filepath.Join(f.dir, "aside.mkv")
			well(t, os.Rename(in, aside))
			right := put(place)(t, f)
			return func() { right(); well(t, os.MkdirAll(filepath.Dir(in), 0o775)); well(t, os.Rename(aside, in)) }
		}, []string{"at the place of its original", "another file: "}},
		{"another file at the film's old place", true, put(old("media/Film (2020)/Film.mkv")), []string{"its original", "at its old place: another file: "}},
		{"another file at the old place of a film that is not retired", false, put(old("media/Film (2020)/Film.mkv")),
			[]string{"its original", "at its old place: another file: "}},
		{"another file at the subtitle file's old place", false, put(old("media/Film (2020)/Film.en.srt")),
			[]string{"at its old place: another file: ", "Film.en.srt"}},
		{"another file at the film's old place alone", true, func(t *testing.T, f *migrationFixture) func() {
			in, aside := f.inTrash(t, "Film.mkv"), filepath.Join(f.dir, "aside.mkv")
			well(t, os.Rename(in, aside))
			right := put(old("media/Film (2020)/Film.mkv"))(t, f)
			return func() { right(); well(t, os.MkdirAll(filepath.Dir(in), 0o775)); well(t, os.Rename(aside, in)) }
		}, []string{"its original", "found: no; deleted: "}},
		{"something where its folder was staged", false, func(t *testing.T, f *migrationFixture) func() {
			librarytest.Write(t, filepath.Join(f.stagedDir(mgFilm), "in the way"), []byte("x"))
			return func() { well(t, os.RemoveAll(f.stagedDir(mgFilm))) }
		}, []string{"the publish move of ", "at its old place: "}},
		{"what was left of its old package gone", false, func(t *testing.T, f *migrationFixture) func() {
			at, aside := filepath.Join(f.runDir, "legacy", "movies", mgFilm[:2], mgFilm), filepath.Join(f.dir, "aside")
			move(t, at, aside)
			return func() { move(t, aside, at) }
		}, []string{"the legacy move of ", "it is not there, nor at its old place"}},
		{"a film that is not retired in the trash", false, strays(place, sid), []string{"its original", "is not retired and lies in the trash: "}},
		{"a subtitle file in the trash, its film not retired", false, strays(sub, sid), []string{"Film.en.srt", "its original not retired: "}},
		{"an extra's original that is not retired in the trash", false, strays(trailer, extraPrefix+mgExtra),
			[]string{"the original of extra " + mgExtra, "is not retired and lies in the trash: "}},
		{"a film that is not retired nowhere", false, func(t *testing.T, f *migrationFixture) func() {
			aside := filepath.Join(f.dir, "aside.mkv")
			well(t, os.Rename(place(f), aside))
			return func() { move(t, aside, place(f)) }
		}, []string{"its original", "neither at its place nor in the trash"}},
		{"only another file of its name in the trash", true, func(t *testing.T, f *migrationFixture) func() {
			in, aside := f.inTrash(t, "Film.mkv"), filepath.Join(f.dir, "aside.mkv")
			well(t, os.Rename(in, aside))
			librarytest.Write(t, in, []byte(theirs))
			return func() { well(t, os.Rename(aside, in)) }
		}, []string{"its original", "of its name in the trash: ", "not the file recorded"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			before, tree := f.state(t), f.tree(t)
			if c.retired {
				f.retired(t)
			} else {
				f.adopts(t, mgFilm)
			}
			right := c.wrong(t, f)
			stands, state := f.tree(t), f.state(t)
			for range 2 {
				got, why := f.reverts(t, mgFilm)
				for _, says := range c.says {
					if got != StateRefused || !strings.Contains(why, says) {
						t.Errorf("Revert: %s, %q; want it refused saying %q", got, why, says)
					}
				}
				if f.tree(t) != stands || f.state(t) != state {
					t.Fatalf("a refused revert left\n%s\nof\n%s", f.tree(t), stands)
				}
			}
			right()
			if got, why := f.reverts(t, mgFilm); got != StateReverted || why != "" || f.state(t) != before || f.tree(t) != tree {
				t.Errorf("put right: %s, %q; the database as before %v, the tree\n%s\nwant\n%s", got, why, f.state(t) == before, f.tree(t), tree)
			}
		})
	}
}

// Nothing but the recorded file comes back from the trash where a quick hash, or the copy
// of a subtitle file in its original's record, tells it, whatever else of its name lies
// there. What is told by its name alone, and what does not come back, the answer names.
func TestARevertTellsAFileFromAnotherOfItsName(t *testing.T) {
	const theirs = "another file, put here by a person"
	// unhashed has nothing say the film's quick hash, the plan neither
	unhashed := func(t *testing.T, f *migrationFixture) {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET qh1 = NULL`)
		u := f.units[mgFilm]
		u.DB.Sources[0].QH1 = nil
		f.unit(t, mgFilm, "movie", u.Moves, &u.Guards, u.DB)
	}
	for _, c := range []struct {
		name  string
		is    func(t *testing.T, f *migrationFixture) (theirs string) // a file that is not to move
		state string
		says  string // "" for nothing
		as    bool   // the title as before the adoption after
	}{
		{"another before the film", func(t *testing.T, f *migrationFixture) string {
			return inOtherMove(t, f.inTrash(t, "Film.mkv"), "00000000", "Film.mkv", theirs)
		}, StateReverted, "stays in the trash: ", true},
		{"another before the extra's", func(t *testing.T, f *migrationFixture) string {
			return inOtherMove(t, f.inTrash(t, "trailer.mov"), "00000000", "trailer.mov", theirs)
		}, StateReverted, "stays in the trash: ", true},
		{"another before the extra's, whose row lost its quick hash", func(t *testing.T, f *migrationFixture) string {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET sourceqh1 = NULL, error = 'said since'`)
			return inOtherMove(t, f.inTrash(t, "trailer.mov"), "00000000", "trailer.mov", theirs)
		}, StateReverted, "stays in the trash: ", true},
		{"another before the subtitle file", func(t *testing.T, f *migrationFixture) string {
			return inOtherMove(t, f.inTrash(t, "Film.en.srt"), "00000000", "Film.en.srt", theirs)
		}, StateReverted, "stays in the trash: ", true},
		{"another before the film, its row without a quick hash", func(t *testing.T, f *migrationFixture) string {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET qh1 = NULL`)
			return inOtherMove(t, f.inTrash(t, "Film.mkv"), "00000000", "Film.mkv", strings.Repeat("x", len("the original of "+mgFilm)))
		}, StateReverted, "stays in the trash: ", true},
		{"no quick hash of the film, another of another size", func(t *testing.T, f *migrationFixture) string {
			unhashed(t, f)
			return inOtherMove(t, f.inTrash(t, "Film.mkv"), "00000000", "Film.mkv", theirs)
		}, StateReverted, "told by its name and size alone, no quick hash recorded: ", true},
		{"no quick hash of the film, another of its size", func(t *testing.T, f *migrationFixture) string {
			unhashed(t, f)
			return inOtherMove(t, f.inTrash(t, "Film.mkv"), "00000000", "Film.mkv", strings.Repeat("x", len("the original of "+mgFilm)))
		}, StateRefused, "several files of its name and size in the trash: ", false},
		{"the film renamed in the trash", func(t *testing.T, f *migrationFixture) string {
			in := f.inTrash(t, "Film.mkv")
			well(t, os.Rename(in, filepath.Join(filepath.Dir(in), "original.mkv")))
			return ""
		}, StateReverted, "", true},
		{"the subtitle file changed in the trash", func(t *testing.T, f *migrationFixture) string {
			librarytest.Write(t, f.inTrash(t, "Film.en.srt"), []byte(theirs))
			return ""
		}, StateReverted, "told by its name alone, its record has no copy of it: ", false},
		{"two that may be the subtitle file", func(t *testing.T, f *migrationFixture) string {
			librarytest.Write(t, f.inTrash(t, "Film.en.srt"), []byte(theirs))
			return inOtherMove(t, f.inTrash(t, "Film.en.srt"), "00000000", "Film.en.srt", theirs+" too")
		}, StateReverted, "several of its name in the trash, its record has a copy of none: ", false},
		{"the subtitle file nowhere", func(t *testing.T, f *migrationFixture) string {
			well(t, os.Remove(f.inTrash(t, "Film.en.srt")))
			return ""
		}, StateReverted, "Film.en.srt: neither at its place nor in the trash", false},
		{"a stop left half of an event", func(t *testing.T, f *migrationFixture) string {
			dirs, _ := filepath.Glob(filepath.Join(f.itemDir(mgFilm), "events", "*"))
			if len(dirs) != 1 {
				t.Fatalf("events: %v", dirs)
			}
			well(t, os.Remove(filepath.Join(dirs[0], EventFile)))
			return ""
		}, StateReverted, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			before, tree := f.state(t), f.tree(t)
			was := content(t, filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv"))
			f.retired(t)
			other := c.is(t, f)
			holds := ""
			if other != "" {
				holds = content(t, other)
			}
			state, why := f.reverts(t, mgFilm)
			if state != c.state || (c.says == "") != (why == "") || !strings.Contains(why, c.says) {
				t.Errorf("Revert: %s, %q; want %s saying %q", state, why, c.state, c.says)
			}
			if other != "" {
				if !exists(other) || content(t, other) != holds {
					t.Fatalf("the other file is not where it was")
				}
				well(t, os.RemoveAll(filepath.Join(f.p.Work, WorkTrash)))
				well(t, os.MkdirAll(filepath.Join(f.p.Work, WorkTrash), 0o775))
			}
			if c.state == StateReverted && content(t, filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv")) != was {
				t.Error("another film is put back")
			}
			if c.as && (f.state(t) != before || noPlans(f.tree(t)) != noPlans(tree)) {
				t.Errorf("the database as before %v, the tree\n%s\nwant\n%s", f.state(t) == before, f.tree(t), tree)
			}
		})
	}
}

// noPlans is the tree without the run's plans, which a test may write again.
func noPlans(tree string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(tree, "\n"), func(line string) bool { return strings.Contains(line, "/units/") }), "\n")
}

// A film whose second name in the library is purged has its first still: its adoption is
// reverted all the same.
func TestARevertOfAPurgedSecondName(t *testing.T) {
	c := theUnits[slices.IndexFunc(theUnits, func(u struct {
		name, item, old string
		of              func(t *testing.T) *migrationFixture
		adopted         func(t *testing.T, f *migrationFixture)
	}) bool {
		return u.name == "linked, its second name retired"
	})]
	f := c.of(t)
	before := f.stateOf(t, c.item)
	c.adopted(t, f)
	days(t, f.retirerOn(t), 6)
	if got := files(t, filepath.Join(f.p.Work, WorkTrash)); len(got) != 0 {
		t.Fatalf("the trash: %v", got)
	}
	f.policy(t, false)
	if state, why := f.reverts(t, c.item); state != StateReverted || f.stateOf(t, c.item) != before || !statOK(filepath.Join(f.dir, c.old)) {
		t.Errorf("Revert: %s, %q; the database as before %v", state, why, f.stateOf(t, c.item) == before)
	}
}

// What a revert has to name it names in the answer it ends with, and in the journal,
// though the file was put back, and nothing tells it any more, before it stopped.
func TestARevertGoneOnWithNamesWhatItDidBefore(t *testing.T) {
	begin := func() *migrationFixture {
		f := newMigrationFixture(t)
		f.retired(t)
		librarytest.Write(t, f.inTrash(t, "Film.en.srt"), []byte("changed since"))
		return f
	}
	steps := begin().revertDies(t, mgFilm, -1)
	for _, step := range []string{backCleaned, backDatabase, backCommitted, backPruned} {
		f := begin()
		f.revertDies(t, mgFilm, slices.IndexFunc(steps, func(s string) bool { return strings.HasPrefix(s, step) }))
		state, why := f.reverts(t, mgFilm)
		if state != StateReverted || strings.Count(why, "told by its name alone, its record has no copy of it: ") == 0 {
			t.Errorf("stopped at %s, again: %s, %q", step, state, why)
		}
		if ij := f.journal(t)[mgFilm]; ij.state() != StateReverted || ij.attempts[len(ij.attempts)-1].unit.Reason != why {
			t.Errorf("stopped at %s: the journal ends with %+v", step, ij.attempts[len(ij.attempts)-1].unit)
		}
	}
}

// An original no move of the adoption is of comes back from the trash too: nothing
// would tell whose it is once its row is as it was. One that is not retired is
// refused there, and is no business of a revert anywhere else.
func TestARevertOfAnOriginalTheAdoptionDidNotMove(t *testing.T) {
	begin := func() (f *migrationFixture, place string) {
		f = newMigrationFixture(t)
		place = filepath.Join(f.p.Extras, "film", "trailer.mov")
		u := f.units[mgFilm]
		var left []Move
		for _, mv := range u.Moves {
			if filepath.Clean(mv.To) == place {
				move(t, mv.From, mv.To)
				continue
			}
			left = append(left, mv)
		}
		if len(left) != len(u.Moves)-1 {
			t.Fatalf("the moves: %+v", u.Moves)
		}
		f.unit(t, mgFilm, "movie", left, &u.Guards, u.DB)
		return f, place
	}
	f, place := begin()
	before, was := f.state(t), content(t, place)
	f.retired(t)
	if exists(place) {
		t.Fatal("the extra's original is not retired")
	}
	if state, why := f.reverts(t, mgFilm); state != StateReverted || f.state(t) != before || !exists(place) || content(t, place) != was {
		t.Errorf("Revert: %s, %q; the database as before %v, the extra's original there %v", state, why, f.state(t) == before, exists(place))
	}

	f, place = begin()
	f.adopts(t, mgFilm)
	in := filepath.Join(f.p.Work, WorkTrash, "20261224", extraPrefix+mgExtra, "moving-01234567", "trailer.mov")
	move(t, place, in)
	if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "is not retired and lies in the trash: "+in) {
		t.Errorf("one in the trash, not retired: %s, %q", state, why)
	}
	well(t, os.Remove(in))
	if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" {
		t.Errorf("one that is nowhere: %s, %q", state, why)
	}
}

// retirerOn is the retire job with the policy on.
func (f *migrationFixture) retirerOn(t *testing.T) *Retirer {
	t.Helper()
	f.policy(t, true)
	return f.retirer()
}

// A film that got into the trash once its folder went back to staging goes to its old
// place from there, not into the library.
func TestARevertGoneOnWithPutsAFilmWhereItWas(t *testing.T) {
	f := newVersionsFixture(t)
	before, tree := f.stateOf(t, mgInto), f.tree(t)
	f.adopts(t, mgInto)
	f.retires(t)
	steps := f.revertDies(t, mgInto, 1000)
	if !strings.HasPrefix(steps[len(steps)-1], backPruned) {
		t.Fatalf("the steps: %q", steps)
	}
	f = newVersionsFixture(t)
	before, tree = f.stateOf(t, mgInto), f.tree(t)
	f.adopts(t, mgInto)
	f.retires(t)
	f.revertDies(t, mgInto, slices.IndexFunc(steps, func(s string) bool { return strings.HasPrefix(s, backDatabase) }))
	in := filepath.Join(f.p.Work, WorkTrash, "20261224", IDOf(mgInto+":source"), "moving-01234567", "original.mkv")
	move(t, filepath.Join(f.dir, "media", "Into (2021)", "Into (2021) Bluray-1080p.MKV"), in)
	if state, why := f.reverts(t, mgInto); state != StateReverted || f.stateOf(t, mgInto) != before || f.tree(t) != tree {
		t.Errorf("Revert: %s, %q; the database as before %v, the tree\n%s\nwant\n%s", state, why, f.stateOf(t, mgInto) == before, f.tree(t), tree)
	}
}
