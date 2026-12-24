package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An extra's original that is not in the trash while the trash's grace runs may only be
// out of reach: a revert waits for it, and takes it for deleted once the grace is over.

// deletedAt is when the deletion of the extra's original was noted.
func (f *migrationFixture) deletedAt(t *testing.T) (at time.Time) {
	t.Helper()
	well(t, f.st.Pool().QueryRow(context.Background(), `SELECT sourcedeletedat FROM com_nalet_katalog_itemextras WHERE id = $1`, mgExtra).Scan(&at))
	return at
}

// ages has the deletions of the originals noted days days before they were.
func (f *migrationFixture) ages(t *testing.T, days int) {
	t.Helper()
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET sourcedeletedat = sourcedeletedat - make_interval(days => $1::int)`, days)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET deletedat = deletedat - make_interval(days => $1::int),
		retireeventat = retireeventat - make_interval(days => $1::int)`, days)
}

// revertsAt is reverts of the film at the time now.
func (f *migrationFixture) revertsAt(t *testing.T, now time.Time) (state, why string) {
	t.Helper()
	m := f.migration(t)
	m.now = func() time.Time { return now }
	rep, err := m.Revert(context.Background(), []string{mgFilm})
	if err != nil || len(rep.Units) != 1 {
		t.Fatalf("Revert: %+v, %v", rep, err)
	}
	return rep.Units[0].State, rep.Units[0].Reason
}

// filmOut puts the film and its subtitle file back where they were before the adoption, as
// a person does: the extra's original alone is in the trash still.
func (f *migrationFixture) filmOut(t *testing.T) {
	t.Helper()
	for _, name := range []string{"Film.mkv", "Film.en.srt"} {
		in := fileOf(t, trashOfRun(f), name)
		if !exists(in) { // beside its place (otherDisk)
			in = fileOf(t, f.p.Arrivals, name)
		}
		move(t, in, filepath.Join(f.dir, "media", "Film (2020)", name))
	}
}

// unreadable has nobody read the folder dir.
func unreadable(t *testing.T, dir string) (back func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads all")
	}
	well(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o775) })
	return func() { well(t, os.Chmod(dir, 0o775)) }
}

func trashOfRun(f *migrationFixture) string { return filepath.Join(f.p.Work, WorkTrash) }

