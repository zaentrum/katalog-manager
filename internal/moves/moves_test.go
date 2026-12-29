package moves

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A film goes to the other storage: whole, with its files' dates, and its old folder
// stays for a day.
func TestL_C27_AFilmGoesToAnotherStorage(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	out := w.order(film, "fast")
	if len(out) != 1 || out[0].FromName != "media" || out[0].ToName != "fast" || out[0].State != store.MoveWaiting || out[0].Reason != store.MoveForTurn {
		t.Fatalf("%+v", out)
	}
	w.pass()
	w.moves(film, store.MoveMoved)
	w.whole("moved")
	if w.lies(film) != w.two.Fast {
		t.Fatal("it lies on media")
	}
	if got := w.holds(dir); len(got) != len(w.has[folder(film, "")]) {
		t.Errorf("the old folder holds %d files", len(got))
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_itemversions WHERE verifiedlevel = 'full' AND verifiedat IS NOT NULL`); n != 1 {
		t.Error("every hash was compared, and the version is not checked in full")
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE filemodifiedat = '2026-03-01T12:00:00Z'`); n != 1 {
		t.Error("the file's date is not in the catalog any more")
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_items WHERE libraryprojectedat IS NULL`); n != 1 {
		t.Error("its texts are not written again")
	}
	w.later(Kept - time.Minute)
	w.pass()
	w.moves(film, store.MoveMoved)
	w.later(2 * time.Minute)
	w.ends("after a day", w.two.Fast)
	// And back.
	w.order(film, "media")
	w.ends("back", w.two.Media)
}

// With one storage nothing is asked, neither the catalog nor a disk, and ordering is
// answered.
func TestL_C27_OneStorageAsksNothing(t *testing.T) {
	st := storetest.Open(t)
	w := &world{t: t, st: st}
	counted, asked := storetest.Counted(t, st)
	w.st = counted
	dir := t.TempDir()
	w.cfg.LibraryRoot, w.cfg.WorkRoot, w.cfg.ArrivalsRoot = dir, dir+"/.work", dir+"/.work/incoming"
	w.s = w.instance()
	w.pass()
	if sent := asked.Take(); len(sent) != 0 {
		t.Errorf("a pass asks the catalog: %v", sent)
	}
	if all, _ := os.ReadDir(dir); len(all) != 0 {
		t.Errorf("it made %v", all)
	}
	storetest.AddItem(t, st, film, "movie", "Sintel", "")
	ctx := context.Background()
	if out, err := w.s.Order(ctx, film, "media", "tester"); err != nil || len(out) != 0 {
		t.Errorf("to the one there is: %v, %v", out, err)
	}
	if _, err := w.s.Order(ctx, film, "fast", "tester"); code(err) != "NOT_FOUND" {
		t.Errorf("to another: %v", err)
	}
	if err := w.s.End(ctx, film); code(err) != "NOT_FOUND" {
		t.Errorf("ended: %v", err)
	}
	if out, n, _, err := w.s.List(ctx, "", "", store.MoveFilter{}); err != nil || n != 0 || len(out) != 0 {
		t.Errorf("listed: %v, %v", out, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		t.Errorf("%d rows", n)
	}
}

// What moveTitle and movePlan refuse, and that the same order is one order.
func TestL_C27_AnOrder(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.show(ep1, ep2)
	ctx := context.Background()
	refused := func(id, to, want string) {
		t.Helper()
		if _, err := w.s.Order(ctx, id, to, "tester"); code(err) != want {
			t.Errorf("order %s to %s: %v, not %s", id, to, err, want)
		}
		if _, err := w.s.Plan(ctx, id, to); code(err) != want {
			t.Errorf("plan %s to %s: %v, not %s", id, to, err, want)
		}
	}
	refused("3f0c0000-0000-4000-8000-00000000dead", "fast", "NOT_FOUND")
	refused(film, "large", "NOT_FOUND")
	w.two.Room(w.two.Fast, 100, 100)
	w.two.Ask(t)
	refused(film, "fast", "STORAGE_FULL")
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 0) // full now, but it could lie there
	w.two.Ask(t)
	if _, err := w.s.Plan(ctx, film, "fast"); err != nil {
		t.Errorf("to a full one: %v", err)
	}
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 500*storagetest.GB)
	back := storagetest.Ways[1].Take(t, w.two, w.two.Fast)
	refused(film, "fast", "STORAGE_AWAY")
	back()

	first, again := w.order(film, "fast"), w.order(film, "fast")
	if len(first) != 1 || len(again) != 1 || first[0].ID != again[0].ID {
		t.Errorf("twice: %+v, %+v", first, again)
	}
	plan, err := w.s.Plan(ctx, series, "fast")
	must(t, err)
	if plan.Episodes != 2 || plan.From != "media" || plan.To != "fast" || plan.Title != "Caminandes" || plan.Bytes <= 0 {
		t.Errorf("plan: %+v", plan)
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 1 {
		t.Errorf("a plan makes rows: %d", n)
	}
	all := w.order(series, "fast")
	if len(all) != 3 || all[0].ItemID != series || all[1].ItemID != ep1 || all[2].ItemID != ep2 {
		t.Errorf("a series: %+v", all)
	}
	page, total, next, err := w.s.List(ctx, "", "", store.MoveFilter{First: 3})
	if err != nil || total != 4 || len(page) != 3 || next == nil {
		t.Fatalf("a page: %d of %d, %v", len(page), total, err)
	}
	if rest, _, next, err := w.s.List(ctx, "", "", store.MoveFilter{First: 3, After: *next}); err != nil || len(rest) != 1 || next != nil ||
		rest[0].ItemID != ep2 {
		t.Errorf("the rest: %+v, %v", rest, err)
	}
	if of, total, _, err := w.s.List(ctx, series, "fast", store.MoveFilter{State: store.MoveWaiting}); err != nil || total != 3 || len(of) != 3 {
		t.Errorf("of the series: %+v, %v", of, err)
	}
	// Where the title lies, nothing is to be moved, and the order there was ends.
	if back := w.order(film, "media"); len(back) != 0 || w.move(film) != "" {
		t.Errorf("to where it lies: %+v, %q", back, w.move(film))
	}
	must(t, w.s.End(ctx, series))
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		t.Errorf("a series' end leaves %d", n)
	}
	if err := w.s.End(ctx, series); code(err) != "NOT_FOUND" {
		t.Errorf("ended twice: %v", err)
	}
}

// A series goes with its episodes, one after the other; an episode alone leaves it.
func TestL_C27_ASeriesWhoseEpisodesWentFirst(t *testing.T) {
	w := newWorld(t)
	dir := w.show(ep1, ep2, ep3)
	rel := strings.TrimPrefix(dir, w.two.Media+"/")
	w.order(ep1, "fast")
	w.pass()
	if w.lies(ep1) != w.two.Fast || w.lies(series) != w.two.Media || w.lies(ep2) != w.two.Media {
		t.Fatal("one episode takes others with it")
	}
	w.whole("one went")
	if left := w.files(w.two.Fast + "/" + rel); slices.Contains(left, "item.json") {
		t.Error("the series' own files went with it")
	}
	if len(w.order(series, "fast")) != 3 {
		t.Error("the one that lies there is ordered again")
	}
	w.ends("all of it", w.two.Fast)
	if _, err := os.Stat(w.two.Fast + "/" + rel + "/seasons"); err != nil {
		t.Errorf("an empty folder: %v", err)
	}
}

// An unfinished episode holds itself up, and neither its series nor the others.
func TestL_C27_AnEpisodeThatIsNotFinished(t *testing.T) {
	w := newWorld(t)
	w.show(ep1, ep2, ep3)
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'in_progress' WHERE item_id = $1`, ep2)
	w.order(series, "fast")
	w.pass()
	w.moves(ep2, "waiting work")
	w.moves(ep1, store.MoveMoved)
	w.moves(ep3, store.MoveMoved)
	w.moves(series, store.MoveMoved)
	w.whole("one waits")
	w.later(Kept + time.Hour)
	w.pass()
	w.whole("its folder stays below the series' old one")
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE item_id = $1`, ep2)
	w.ends("finished", w.two.Fast)
}

// The episodes one file covers go together.
func TestL_C27_EpisodesOfOneFile(t *testing.T) {
	w := newWorld(t)
	dir := w.show(ep1)
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
	rel := folder(ep2, series)
	w.write(filepath.Join(w.two.Media, rel, "item.json"), "{}")
	w.write(filepath.Join(w.two.Media, rel, "metadata.json"), "{}")
	w.keep(rel)
	if out := w.order(ep2, "fast"); len(out) != 1 || out[0].ItemID != ep1 {
		t.Fatalf("%+v", out)
	}
	w.pass()
	w.whole("moved")
	if w.lies(ep1) != w.two.Fast || w.lies(ep2) != w.two.Fast {
		t.Error("they lie apart")
	}
	delete(w.has, strings.TrimPrefix(dir, w.two.Media+"/"))
	w.ends("a day later", w.two.Fast)
}

// The service is stopped at each step of a move, and started again: the title is
// whole at one place at any moment, and nothing is left of what was begun.
func TestL_C27_StoppedAtEachStep(t *testing.T) {
	met := map[string]bool{}
	each(t, 1, func(t *testing.T, n int) bool {
		w := newWorld(t)
		w.movie(film)
		w.order(film, "fast")
		step := w.dies(n)
		if step == "" {
			w.whole("not stopped")
			return false
		}
		met[step] = true
		w.whole("stopped at " + step)
		w.ends("stopped at "+step+" and started again", w.two.Fast)
		return true
	})
	for _, step := range []string{"copying", "written", "file", "copied", "held", "written to the catalog", "renamed", "switched"} {
		if !met[step] {
			t.Errorf("it was not stopped at %q", step)
		}
	}
}

// The same for a series into a folder that is there already, and for its old folder.
func TestL_C27_ASeriesStoppedAtEachStep(t *testing.T) {
	met := map[string]bool{}
	each(t, 1, func(t *testing.T, n int) bool {
		w := newWorld(t)
		w.show(ep1)
		w.order(ep1, "fast")
		w.pass()
		w.order(series, "fast")
		step := w.dies(n)
		if step == "" {
			return false
		}
		met[step] = true
		w.whole("stopped at " + step)
		w.ends("stopped at "+step+" and started again", w.two.Fast)
		return true
	})
	if !met["one by one"] {
		t.Errorf("met %v", met)
	}
}

func TestL_C27_StoppedWhileTheOldFolderGoes(t *testing.T) {
	met := map[string]bool{}
	each(t, 1, func(t *testing.T, n int) bool {
		w := newWorld(t)
		w.movie(film)
		w.order(film, "fast")
		w.pass()
		w.later(Kept + time.Hour)
		step := w.dies(n)
		if step == "" {
			return false
		}
		met[step] = true
		w.whole("stopped at " + step)
		w.oneOrNothing("stopped at "+step, w.two.Media)
		w.ends("stopped at "+step+" and started again", w.two.Fast)
		if left := w.trash(w.two.Media); len(left) > 0 {
			t.Errorf("stopped at %s: the trash holds %v", step, left)
		}
		return true
	})
	for _, step := range []string{"leaving", "taken away", "one old file", "deleted", "left"} {
		if !met[step] {
			t.Errorf("it was not stopped at %q", step)
		}
	}
}
