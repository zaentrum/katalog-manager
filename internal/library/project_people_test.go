package library

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// allPeopleBehind marks the fixture's people behind.
func (c *retryCatalog) allPeopleBehind(t *testing.T) {
	t.Helper()
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_people SET libraryprojectedat = NULL`)
}

// peopleBehind is how many of the fixture's credited people the catalog marks
// behind.
func (c *retryCatalog) peopleBehind(t *testing.T) int {
	t.Helper()
	return storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_people
		WHERE id IN ($1, $2, $3) AND (libraryprojectedat IS NULL OR modifiedat > libraryprojectedat)`, fxAda, fxBen, fxCy)
}

// deletedPeople removes Cy and Ben from the catalog, an hour apart.
func (c *retryCatalog) deletedPeople(t *testing.T) {
	t.Helper()
	storetest.Exec(t, c.st, `DELETE FROM com_nalet_katalog_people WHERE id IN ($1, $2)`, fxCy, fxBen)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby, deletedat) VALUES
		($1, 'person', 'Cy', 'test', '2026-09-10 10:00:00'), ($2, 'person', 'Ben', 'test', '2026-09-10 11:00:00')`, fxCy, fxBen)
}

// atLook calls then as the pass looks at the time for the nth time: a pass with
// no title behind looks once before the titles, once before the people, and
// once for each person it writes.
func (c *retryCatalog) atLook(n int, then func()) {
	looks := 0
	c.p.now = func() time.Time {
		if looks++; looks == n {
			then()
		}
		return c.at
	}
}

// filesUnder are the files under dir, if it is there.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

func makeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func removeAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// The empty mount point of a volume that is not mounted is not the library:
// nothing is written into it, and nothing is noted as written.
func TestAnEmptyMountPointIsNotTheLibrary(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	away := c.paths.Root + ".away"
	moveTo(t, c.paths.Root, away)
	makeDir(t, c.paths.Root)
	if _, _, err := c.pass(t); err == nil {
		t.Error("a pass over an empty mount point with nothing behind says nothing")
	}
	c.change(t, fxFilm)
	c.allPeopleBehind(t)
	for range 2 {
		items, people, err := c.pass(t)
		if err == nil || items != 0 || people != 0 {
			t.Errorf("a pass into an empty mount point: %d titles, %d people, %v", items, people, err)
		}
		c.later()
	}
	if f := filesUnder(t, c.paths.Root); len(f) != 0 {
		t.Errorf("written into the mount point: %v", f)
	}
	if n := c.peopleBehind(t); n != 3 || !c.behind(t, fxFilm) {
		t.Errorf("noted as written: %d people behind, the film behind %v", n, c.behind(t, fxFilm))
	}
	removeAll(t, c.paths.Root)
	moveTo(t, away, c.paths.Root)
	if _, people, err := c.pass(t); err != nil || people != 3 || c.behind(t, fxFilm) {
		t.Errorf("the volume back: %d people, %v, the film behind %v", people, err, c.behind(t, fxFilm))
	}
}

// A library with no title recorded in it may be empty: it is the library.
func TestANewEmptyLibraryIsTheLibrary(t *testing.T) {
	c := newRetryCatalog(t)
	removeAll(t, c.paths.Root)
	makeDir(t, c.paths.Root)
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_items SET recordedat = NULL`)
	if _, _, err := c.pass(t); err != nil {
		t.Errorf("a pass over a new, empty library: %v", err)
	}
}

// A library of movies alone, or of series alone, is the library.
func TestALibraryOfOneKindIsTheLibrary(t *testing.T) {
	for _, only := range []string{MoviesDir, SeriesDir} {
		c := newRetryCatalog(t)
		other := SeriesDir
		if only == SeriesDir {
			other = MoviesDir
		}
		removeAll(t, filepath.Join(c.paths.Root, other))
		c.allPeopleBehind(t)
		if _, people, err := c.pass(t); err != nil || people != 3 {
			t.Errorf("a library of %s/ alone: %d people, %v", only, people, err)
		}
	}
}