// Whatever keeps the trash from being looked into, the revert is refused with nothing
// moved and names the extra; once the trash is there again it goes through to its end.
// A trash that can't be looked into tells nothing once the grace is over either.
func TestARevertWaitsForAnExtrasOriginal(t *testing.T) {
	for _, c := range []struct {
		name   string
		beside bool // the trash is on another filesystem
		aged   bool // the grace is over
		gone   func(t *testing.T, f *migrationFixture) (back func())
		says   []string
	}{
		{"the trash mounted empty", false, false, func(t *testing.T, f *migrationFixture) func() { return away(t, trashOfRun(f), true) },
			[]string{"expected in the trash: ", "; found: no; deleted: ", "; the trash's grace ends: ", "; the trash: empty"}},
		{"another's move in a trash mounted empty", false, false, func(t *testing.T, f *migrationFixture) func() {
			back := away(t, trashOfRun(f), true)
			librarytest.Write(t, filepath.Join(f.p.TrashDir(time.Now(), "another"), "moving-01234567", "Another.mkv"), []byte("another film"))
			return back
		}, []string{"expected in the trash: ", "; found: no; deleted: ", "; the trash's grace ends: "}},
		{"another file of its name in a trash mounted empty", false, false, func(t *testing.T, f *migrationFixture) func() {
			back := away(t, trashOfRun(f), true)
			librarytest.Write(t, filepath.Join(f.p.ExtraTrashDir(time.Now(), mgExtra), "moving-01234567", "trailer.mov"), []byte("another"))
			return back
		}, []string{"expected in the trash: ", "of its name there: not the file recorded: ", "moving-01234567/trailer.mov"}},
		{"taken out of the trash by a person", false, false, func(t *testing.T, f *migrationFixture) func() {
			in, aside := f.inTrash(t, "trailer.mov"), filepath.Join(f.dir, "aside.mov")
			well(t, os.Rename(in, aside))
			return func() { well(t, os.Rename(aside, in)) }
		}, []string{"expected in the trash: "}},
		{"no trash", false, false, func(t *testing.T, f *migrationFixture) func() { return away(t, trashOfRun(f), false) },
			[]string{"is in the trash cannot be told: "}},
		{"no trash, the grace over", false, true, func(t *testing.T, f *migrationFixture) func() { return away(t, trashOfRun(f), false) },
			[]string{"is in the trash cannot be told: "}},
		{"a trash nobody may read, the grace over", false, true, func(t *testing.T, f *migrationFixture) func() { return unreadable(t, trashOfRun(f)) },
			[]string{"is in the trash cannot be told: "}},
		{"its day in the trash not to be read", false, false, func(t *testing.T, f *migrationFixture) func() {
			return unreadable(t, f.p.TrashDay(f.deletedAt(t)))
		}, []string{"is in the trash cannot be told: "}},
		{"beside its place, that disk away, the grace over", true, true, func(t *testing.T, f *migrationFixture) func() { return away(t, f.p.Extras, false) },
			[]string{"is in the trash cannot be told: "}},
		{"beside its place, that disk mounted empty, the grace over", true, true, func(t *testing.T, f *migrationFixture) func() { return away(t, f.p.Extras, true) },
			[]string{"is in the trash cannot be told: "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			before := f.state(t)
			if c.beside {
				otherDisk(t, f.p)
			}
			f.retired(t)
			f.filmOut(t)
			if c.aged {
				f.ages(t, 9)
			}
			back := c.gone(t, f)
			stands, state := f.tree(t), f.state(t)
			for range 2 {
				got, why := f.reverts(t, mgFilm)
				for _, says := range append(c.says, "the original of extra "+mgExtra) {
					if got != StateRefused || !strings.Contains(why, says) {
						t.Errorf("Revert: %s, %q; want it refused saying %q", got, why, says)
					}
				}
				if strings.Contains(why, "grace is over") || strings.Contains(why, "for good") {
					t.Errorf("Revert says %q, and nobody can tell", why)
				}
				if f.tree(t) != stands || f.state(t) != state {
					t.Fatalf("a refused revert left\n%s\nof\n%s", f.tree(t), stands)
				}
			}
			back()
			if got, why := f.reverts(t, mgFilm); got != StateReverted || why != "" || f.state(t) != before {
				t.Errorf("there again: %s, %q; the database as before %v", got, why, f.state(t) == before)
			}
			if old := filepath.Join(f.dir, "extras", "film", "trailer.mov"); content(t, old) != "a trailer" {
				t.Error("another file at the old place of the extra's original")
			}
		})
	}
}

// The day of an extra's original in the trash that can't be read tells nothing once the
// grace is over: a purge did not get into it either.
func TestADayOfTheTrashThatCannotBeReadTellsNothing(t *testing.T) {
	f := newMigrationFixture(t)
	f.retired(t)
	f.filmOut(t)
	in, noted := f.inTrash(t, "trailer.mov"), f.deletedAt(t)
	back := unreadable(t, f.p.TrashDay(noted))
	late := noted.Add(9 * 24 * time.Hour)
	if state, why := f.revertsAt(t, late); state != StateRefused || !strings.Contains(why, "extra "+mgExtra+" is in the trash cannot be told: ") {
		t.Errorf("Revert: %s, %q", state, why)
	}
	back()
	if !exists(in) {
		t.Fatal("the extra's original is gone")
	}
	if state, why := f.revertsAt(t, late); state != StateReverted || why != "" {
		t.Errorf("read again: %s, %q", state, why)
	}
}

