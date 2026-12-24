package library

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What comes between a revert that stopped and the next try: the retire job, an admin, a
// file put by a person, a disk that is away, a journal cut in the middle of a line.

// oldPackage is the item's package folder in the store before the library.
func (f *migrationFixture) oldPackage(id string) string {
	return LegacyPackageDir(f.cfg.PackagesRoot, "movie", id)
}

// stopsAt is the unit id adopted, or retired, by adopted, its revert stopped at the first
// step of the name step.
func stopsAt(t *testing.T, id string, adopted func(t *testing.T, f *migrationFixture), step string) *migrationFixture {
	t.Helper()
	begin := func() *migrationFixture {
		f := newMigrationFixture(t)
		f.before, f.beforeTree = f.state(t), f.tree(t)
		adopted(t, f)
		return f
	}
	steps := begin().revertDies(t, id, -1)
	n := slices.IndexFunc(steps, func(s string) bool { return strings.HasPrefix(s, step) })
	if n < 0 {
		t.Fatalf("no step %q in %q", step, steps)
	}
	f := begin()
	f.revertDies(t, id, n)
	return f
}

func adoptedFilm(t *testing.T, f *migrationFixture) { f.adopts(t, mgFilm) }
func retiredFilm(t *testing.T, f *migrationFixture) { f.retired(t) }
func adoptedGone(t *testing.T, f *migrationFixture) { f.adopts(t, mgGone) }

// cleans is the retire job with old package folders due at once.
func (f *migrationFixture) cleans(t *testing.T) *Retirer {
	t.Helper()
	f.policy(t, true)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s8', $1, '0')`, SettingSupersededGrace)
	r := f.retirer()
	r.now = func() time.Time { return time.Now().Add(time.Minute) }
	return r
}

// goesBack has the revert of id come to its end, as nothing had stopped it.
func (f *migrationFixture) goesBack(t *testing.T, id, before, tree string) {
	t.Helper()
	f.policy(t, false)
	if state, why := f.reverts(t, id); state != StateReverted || why != "" || f.state(t) != before || f.tree(t) != tree {
		t.Errorf("again: %s, %q; the database as before %v, the tree\n%s\nwant\n%s", state, why, f.state(t) == before, f.tree(t), tree)
	}
}

// The old package a stopped revert put back is a title's only one. The retire job leaves
// it while the run that has it can't be read, whichever folder on the way can't, and
// while the folder of all runs may be away; it takes none on what it can't tell.
func TestAnOldPackageStaysWhileItsRunCannotBeRead(t *testing.T) {
	for _, what := range []string{"nothing", "units", "run", "migration", "work", "journal", "work, empty", "migration, gone from an empty work"} {
		t.Run(what, func(t *testing.T) {
			f := stopsAt(t, mgGone, adoptedGone, backDatabase)
			pkg := f.oldPackage(mgGone)
			if !exists(pkg) {
				t.Fatal("the old package is not back")
			}
			back := func() {}
			unread := func(path string) {
				fi, err := os.Stat(path)
				well(t, err)
				well(t, os.Chmod(path, 0))
				back = func() { well(t, os.Chmod(path, fi.Mode().Perm())) }
			}
			if os.Geteuid() == 0 && !strings.Contains(what, "empty") {
				t.Skip("root reads all")
			}
			r := f.cleans(t)
			switch what {
			case "units":
				unread(filepath.Join(f.runDir, "units"))
			case "run":
				unread(f.runDir)
			case "migration":
				unread(filepath.Dir(f.runDir))
			case "work":
				unread(f.p.Work)
			case "journal":
				unread(filepath.Join(f.runDir, "journal.jsonl"))
			case "work, empty":
				back = away(t, f.p.Work, true)
			case "migration, gone from an empty work":
				back = away(t, f.p.Work, false)
			}
			_, _ = r.legacyPackages(context.Background(), f.p, Settings{}, r.now())
			back()
			if !exists(pkg) {
				t.Fatal("the title's only package is moved aside")
			}
			_, _ = r.Pass(context.Background())
			if !exists(pkg) {
				t.Fatal("the title's only package is moved aside once all can be read")
			}
			f.goesBack(t, mgGone, f.before, f.beforeTree)
		})
	}
}

// An adoption or a revert whose end the run's journal does not have keeps the package too.
func TestAnOldPackageStaysWhileItsAdoptionIsBegun(t *testing.T) {
	f := newMigrationFixture(t)
	if stays, why := putBackByARevert(f.p, mgGone); stays {
		t.Errorf("no journal: %s", why)
	}
	j, err := OpenJournal(filepath.Join(f.runDir, "journal.jsonl"), time.Now)
	well(t, err)
	defer j.Close()
	well(t, j.Add(JournalEntry{ItemID: mgGone, Op: OpUnit, State: StateReverted}))
	if stays, why := putBackByARevert(f.p, mgGone); stays {
		t.Errorf("reverted: %s", why)
	}
	well(t, j.Add(JournalEntry{ItemID: mgGone, Op: OpMove, State: StateDone}))
	if stays, _ := putBackByARevert(f.p, mgGone); !stays {
		t.Error("one begun does not keep it")
	}
	well(t, j.Add(JournalEntry{ItemID: mgGone, Op: OpUnit, State: StateAdopted}))
	if stays, _ := putBackByARevert(f.p, mgGone); !stays {
		t.Error("one adopted does not keep it")
	}
}

