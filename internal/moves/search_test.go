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

	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
)

// listings has it be counted how often each folder is listed, until over.
func (w *world) listings() (of func(path string) int, over func()) {
	var mu sync.Mutex
	n := map[string]int{}
	over = w.two.Hold(func(op, path string) bool {
		if op == "readdir" {
			mu.Lock()
			defer mu.Unlock()
			n[path]++
		}
		return false
	})
	return func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return n[path]
	}, over
}

// However many titles there are, the search takes no more accesses than there are folders
// they lie in: 80,000 movies on two storages, each where the catalog says.
func TestL_C27_TheSearchOf80000Titles(t *testing.T) {
	if testing.Short() {
		t.Skip("it makes 80,000 folders")
	}
	w := newWorld(t)
	for n := range 80000 {
		top := w.two.Media
		if n/256%2 == 1 {
			top = w.two.Fast
		}
		dir := fmt.Sprintf("%s/movies/%02x/%02xac0000-0000-4000-8000-%012d", top, n%256, n%256, n)
		if n < 512 {
			must(t, os.MkdirAll(filepath.Dir(dir), 0o755))
		}
		must(t, os.Mkdir(dir, 0o755))
	}
	w.exec(`INSERT INTO com_nalet_katalog_items (id, type, title, storage_id, createdat, modifiedat, recordedat)
		SELECT lpad(to_hex(n % 256), 2, '0') || 'ac0000-0000-4000-8000-' || lpad(n::text, 12, '0'), 'movie', 'Title ' || n,
			CASE WHEN n / 256 % 2 = 1 THEN $1 END, now(), now(), now() FROM generate_series(0, 79999) n`, storagetest.FastID)
	w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir, completedat)
		SELECT 'ac' || substr(id, 3), id, '{}', 'complete', CASE WHEN storage_id IS NULL THEN $1 ELSE $2 END || '/movies/' || left(id, 2) || '/' || id || '/versions/v', now()
		FROM com_nalet_katalog_items`, w.two.Media, w.two.Fast)
	var mu sync.Mutex
	n := 0
	over := w.two.Hold(func(string, string) bool {
		mu.Lock()
		defer mu.Unlock()
		n++
		return false
	})
	began, met := time.Now(), w.on("not there", 1, func() {})
	w.pass()
	took := time.Since(began)
	over()
	t.Logf("%d accesses, %s", n, took)
	if n > 1100 || n < 512 || *met {
		t.Errorf("%d accesses, and a title that is not there %t", n, *met)
	}
	if w.s.looks != nil || w.s.searched.IsZero() {
		t.Error("the search did not come to its end")
	}
}

// While the titles are looked for the others have their turn: one that is ordered begins
// with the next slice, and the search goes on behind it where it stopped.
func TestL_C27_AnOrderDoesNotWaitForTheSearch(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	w.show(ep1)
	w.moved()
	w.movie(other)
	w.restored(folder(film, ""), seriesFolder, folder(ep1, series))
	w.s.slice = 0
	listed, over := w.listings()
	var steps []string
	w.s.at = func(step string) {
		if step != "searching" && step != "copying" && step != "found" {
			return
		}
		if steps = append(steps, step); len(steps) == 1 {
			w.order(other, "fast")
		}
	}
	w.pass()
	over()
	if len(steps) < 3 || steps[0] != "searching" || steps[1] != "copying" {
		t.Errorf("the steps: %v", steps)
	}
	if n := len(slices.DeleteFunc(slices.Clone(steps), func(s string) bool { return s != "found" })); n != 3 {
		t.Errorf("%d were found: %v", n, steps)
	}
	w.whole("found, and moved")
	w.onTop("found, and moved", w.two.Fast, film, series, ep1, other)
	for _, top := range []string{w.two.Media, w.two.Fast} {
		for _, dir := range []string{"/movies", "/series", "/movies/3f", "/series/5e"} {
			if _, err := os.Stat(top + dir); err == nil && listed(top+dir) != 1 {
				t.Errorf("%s was listed %d times", top+dir, listed(top+dir))
			}
		}
	}
	if w.s.looks != nil {
		t.Error("the search goes on still")
	}

	// Where the lock is lost in the middle of it, it ends there; the next pass goes on.
	w.goesOn()
	w.ends("moved", w.two.Fast)
	w.restored(folder(film, ""), folder(other, ""))
	n := 0
	w.s.at = func(step string) {
		if step == "not there" {
			if n++; n == 1 {
				w.losesLock()
				w.exec(`UPDATE com_nalet_katalog_itemversions SET state = 'building' WHERE item_id = $1`, film) // nothing is looked for of it
			}
		}
	}
	if err := w.s.Pass(context.Background()); err == nil || n != 1 {
		t.Errorf("the lock was lost, and it looked at %d titles: %v", n, err)
	}
	w.onTop("the lock was lost", w.two.Media, film, other)
	w.exec(`UPDATE com_nalet_katalog_itemversions SET state = 'complete' WHERE item_id = $1`, film)
	listed, over = w.listings()
	w.pass()
	over()
	w.onTop("it went on", w.two.Fast, other)
	if listed(w.two.Media+"/movies") > 0 {
		t.Error("it began anew")
	}
}

// A series' folder on another storage that holds only its episodes is not the series: that
// one is on its own storage, and one look there says so. A folder that is of no title, or
// lies where no title does, is nothing.
func TestL_C27_WhatTheSearchPassesOver(t *testing.T) {
	w := newWorld(t)
	w.show(ep1, ep2)
	w.order(ep1, "fast")
	w.pass()
	w.later(Kept + time.Hour)
	w.settles()
	w.whole("one episode moved")
	w.gone("one episode moved", w.two.Media, folder(ep1, series))
	w.movie(film)
	w.write(w.two.Fast+"/movies/3f/notes/a.txt", "x")
	w.write(w.two.Fast+"/movies/ab/"+film+"/a.txt", "x")
	w.write(w.two.Fast+"/movies/"+film, "a file")
	w.s = w.instance()
	var mu sync.Mutex
	asked := map[string]int{}
	over := w.two.Hold(func(op, path string) bool {
		if op == "lstat" {
			mu.Lock()
			defer mu.Unlock()
			asked[strings.TrimPrefix(path, w.two.Media)]++
		}
		return false
	})
	met, said := w.on("not there", 1, func() {}), logged(t)
	must(t, w.s.search(context.Background()))
	over()
	mu.Lock()
	defer mu.Unlock()
	if want := "/" + seriesFolder + "/item.json"; len(asked) != 1 || asked[want] != 1 || *met || said.Len() > 0 {
		t.Errorf("asked for %v; not there %t; the log: %s", asked, *met, said)
	}
}

// Wherever a storage stops answering in the search, that ends soon, nothing is taken for
// what it is not, and the title is found once the storage answers again.
func TestL_C27_AStorageThatHangsInTheSearch(t *testing.T) {
	for _, own := range []bool{false, true} {
		for nth := 2; ; nth += 7 {
			w := newWorldThat(t, notAnswering)
			w.movie(film)
			w.moved()
			w.restored(folder(film, ""))
			top := w.two.Fast
			if own {
				top = w.two.Media
			}
			h := w.two.HangFrom(top, nth)
			began := time.Now()
			if err := w.s.search(context.Background()); err != nil {
				t.Errorf("own %t, access %d: %v", own, nth, err)
			}
			took := time.Since(began)
			_, at, _ := h.Over()
			if at == "" {
				if nth < 6 {
					t.Errorf("own %t: only %d accesses", own, nth)
				}
				break
			}
			if took > 8*limit {
				t.Errorf("own %t, %s hangs: the search took %s", own, at, took)
			}
			for range 20 {
				w.later(searchLeast + time.Minute)
				w.settles()
				if w.lies(film) == w.two.Fast {
					break
				}
			}
			w.whole(at)
			w.onTop(at, w.two.Fast, film)
		}
	}
}

// How often the titles are looked for where a storage comes and goes: once an hour at the
// most, and once a day where it doesn't.
func TestL_C27_HowOftenTheTitlesAreLookedFor(t *testing.T) {
	for _, comes := range []bool{true, false} {
		w := newWorld(t)
		w.movie(film)
		w.clock(0)
		searches, last := 0, w.s.searched
		for m := range 48 * 6 {
			if comes && m%5 == 0 { // it was away for a moment
				w.s.searchedOn = []string{storagetest.MediaID}
			}
			w.pass()
			if w.s.searched != last {
				searches, last = searches+1, w.s.searched
			}
			w.later(10 * time.Minute)
		}
		if comes && (searches < 24 || searches > 48) || !comes && searches != 2 {
			t.Errorf("a storage comes and goes %t: %d searches in two days", comes, searches)
		}
	}
}
