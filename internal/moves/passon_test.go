package moves

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// field has the finished titles of the storage of the name go to the one named to, as
// updateStorage does.
func (w *world) field(name, to string) *storageops.Shown {
	w.t.Helper()
	is, err := storageops.New(w.st, w.cfg).Update(context.Background(), name, store.StorageChange{FinishedTo: &to}, "tester")
	must(w.t, err)
	return is
}

// passing is how many titles are still to go from the storage of the name, and stay.
func (w *world) passing(name string) (n store.Passing) {
	w.t.Helper()
	all, err := storageops.New(w.st, w.cfg).List(context.Background())
	must(w.t, err)
	for _, s := range all {
		if s.Name == name && s.Passing != nil {
			n = *s.Passing
		}
	}
	return n
}

// finished has the version of the title id be whole since days ago.
func (w *world) finished(id string, days int) {
	w.t.Helper()
	w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() - make_interval(days => $2) WHERE item_id = $1`, id, days)
}

// films makes n films, the first one finished longest.
func (w *world) films(n int) (ids []string) {
	w.t.Helper()
	for i := range n {
		id := fmt.Sprintf("3f0c0000-0000-4000-8000-0000000002%02d", i)
		w.movie(id)
		w.finished(id, 100-i)
		ids = append(ids, id)
	}
	return ids
}

// switched notes the titles in the order they get their new storage, and calls then
// after each with how many there were.
func (w *world) switched(then func(n int)) *[]string {
	was, out := map[string]string{}, new([]string)
	for rel := range w.has {
		was[idOf(rel)] = w.lies(idOf(rel))
	}
	w.s.at = func(step string) {
		if step != "switched" {
			return
		}
		for id, top := range was {
			if on := w.lies(id); on != top {
				was[id], *out = on, append(*out, id)
				if then != nil {
					then(len(*out))
				}
			}
		}
	}
	return out
}

func (w *world) rows(where string) int {
	w.t.Helper()
	return w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE ` + where)
}

// The one finished longest goes first, a series' own folder right before the first of its
// episodes, and each move is one that nobody asked for.
func TestL_C31_TheTitleFinishedLongestGoesFirst(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.show(ep1, ep2)
	for id, days := range map[string]int{film: 2, other: 9, ep1: 1, ep2: 5} {
		w.finished(id, days)
	}
	w.pass()
	if n := w.rows("true"); n != 0 {
		t.Fatalf("%d moves with stay", n)
	}
	if is := w.field("media", "fast"); is.FinishedTo != "fast" || is.Passing == nil || *is.Passing != (store.Passing{ToGo: 5}) {
		t.Fatalf("%+v, %+v", is, is.Passing)
	}
	got := w.switched(func(n int) {
		if n := w.rows("orderedby = 'field' AND askedby IS NULL"); n != w.rows("true") {
			t.Errorf("%d of %d rows are the field's", n, w.rows("true"))
		}
		if n := w.rows("state <> 'moved'"); n > 1 { // an episode behind its series
			t.Errorf("%d are ordered besides the one that goes", n)
		}
	})
	w.pass()
	if want := []string{other, series, ep2, film, ep1}; !slices.Equal(*got, want) {
		t.Errorf("they went as %v, not %v", *got, want)
	}
	if n := w.passing("media"); n != (store.Passing{}) {
		t.Errorf("still to go: %+v", n)
	}
	w.ends("moved", w.two.Fast)
}