// The retire job takes no old package folder on what it read before: a revert that ran to
// its end since has the title without a version, one that runs holds the title's lock.
// What it leaves so it comes to again in a next pass.
func TestAnOldPackageIsAskedOfRightBeforeItMoves(t *testing.T) {
	t.Run("reverted in between", func(t *testing.T) {
		f := newMigrationFixture(t)
		before, tree := f.state(t), f.tree(t)
		f.adopts(t, mgGone)
		pkg := f.oldPackage(mgGone)
		r := f.cleans(t)
		came := atStep(t, stepLegacy, pkg, func() {
			if state, why := f.reverts(t, mgGone); state != StateReverted || why != "" {
				t.Errorf("Revert: %s, %q", state, why)
			}
		})
		_, _ = r.legacyPackages(context.Background(), f.p, Settings{}, r.now())
		if !came() {
			t.Fatal("not looked at")
		}
		if !exists(filepath.Join(pkg, "hls")) || f.state(t) != before || f.tree(t) != tree {
			t.Errorf("the package put back is there %v; the tree\n%s\nwant\n%s", exists(filepath.Join(pkg, "hls")), f.tree(t), tree)
		}
	})
	t.Run("its lock held", func(t *testing.T) {
		f := newMigrationFixture(t)
		f.adopts(t, mgGone)
		pkg := f.oldPackage(mgGone)
		librarytest.Write(t, filepath.Join(pkg, "manifest.json"), []byte("{}"))
		well(t, os.RemoveAll(f.runDir)) // no run of it: packaged in the library
		r := f.cleans(t)
		tx, err := f.st.Pool().Begin(context.Background())
		well(t, err)
		well(t, LockItem(context.Background(), tx, mgGone))
		if n, err := r.legacyPackages(context.Background(), f.p, Settings{}, r.now()); n != 0 || err != nil || !exists(pkg) {
			t.Errorf("its lock held: %d moved, %v; there %v", n, err, exists(pkg))
		}
		well(t, tx.Rollback(context.Background()))
		if n, err := r.legacyPackages(context.Background(), f.p, Settings{}, r.now()); n != 1 || err != nil || exists(pkg) {
			t.Errorf("a pass later: %d moved, %v; there %v", n, err, exists(pkg))
		}
	})
}

