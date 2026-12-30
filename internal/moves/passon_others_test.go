package moves

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The finished titles of a storage (passon.go) beside what others order, storages that
// are away, and titles that can't go.

// addsLarge adds the storage large as an admin does; the service begins anew.
func (w *world) addsLarge() {
	w.t.Helper()
	large := w.t.TempDir() + "/large"
	must(w.t, os.MkdirAll(large, 0o755))
	w.cfg.LibraryVolumes["large"] = large
	w.two.Room(large, 1000*storagetest.GB, 500*storagetest.GB)
	_, err := storageops.New(w.st, w.cfg).Add(context.Background(), "large", nil, "tester")
	must(w.t, err)
	w.s = w.instance()
}

// trashed has the original of the title id be recorded as one in the trash of the storage
// with the top, and answers where; nothing lies there.
func (w *world) trashed(id, top string) string {
	w.t.Helper()
	path := filepath.Join(top, ".work/trash/2026-06-10", id)
	w.exec(`UPDATE com_nalet_katalog_itemsources SET trashpath = $2 WHERE item_id = $1`, id, path)
	return path
}

// step asks for a package of the title id anew, which waits for what details says.
func (w *world) step(id, details string) {
	w.t.Helper()
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending', details = $2 WHERE item_id = $1 AND step = 'package'`, id, details)
}

// A move that waits to go to a storage ends once that passes its titles on, whoever
// ordered it: its title would go there and back. One that runs then is finished.
func TestL_C31_AnOrderFromBeforeTheField(t *testing.T) {
	for what, passes := range map[string]func(w *world){
		"with the field": func(w *world) { w.field("media", "fast") },
		"at its turn": func(w *world) { // as where the row was written after the field was
			w.exec(`UPDATE com_nalet_katalog_storages SET finishedto = 'fast' WHERE name = 'media'`)
			w.reads()
		},
	} {
		t.Run(what, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.moved()
			w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s', $1, 'chapters', 'pending')`, film)
			w.order(film, "media")
			w.pass()
			w.moves(film, "waiting work")
			said := logged(t)
			passes(w)
			if n := w.rows("true"); n != 0 && what == "with the field" {
				t.Errorf("%d moves are left", n)
			}
			w.exec(`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 's'`)
			got := w.switched(nil)
			for range 5 {
				w.pass()
				w.later(2 * time.Hour)
			}
			if len(*got) != 0 || w.lies(film) != w.two.Fast || w.rows("true") != 0 {
				t.Errorf("it moved %d times, %d moves are left", len(*got), w.rows("true"))
			}
			if why := "is over: The storage “media” passes its finished titles on to “fast”."; what == "at its turn" && strings.Count(said.String(), why) != 1 {
				t.Errorf("the log doesn't say why: %s", said)
			}
		})
	}

	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.order(film, "media")
	got := w.switched(nil)
	at := w.s.at
	w.on("copied", 1, func() { w.field("media", "fast") })
	field := w.s.at
	w.s.at = func(step string) { field(step); at(step) }
	w.pass()
	if len(*got) != 2 || w.lies(film) != w.two.Fast { // to media, and from there as any title of it
		t.Errorf("one that ran: it moved %d times, and is on %s", len(*got), w.lies(film))
	}
	w.whole("one that ran")
}