// The grace is over for a revert when it is for the purge, not before: until then the
// file lies in a trash that is there. A clock set back has it run on.
func TestARevertCountsTheGraceAsThePurgeDoes(t *testing.T) {
	begin := func() (f *migrationFixture, noted, until time.Time) {
		f = newMigrationFixture(t)
		f.retired(t)
		noted = f.deletedAt(t)
		return f, noted, noted.UTC().Truncate(24 * time.Hour).Add(48 * time.Hour)
	}
	f, _, until := begin()
	in, r := f.inTrash(t, "trailer.mov"), f.retirer()
	for _, late := range []bool{false, true} {
		now := until.Add(-time.Second)
		if late {
			now = until
		}
		if _, err := r.purge(context.Background(), f.p, Defaults(), now); err != nil || exists(in) == late {
			t.Errorf("a purge at %s: the extra's original there %v, %v", now, exists(in), err)
		}
	}
	f, noted, until := begin()
	f.filmOut(t)
	defer away(t, trashOfRun(f), true)()
	for name, now := range map[string]time.Time{"at once": noted, "a second before its end": until.Add(-time.Second),
		"the clock set back a day": noted.Add(-24 * time.Hour), "the clock set back a year": noted.Add(-365 * 24 * time.Hour)} {
		if state, why := f.revertsAt(t, now); state != StateRefused || !strings.Contains(why, "the trash's grace ends: "+until.Format(time.RFC3339)) {
			t.Errorf("%s: %s, %q", name, state, why)
		}
	}
	grace := func(value string) {
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_settings`)
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s9', $1, $2)`, SettingTrashGrace, value)
	}
	grace("30d")
	if state, why := f.revertsAt(t, until); state != StateRefused {
		t.Errorf("a grace of 30 days: %s, %q", state, why)
	}
	grace("not a duration") // is the default
	if state, why := f.revertsAt(t, until.Add(-time.Second)); state != StateRefused {
		t.Errorf("a grace nobody can read: %s, %q", state, why)
	}
	if state, why := f.revertsAt(t, until); state != StateReverted || !strings.Contains(why, "the original of extra "+mgExtra+" is not in the trash, which is empty: ") {
		t.Errorf("at its end: %s, %q", state, why)
	}
	var kept bool
	well(t, f.st.Pool().QueryRow(context.Background(), `SELECT sourcepath IS NULL AND sourcedeletedat = $2
		FROM com_nalet_katalog_itemextras WHERE id = $1`, mgExtra, noted).Scan(&kept))
	if !kept {
		t.Error("its row does not have it deleted as it was")
	}

	// with a grace of 0 it was unlinked as it was noted
	f, noted, _ = begin()
	f.filmOut(t)
	well(t, os.Remove(f.inTrash(t, "trailer.mov")))
	grace("0")
	if state, why := f.revertsAt(t, noted.Add(-time.Hour)); state != StateRefused {
		t.Errorf("no grace, the clock set back: %s, %q", state, why)
	}
	if state, why := f.revertsAt(t, noted.Add(time.Second)); state != StateReverted {
		t.Errorf("no grace: %s, %q", state, why)
	}
}

// That the grace is over is said of the film where it is, and of a deletion whose time is
// not recorded it is not.
func TestThatTheGraceIsOverIsSaidWhereItIs(t *testing.T) {
	for _, c := range []struct {
		name     string
		do       func(t *testing.T, f *migrationFixture)
		says     string
		over     bool
		reverted bool
	}{
		{"it runs", func(*testing.T, *migrationFixture) {}, "; the trash's grace ends: 20", false, false},
		{"it is over", func(t *testing.T, f *migrationFixture) { f.ages(t, 9) }, "was deleted for good: ", true, false},
		{"no time recorded", func(t *testing.T, f *migrationFixture) {
			f.ages(t, 9)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET deletedat = NULL`)
		}, "; deleted: not recorded; the trash's grace ends: not known", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			f.retired(t)
			well(t, os.Remove(f.inTrash(t, "Film.mkv"))) // the extra's lies there still
			c.do(t, f)
			stands := f.tree(t)
			state, why := f.reverts(t, mgFilm)
			if state != StateRefused || !strings.Contains(why, "its original ") || !strings.Contains(why, c.says) ||
				strings.Contains(why, "grace is over") != c.over || f.tree(t) != stands {
				t.Errorf("Revert: %s, %q; want it to say %q", state, why, c.says)
			}
		})
	}
}

// A deletion of an extra's original with no time recorded is none: the original is
// neither taken for deleted nor given up.
func TestAnExtrasOriginalWithoutATimeIsNotGivenUp(t *testing.T) {
	f := newMigrationFixture(t)
	f.retired(t)
	f.filmOut(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET sourcedeletedat = NULL`)
	back := away(t, trashOfRun(f), true)
	if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "the original of extra "+mgExtra+" is neither at its place nor in the trash") {
		t.Errorf("Revert: %s, %q", state, why)
	}
	back()
	if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, f.inTrash(t, "trailer.mov")) {
		t.Errorf("there again: %s, %q", state, why)
	}
}