// Whatever file of the title lies in the trash after its revert, the answer and the
// journal name it: nothing else tells whose it is from then on.
func TestARevertNamesWhatStaysInTheTrash(t *testing.T) {
	const theirs = "another file, put here by a person"
	film := func(f *migrationFixture) string { return filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv") }
	sub := func(f *migrationFixture) string { return filepath.Join(f.dir, "media", "Film (2020)", "Film.en.srt") }
	// strayed puts a file into the trash as a late move of the film's does
	strayed := func(t *testing.T, f *migrationFixture, name, b string) string {
		in := filepath.Join(f.p.TrashDir(time.Now(), IDOf(mgFilm+":source")), "moving-01234567", name)
		librarytest.Write(t, in, []byte(b))
		return in
	}
	for _, c := range []struct {
		name  string
		f     func(t *testing.T) *migrationFixture
		wrong func(t *testing.T, f *migrationFixture) (stays string)
		says  []string
	}{
		{"a copy of the film, the film where it was", func(t *testing.T) *migrationFixture { return stopsAt(t, mgFilm, retiredFilm, backDatabase) },
			func(t *testing.T, f *migrationFixture) string { return strayed(t, f, "Film.mkv", content(t, film(f))) }, nil},
		{"another name of the film's, the film where it was", func(t *testing.T) *migrationFixture { return stopsAt(t, mgFilm, adoptedFilm, backDatabase) },
			func(t *testing.T, f *migrationFixture) string { return strayed(t, f, "Film.nfo", theirs) }, nil},
		{"a film changed since, another where it was", func(t *testing.T) *migrationFixture { return stopsAt(t, mgFilm, adoptedFilm, backDatabase) },
			func(t *testing.T, f *migrationFixture) string {
				in := strayed(t, f, "Film.mkv", "the film, its tags edited")
				librarytest.Write(t, film(f), []byte(theirs))
				return in
			}, []string{"not the file recorded"}},
		{"a subtitle file changed since, another where it was", func(t *testing.T) *migrationFixture {
			f := newMigrationFixture(t)
			f.retired(t)
			return f
		}, func(t *testing.T, f *migrationFixture) string {
			in := f.inTrash(t, "Film.en.srt")
			librarytest.Write(t, in, []byte("a person's own changes"))
			librarytest.Write(t, sub(f), []byte(theirs))
			return in
		}, nil},
		{"a subtitle file changed since, another at its place", func(t *testing.T) *migrationFixture {
			f := newMigrationFixture(t)
			f.retired(t)
			return f
		}, func(t *testing.T, f *migrationFixture) string {
			in := f.inTrash(t, "Film.en.srt")
			librarytest.Write(t, in, []byte("a person's own changes"))
			librarytest.Write(t, filepath.Join(f.p.Arrivals, "Film (2020)", "Film.en.srt"), []byte(theirs))
			return in
		}, []string{"told by its name alone"}},
		{"the subtitle file itself, another where it was", func(t *testing.T) *migrationFixture {
			f := newMigrationFixture(t)
			f.retired(t)
			return f
		}, func(t *testing.T, f *migrationFixture) string {
			librarytest.Write(t, sub(f), []byte(theirs))
			return f.inTrash(t, "Film.en.srt")
		}, []string{"at its old place: another file: "}},
		{"another trailer beside the extra's", func(t *testing.T) *migrationFixture {
			f := newMigrationFixture(t)
			f.retired(t)
			return f
		}, func(t *testing.T, f *migrationFixture) string {
			return inOtherMove(t, f.inTrash(t, "trailer.mov"), "00000000", "trailer.mov", theirs)
		}, []string{"extra " + mgExtra}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := c.f(t)
			in := c.wrong(t, f)
			was := content(t, in)
			state, why := f.reverts(t, mgFilm)
			if state != StateReverted || strings.Count(why, in) != 1 {
				t.Errorf("Revert: %s, %q; want it to name %s once", state, why, in)
			}
			for _, says := range c.says {
				if !strings.Contains(why, says) {
					t.Errorf("Revert: %q; want it to say %q", why, says)
				}
			}
			if !exists(in) || content(t, in) != was {
				t.Errorf("%s is not there as it was", in)
			}
			ij := f.journal(t)[mgFilm]
			if last := ij.attempts[len(ij.attempts)-1].unit; last.State != StateReverted || !strings.Contains(last.Reason, in) {
				t.Errorf("the journal ends with %+v", last)
			}
		})
	}
}