// A person whose write fails because the library went is not held back for
// it: they are written as soon as it is there again.
func TestALibraryThatGoesUnderAWriteHoldsNoPersonBack(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	c.allPeopleBehind(t)
	away := c.paths.Root + ".away"
	c.atLook(3, func() {
		moveTo(t, c.paths.Root, away)
		if err := os.WriteFile(c.paths.Root, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if _, people, err := c.pass(t); err == nil || people != 0 {
		t.Errorf("a pass the library left: %d people, %v", people, err)
	}
	removeAll(t, c.paths.Root)
	moveTo(t, away, c.paths.Root)
	if _, people, err := c.pass(t); err != nil || people != 3 {
		t.Errorf("the library back: %d people, %v", people, err)
	}
}

// The library goes between the titles and the people: no person is written
// into what is left where it was.
func TestAPersonIsNotWrittenOnceTheLibraryIsGone(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	c.allPeopleBehind(t)
	c.atLook(2, func() {
		moveTo(t, c.paths.Root, c.paths.Root+".away")
		makeDir(t, c.paths.Root)
	})
	if _, people, err := c.pass(t); err == nil || people != 0 {
		t.Errorf("a pass the library left: %d people, %v", people, err)
	}
	if f := filesUnder(t, c.paths.Root); len(f) != 0 {
		t.Errorf("written into the mount point: %v", f)
	}
	if n := c.peopleBehind(t); n != 3 {
		t.Errorf("%d people behind", n)
	}
}

// The library's folder goes while a person is written, and the write makes it
// again: that person is not noted as written, and the folder made is not the
// library.
func TestAPersonWrittenAsTheLibraryGoesIsNotNotedAsWritten(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	c.allPeopleBehind(t)
	c.atLook(3, func() { moveTo(t, c.paths.Root, c.paths.Root+".away") })
	if _, people, err := c.pass(t); err == nil || people != 0 {
		t.Errorf("a pass the library left: %d people, %v", people, err)
	}
	made := filesUnder(t, c.paths.Root)
	if len(made) == 0 {
		t.Fatal("the test needs the write to make the folder again")
	}
	c.later()
	if _, people, err := c.pass(t); err == nil || people != 0 {
		t.Errorf("a pass over the folder the write made: %d people, %v", people, err)
	}
	if now := filesUnder(t, c.paths.Root); len(now) != len(made) {
		t.Errorf("written there since: %v", now)
	}
	if n := c.peopleBehind(t); n != 3 {
		t.Errorf("%d people behind", n)
	}
}

// A person who cannot be written is held back; the others are written, the
// deletions go on, and the person is tried again later.
func TestAPersonWhoCannotBeWrittenDoesNotEndThePass(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	// The first of the three by id is the one in the way.
	first := min(fxAda, fxBen, fxCy)
	rest := []string{fxAda, fxBen, fxCy}
	record := filepath.Join(c.paths.PersonDir(first), "person.json")
	removeAll(t, record)
	if err := os.MkdirAll(filepath.Join(record, "in-the-way"), 0o755); err != nil {
		t.Fatal(err)
	}
	gone := "99999999-9999-4999-8999-999999999999"
	if err := os.MkdirAll(c.paths.PersonDir(gone), 0o755); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby, deletedat) VALUES
		($1, 'person', 'Gone', 'test', '2026-09-10 10:00:00')`, gone)
	c.allPeopleBehind(t)
	if _, people, err := c.pass(t); err != nil || people != len(rest)-1 {
		t.Errorf("a pass with one person in the way: %d people, %v", people, err)
	}
	if n := c.peopleBehind(t); n != 1 {
		t.Errorf("%d people behind", n)
	}
	if _, err := os.Stat(c.paths.PersonDir(gone)); !os.IsNotExist(err) {
		t.Errorf("the deleted person's folder: %v", err)
	}
	removeAll(t, record)
	if _, people, err := c.pass(t); err != nil || people != 0 {
		t.Errorf("at once again: %d people, %v", people, err)
	}
	c.later()
	if _, people, err := c.pass(t); err != nil || people != 1 || c.peopleBehind(t) != 0 {
		t.Errorf("later: %d people, %v", people, err)
	}
}

// A whole batch of people there is nothing to write of does not have a pass
// read them over and over.
func TestAPassEndsThoughABatchOfPeopleHaveNothingToWrite(t *testing.T) {
	c := newRetryCatalog(t)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_people (id, name)
		SELECT '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), '' FROM generate_series(1, $1) n`, projectorBatch)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_itempeople (id, item_id, person_id, role)
		SELECT 'nameless-' || n, $1, '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), 'actor' FROM generate_series(1, $2) n`,
		fxFilm, projectorBatch)
	if _, people, err := c.pass(t); err != nil || people != 3 {
		t.Errorf("a pass with %d people without a name: %d people, %v", projectorBatch, people, err)
	}
}

// The library goes before the deletions: the log's cursor passes no folder
// that only seems gone.
func TestADeletionIsNotPassedOverWhileTheLibraryIsAway(t *testing.T) {
	for name, leftBehind := range map[string]func(t *testing.T, root string){
		"the folder is gone":         func(*testing.T, string) {},
		"an empty mount point stays": makeDir,
	} {
		t.Run(name, func(t *testing.T) {
			c := newRetryCatalog(t)
			if _, _, err := c.pass(t); err != nil {
				t.Fatal(err)
			}
			c.deletedPeople(t)
			away := c.paths.Root + ".away"
			c.atLook(2, func() {
				moveTo(t, c.paths.Root, away)
				leftBehind(t, c.paths.Root)
			})
			if _, _, err := c.pass(t); err == nil {
				t.Error("a pass the library left before the deletions says nothing")
			}
			removeAll(t, c.paths.Root)
			moveTo(t, away, c.paths.Root)
			if _, _, err := c.pass(t); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{fxCy, fxBen} {
				if _, err := os.Stat(c.paths.PersonDir(id)); !os.IsNotExist(err) {
					t.Errorf("the deleted person %s's folder: %v", id, err)
				}
			}
		})
	}
}