// Two that were finished at the same moment go by their ids.
func TestL_C31_TwoFinishedAtOnce(t *testing.T) {
	w := newWorld(t)
	w.movie(other)
	w.movie(film)
	w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = '2026-01-01T00:00:00Z'`)
	w.field("media", "fast")
	got := w.switched(nil)
	w.pass()
	if !slices.Equal(*got, []string{film, other}) {
		t.Errorf("they went as %v", *got)
	}
}

// Nothing is ordered before the first search for the titles is through, nor while a
// storage was not searched.
func TestL_C31_NothingGoesBeforeTheTitlesWereLookedFor(t *testing.T) {
	w := newWorld(t)
	w.films(3)
	w.field("media", "fast")
	ctx := context.Background()
	for what, has := range map[string]func(){
		"before the search": func() { w.s.searched = time.Time{} },
		"fast not searched": func() { w.s.searched, w.s.searchedOn = time.Now(), []string{storagetest.MediaID} },
	} {
		has()
		if due, err := w.s.passDue(ctx); err != nil || due {
			t.Errorf("%s: due %t, %v", what, due, err)
		}
		if ran, err := w.s.next(ctx, map[string]bool{}); err != nil || ran || w.rows("true") != 0 {
			t.Errorf("%s: ran %t, %v, %d moves", what, ran, err, w.rows("true"))
		}
	}
	w.s = w.instance()
	w.s.slice = 0 // the search takes several turns
	orders := 0
	w.s.at = func(step string) {
		if step == "ordering" {
			if orders++; w.s.searched.IsZero() {
				t.Error("one is ordered while the titles are looked for")
			}
		}
	}
	w.pass()
	if orders != 3 {
		t.Errorf("%d were ordered", orders)
	}
	w.goesOn()
	w.ends("searched", w.two.Fast)
}

// What becomes of a title between being found and being ordered decides whether it goes.
func TestL_C31_ATitleThatChangesRightBeforeItsOrder(t *testing.T) {
	step := func(w *world, name, status string) {
		w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES (gen_random_uuid()::varchar, $1, $2, $3)`, film, name, status)
	}
	for _, c := range []struct {
		what       string
		do, undo   func(w *world)
		goes, gone bool
	}{
		{"a subtitle is made", func(w *world) { step(w, "subtitles", "pending") },
			func(w *world) {
				w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE step = 'subtitles'`)
			}, false, false},
		{"a new package is made", func(w *world) {
			w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, state) VALUES ('building', $1, 'building')`, film)
		}, func(w *world) { w.exec(`DELETE FROM com_nalet_katalog_itemversions WHERE id = 'building'`) }, false, false},
		{"an extra is made", func(w *world) {
			w.exec(`INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state)
				VALUES ('extra', $1, 'short', 'A short', 'api', 'packaging')`, film)
		}, func(w *world) { w.exec(`DELETE FROM com_nalet_katalog_itemextras WHERE id = 'extra'`) }, false, false},
		{"it is held", func(w *world) { w.exec(`UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, film) }, nil, true, false},
		{"it is removed", func(w *world) {
			w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, film)
		}, nil, false, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.movie(other)
			w.finished(film, 9)
			w.field("media", "fast")
			w.on("ordering", 1, func() { c.do(w) })
			w.pass()
			w.goesOn()
			if w.lies(other) != w.two.Fast {
				t.Errorf("the other one waits: %q", w.move(other))
			}
			if c.gone {
				if n := w.rows("item_id = '" + film + "'"); n != 0 {
					t.Errorf("%d moves of a title that is no more", n)
				}
				return
			}
			if went := w.lies(film) == w.two.Fast; went != c.goes {
				t.Fatalf("it went: %t, not %t: %q", went, c.goes, w.move(film))
			}
			w.whole(c.what)
			if c.goes {
				return
			}
			if w.move(film) != "" {
				t.Errorf("it holds a place among those that wait: %q", w.move(film))
			}
			w.pass()
			if n := w.passing("media"); n != (store.Passing{ToGo: 1}) || w.move(film) != "" {
				t.Errorf("a moment later: %+v, %q", n, w.move(film))
			}
			c.undo(w)
			w.later(notYetLeast + time.Minute)
			w.ends("finished again", w.two.Fast)
		})
	}
}

// A title that is not finished stays where it is, whatever keeps it, and is not ordered;
// those behind it go.
func TestL_C31_AnUnfinishedTitleIsNotOrdered(t *testing.T) {
	for what, sql := range map[string]string{
		"a step":          `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s', $1, 'chapters', 'in_progress')`,
		"a version":       `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state) VALUES ('v', $1, 'superseded')`,
		"an encode again": `INSERT INTO com_nalet_katalog_reencodequeue (id, item_id, state) VALUES ('q', $1, 'queued')`,
		"an original":     `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = $1`,
	} {
		t.Run(what, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.movie(other)
			w.finished(film, 9)
			w.exec(sql, film)
			w.field("media", "fast")
			ordered := 0
			w.s.at = func(step string) {
				if step == "ordering" {
					ordered++
				}
			}
			w.pass()
			w.pass()
			if ordered != 1 || w.lies(film) != w.two.Media || w.lies(other) != w.two.Fast {
				t.Errorf("%d orders, it is on %s, the other on %s", ordered, w.lies(film), w.lies(other))
			}
		})
	}
}

// The field set by mistake on the first storage, and set back while the second title is
// copied: one moved, and all the others are where they were, whole, with nothing owed.
func TestL_C31_SetByMistakeAndSetBack(t *testing.T) {
	w := newWorld(t)
	ids := w.films(8)
	w.pass()
	w.order(ids[7], "fast") // an admin's, which stays
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET reason = 'retry'`)
	w.s.tries = tries
	w.s.failed[w.order(ids[7], "fast")[0].ID] = failure{1, time.Now().Add(time.Hour)}
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET reason = 'retry'`)
	said := logged(t)
	w.field("media", "fast")
	copying := 0
	w.s.at = func(step string) {
		if step == "copied" {
			if copying++; copying == 2 {
				w.field("media", "stay")
			}
		}
	}
	w.pass()
	w.goesOn()
	w.pass()
	w.whole("set back")
	moved := 0
	for _, id := range ids {
		if w.lies(id) == w.two.Fast {
			moved++
		}
	}
	t.Logf("NUMBER set back: %d of %d titles moved", moved, len(ids))
	if moved != 1 || w.lies(ids[0]) != w.two.Fast {
		t.Errorf("%d titles moved", moved)
	}
	if n := w.rows("orderedby = 'field' AND state <> 'moved'"); n != 0 {
		t.Errorf("%d moves of the field are left", n)
	}
	if is := w.move(ids[7]); is != "waiting retry" {
		t.Errorf("the admin's move: %q", is)
	}
	w.clean("set back")
	for _, id := range ids[1:7] {
		if _, err := os.Stat(filepath.Join(w.two.Fast, folder(id, ""))); !os.IsNotExist(err) {
			t.Errorf("%s has a folder on fast: %v", id, err)
		}
	}
	for _, want := range []string{`the finished titles of media: from "stay" to "fast" by tester, 8 titles to go`,
		`the finished titles of media: from "fast" to "stay" by tester, 0 titles to go`} {
		if strings.Count(said.String(), want) != 1 {
			t.Errorf("it isn't said once: %s\n%s", want, said)
		}
	}
}