// Where no quick hash is recorded a size tells no film from another file: one of them in
// the trash and one where it belongs, or was, is for a person to tell; one alone is taken,
// and the answer says by what.
func TestASizeAloneTellsNoFilm(t *testing.T) {
	unhashed := func(t *testing.T, f *migrationFixture) {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET qh1 = NULL`)
		u := f.units[mgFilm]
		u.DB.Sources[0].QH1 = nil
		f.unit(t, mgFilm, "movie", u.Moves, &u.Guards, u.DB)
	}
	zeros := string(make([]byte, len("the original of "+mgFilm)))
	for _, at := range []string{"media/Film (2020)/Film.mkv", "place"} {
		f := newMigrationFixture(t)
		f.retired(t)
		unhashed(t, f)
		path := filepath.Join(f.dir, at)
		if at == "place" {
			path = filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv")
		}
		in := f.inTrash(t, "Film.mkv")
		librarytest.Write(t, path, []byte(zeros))
		stands := f.tree(t)
		state, why := f.reverts(t, mgFilm)
		if state != StateRefused || !strings.Contains(why, in) || !strings.Contains(why, path) || !strings.Contains(why, "no quick hash recorded") ||
			f.tree(t) != stands {
			t.Errorf("another at %s: %s, %q", at, state, why)
		}
		well(t, os.Remove(path))
		if state, why := f.reverts(t, mgFilm); state != StateReverted || !strings.Contains(why, "told by its name and size alone") {
			t.Errorf("taken away: %s, %q", state, why)
		}
	}
	f := stopsAt(t, mgFilm, func(t *testing.T, f *migrationFixture) { f.retired(t); unhashed(t, f) }, backDatabase)
	old := filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv")
	if state, why := f.reverts(t, mgFilm); state != StateReverted ||
		!strings.Contains(why, "told by its name and size alone, no quick hash recorded: "+old) {
		t.Errorf("where it was alone: %s, %q", state, why)
	}
}

// A trash that can't be read holds up no revert whose files are back already: the answer
// says that nobody knows what lies there.
func TestATrashThatIsAwayHoldsUpNoFileThatIsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads all")
	}
	f := stopsAt(t, mgFilm, retiredFilm, backDatabase)
	trash := filepath.Join(f.p.Work, WorkTrash)
	well(t, os.Chmod(trash, 0))
	defer func() { _ = os.Chmod(trash, 0o775) }()
	if state, why := f.reverts(t, mgFilm); state != StateReverted || !strings.Contains(why, "lies in the trash cannot be told: ") {
		t.Errorf("Revert: %s, %q", state, why)
	}
}

// A trash that is not there, or is mounted empty, once the film is out of it says nothing
// of the subtitle file that lies in it still: the first refuses, the second is named.
func TestATrashThatIsAwayHasTheSubtitleFileStill(t *testing.T) {
	for _, empty := range []bool{false, true} {
		f := newMigrationFixture(t)
		before := f.state(t)
		f.retired(t)
		f.revertDies(t, mgFilm, 1)
		f.inTrash(t, "Film.en.srt")
		// the extra's original out of it too: the subtitle file alone is in question
		trailer := filepath.Join(f.p.Extras, "film", "trailer.mov")
		move(t, f.inTrash(t, "trailer.mov"), trailer)
		back := away(t, filepath.Join(f.p.Work, WorkTrash), empty)
		state, why := f.reverts(t, mgFilm)
		if empty {
			if state != StateReverted || !strings.Contains(why, "which is empty: it was deleted for good, or the disk of ") {
				t.Errorf("mounted empty: %s, %q", state, why)
			}
			continue
		}
		if state != StateRefused || !strings.Contains(why, "is in the trash cannot be told: ") {
			t.Fatalf("away: %s, %q", state, why)
		}
		back()
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || f.state(t) != before {
			t.Errorf("there again: %s, %q; the database as before %v", state, why, f.state(t) == before)
		}
	}
	// all back where they were: the answer says that nobody looked
	f := stopsAt(t, mgFilm, retiredFilm, backDatabase)
	defer away(t, filepath.Join(f.p.Work, WorkTrash), false)()
	if state, why := f.reverts(t, mgFilm); state != StateReverted || !strings.Contains(why, "in the trash cannot be told: ") {
		t.Errorf("all back: %s, %q", state, why)
	}
}

// A film changed where it was, once a stopped revert put it back, is taken as it is: it
// was not retired, and nothing else is the film.
func TestAFilmChangedWhereItWasStaysThere(t *testing.T) {
	f := stopsAt(t, mgFilm, adoptedFilm, backDatabase)
	old := filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv")
	librarytest.Write(t, old, []byte("the film, its tags edited"))
	state, why := f.reverts(t, mgFilm)
	if state != StateReverted || !strings.Contains(why, old+": not the file recorded") || content(t, old) != "the film, its tags edited" {
		t.Errorf("Revert: %s, %q", state, why)
	}
}

// A file at one of the adoption's places again, once the database is as it was, is not
// over: the journal's last line is not written over it.
func TestARevertIsNotOverWhileAFileIsInTheLibrary(t *testing.T) {
	f := stopsAt(t, mgFilm, adoptedFilm, backCommitted)
	place := filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv")
	librarytest.Write(t, place, []byte("another"))
	if state, why := f.reverts(t, mgFilm); state != StateRefused || !exists(place) {
		t.Errorf("Revert: %s, %q", state, why)
	}
	well(t, os.Remove(place))
	if state, why := f.reverts(t, mgFilm); state != StateReverted {
		t.Errorf("taken away: %s, %q", state, why)
	}
}

// An extra registered at the old place of the title's own since is found before anything
// moves: the catalog takes no file for two extras. So after a stop.
func TestAnExtraRegisteredAtAnOldPlaceIsNamed(t *testing.T) {
	const again = "99999999-0000-4000-8000-000000000009"
	for _, stopped := range []bool{false, true} {
		var f *migrationFixture
		if stopped {
			f = stopsAt(t, mgFilm, adoptedFilm, backDatabase)
		} else {
			f = newMigrationFixture(t)
			f.adopts(t, mgFilm)
		}
		old := filepath.Join(f.dir, "extras", "film", "trailer.mov")
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, sourcepath)
			VALUES ($1, $2, 'trailer', 'Again', 'scanner', 'pending', $3)`, again, mgGone, old)
		stands := f.tree(t)
		if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, again) || !strings.Contains(why, old) || f.tree(t) != stands {
			t.Errorf("stopped %v: %s, %q; all where it was %v", stopped, state, why, f.tree(t) == stands)
		}
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET removedat = now() WHERE id = $1`, again)
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" {
			t.Errorf("stopped %v, that one removed: %s, %q", stopped, state, why)
		}
	}
}

// What is written into the title's folder after a stop took it back to staging refuses no
// next try, and is kept beside the run's journal. A folder with anything else in it does.
func TestWhatIsWrittenAfterAStopIsKept(t *testing.T) {
	for _, step := range []string{backDatabase, backCommitted, backPruned} {
		for _, retired := range []bool{false, true} {
			adopted := map[bool]func(*testing.T, *migrationFixture){false: adoptedFilm, true: retiredFilm}[retired]
			f := stopsAt(t, mgFilm, adopted, step)
			folder := f.itemDir(mgFilm)
			if exists(folder) {
				t.Fatalf("%s: its folder is in the library", step)
			}
			event, err := WriteEvent(folder, Event{ID: IDOf("extra-removed:" + mgExtra), At: time.Now().UTC().Truncate(time.Second),
				By: "an admin", Kind: EventExtraRemoved, ExtraID: mgExtra})
			well(t, err)
			was := content(t, filepath.Join(event, EventFile))
			rel, err := filepath.Rel(folder, event)
			well(t, err)
			film := filepath.Join(folder, "versions", "one", "original.mkv")
			librarytest.Write(t, film, []byte("a film"))
			stands := f.tree(t)
			if state, why := f.reverts(t, mgFilm); state != StateRefused || f.tree(t) != stands ||
				step == backDatabase && !strings.Contains(why, film) {
				t.Errorf("%s, a film in it: %s, %q", step, state, why)
			}
			well(t, os.RemoveAll(filepath.Join(folder, "versions")))
			state, why := f.reverts(t, mgFilm)
			kept := filepath.Join(f.runDir, "since", mgFilm, "1")
			if state != StateReverted || !strings.Contains(why, kept) || exists(folder) {
				t.Errorf("%s, retired %v: %s, %q; its folder in the library %v", step, retired, state, why, exists(folder))
			}
			if at := filepath.Join(kept, rel, EventFile); !exists(at) || content(t, at) != was {
				t.Errorf("%s, retired %v: the event is not kept: %v", step, retired, files(t, f.runDir))
			}
			if !exists(filepath.Join(f.stagedDir(mgFilm), ItemFile)) {
				t.Errorf("%s: the staged folder is gone", step)
			}
		}
	}
	f := stopsAt(t, mgFilm, adoptedFilm, backDatabase)
	well(t, os.MkdirAll(filepath.Join(f.itemDir(mgFilm), "events"), 0o775))
	if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || exists(f.itemDir(mgFilm)) {
		t.Errorf("empty folders: %s, %q", state, why)
	}
}

// Two stops, something written after each: both are kept.
func TestWhatIsWrittenAfterEachStopIsKept(t *testing.T) {
	f := stopsAt(t, mgFilm, adoptedFilm, backDatabase)
	for n, name := range []string{"1", "2"} {
		librarytest.Write(t, filepath.Join(f.itemDir(mgFilm), "events", name, EventFile), []byte(name))
		if n == 0 {
			f.revertDies(t, mgFilm, 0)
		}
	}
	state, why := f.reverts(t, mgFilm)
	for _, name := range []string{"1", "2"} {
		if at := filepath.Join(f.runDir, "since", mgFilm, name, "events", name, EventFile); state != StateReverted || !exists(at) ||
			!strings.Contains(why, filepath.Join("since", mgFilm, name)) {
			t.Errorf("Revert: %s, %q; %s there %v", state, why, at, exists(at))
		}
	}
}

// An extra an admin removed, its folder deleted since, and an extra's original the trash
// was purged of come back for nobody: they are named, and the film goes back without.
// The catalog has the purged one deleted still.
func TestAnExtraThatIsGoneStopsNoFilm(t *testing.T) {
	film := func(f *migrationFixture) string { return filepath.Join(f.dir, "media", "Film (2020)", "Film.mkv") }
	was := content(t, film(newMigrationFixture(t)))
	extra := func(t *testing.T, f *migrationFixture) (path string, deleted, removed bool) {
		var at *string
		well(t, f.st.Pool().QueryRow(context.Background(), `SELECT sourcepath, sourcedeletedat IS NOT NULL, removedat IS NOT NULL
			FROM com_nalet_katalog_itemextras WHERE id = $1`, mgExtra).Scan(&at, &deleted, &removed))
		return deref(at), deleted, removed
	}
	removes := func(t *testing.T, f *migrationFixture) {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET removedat = now(), removedby = 'an admin' WHERE id = $1`, mgExtra)
		well(t, os.RemoveAll(filepath.Join(f.itemDir(mgFilm), "extras")))
	}
	purges := func(t *testing.T, f *migrationFixture) {
		well(t, os.Remove(f.inTrash(t, "trailer.mov")))
		f.ages(t, 9)
	}
	t.Run("removed", func(t *testing.T) {
		f := newMigrationFixture(t)
		f.adopts(t, mgFilm)
		well(t, os.RemoveAll(filepath.Join(f.itemDir(mgFilm), "extras")))
		if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "it is not there, nor at its old place") {
			t.Errorf("its folder gone, not removed: %s, %q", state, why)
		}
		removes(t, f)
		state, why := f.reverts(t, mgFilm)
		if _, _, removed := extra(t, f); state != StateReverted || !strings.Contains(why, "extra "+mgExtra) || !removed || content(t, film(f)) != was {
			t.Errorf("Revert: %s, %q; removed still %v", state, why, removed)
		}
	})
	t.Run("removed, its original away too", func(t *testing.T) {
		f := newMigrationFixture(t)
		f.adopts(t, mgFilm)
		well(t, os.Remove(filepath.Join(f.p.Extras, "film", "trailer.mov")))
		if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "is neither at its place nor in the trash") {
			t.Errorf("not removed: %s, %q", state, why)
		}
		removes(t, f)
		state, why := f.reverts(t, mgFilm)
		if _, deleted, _ := extra(t, f); state != StateReverted || deleted || !strings.Contains(why, "the original of extra "+mgExtra) || content(t, film(f)) != was {
			t.Errorf("Revert: %s, %q; said deleted %v", state, why, deleted)
		}
	})
	t.Run("its trash away after a stop", func(t *testing.T) {
		f := newMigrationFixture(t)
		before := f.state(t)
		f.retired(t)
		f.revertDies(t, mgFilm, 1)
		f.inTrash(t, "trailer.mov")
		back := away(t, filepath.Join(f.p.Work, WorkTrash), false)
		if state, why := f.reverts(t, mgFilm); state != StateRefused || !strings.Contains(why, "is in the trash cannot be told: ") {
			t.Errorf("Revert: %s, %q", state, why)
		}
		back()
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || f.state(t) != before {
			t.Errorf("there again: %s, %q; the database as before %v", state, why, f.state(t) == before)
		}
	})
	t.Run("purged, another of its name in the trash", func(t *testing.T) {
		f := newMigrationFixture(t)
		f.retired(t)
		its := f.inTrash(t, "trailer.mov")
		other := inOtherMove(t, its, "00000000", "trailer.mov", "another")
		well(t, os.Remove(its))
		f.ages(t, 9)
		state, why := f.reverts(t, mgFilm)
		if path, deleted, _ := extra(t, f); state != StateReverted || strings.Count(why, other) != 1 || path != "" || !deleted || !exists(other) {
			t.Errorf("Revert: %s, %q; the extra's original at %q, deleted %v", state, why, path, deleted)
		}
	})
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "purged", true: "purged after a stop"}[stopped], func(t *testing.T) {
			f := newMigrationFixture(t)
			f.retired(t)
			if stopped {
				// the film out of the trash, the extra's original in it still
				f.revertDies(t, mgFilm, 1)
				if exists(f.inTrash(t, "trailer.mov")); exists(filepath.Join(f.p.Work, WorkTrash, "Film.mkv")) {
					t.Fatal("the film is in the trash")
				}
			}
			purges(t, f)
			state, why := f.reverts(t, mgFilm)
			path, deleted, _ := extra(t, f)
			if state != StateReverted || !strings.Contains(why, "the original of extra "+mgExtra) || path != "" || !deleted || content(t, film(f)) != was {
				t.Errorf("Revert: %s, %q; the extra's original at %q, deleted %v", state, why, path, deleted)
			}
		})
	}
}