// An extra an admin removed once its original was retired is waited for as any other.
func TestARemovedExtrasOriginalIsWaitedFor(t *testing.T) {
	f := newMigrationFixture(t)
	f.retired(t)
	f.filmOut(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET removedat = now(), removedby = 'an admin' WHERE id = $1`, mgExtra)
	well(t, os.RemoveAll(filepath.Join(f.itemDir(mgFilm), "extras")))
	back := away(t, trashOfRun(f), true)
	if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "the original of extra "+mgExtra+": expected in the trash: ") {
		t.Errorf("Revert: %s, %q", state, why)
	}
	back()
	if state, why := f.reverts(t, mgFilm); state != StateReverted || !exists(filepath.Join(f.dir, "extras", "film", "trailer.mov")) {
		t.Errorf("there again: %s, %q", state, why)
	}
}

// Of two extras one alone is out of reach, whichever: it is named, and neither moves.
func TestOneOfTwoExtrasOriginalsOutOfReach(t *testing.T) {
	const second = "e1e1e1e1-0000-4000-8000-00000000000e"
	for _, lacks := range []string{mgExtra, second} {
		f := newMigrationFixture(t)
		old, place := filepath.Join(f.dir, "extras", "film", "teaser.mov"), filepath.Join(f.p.Extras, "film", "teaser.mov")
		librarytest.Write(t, old, []byte("a teaser"))
		size, qh1, err := QH1(old)
		well(t, err)
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, sourcepath, sourcesize, sourceqh1)
			VALUES ($1, $2, 'trailer', 'Teaser', 'api', 'pending', $3, $4, $5)`, second, mgFilm, old, size, qh1)
		u := f.units[mgFilm]
		u.DB.Extras = append(u.DB.Extras, UnitExtra{ID: second, SourcePath: &place})
		f.unit(t, mgFilm, "movie", append(u.Moves, Move{MoveOriginal, old, place}), &u.Guards, u.DB)
		before := f.state(t)
		f.retired(t)
		// the second's goes as the retire job has it go (noteExtra)
		now := time.Now()
		move(t, place, filepath.Join(f.p.ExtraTrashDir(now, second), "moving-01234567", "teaser.mov"))
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET sourcepath = NULL, sourcedeletedat = $2 WHERE id = $1`, second, now)

		name, there := "trailer.mov", second
		if lacks == second {
			name, there = "teaser.mov", mgExtra
		}
		in, aside := f.inTrash(t, name), filepath.Join(f.dir, "aside.mov")
		well(t, os.Rename(in, aside))
		stands := f.tree(t)
		if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "extra "+lacks) || strings.Contains(why, there) || f.tree(t) != stands {
			t.Errorf("%s lacks: %s, %q; nothing moved %v", name, state, why, f.tree(t) == stands)
		}
		well(t, os.Rename(aside, in))
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || f.state(t) != before ||
			content(t, old) != "a teaser" || content(t, filepath.Join(f.dir, "extras", "film", "trailer.mov")) != "a trailer" {
			t.Errorf("%s there again: %s, %q; the database as before %v", name, state, why, f.state(t) == before)
		}
	}
}

// The trash is mounted empty after a stop at any step of a revert, and a pass of the
// retire job runs then: the extra's original is there throughout, and once the trash is
// back the revert ends as one that nothing stopped.
func TestATrashMountedEmptyAfterAnyStopLosesNothing(t *testing.T) {
	begin := func() (f *migrationFixture, before, tree string) {
		f = newMigrationFixture(t)
		before, tree = f.state(t), f.tree(t)
		f.retired(t)
		return f, before, tree
	}
	whole, _, _ := begin()
	waited := 0
	steps := whole.revertDies(t, mgFilm, -1)
	for n, step := range steps {
		f, before, tree := begin()
		f.revertDies(t, mgFilm, n)
		out := exists(fileOf(t, trashOfRun(f), "trailer.mov"))
		well(t, os.MkdirAll(trashOfRun(f), 0o775))
		back := away(t, trashOfRun(f), true)
		state, why := f.reverts(t, mgFilm)
		if out && state != StateRefused || !out && state != StateReverted {
			t.Errorf("stopped at %s, the extra's original in the trash %v: %s, %q", step, out, state, why)
		}
		if state == StateRefused {
			waited++
		}
		f.policy(t, true)
		_, _ = f.retirer().Pass(context.Background())
		f.policy(t, false)
		back()
		if f.copies(t, "a trailer") == 0 {
			t.Fatalf("stopped at %s: the extra's original is nowhere", step)
		}
		if state == StateRefused {
			if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" {
				t.Errorf("stopped at %s, the trash there again: %s, %q", step, state, why)
			}
		}
		if f.state(t) != before || f.tree(t) != tree {
			t.Errorf("stopped at %s: the database as before %v, the tree\n%s\nwant\n%s", step, f.state(t) == before, f.tree(t), tree)
		}
	}
	if waited == 0 {
		t.Errorf("no stop of %q left the extra's original in the trash", steps)
	}
}

// A subtitle file changed in a trash that is mounted empty, another file at its old place:
// the answer names where each is. One that a try before put there is no other file.
func TestAChangedSubtitleFileOutOfReachIsNamed(t *testing.T) {
	f := newMigrationFixture(t)
	f.retired(t)
	f.revertDies(t, mgFilm, 1) // the film is out of the trash
	move(t, f.inTrash(t, "trailer.mov"), filepath.Join(f.p.Extras, "film", "trailer.mov"))
	in, old := f.inTrash(t, "Film.en.srt"), filepath.Join(f.dir, "media", "Film (2020)", "Film.en.srt")
	librarytest.Write(t, in, []byte("a person's own changes"))
	librarytest.Write(t, old, []byte("another file"))
	back := away(t, trashOfRun(f), true)
	state, why := f.reverts(t, mgFilm)
	if state != StateReverted || !strings.Contains(why, "expected in the trash: "+filepath.Dir(filepath.Dir(in))+"; found: no; at its old place: another file: "+old) {
		t.Errorf("Revert: %s, %q; want it to name %s and %s", state, why, in, old)
	}
	if ij := f.journal(t)[mgFilm]; ij.attempts[len(ij.attempts)-1].unit.Reason != why {
		t.Error("the journal does not name it")
	}
	back()
	if content(t, in) != "a person's own changes" || content(t, old) != "another file" {
		t.Error("one of the two is another file now")
	}

	f = stopsAt(t, mgFilm, func(t *testing.T, f *migrationFixture) {
		f.retired(t)
		librarytest.Write(t, f.inTrash(t, "Film.en.srt"), []byte("a person's own changes"))
	}, backDatabase)
	if state, why := f.reverts(t, mgFilm); state != StateReverted || strings.Contains(why, "another file") {
		t.Errorf("put back by a try before: %s, %q", state, why)
	}
}

// The item's record in the library's folder again, after a stop took that folder back to
// staging, is no leftover to be kept aside: the revert is refused, all where it is.
func TestARecordInTheLibraryAgainRefusesARevert(t *testing.T) {
	for _, step := range []string{backDatabase, backCommitted, backPruned} {
		f := stopsAt(t, mgFilm, retiredFilm, step)
		record := filepath.Join(f.itemDir(mgFilm), ItemFile)
		librarytest.Write(t, record, []byte(`{"itemId": "`+mgFilm+`"}`))
		stands, state := f.tree(t), f.state(t)
		if got, why := f.reverts(t, mgFilm); got != StateRefused || why == "" || f.tree(t) != stands || f.state(t) != state {
			t.Errorf("%s: %s, %q; all where it was %v", step, got, why, f.tree(t) == stands)
		}
		well(t, os.RemoveAll(filepath.Dir(record)))
		if got, why := f.reverts(t, mgFilm); got != StateReverted || why != "" || f.state(t) != f.before || f.tree(t) != f.beforeTree {
			t.Errorf("%s, taken away: %s, %q; the database as before %v", step, got, why, f.state(t) == f.before)
		}
	}
}