// A title that stayed on an order to another storage doesn't stay for the field that is
// set afterwards.
func TestL_C31_ATitleThatStayedOnItsWayElsewhere(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.addsLarge()
	w.order(film, "large")
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'failed'`)
	w.field("media", "fast")
	if n := w.passing("media"); n != (store.Passing{ToGo: 2}) {
		t.Errorf("%+v", n)
	}
	w.pass()
	if w.storageOf(film) != "fast" || w.storageOf(other) != "fast" {
		t.Errorf("on %s: %q, the other on %s", w.storageOf(film), w.move(film), w.storageOf(other))
	}
}

// A storage that is neither the one a title lies on nor the one it goes to is away: the
// title that can't be asked for it is put aside, before its order and after it, and holds
// up no other.
func TestL_C31_AThirdStorageIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		for _, when := range []string{"before", "ordering"} {
			t.Run(way.Name+", "+when, func(t *testing.T) {
				w := newWorldThat(t, way.Name)
				ids := w.films(3)
				w.addsLarge()
				for _, id := range ids {
					w.order(id, "fast")
				}
				w.settles()
				w.later(Kept + time.Hour)
				w.settles()
				w.trashed(ids[0], w.two.Media)
				w.field("fast", "large")
				var back func()
				away := func() {
					back = way.Take(t, w.two, w.two.Media)
					w.two.Ask(t)
				}
				if when == "before" {
					away()
				} else {
					w.on(when, 1, away)
				}
				for range 3 {
					w.pass()
				}
				w.goesOn()
				if on := []string{w.storageOf(ids[0]), w.storageOf(ids[1]), w.storageOf(ids[2])}; !slices.Equal(on, []string{"fast", "large", "large"}) {
					t.Errorf("they are on %v: %q", on, w.move(ids[0]))
				}
				if n := w.rows("state <> 'moved'"); n != 0 {
					t.Errorf("%d wait", n)
				}
				back()
				w.two.Patient(t) // a slow disk is not one that is away
				w.reads()
				w.later(notYetLeast + time.Minute)
				if w.pass(); w.storageOf(ids[0]) != "large" {
					t.Errorf("back: it is on %s: %q", w.storageOf(ids[0]), w.move(ids[0]))
				}
			})
		}
	}
}

// Where one of the two goes away while a title is asked, the title is not put aside: it
// goes once the storage is back.
func TestL_C31_AStorageGoesAwayWhileATitleIsAsked(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(fmt.Sprintf("fast %t", fast), func(t *testing.T) {
			w := newWorld(t)
			ids := w.films(2)
			w.pass()
			w.field("media", "fast")
			root := w.two.Media
			if fast {
				root = w.two.Fast
			}
			for _, id := range ids {
				w.trashed(id, root)
			}
			ctx := context.Background()
			set, err := library.ReadSettings(ctx, w.st.Pool())
			must(t, err)
			back := storagetest.Ways[0].Take(t, w.two, root)
			ordered, err := w.s.passFrom(ctx, set, w.two.Set.Named("media"), w.two.Set.Named("fast"), true)
			if err != nil || ordered || len(w.s.notYet) != 0 || len(w.s.resting) != 0 {
				t.Errorf("ordered %t, %v; %d are put aside, %d storages rest", ordered, err, len(w.s.notYet), len(w.s.resting))
			}
			back()
			w.two.Patient(t)
			w.reads()
			w.ends("back", w.two.Fast)
		})
	}
}

// A move the field had ordered and that an admin ends is over for good: the title stays,
// also after a restart, until it gets a new version or the field is set anew.
func TestL_C31_AnAdminEndsOneOfTheField(t *testing.T) {
	for what, again := range map[string]func(w *world, id string){
		"a new version": func(w *world, id string) {
			w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() + interval '1 second' WHERE item_id = $1`, id)
		},
		"the field set anew": func(w *world, _ string) { w.field("media", "fast") },
	} {
		t.Run(what, func(t *testing.T) {
			w := newWorld(t)
			ids := w.films(3)
			w.field("media", "fast")
			ctx := context.Background()
			w.on("copied", 1, func() { must(t, w.s.End(ctx, ids[0])) })
			w.pass()
			w.goesOn()
			w.moves(ids[0], "stays ended")
			if err := w.s.End(ctx, ids[0]); code(err) != "NOT_FOUND" {
				t.Errorf("ended twice: %v", err)
			}
			w.s = w.instance()
			for range 3 {
				w.pass()
				w.later(25 * time.Hour)
			}
			if w.lies(ids[0]) != w.two.Media || w.lies(ids[1]) != w.two.Fast || w.lies(ids[2]) != w.two.Fast {
				t.Errorf("days later: %q, %q, %q", w.move(ids[0]), w.move(ids[1]), w.move(ids[2]))
			}
			if n := w.passing("media"); n != (store.Passing{Stay: 1}) {
				t.Errorf("%+v", n)
			}
			w.whole("ended")
			w.clean("ended")
			again(w, ids[0])
			w.later(2 * restMost)
			w.ends(what, w.two.Fast)
		})
	}
}