// unlinkedDisk has a filesystem of no rename that overwrites nothing, as the client of a
// network share has none, and, unless links, of no second name either.
func unlinkedDisk(t *testing.T, links bool) {
	t.Helper()
	if !links {
		noSecondName(t)
	}
	renameNew = func(from, to string) error {
		return &os.LinkError{Op: "renameat2", Old: from, New: to, Err: syscall.EINVAL}
	}
	t.Cleanup(func() { linkFile, renameNew = os.Link, renameOverNothing })
}

// A run is adopted and reverted on a share without that rename as on any other: a file
// goes by a second name, a folder, which gets none, by a rename that overwrites no file.
func TestAShareWithoutThatRenameAdoptsAndReverts(t *testing.T) {
	for _, c := range theUnits {
		t.Run(c.name, func(t *testing.T) {
			plain := c.of(t)
			c.adopted(t, plain)
			adopted := plain.tree(t)
			if state, why := plain.reverts(t, c.item); state != StateReverted {
				t.Fatalf("on any other: %s, %q", state, why)
			}
			tree := noPlans(plain.tree(t))
			f := c.of(t)
			before := f.stateOf(t, c.item)
			unlinkedDisk(t, true)
			c.adopted(t, f)
			names := func(tree string) string { // a move's folder has a name of its own
				var out []string
				for _, line := range strings.Split(tree, "\n") {
					out = append(out, filepath.Base(line))
				}
				slices.Sort(out)
				return strings.Join(out, "\n")
			}
			if names(f.tree(t)) != names(adopted) {
				t.Errorf("adopted:\n%s\nwant\n%s", f.tree(t), adopted)
			}
			if state, why := f.reverts(t, c.item); state != StateReverted || why != "" || f.stateOf(t, c.item) != before || noPlans(f.tree(t)) != tree {
				t.Errorf("Revert: %s, %q; the database as before %v, the tree\n%s\nwant\n%s", state, why, f.stateOf(t, c.item) == before, f.tree(t), tree)
			}
		})
	}
}

