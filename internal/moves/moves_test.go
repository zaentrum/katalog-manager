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
	"github.com/zaentrum/katalog-manager/internal/storageops"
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
	// Nor for a title that is finished: none is to go anywhere.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir, completedat) VALUES ('v', $1, 'complete', '/v', now() - interval '9 days')`, film)
	asked.Take()
	for range 3 {
		w.pass()
	}
	if out, n, _, err := w.s.List(ctx, "", "", store.MoveFilter{State: store.ToGo}); err != nil || n != 0 || len(out) != 0 {
		t.Errorf("listed to go: %v, %v", out, err)
	}
	if sent := asked.Take(); len(sent) != 0 {
		t.Errorf("a pass asks for the titles to go: %v", sent)
	}
	if one, err := storageops.New(counted, w.cfg).List(ctx); err != nil || len(one) != 1 || one[0].Fields || one[0].Passing != nil {
		t.Errorf("the one storage: %+v, %v", one, err)
	}
	if sent := asked.Take(); len(sent) != 3 { // is migration 080 in place, the titles, what is promised
		t.Errorf("the storage is answered with %d statements: %v", len(sent), sent)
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
	// It is as large as the storage but for what that leaves free.
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 500*storagetest.GB)
	w.two.Ask(t)
	small, err := w.s.Plan(ctx, film, "fast")
	must(t, err)
	w.two.Room(w.two.Fast, small.Bytes+small.Bytes/50, small.Bytes+small.Bytes/50)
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
	storagetest.Answers(w.two.Set, w.two.Fast)
	w.exec(`INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, sourcesize, packagesizebytes, removedat)
		VALUES ('x1', $1, 'trailer', 'x', 'api', 'ready', 1000, 500, NULL), ('x2', $1, 'trailer', 'x', 'api', 'ready', 7000, 7000, now())`, film)
	if p, err := w.s.Plan(ctx, film, "fast"); err != nil || p.Bytes != small.Bytes+1500 {
		t.Errorf("with an extra it is %+v, and %d bytes without: %v", p, small.Bytes, err)
	}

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

// From is where what would move lies: not where the series lies, whose episodes may lie
// elsewhere, and nothing where they lie on several storages.
func TestL_C27_WhereThePlanIsFrom(t *testing.T) {
	w := newWorld(t)
	w.show(ep1, ep2)
	w.exec(`INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ('large', 'large', false, 5, 'wait')`)
	is := func(id, to, from string, episodes int32) {
		t.Helper()
		p, err := w.s.Plan(context.Background(), id, to)
		must(t, err)
		if p.From != from || p.To != to || p.Episodes != episodes {
			t.Errorf("%s to %s: from %q, %d episodes; not from %q, %d", id, to, p.From, p.Episodes, from, episodes)
		}
	}
	is(series, "fast", "media", 2)
	is(series, "media", "media", 0)
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, storagetest.FastID, ep2)
	is(series, "media", "fast", 1)
	is(series, "fast", "media", 1)
	is(ep2, "media", "fast", 1)
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = 'large' WHERE id = $1`, ep2)
	is(series, "fast", "", 2)
	is(series, "media", "large", 1)
}

// Those behind the title that moves wait for their turn, and not for their hours still.
func TestL_C27_ThoseBehindWaitForTheirTurn(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.clock(12)
	w.set("library.move.window", "14:00-15:00")
	w.order(film, "fast")
	w.order(other, "fast")
	w.pass()
	w.moves(film, "waiting hours")
	w.moves(other, "waiting hours")
	w.set("library.move.window", "")
	met := w.on("copying", 1, func() { w.moves(other, "waiting turn") })
	w.pass()
	if !*met {
		t.Fatal("not met")
	}
	w.goesOn()
	w.clock(12)
	w.ends("both", w.two.Fast)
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

// An episode that the file covers no more right before the switch does not go with it.
func TestL_C27_AnEpisodeLeavesTheFileRightBeforeTheSwitch(t *testing.T) {
	w := newWorld(t)
	w.show(ep1)
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
	rel := folder(ep2, series)
	w.write(filepath.Join(w.two.Media, rel, "item.json"), "{}")
	w.keep(rel)
	w.order(ep1, "fast")
	met := w.on("copied", 1, func() { w.exec(`UPDATE com_nalet_katalog_items SET coveredby = NULL WHERE id = $1`, ep2) })
	w.pass()
	if !*met {
		t.Fatal("not met")
	}
	w.moves(ep1, "waiting turn")
	w.whole("right before the switch")
	w.pass()
	w.moves(ep1, store.MoveMoved)
	w.whole("the one that is ordered")
	if w.lies(ep1) != w.two.Fast || w.lies(ep2) != w.two.Media {
		t.Error("the episode went with a file that does not cover it")
	}
	w.gone("it is not ordered", w.two.Fast, rel)
}

// A version is checked in full by a move that read each of its files in one go, and not
// by one that took up what a run before it had copied: that was not read from its place.
func TestL_C27_AVersionThatWasNotReadInFull(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.order(film, "fast")
	w.diesAt("copied", 1)
	w.pass()
	w.moves(film, store.MoveMoved)
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_itemversions WHERE verifiedlevel = 'full' OR verifiedat IS NOT NULL`); n != 0 {
		t.Error("the version counts as checked in full")
	}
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
