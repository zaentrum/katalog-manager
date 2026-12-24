package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// forgetRecord takes the catalog's note that the title id is recorded.
func (c *retryCatalog) forgetRecord(t *testing.T, id string) {
	t.Helper()
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_items SET recordedat = NULL WHERE id = $1`, id)
}

func (c *retryCatalog) isRecorded(t *testing.T, id string) bool {
	t.Helper()
	return storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND recordedat IS NOT NULL`, id) == 1
}

// An item's record is not written into the empty mount point of a library that
// is away: the catalog notes nothing, and nothing is made that would pass for
// the library. A new or emptied library with titles recorded works again, for
// the record and the projector, once movies/ is made in it.
func TestAnItemRecordIsNotWrittenIntoAnEmptyMountPoint(t *testing.T) {
	c := newRetryCatalog(t)
	Guard(*c.paths.cfg)
	ctx := context.Background()
	c.forgetRecord(t, fxFilm)
	c.forgetRecord(t, fxEp1)
	root := c.paths.Root
	moveTo(t, root, root+".away")

	record := func(what string) {
		t.Helper()
		for _, id := range []string{fxFilm, fxEp1} {
			if _, err := c.paths.EnsureItemRecord(ctx, c.st.Pool(), id); !isAway(err) {
				t.Errorf("%s: the record of %s: %v", what, id, err)
			}
			if c.isRecorded(t, id) {
				t.Errorf("%s: %s is noted as recorded", what, id)
			}
		}
	}
	record("the library's folder is gone")
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the library's folder was made: %v", err)
	}
	makeDir(t, root)
	record("an empty mount point")
	if got := holding(t, root); len(got) != 0 {
		t.Errorf("made in the mount point: %v", got)
	}
	// people/ alone does not make it the library
	makeDir(t, filepath.Join(root, PeopleDir))
	record("a mount point with people/ alone")
	if got := holding(t, root); len(got) != 1 {
		t.Errorf("made in the mount point: %v", got)
	}

	step := filepath.Join(root, MoviesDir)
	_, err := c.paths.EnsureItemRecord(ctx, c.st.Pool(), fxFilm)
	if err == nil || !strings.Contains(err.Error(), "needs "+step+" made once") {
		t.Errorf("the one step for a new volume: %v", err)
	}
	if _, _, err := c.pass(t); err == nil || !strings.Contains(err.Error(), "needs "+step+" made once") {
		t.Errorf("the projector names the one step too: %v", err)
	}
	makeDir(t, step)
	for _, id := range []string{fxFilm, fxEp1} {
		dir, err := c.paths.EnsureItemRecord(ctx, c.st.Pool(), id)
		if err != nil || !c.isRecorded(t, id) || !statOK(filepath.Join(dir, ItemFile)) {
			t.Errorf("the record of %s once movies/ is there: %v", id, err)
		}
	}
	c.later()
	if _, _, err := c.pass(t); err != nil {
		t.Errorf("the projector once movies/ is there: %v", err)
	}
}

// A volume lost between a title's record being seen and its projection written
// leaves nothing: the title's folder is not made again, with or without a
// metadata/ to write, whatever the mount point holds. It waits for the volume.
func TestAProjectionDoesNotMakeItsTitlesFolder(t *testing.T) {
	for _, id := range []string{fxFilm, fxPlain} {
		c := newRetryCatalog(t)
		if _, _, err := c.pass(t); err != nil {
			t.Fatal(err)
		}
		c.change(t, id)
		c.later()
		root := c.paths.Root
		was := projecting
		t.Cleanup(func() { projecting = was })
		lost := 0
		projecting = func(string) {
			lost++
			moveTo(t, root, root+".away")
			makeDir(t, root)
			makeDir(t, filepath.Join(root, ".work")) // the guard takes this for the library
		}
		items, _, err := c.pass(t)
		if lost != 1 || err == nil || items != 0 {
			t.Errorf("%s: a pass the library left: %d titles, %v, lost %d times", id, items, err, lost)
		}
		if got := holding(t, root); len(got) != 1 {
			t.Errorf("%s: made in the mount point: %v", id, got)
		}
		if !c.behind(t, id) {
			t.Errorf("%s is noted as projected", id)
		}
		projecting = was
		removeAll(t, root)
		moveTo(t, root+".away", root)
		if items, _, err := c.pass(t); err != nil || items != 1 || c.behind(t, id) {
			t.Errorf("%s: the volume back: %d titles, %v", id, items, err)
		}
	}
}

// What the disk says of movies/ or series/ that is not "not there" is what it
// says, not a volume that is not mounted.
func TestAFolderThatCannotBeReadIsNotAMissingVolume(t *testing.T) {
	c := newRetryCatalog(t)
	movies := filepath.Join(c.paths.Root, MoviesDir)
	series := filepath.Join(c.paths.Root, SeriesDir)
	removeAll(t, movies)
	if err := os.Symlink(MoviesDir, movies); err != nil { // a link to itself
		t.Fatal(err)
	}
	// the other is there: the library is
	if err := c.p.libraryThere(context.Background()); err != nil {
		t.Errorf("series/ there: %v", err)
	}
	removeAll(t, series)
	_, _, err := c.pass(t)
	if !errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "neither") {
		t.Errorf("a pass with movies/ unreadable: %v", err)
	}
}