// Another user's file on such a share moves by nothing that could overwrite another: its
// adoption is refused with the reason, all as it was.
func TestAFileThatCannotMoveSafelyIsNotMoved(t *testing.T) {
	f := newMigrationFixture(t)
	before, tree := f.state(t), f.tree(t)
	unlinkedDisk(t, false)
	rep, err := f.migration(t).Adopt(context.Background(), []string{mgFilm})
	if err != nil || rep.Failed != 1 || !strings.Contains(rep.Units[0].Reason, "hard link: operation not permitted") ||
		!strings.Contains(rep.Units[0].Reason, "by hand") || f.state(t) != before || f.tree(t) != tree {
		t.Errorf("Adopt: %+v, %v; the tree\n%s\nwant\n%s", rep, err, f.tree(t), tree)
	}
}

// renameInto overwrites nothing that comes to the place after it looked, and finishes a
// move that stopped with the file under both its names.
func TestRenameIntoOverwritesNothing(t *testing.T) {
	theirs := func(to string) { well(t, os.WriteFile(to, []byte("theirs"), 0o644)) }
	for _, c := range []struct {
		name string
		set  func(to string)
	}{
		{"the rename", func(to string) {
			renameNew = func(from, to string) error { theirs(to); return renameOverNothing(from, to) }
		}},
		{"the link", func(to string) {
			unlinkedDisk(t, true)
			linkFile = func(from, to string) error { theirs(to); return os.Link(from, to) }
		}},
		{"neither", func(to string) {
			unlinkedDisk(t, false)
			linkFile = func(from, to string) error { theirs(to); return syscall.EPERM }
		}},
	} {
		dir := t.TempDir()
		in, to := filepath.Join(dir, "in"), filepath.Join(dir, "sub", "to")
		well(t, os.WriteFile(in, []byte("the film"), 0o644))
		c.set(to)
		err := renameInto(in, to)
		linkFile, renameNew = os.Link, renameOverNothing
		if err == nil || !exists(in) || content(t, in) != "the film" || content(t, to) != "theirs" {
			t.Errorf("%s: %v; the film there %v, theirs %q", c.name, err, exists(in), content(t, to))
		}
	}
	dir := t.TempDir()
	in, to := filepath.Join(dir, "in"), filepath.Join(dir, "to")
	well(t, os.WriteFile(in, []byte("the film"), 0o644))
	well(t, os.Link(in, to))
	if err := renameInto(in, to); err != nil || exists(in) || content(t, to) != "the film" {
		t.Errorf("under both names: %v; the first there %v", err, exists(in))
	}
	// one name, by two ways to it, is not two
	well(t, os.Mkdir(filepath.Join(dir, "a"), 0o755))
	well(t, os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "b")))
	well(t, os.WriteFile(filepath.Join(dir, "a", "film"), []byte("the film"), 0o644))
	well(t, os.Link(filepath.Join(dir, "a", "film"), filepath.Join(dir, "a", "its other name")))
	if in := filepath.Join(dir, "a", "single"); os.WriteFile(in, nil, 0o644) != nil || twoNames(in, filepath.Join(dir, "a", "SINGLE")) {
		t.Error("one name in two cases is taken for two")
	}
	if err := renameInto(filepath.Join(dir, "a", "film"), filepath.Join(dir, "b", "film")); err == nil || !exists(filepath.Join(dir, "a", "film")) {
		t.Errorf("one name by two ways: %v; there %v", err, exists(filepath.Join(dir, "a", "film")))
	}
}

