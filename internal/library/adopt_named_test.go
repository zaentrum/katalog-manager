package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file in the trash that a person has to put back is named with where it lies and where
// it belongs, as failed; once it is there the revert ends.
func TestAFileToBeMovedByHandIsNamedWhereItLies(t *testing.T) {
	f := newMigrationFixture(t)
	before := f.state(t)
	f.retired(t)
	in, place := f.inTrash(t, "Film.mkv"), filepath.Join(f.p.Arrivals, "Film (2020)", "Film.mkv")
	unlinkedDisk(t, false)
	state, why := f.reverts(t, mgFilm)
	if state != StateFailed || !strings.Contains(why, "in the trash: "+in+"; its place: "+place+"; to be moved by hand; ") || !exists(in) {
		t.Errorf("Revert: %s, %q; want it to name %s and %s", state, why, in, place)
	}
	linkFile, renameNew = os.Link, renameOverNothing
	move(t, in, place)
	if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" || f.state(t) != before {
		t.Errorf("moved by hand: %s, %q; the database as before %v", state, why, f.state(t) == before)
	}
}