// Two instances carry each title over once.
func TestL_C31_TwoInstances(t *testing.T) {
	w := newWorld(t)
	w.films(6)
	w.field("media", "fast")
	two := []*Service{w.instance(), w.instance()}
	var wg sync.WaitGroup
	var mu sync.Mutex
	switched := 0
	for _, s := range two {
		s.at = func(step string) {
			if step == "switched" {
				mu.Lock()
				defer mu.Unlock()
				switched++
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if err := s.Pass(context.Background()); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if switched != 6 {
		t.Errorf("%d switches of 6 titles", switched)
	}
	w.ends("by two", w.two.Fast)
}

// The service is stopped at any step: the next one goes on, and nothing is lost or left.
func TestL_C31_ARestartAtEachStep(t *testing.T) {
	each(t, 1, func(t *testing.T, n int) bool {
		w := newWorld(t)
		w.movie(film)
		w.show(ep1)
		w.field("media", "fast")
		step := w.dies(n)
		w.whole("stopped at " + step)
		if n := w.rows("state IN ('waiting', 'copying', 'checking', 'stays')"); n > mostWait {
			t.Errorf("%d moves wait", n)
		}
		w.ends("stopped at "+step, w.two.Fast)
		return step != ""
	})
}

// A storage is away: one title at most waits for it, and none is ordered besides.
func TestL_C31_AStorageIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		for _, fast := range []bool{true, false} {
			for _, when := range []string{"before", "ordering", "copying"} {
				t.Run(fmt.Sprintf("%s, %s, fast %t", way.Name, when, fast), func(t *testing.T) {
					w := newWorldThat(t, way.Name)
					w.films(3)
					w.pass()
					w.field("media", "fast")
					root := w.two.Media
					if fast {
						root = w.two.Fast
					}
					var back func()
					away := func() {
						back = way.Take(t, w.two, root)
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
					if n := w.rows("true"); n > 1 || when == "before" && n != 0 {
						t.Errorf("%d moves, %d wait for the storage", n, w.rows("reason = 'storage-away'"))
					}
					back()
					w.two.Patient(t) // a slow disk is not one that is away
					w.reads()
					w.ends("back", w.two.Fast)
				})
			}
		}
	}
}

// The target is full after five titles: few of those behind them wait for room, a small
// one goes past them, and once there is room again all of them go.
func TestL_C31_TheTargetIsFull(t *testing.T) {
	for _, known := range []bool{true, false} { // whether the catalog knows how large they are
		t.Run(fmt.Sprintf("known %t", known), func(t *testing.T) {
			w := newWorld(t)
			ids := w.films(30)
			small := ids[29]
			for _, id := range ids[5:29] {
				librarytest.Write(t, filepath.Join(w.two.Media, folder(id, ""), "metadata/big.jpg"), []byte(strings.Repeat("b", 50000)))
				w.keep(folder(id, ""))
				if known {
					w.exec(`UPDATE com_nalet_katalog_itemsources SET sizebytes = 50000 WHERE item_id = $1`, id)
				}
			}
			if !known { // else it is behind more than may wait
				w.finished(small, 90)
			}
			w.field("media", "fast")
			w.two.Room(w.two.Fast, 1<<20, 1<<19)
			w.two.Ask(t)
			got := w.switched(func(n int) {
				if n == 5 { // 5 % are left free
					w.two.Room(w.two.Fast, 1<<20, 1<<20/20+20000)
					w.two.Ask(t)
				}
			})
			for range 3 {
				w.pass()
			}
			if len(*got) != 6 || !slices.Contains(*got, small) {
				t.Errorf("%d moved, the small one among them: %t", len(*got), slices.Contains(*got, small))
			}
			n, most := w.rows("state = 'waiting' AND reason = 'no-room'"), mostForRoom
			if !known {
				most = mostWait
			}
			t.Logf("NUMBER full after 5 of 30: %d wait for room", n)
			if n == 0 || n > most || n != w.rows("state <> 'moved'") {
				t.Errorf("%d wait for room, of %d", n, w.rows("state <> 'moved'"))
			}
			if n := w.passing("media"); n != (store.Passing{ToGo: 24}) {
				t.Errorf("%+v", n)
			}
			w.whole("full")
			w.goesOn()
			w.two.Room(w.two.Fast, 1000*storagetest.GB, 500*storagetest.GB)
			w.two.Ask(t)
			if w.pass(); w.rows("state = 'waiting'") != 0 {
				t.Errorf("%d wait with room", w.rows("state = 'waiting'"))
			}
			w.later(notYetLeast + time.Minute)
			w.ends("room again", w.two.Fast)
		})
	}
}

// Room is asked for with what is promised to others.
func TestL_C31_WhatIsPromisedIsNoRoom(t *testing.T) {
	w := newWorld(t)
	w.films(1)
	w.field("media", "fast")
	w.exec(`INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, askedfor, bytes, askedby) VALUES ('p', $1, 'new', $2, 'x')`,
		storagetest.FastID, 470*storagetest.GB)
	w.pass()
	if w.rows("reason = 'no-room'") != 1 {
		t.Errorf("%d wait for room", w.rows("reason = 'no-room'"))
	}
}

// damage has a file of the title id be another than its record says.
func (w *world) damage(id, rel string) {
	w.t.Helper()
	path := filepath.Join(w.lies(id), rel, "versions", versionOf(id), "original.mkv")
	b, err := os.ReadFile(path)
	must(w.t, err)
	b[0] ^= 1
	fi, err := os.Stat(path)
	must(w.t, err)
	must(w.t, os.WriteFile(path, b, 0o644))
	must(w.t, os.Chtimes(path, fi.ModTime(), fi.ModTime()))
	w.keep(rel)
}

// A title that stays keeps its row and isn't ordered again by the field, until it has a
// new version, the field is set anew, or an admin orders it.
func TestL_C31_ATitleThatStays(t *testing.T) {
	for what, again := range map[string]func(w *world){
		"a new version": func(w *world) {
			w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() + interval '1 second' WHERE item_id = $1`, film)
			w.exec(`UPDATE com_nalet_katalog_storagemoves SET since = now() - interval '1 minute'`)
			w.later(2 * restMost)
		},
		"the field set anew": func(w *world) { w.field("media", "fast"); w.later(2 * restLeast) },
		"an admin's order": func(w *world) {
			w.exec(`UPDATE com_nalet_katalog_storages SET finishedto = 'stay'`)
			w.reads()
			w.order(film, "fast")
		},
	} {
		t.Run(what, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.damage(film, folder(film, ""))
			w.field("media", "fast")
			tried := w.begins()
			for range 5 {
				w.pass()
				w.later(25 * time.Hour)
			}
			if is := w.move(film); is != "stays damaged" {
				t.Fatalf("it is %q", is)
			}
			if *tried != 1 {
				t.Errorf("it was tried %d times", *tried)
			}
			if n := w.passing("media"); n != (store.Passing{Stay: 1}) {
				t.Errorf("%+v", n)
			}
			if what != "an admin's order" {
				w.forgets(film) // its failed check would keep it from being read (L.C33)
			}
			again(w)
			w.pass()
			if *tried != 2 {
				t.Errorf("tried %d times after %s", *tried, what)
			}
			w.whole(what)
		})
	}
}

// reads has the set of the storages be read from the catalog, as every 15 seconds.
func (w *world) reads() {
	w.t.Helper()
	must(w.t, storageops.New(w.st, w.cfg).Load(context.Background()))
	w.two.Ask(w.t)
}

// A title without a whole version, which nothing makes, is listed with why once it had
// none for a day; so is one that has no folder in the library.
func TestL_C31_ATitleWithoutAFile(t *testing.T) {
	w := newWorld(t)
	storetest.AddItem(t, w.st, film, "movie", "Sintel", "")
	storetest.AddItem(t, w.st, "odd", "movie", "Sprite Fright", "")
	w.exec(`UPDATE com_nalet_katalog_items SET createdat = now()`)
	w.field("media", "fast")
	if w.pass(); w.rows("true") != 0 {
		t.Fatalf("a title of today: %q, %q", w.move(film), w.move("odd"))
	}
	w.exec(`UPDATE com_nalet_katalog_items SET createdat = now() - interval '25 hours'`)
	w.later(2 * restMost)
	w.pass()
	if w.move(film) != "stays file-gone" || w.move("odd") != "stays file-gone" {
		t.Errorf("%q, %q", w.move(film), w.move("odd"))
	}
	if n := w.passing("media"); n != (store.Passing{Stay: 2}) {
		t.Errorf("%+v", n)
	}
}

// A series goes by itself where none of its episodes is to go, and not before one that is.
func TestL_C31_ASeriesByItself(t *testing.T) {
	w := newWorld(t)
	w.show()
	w.field("media", "fast")
	w.ends("without an episode", w.two.Fast)

	w = newWorld(t)
	w.show(ep1)
	w.damage(ep1, folder(ep1, series))
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s', $1, 'chapters', 'pending')`, ep1)
	w.field("media", "fast")
	if w.pass(); w.lies(series) != w.two.Media || w.rows("true") != 0 {
		t.Errorf("the series goes before its episode: %q", w.move(series))
	}
	w.exec(`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 's'`)
	w.later(2 * restMost)
	w.pass()
	if w.lies(series) != w.two.Fast || w.move(ep1) != "stays damaged" {
		t.Errorf("the series is on %s, its episode %q", w.lies(series), w.move(ep1))
	}
	w.whole("with a damaged episode")

	// The episode stays from the beginning: the series goes all the same.
	w = newWorld(t)
	w.show(ep1)
	w.damage(ep1, folder(ep1, series))
	w.order(ep1, "fast")
	w.pass()
	w.field("media", "fast")
	w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, reason) VALUES ('m', $1, $2, $3, 'stays', 'damaged')`,
		ep1, storagetest.MediaID, storagetest.FastID)
	if w.pass(); w.lies(series) != w.two.Fast {
		t.Errorf("the series stays with an episode that does: %q", w.move(series))
	}
}

// The episodes one file covers go together, once, and each counts.
func TestL_C31_EpisodesOfOneFile(t *testing.T) {
	w := newWorld(t)
	w.show(ep1)
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, coveredby = $2, recordedat = now() WHERE id = $1`, ep2, ep1)
	rel := folder(ep2, series)
	w.write(filepath.Join(w.two.Media, rel, "item.json"), "{}")
	w.keep(rel)
	w.exec(`UPDATE com_nalet_katalog_items SET createdat = now() - interval '9 days'`)
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s', $1, 'chapters', 'pending')`, ep1)
	if is := w.field("media", "fast"); is.Passing.ToGo != 3 {
		t.Errorf("%+v", is.Passing)
	}
	ordered := w.on("ordering", 1, func() {})
	if w.pass(); *ordered {
		t.Error("one goes before its file is finished")
	}
	w.exec(`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 's'`)
	w.later(2 * restMost)
	w.on("copied", 2, func() {
		if n := w.rows("item_id = '" + ep2 + "'"); n != 0 {
			t.Errorf("%d moves of the covered one", n)
		}
	})
	w.pass()
	w.goesOn()
	if w.lies(ep1) != w.two.Fast || w.lies(ep2) != w.two.Fast || w.lies(series) != w.two.Fast {
		t.Error("they lie apart")
	}
	w.ends("moved", w.two.Fast)
}

// What an admin orders meanwhile goes next, then what a flow does.
func TestL_C31_AnAdminsOrderGoesFirst(t *testing.T) {
	w := newWorld(t)
	ids := w.films(5)
	w.field("media", "fast")
	flow := auth.WithPrincipal(context.Background(), (&auth.Automation{Name: "ops.nightly"}).Principal())
	got := w.switched(func(n int) {
		if n == 1 {
			_, err := w.s.Order(flow, ids[3], "fast", "ops.nightly")
			must(t, err)
			w.order(ids[4], "fast")
			if w.rows("orderedby = 'flow'") != 1 || w.rows("orderedby = 'admin' AND askedby = 'tester'") != 1 {
				t.Error("whose orders they are is not on their rows")
			}
		}
	})
	w.pass()
	if want := []string{ids[0], ids[4], ids[3], ids[1], ids[2]}; !slices.Equal(*got, want) {
		t.Errorf("they went as %v", *got)
	}
}

// While an admin's title waits for something, those of the field go on; outside the hours
// none does, and none is ordered.
func TestL_C31_TheHoursAndOnesThatWait(t *testing.T) {
	w := newWorld(t)
	ids := w.films(3)
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('s', $1, 'chapters', 'pending')`, ids[2])
	w.field("media", "fast")
	w.clock(12)
	w.set("library.move.window", "23:00-07:00")
	if w.pass(); w.rows("true") != 0 {
		t.Errorf("%d are ordered outside the hours, with no other move", w.rows("true"))
	}
	w.order(ids[2], "fast")
	w.pass()
	if n := w.rows("orderedby = 'field'"); n != 0 || w.lies(ids[0]) != w.two.Media {
		t.Errorf("%d are ordered outside the hours", n)
	}
	w.later(12 * time.Hour)
	w.pass()
	if w.lies(ids[0]) != w.two.Fast || w.lies(ids[1]) != w.two.Fast || w.move(ids[2]) != "waiting work" {
		t.Errorf("in the hours: %q, %q, %q", w.move(ids[0]), w.move(ids[1]), w.move(ids[2]))
	}
}

// No title is moved to a storage that passes its own on, whoever orders it and however
// close the order is to the change.
func TestL_C31_NoMoveToAStorageThatPassesOn(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.moved()
	w.field("media", "fast")
	ctx := context.Background()
	const want = "STORAGE_PASSES_ON"
	if _, err := w.s.Order(ctx, film, "media", "tester"); code(err) != want || err.Error() != "The storage “media” passes its finished titles on to “fast”." {
		t.Errorf("the order: %v", err)
	}
	if _, err := w.s.Plan(ctx, film, "media"); code(err) != want {
		t.Errorf("its plan: %v", err)
	}
	if _, err := w.st.OrderMoves(ctx, storagetest.MediaID, []store.MoveOrder{{ItemID: film, From: storagetest.FastID}}, "tester"); code(err) != want {
		t.Errorf("an instance that doesn't know the field yet: %v", err)
	}
	if _, err := w.st.OrderMovesAs(ctx, store.ByField, storagetest.FastID, []store.MoveOrder{{ItemID: film, From: storagetest.FastID}}, ""); err == nil {
		t.Error("an order of a field that says otherwise")
	}
	if n := w.rows("true"); n != 0 {
		t.Errorf("%d moves", n)
	}
}

// A pass orders no more after a while, so that what is done at its beginning has its turn.
func TestL_C31_APassEnds(t *testing.T) {
	w := newWorld(t)
	w.films(3)
	w.field("media", "fast")
	got := w.switched(func(int) { w.s.began = w.s.began.Add(-passFor) })
	w.pass()
	if len(*got) != 1 {
		t.Errorf("%d in one pass", len(*got))
	}
	w.goesOn()
	w.ends("the next passes", w.two.Fast)
}

// With nothing to do the titles are not asked for: neither while every storage's stay,
// nor once all have gone.
func TestL_C31_NothingToDoAsksNearlyNothing(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.exec(`UPDATE com_nalet_katalog_itemversions SET state = 'superseded' WHERE item_id = $1`, other) // never finished
	counted, asked := storetest.Counted(t, w.st)
	st := w.st
	hour := func() (all, titles, prints int) {
		w.st = counted
		w.s.st = counted
		asked.Take()
		for range 180 {
			w.later(20 * time.Second)
			w.s.swept = time.Now()
			w.pass()
		}
		for _, sql := range asked.Take() {
			if all++; strings.Contains(sql, "(SELECT i.id, v.id AS version") {
				titles++
			} else if strings.Contains(sql, "pg_stat_user_tables") {
				prints++
			}
		}
		w.st = st
		return all, titles, prints
	}
	w.clock(12)
	w.pass()
	was, titles, prints := hour()
	t.Logf("NUMBER an idle hour with stay: %d statements", was)
	if titles+prints != 0 {
		t.Errorf("with stay the titles are asked for %d times, the counters %d times", titles, prints)
	}
	w.field("media", "fast")
	w.pass()
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET switchedat = $1`, w.s.now())
	w.later(Kept + time.Hour)
	if w.pass(); w.lies(film) != w.two.Fast || w.rows("true") != 0 {
		t.Fatalf("%d moves are left", w.rows("true"))
	}
	w.s.searched = w.s.now() // no search is due within the hour
	hour()
	w.s.searched = w.s.now()
	is, titles, prints := hour()
	t.Logf("NUMBER an idle hour with the field set: %d statements, %d of them for the titles, %d for the counters", is, titles, prints)
	if titles > 2 || prints > 15 {
		t.Errorf("the titles are asked for %d times, the counters %d times", titles, prints)
	}
	// A title that is finished is found within minutes.
	w.movie(ep3)
	w.settled()
	w.later(restLeast + time.Second)
	if w.pass(); w.lies(ep3) != w.two.Fast {
		t.Error("a new title is not found")
	}
}