// A stop between the second name of a file and the end of its first is gone on with: out
// of the trash, and back where it was.
func TestARevertGoesOnWithAFileUnderBothNames(t *testing.T) {
	for _, c := range []struct {
		name string
		two  func(t *testing.T, f *migrationFixture)
	}{
		{"in the trash and at its place", func(t *testing.T, f *migrationFixture) {
			for name, place := range map[string]string{"Film.mkv": filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv"),
				"Film.en.srt": filepath.Join(f.p.Arrivals, "Film (2020)", "Film.en.srt"),
				"trailer.mov": filepath.Join(f.p.Extras, "film", "trailer.mov")} {
				well(t, os.MkdirAll(filepath.Dir(place), 0o775))
				well(t, os.Link(f.inTrash(t, name), place))
			}
		}},
		{"in the trash and where it was", func(t *testing.T, f *migrationFixture) {
			for name, old := range map[string]string{"Film.mkv": "media/Film (2020)/Film.mkv", "Film.en.srt": "media/Film (2020)/Film.en.srt",
				"trailer.mov": "extras/film/trailer.mov"} {
				well(t, os.MkdirAll(filepath.Dir(filepath.Join(f.dir, old)), 0o775))
				well(t, os.Link(f.inTrash(t, name), filepath.Join(f.dir, old)))
			}
		}},
		{"at its place and where it was", func(t *testing.T, f *migrationFixture) {
			f.revertDies(t, mgFilm, 3) // all out of the trash
			for old, place := range map[string]string{"media/Film (2020)/Film.mkv": filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv"),
				"media/Film (2020)/Film.en.srt": filepath.Join(f.p.Arrivals, "Film (2020)", "Film.en.srt"),
				"extras/film/trailer.mov":       filepath.Join(f.p.Extras, "film", "trailer.mov")} {
				well(t, os.MkdirAll(filepath.Dir(filepath.Join(f.dir, old)), 0o775))
				well(t, os.Link(place, filepath.Join(f.dir, old)))
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			before, tree := f.state(t), f.tree(t)
			f.retired(t)
			c.two(t, f)
			f.goesBack(t, mgFilm, before, tree)
		})
	}
}

// A line of the journal a stop cut in the middle is ended before the next is written, and
// skipped by who reads: it swallows none. Who only reads ends nothing.
func TestACutLineSwallowsNoneAfterIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	open := func() *Journal {
		j, err := OpenJournal(path, time.Now)
		well(t, err)
		return j
	}
	j := open()
	well(t, j.Add(JournalEntry{ItemID: "a", Op: OpUnit, State: StateAdopted}))
	well(t, j.Add(JournalEntry{ItemID: "b", Op: OpUnit, State: StateAdopted}))
	well(t, j.Close())
	b, err := os.ReadFile(path)
	well(t, err)
	cut := b[:len(b)-20]
	well(t, os.WriteFile(path, cut, 0o664))
	j = open()
	if now, _ := os.ReadFile(path); !bytes.Equal(now, cut) {
		t.Errorf("read alone, it holds\n%s", now)
	}
	well(t, j.Add(JournalEntry{ItemID: "a", Op: OpUnit, State: StateReverted}))
	well(t, j.Add(JournalEntry{ItemID: "c", Op: OpUnit, State: StateAdopted}))
	well(t, j.Close())
	j = open()
	defer j.Close()
	items := j.items()
	if items["a"].state() != StateReverted || items["b"].state() != "" || items["c"].state() != StateAdopted {
		t.Errorf("a %q, b %q, c %q", items["a"].state(), items["b"].state(), items["c"].state())
	}
	// only the end of the line cut
	whole := b[:len(b)-1]
	well(t, os.WriteFile(path, whole, 0o664))
	j = open()
	defer j.Close()
	well(t, j.Add(JournalEntry{ItemID: "c", Op: OpUnit, State: StateAdopted}))
	if items := open().items(); items["b"].state() != StateAdopted || items["c"].state() != StateAdopted {
		t.Errorf("its end alone cut: b %q, c %q", items["b"].state(), items["c"].state())
	}
}