// A title that is finished since is asked again within 6 hours, however long it wasn't,
// also where its storage rests then.
func TestL_C31_HowLongAfterItsOriginalLeftTheTrash(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.clock(0)
	trash := w.trashed(film, w.two.Media)
	librarytest.Write(t, filepath.Join(trash, "original.mkv"), []byte("x"))
	w.field("media", "fast")
	const step = 10 * time.Minute
	var empty time.Duration
	for at := time.Duration(0); at < 80*time.Hour; at += step {
		was := w.s.notYet[film].until
		if w.pass(); w.lies(film) == w.two.Fast {
			t.Logf("NUMBER its original left the trash after %s, it went %s later", empty, at-empty)
			if empty == 0 || at > empty+6*time.Hour+restLeast+step {
				t.Errorf("it went after %s", at)
			}
			return
		}
		// Right after it was asked, once its wait is the longest.
		if empty == 0 && at > 30*time.Hour && w.s.notYet[film].until != was {
			must(t, os.RemoveAll(trash))
			empty = at
		} else if empty != 0 && at == empty+30*time.Minute { // another rest begins
			w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE item_id = $1`, film)
			w.settled()
		}
		w.later(step)
	}
	t.Error("it did not go in 80 hours")
}

// The wait for one storage says nothing of another: with a field that names another one the
// titles are looked at at once.
func TestL_C31_ARestIsOfOneStorage(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.damage(film, folder(film, ""))
	w.addsLarge()
	w.field("media", "fast")
	tried := w.begins()
	w.pass()
	w.pass() // nothing is to go: it rests
	if w.move(film) != "stays damaged" || *tried != 1 || w.s.resting[storagetest.MediaID] == nil {
		t.Fatalf("%q, tried %d times, it rests: %t", w.move(film), *tried, w.s.resting[storagetest.MediaID] != nil)
	}
	w.forgets(film) // its failed check would keep it from being read (L.C33)
	w.field("media", "large")
	if w.pass(); *tried != 2 {
		t.Errorf("tried %d times", *tried)
	}
}

// One title waits for what all of a storage would wait for, and no other is ordered.
func TestL_C31_OneWaitsForAllOfThem(t *testing.T) {
	w := newWorld(t)
	w.films(3)
	w.movie(film)
	w.step(film, store.WaitsNotMounted+"fast")
	w.field("media", "fast")
	for range 3 {
		w.pass()
	}
	if n := w.rows("reason = 'not-mounted'"); n != 1 || w.rows("true") != 1 {
		t.Errorf("%d moves, %d wait for the volume", w.rows("true"), n)
	}
}

// While a step waits for room on the storage they go to, no more of them wait than those
// that wait for room, however small they are.
func TestL_C31_AStepWaitsForRoomThere(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.films(15)
	w.step(film, store.WaitsFor+store.MoveForRoom)
	w.field("media", "fast")
	for range 3 {
		w.pass()
	}
	if n := w.rows("reason = 'no-room'"); n != mostForRoom || w.rows("true") != n {
		t.Errorf("%d moves, %d wait for room", w.rows("true"), n)
	}
}

// A full storage and thousands of titles that don't fit: they are asked for their size, a
// page at a time, and not whether they are finished.
func TestL_C31_AFullTargetIsAskedLittle(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat, recordedat)
		SELECT 'ac0c0000-0000-4000-8000-' || lpad(n::text, 12, '0'), 'movie', 'Title ' || n, now(), now(), now() FROM generate_series(1, 6000) n`)
	w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
		SELECT 'ad' || substr(id, 3), id, '{}', 'complete', $1 || '/movies/ac/' || id || '/versions/v', now() - interval '9 days' FROM com_nalet_katalog_items`, w.two.Media)
	w.exec(`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recordedat)
		SELECT 'ae' || substr(id, 3), id, 'x.mkv', 10000000000, 'present', now() FROM com_nalet_katalog_items`)
	for _, id := range w.films(10) { // finished longest: these wait for room
		librarytest.Write(t, filepath.Join(w.two.Media, folder(id, ""), "metadata/big.jpg"), []byte(strings.Repeat("b", 50000)))
		w.exec(`UPDATE com_nalet_katalog_itemsources SET sizebytes = 50000 WHERE item_id = $1`, id)
	}
	w.exec(`ANALYZE`)
	w.pass()
	w.field("media", "fast")
	w.two.Room(w.two.Fast, 1<<20, 1<<20/20+20000)
	w.two.Ask(t)
	st := w.st
	counted, asked := storetest.Counted(t, st)
	w.s.st = counted
	w.s.retry = time.Minute // of the clock that isn't moved on: each third pass
	asked.Take()
	for n := range 180 {
		if n%3 == 0 {
			clear(w.s.tried)
		}
		w.s.swept = time.Now()
		w.pass()
		w.later(20 * time.Second)
	}
	n := len(asked.Take())
	w.s.st = st
	t.Logf("NUMBER a full target and 6,000 titles: %d statements in an hour, %d are put aside", n, len(w.s.notYet))
	if w.rows("state = 'waiting'") != mostForRoom || len(w.s.notYet) < atOnce || len(w.s.notYet) > 13*atOnce {
		t.Errorf("%d wait, %d are put aside", w.rows("state = 'waiting'"), len(w.s.notYet))
	}
	if n > 30000 {
		t.Errorf("%d statements", n)
	}
}