// settled waits until the counters of the tables say what was written: a session tells
// them once a second at most.
func (w *world) settled() {
	w.t.Helper()
	was, err := w.st.GoingPrint(context.Background())
	must(w.t, err)
	for range 1200 {
		if is, err := w.st.GoingPrint(context.Background()); err != nil || is != was {
			must(w.t, err)
			time.Sleep(1500 * time.Millisecond)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 80,000 titles, 5,000 of them unfinished: what finding the next one and counting them
// takes, at the beginning and near the end.
func TestL_C31_80000Titles(t *testing.T) {
	if testing.Short() {
		t.Skip("it makes 80,000 titles")
	}
	w := newWorld(t)
	// 15,000 movies, then 1,000 series, then their 64,000 episodes.
	const id = `lpad(to_hex(%[1]s %% 256), 2, '0') || 'ac0000-0000-4000-8000-' || lpad((%[1]s)::text, 12, '0')`
	w.exec(`INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, createdat, modifiedat, recordedat)
		SELECT ` + fmt.Sprintf(id, "n") + `, CASE WHEN n < 15000 THEN 'movie' WHEN n < 16000 THEN 'series' ELSE 'episode' END, 'Title ' || n,
			CASE WHEN n >= 16000 THEN ` + fmt.Sprintf(id, "(15000 + n % 1000)") + ` END, now(), now(), now()
		FROM generate_series(0, 79999) n`)
	w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
		SELECT 'ac' || substr(id, 3), id, '{}', 'complete', $1 || '/movies/' || left(id, 2) || '/' || id || '/versions/v',
			now() - make_interval(secs => 200000 - right(id, 12)::int) FROM com_nalet_katalog_items WHERE type <> 'series'`, w.two.Media)
	w.exec(`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recordedat)
		SELECT 'ad' || substr(id, 3), id, 'x.mkv', 1000000, 'present', now() FROM com_nalet_katalog_items WHERE type <> 'series'`)
	// The 5,000 finished longest are not finished: 4,000 by a step, 1,000 as only Finished says.
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		SELECT gen_random_uuid()::varchar, i.id, s, CASE WHEN s = 'chapters' AND right(i.id, 12)::int < 4000 THEN 'pending' ELSE 'done' END
		FROM com_nalet_katalog_items i, unnest(ARRAY['probe', 'transcode', 'package', 'takein', 'chapters', 'subtitles']) s`)
	w.exec(`UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE right(item_id, 12)::int BETWEEN 4000 AND 4999`)
	w.exec(`ANALYZE`)
	is := w.field("media", "fast")
	if is.Passing.ToGo != 80000 {
		t.Fatalf("%+v", is.Passing)
	}
	ctx := context.Background()
	timed := func(what string, most time.Duration, do func()) {
		t.Helper()
		var all []time.Duration
		for range 5 {
			began := time.Now()
			do()
			all = append(all, time.Since(began))
		}
		slices.Sort(all)
		t.Logf("NUMBER %s: %s", what, all[2].Round(time.Millisecond/10))
		if all[2] > most {
			t.Errorf("%s took %s", what, all[2])
		}
	}
	measure := func(when string) {
		t.Helper()
		timed(when+", the next ones", 500*time.Millisecond, // of a busy machine; it is to be 100 ms
			func() { _, err := w.st.NextToGo(ctx, "", nil, atOnce); must(t, err) })
		timed(when+", the count", time.Second, func() { _, err := w.st.PassingOn(ctx, []string{""}); must(t, err) })
		timed(when+", a page of them", 2*time.Second, func() {
			_, _, _, err := w.s.List(ctx, "", "media", store.MoveFilter{State: store.ToGo})
			must(t, err)
		})
		timed(when+", the counters", time.Second, func() { _, err := w.st.GoingPrint(ctx); must(t, err) })
	}
	measure("80,000 to go")
	alone, err := w.st.NextToGo(ctx, "", nil, 1000)
	must(t, err)
	timed("1,000 left alone for a while, the next ones", 500*time.Millisecond, func() {
		if next, err := w.st.NextToGo(ctx, "", alone, 1); err != nil || !slices.Equal(next, []string{"88ac0000-0000-4000-8000-000000005000"}) {
			t.Errorf("%v, %v", next, err)
		}
	})
	alone, err = w.st.NextToGo(ctx, "", nil, 60000)
	must(t, err)
	timed("60,000 left alone for a while, the next ones", 500*time.Millisecond, func() {
		if next, err := w.st.NextToGo(ctx, "", alone, atOnce); err != nil || len(next) != atOnce || slices.Contains(alone, next[0]) {
			t.Errorf("%d, %v", len(next), err)
		}
	})
	timed("the plan", 10*time.Second, func() {
		p, err := storageops.New(w.st, w.cfg).PassPlan(ctx, "media", "stay")
		if err != nil || p != nil {
			t.Errorf("%+v, %v", p, err)
		}
		n, bytes, err := w.st.TitlesBytes(ctx, "")
		if err != nil || n != 80000 || bytes != 78000*1000000 { // an original on its way out is none
			t.Errorf("%d titles, %d bytes, %v", n, bytes, err)
		}
	})
	// Past the 1,000 that are not finished to the first that is.
	w.s.searched, w.s.searchedOn = w.s.now(), []string{storagetest.MediaID, storagetest.FastID}
	set, err := library.ReadSettings(ctx, w.st.Pool())
	must(t, err)
	asks, began := 0, time.Now()
	for w.s.began = time.Now(); w.rows("true") == 0 && asks < 20; asks++ {
		if due, err := w.s.passDue(ctx); err != nil || !due {
			t.Fatalf("due %t, %v", due, err)
		}
		_, err := w.s.passOn(ctx, set)
		must(t, err)
	}
	t.Logf("NUMBER 1,000 that aren't finished are asked in %d passes, %s together", asks, time.Since(began).Round(time.Millisecond))
	if n := w.rows("right(item_id, 12)::int = 5000"); n != 1 || w.rows("true") != 1 {
		t.Errorf("%d moves, %d of the first finished one", w.rows("true"), n)
	}
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE right(id, 12)::int >= 5000`, storagetest.FastID)
	w.exec(`ANALYZE`)
	measure("5,000 left")
	// None that has a version may go: the series are looked at too.
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE step = 'chapters' AND right(item_id, 12)::int < 5000`)
	measure("5,000 left, all with a step")
	w.exec(`UPDATE com_nalet_katalog_items SET storage_id = NULL`)
	w.exec(`INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, orderedby, since)
		SELECT 'mm' || substr(id, 3), id, $1, $2, CASE WHEN n % 10 = 0 THEN 'stays' ELSE 'moved' END, 'field', now()
		FROM (SELECT id, right(id, 12)::int AS n FROM com_nalet_katalog_items) i WHERE n BETWEEN 6000 AND 15999`, storagetest.MediaID, storagetest.FastID)
	measure("80,000 to go, 1,000 of them stay, 9,000 rows of moved ones")
	all, err := w.st.NextToGo(ctx, "", nil, 80000)
	must(t, err)
	// Neither the series, nor the 900 with a version that stay, nor the one that is ordered.
	if len(all) != 80000-5000-1000-900-1 || slices.ContainsFunc(all, func(id string) bool { return id[24:] < "000000005000" }) {
		t.Errorf("%d may go", len(all))
	}
}

