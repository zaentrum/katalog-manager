package moves

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// One finished titles' guard each: what a storage passes on by itself is looked
// at again before it goes (change L.C31 of the specification).

// ordered counts the orders the field gives.
func (w *world) ordered() *int {
	n := new(int)
	w.s.at = func(step string) {
		if step == "ordering" {
			*n++
		}
	}
	return n
}

// inTheTrash gives the title id an original that was retired and still lies in
// the trash.
func (w *world) inTheTrash(id string) {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "old.mkv")
	w.write(path, "an original that was retired")
	w.exec(`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, trashpath, deletedat)
		VALUES ('trashed', $1, 'old.mkv', 1, 'deleted', $2, now())`, id, path)
}

// A title whose original still lies in the trash is not ordered until it is
// gone from there.
func TestL_C31_AnOriginalInTheTrashHoldsTheTitleAtItsOrder(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.inTheTrash(film)
	w.field("media", "fast")
	n := w.ordered()
	w.pass()
	if *n != 0 || w.lies(film) != w.two.Media {
		t.Fatalf("%d orders with its original in the trash, it lies on %s", *n, w.lies(film))
	}
	w.exec(`UPDATE com_nalet_katalog_itemsources SET trashpath = NULL WHERE id = 'trashed'`)
	w.later(notYetMost + time.Minute)
	w.ends("the trash is empty", w.two.Fast)
}

// A move the field ordered doesn't begin once the field names another storage,
// however that was written.
func TestL_C31_TheFieldsMoveEndsOnceTheFieldNamesAnother(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.field("media", "fast")
	out, err := w.st.OrderMovesAs(context.Background(), store.ByField, storagetest.FastID,
		[]store.MoveOrder{{ItemID: film, From: storagetest.MediaID}}, "")
	must(t, err)
	if len(out) != 1 {
		t.Fatalf("ordered %+v", out)
	}
	// as another instance's change reaches this one: the move is not ended with it
	w.exec(`UPDATE com_nalet_katalog_storages SET finishedto = 'stay' WHERE id = $1`, storagetest.MediaID)
	must(t, storageops.New(w.st, w.cfg).Load(context.Background()))
	w.pass()
	if w.lies(film) != w.two.Media || w.move(film) != "" {
		t.Fatalf("it lies on %s, its move %q", w.lies(film), w.move(film))
	}
}

// A title that is not finished is asked again an hour later, then two hours
// later, not every hour.
func TestL_C31_ATitleNotFinishedIsAskedLaterEachTime(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.inTheTrash(film)
	w.field("media", "fast")
	w.clock(12)
	w.pass()
	if is := w.s.notYet[film].wait; is != notYetLeast {
		t.Fatalf("asked again after %s", is)
	}
	w.later(notYetLeast + time.Minute)
	w.pass()
	if is := w.s.notYet[film].wait; is != 2*notYetLeast {
		t.Fatalf("asked a second time, again after %s", is)
	}
}

// A title that moved there and back is counted once, and listed once.
func TestL_C31_ATitleThatMovedBeforeIsCountedOnce(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.order(film, "media")
	w.pass()
	if w.lies(film) != w.two.Media {
		t.Fatalf("it lies on %s", w.lies(film))
	}
	w.s.at = func(string) {}
	if is := w.field("media", "fast"); is.Passing == nil || *is.Passing != (store.Passing{ToGo: 1}) {
		t.Fatalf("%+v", is.Passing)
	}
	out, total, _, err := w.st.TitlesToGo(context.Background(), []string{storagetest.MediaID, ""}, store.MoveFilter{})
	must(t, err)
	if total != 1 || len(out) != 1 {
		t.Fatalf("%d titles to go: %+v", total, out)
	}
	// the field takes it: a move carried out before stands for nothing
	next, err := w.st.NextToGo(context.Background(), w.two.Set.ByID(storagetest.MediaID).Key(), nil, 10)
	must(t, err)
	if !slices.Equal(next, []string{film}) {
		t.Fatalf("next to go: %v", next)
	}
}

// The titles the field takes next are those with no step under way; a step of
// its retirement holds none back.
func TestL_C31_TheQueryOfTheNextTitleLooksAtItsSteps(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s1', $1, 'chapters', 'in_progress'),
		('s2', $2, 'retire', 'pending')`, film, other)
	next, err := w.st.NextToGo(context.Background(), w.two.Set.ByID(storagetest.MediaID).Key(), nil, 10)
	must(t, err)
	if !slices.Equal(next, []string{other}) {
		t.Fatalf("next to go: %v", next)
	}
}