// A revert whose journal a stop cut in the middle of a line has its end in it, once it is
// gone on with: the unit may be adopted again.
func TestARevertWhoseJournalIsCutEndsInIt(t *testing.T) {
	for _, step := range []string{backCleaned, backDatabase, backCommitted, backPruned} {
		f := stopsAt(t, mgFilm, retiredFilm, step)
		path := filepath.Join(f.runDir, "journal.jsonl")
		b, err := os.ReadFile(path)
		well(t, err)
		well(t, os.WriteFile(path, b[:len(b)-20], 0o664))
		if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" {
			t.Errorf("%s: %s, %q", step, state, why)
		}
		if state := f.journal(t)[mgFilm].state(); state != StateReverted {
			t.Errorf("%s: the journal has it %q", step, state)
		}
		if rep, err := f.migration(t).Adopt(context.Background(), []string{mgFilm}); err != nil || rep.Adopted != 1 {
			t.Errorf("%s, adopted again: %+v, %v", step, rep, err)
		}
	}
}

// Each move a revert undoes is in the journal once, wherever it stopped.
func TestEachMoveUndoneIsJournaledOnce(t *testing.T) {
	for _, step := range []string{backMoved, backJournaled, backDatabase} {
		f := stopsAt(t, mgFilm, retiredFilm, step)
		if state, why := f.reverts(t, mgFilm); state != StateReverted {
			t.Fatalf("%s: %s, %q", step, state, why)
		}
		times := map[string]int{}
		attempts := f.journal(t)[mgFilm].attempts
		for _, e := range attempts[len(attempts)-1].entries {
			if e.Op == OpMove && e.State == StateReverted {
				times[e.From]++
			}
		}
		if len(times) == 0 {
			t.Errorf("%s: no move of it", step)
		}
		for from, n := range times {
			if n != 1 {
				t.Errorf("%s: %s: %d times", step, from, n)
			}
		}
	}
}

// What an admin is told of a file that has to be put back by hand names why, and whose it
// is.
func TestAFileToBePutBackByHandSaysWhy(t *testing.T) {
	unlinkedDisk(t, false)
	dir := t.TempDir()
	in, place := filepath.Join(dir, "in.mkv"), filepath.Join(dir, "place.mkv")
	well(t, os.WriteFile(in, []byte("the film"), 0o644))
	err := putIn(in, place, dir)
	for _, says := range []string{"to be put back by hand", "hard link: operation not permitted", "owner: user "} {
		if !errors.Is(err, errNoLink) || !strings.Contains(err.Error(), says) {
			t.Errorf("it says %v; want %q in it", err, says)
		}
	}
	if strings.Contains(err.Error(), "no hard links on its file system") {
		t.Errorf("it says %v", err)
	}
}