// A storage is emptied while its titles play, in the five steps of the specification.
func TestL_C32_AStorageIsEmptied(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	large := t.TempDir() + "/large"
	must(t, os.MkdirAll(large, 0o755))
	w.cfg.LibraryVolumes["large"] = large
	w.two.Room(large, 1000*storagetest.GB, 500*storagetest.GB)
	ops := storageops.New(w.st, w.cfg)

	// On fast: a film, one that is damaged, one that is watched, one that is encoded again
	// in the middle, one whose original alone is there, a series with one episode there and
	// one on media.
	const damaged, watched, again, alone = "3f0c0000-0000-4000-8000-000000000003", "3f0c0000-0000-4000-8000-000000000004",
		"3f0c0000-0000-4000-8000-000000000005", "3f0c0000-0000-4000-8000-000000000006"
	for _, id := range []string{film, damaged, watched, again, alone} {
		w.movie(id)
	}
	w.exec(`UPDATE com_nalet_katalog_itemversions SET state = 'taken', completedat = NULL WHERE item_id = $1`, alone)
	w.show(ep1)
	w.moved()
	w.later(-Kept - time.Hour) // the clock is that of the catalog again
	storetest.AddItem(t, w.st, ep2, "episode", "Episode 2", series)
	w.titled(ep2, folder(ep2, series))
	w.damage(damaged, folder(damaged, ""))
	w.has[folder(damaged, "")] = w.holds(filepath.Join(w.two.Fast, folder(damaged, "")))
	w.field("media", "fast") // as it was before
	watching, err := os.Open(filepath.Join(w.two.Fast, folder(watched, ""), "versions", versionOf(watched), "original.mkv"))
	must(t, err)
	defer watching.Close()

	// 1. The new volume is made a storage.
	_, err = ops.Add(ctx, "large", nil, "tester")
	must(t, err)
	w.s = w.instance()
	// 2. New titles go elsewhere, and who passes its own on to the old one to the new.
	_, err = ops.Update(ctx, "large", store.StorageChange{NewTitles: true}, "tester")
	must(t, err)
	to := "large"
	if _, err := ops.Update(ctx, "fast", store.StorageChange{FinishedTo: &to}, "tester"); code(err) != "STORAGE_PASSES_ON" ||
		err.Error() != "The storage “media” passes its finished titles on to “fast”." {
		t.Fatalf("a chain: %v", err)
	}
	w.field("media", "large")
	// 3. The old one's go to the new one.
	if is := w.field("fast", "large"); *is.Passing != (store.Passing{ToGo: 7}) {
		t.Errorf("%+v", is.Passing)
	}
	where := func(id string) string {
		on, err := store.StorageOf(ctx, w.st.Pool(), id)
		must(t, err)
		return w.two.Set.ByID(on).Name
	}
	renewed := false
	w.s.at = func(step string) {
		if step == "switched" && !renewed { // encoded again while the others move
			renewed = true
			w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('again', $1, 'transcode', 'pending')`, again)
		}
	}
	w.pass()
	w.goesOn()
	// 4. What is still to go, and what stays, with why.
	if n := w.passing("fast"); n != (store.Passing{ToGo: 1, Stay: 1}) || where(again) != "fast" {
		t.Errorf("%+v, the one encoded again is on %s", n, where(again))
	}
	list := func(state string) (out []string) {
		all, total, _, err := w.s.List(ctx, "", "fast", store.MoveFilter{State: state})
		must(t, err)
		for _, m := range all {
			out = append(out, strings.TrimSpace(m.ItemID+" "+m.FromName+" "+m.ToName+" "+m.Reason))
		}
		if int(total) != len(all) {
			t.Errorf("%s: %d of %d", state, len(all), total)
		}
		return out
	}
	if got := list(store.ToGo); !slices.Equal(got, []string{again + " fast large"}) {
		t.Errorf("to go: %v", got)
	}
	if got := list(store.MoveStays); !slices.Equal(got, []string{damaged + " fast large damaged"}) {
		t.Errorf("they stay: %v", got)
	}
	b := make([]byte, 8)
	if n, err := watching.Read(b); err != nil || string(b[:n]) != "the film" {
		t.Errorf("who watches reads %q, %v", b[:n], err)
	}
	w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE id = 'again'`)
	w.exec(`UPDATE com_nalet_katalog_itemversions SET completedat = now() WHERE item_id = $1`, again)
	w.later(2 * notYetLeast)
	w.pass()
	for _, id := range []string{film, watched, again, alone, series, ep1, ep2} {
		if where(id) != "large" {
			t.Errorf("%s is on %s: %q", id, where(id), w.move(id))
		}
	}
	// 5. It is taken out once no title and no old folder lies on it.
	holds := func(n int) {
		t.Helper()
		if err := ops.Remove(ctx, "fast", "tester"); code(err) != "STORAGE_HOLDS_TITLES" || !strings.HasPrefix(err.Error(), fmt.Sprint(n, " title")) {
			t.Errorf("taken out with %d: %v", n, err)
		}
	}
	holds(7) // six old folders, and the damaged one
	w.later(Kept + time.Hour)
	w.pass()
	holds(1)
	if n := w.passing("fast"); n != (store.Passing{Stay: 1}) {
		t.Errorf("%+v", n)
	}
	w.exec(`DELETE FROM com_nalet_katalog_items WHERE id = $1`, damaged)
	must(t, ops.Remove(ctx, "fast", "tester"))
	if all := w.two.Set.All(); len(all) != 2 || all[0].FinishedTo != "large" || all[1].FinishedTo != storage.Stay {
		t.Errorf("the storages after it: %+v", all)
	}
}

// The first storage is emptied too: it stays one, and says what stays on it.
func TestL_C32_TheFirstStorageIsEmptied(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.movie(other)
	w.show(ep1)
	w.damage(other, folder(other, ""))
	w.field("media", "fast")
	w.pass()
	w.later(Kept + time.Hour)
	w.pass()
	if n := w.passing("media"); n != (store.Passing{Stay: 1}) || w.move(other) != "stays damaged" {
		t.Errorf("%+v, %q", n, w.move(other))
	}
	if err := storageops.New(w.st, w.cfg).Remove(context.Background(), "media", "tester"); code(err) != "STORAGE_IN_USE" {
		t.Errorf("taken out: %v", err)
	}
	w.whole("emptied")
	if left := w.files(w.two.Media + "/movies"); !slices.ContainsFunc(left, func(f string) bool { return strings.Contains(f, other) }) ||
		slices.ContainsFunc(left, func(f string) bool { return strings.Contains(f, film) }) {
		t.Errorf("on media are %v", left)
	}
}
