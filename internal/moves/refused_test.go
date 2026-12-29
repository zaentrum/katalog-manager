package moves

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A storage that says it has room and refuses what is written, as a share with a limit:
// of the many titles that are to go there no more than 27 are begun for nothing in a day,
// nothing of those that wait is listed, and what fits goes on. Once it takes writes again
// everything is moved within the hour.
func TestL_C27_AStorageThatRefusesWhatIsWritten(t *testing.T) {
	const kb = 1 << 10
	w := newWorld(t)
	id := func(n int) string { return fmt.Sprintf("3f0c0000-0000-4000-8000-0000000001%02d", n) }
	const big, small = 18, 2 // two small ones are ordered last
	for n := range big + small {
		dir := w.movie(id(n))
		if n < big {
			for i := range 8 {
				librarytest.Write(t, fmt.Sprintf("%s/metadata/big-%d.jpg", dir, i), []byte(strings.Repeat("b", 40*kb+n*kb%(11*kb))))
			}
			w.keep(folder(id(n), ""))
		}
	}
	w.clock(0)
	w.s.tries = tries
	w.two.Takes(w.two.Fast, 200*kb)
	for n := range big + small {
		w.order(id(n), "fast")
	}
	begun, said := w.begins(), logged(t)
	moved := func() (n int) {
		return w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE state = 'moved'`)
	}
	var mu sync.Mutex
	listed := 0
	w.two.Hold(func(op, path string) bool {
		if op == "readdir" && strings.HasPrefix(path, w.two.Media+"/movies/") && strings.Count(strings.TrimPrefix(path, w.two.Media), "/") == 3 {
			mu.Lock()
			defer mu.Unlock()
			listed++
		}
		return false
	})
	w.pass()
	w.pass()
	if n := moved(); n != small {
		t.Errorf("%d of the %d titles that fit moved", n, small)
	}
	for at := time.Duration(0); at < 24*time.Hour-time.Minute; {
		step := time.Minute
		if at >= 25*time.Minute {
			step = 12 * time.Minute
		}
		at += step
		w.later(step)
		w.pass()
	}
	refused := *begun - small
	if refused > mostRefused || refused < 20 {
		t.Errorf("%d copies were begun for nothing in a day", refused)
	}
	mu.Lock()
	if n := listed; n > *begun*3 { // when it is copied, and before and after the switch
		t.Errorf("the titles' folders were listed %d times for %d copies", n, *begun)
	}
	mu.Unlock()
	for n := range big {
		w.moves(id(n), "waiting no-room")
	}
	if n := strings.Count(said.String(), "refuses what is written"); n != 1 {
		t.Errorf("it is logged %d times", n)
	}
	w.clean("refused")
	w.whole("refused")

	w.two.Takes(w.two.Fast, 0)
	for range 61 {
		w.later(time.Minute)
		w.pass()
	}
	if n := moved(); n != big+small {
		t.Errorf("an hour after it takes writes again %d titles moved", n)
	}
	if len(w.s.refused) > 0 {
		t.Error("it counts as one that refuses still")
	}
	w.whole("it takes writes again")
}

// What a storage took when it refused, how long it is left alone, and when that is over.
func TestL_C27_WhatARefusalSays(t *testing.T) {
	now := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	fast := &storage.Disk{Storage: storage.Storage{ID: storagetest.FastID, Name: "fast"}}
	anew := func() *Service {
		return &Service{tries: tries, said: map[string]string{}, refused: map[string]*refusal{}, now: func() time.Time { return now }}
	}
	s := anew()
	refuses := func(took, open int64) {
		s.wrote(&run{to: fast, m: store.StorageMove{Bytes: 1000, Copied: took + open}, open: open, refused: true}, &held{reason: store.MoveForRoom})
	}
	comes := func(bytes int64) { s.wrote(&run{to: fast, m: store.StorageMove{Bytes: bytes, Copied: bytes}}, nil) }
	takes := func(when string, needs int64, want bool) {
		t.Helper()
		if is := s.takes(fast.ID, needs); is != want {
			t.Errorf("%s: %d bytes go there: %t", when, needs, is)
		}
	}
	takes("it never refused", 1<<40, true)
	refuses(100, 20)
	takes("it took a hundred", 100, true)
	takes("what was not on the disk yet does not count", 101, false)
	comes(60)
	takes("sixty of it went there", 40, true)
	takes("sixty of it went there", 41, false)
	now = now.Add(time.Minute - time.Second)
	takes("a second before the minute is over", 41, false)
	now = now.Add(time.Second)
	takes("a minute later", 1000, true)
	for n, wait := range []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour, time.Hour} {
		refuses(100, 0)
		takes(fmt.Sprint("refused again, ", n), 101, false)
		now = now.Add(wait - time.Second)
		takes(fmt.Sprint("refused again, ", n, ", nearly over"), 101, false)
		now = now.Add(time.Second)
		takes(fmt.Sprint("refused again, ", n, ", over"), 101, true)
	}
	comes(100) // that says no more than what is known
	refuses(100, 0)
	now = now.Add(5 * time.Minute)
	takes("one that fits came through, and the count goes on", 101, false)
	now = now.Add(time.Hour)
	comes(101)
	takes("one that needs more came through", 1<<40, true)
	refuses(100, 0)
	now = now.Add(time.Minute)
	takes("and the count begins anew", 101, true)
	s.wrote(&run{to: fast, m: store.StorageMove{Bytes: 1000}}, errors.New("a file can't be read"))
	takes("another failure says nothing of it", 101, true)

	// What fits is refused too: nothing goes there before the time is over, and however it
	// goes on, there are no more than 27 in a day.
	for _, fifth := range []bool{false, true} {
		s = anew()
		n, since := 0, now
		for ; now.Sub(since) < 24*time.Hour; now = now.Add(10 * time.Second) {
			if !s.takes(fast.ID, 1000) {
				continue
			}
			refuses(100, 0)
			if n++; n == 1 && !fifth || n == 5 && fifth {
				takes("it took a hundred before", 100, true)
				refuses(90, 0)
				takes("less than it took was refused", 1, false)
				n++
			}
		}
		if n > mostRefused || n < mostRefused-1 {
			t.Errorf("%d refusals in a day", n)
		}
		now = now.Add(time.Hour)
		takes("the next day", 1000, true)
	}
}

// ---- a title that became smaller, an order at a bad moment ----

// A move that waits for room is listed anew once after a restart, as its title may have
// become smaller meanwhile, and not with each pass.
func TestL_C27_SmallerWhileTheServiceWasDown(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	librarytest.Write(t, dir+"/metadata/big.jpg", []byte(strings.Repeat("b", 1000)))
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 50*storagetest.GB+100)
	w.two.Ask(t)
	w.order(film, "fast")
	w.pass()
	w.pass()
	w.moves(film, "waiting no-room")
	var bytes int64
	size := func() int64 {
		must(t, w.st.Pool().QueryRow(context.Background(), `SELECT bytes FROM com_nalet_katalog_storagemoves`).Scan(&bytes))
		return bytes
	}
	was := size()
	librarytest.Write(t, dir+"/metadata/big.jpg", []byte("b"))
	w.keep(folder(film, ""))
	w.s = w.instance()
	var mu sync.Mutex
	listed := 0
	w.two.Hold(func(op, path string) bool {
		if op == "readdir" && path == dir {
			mu.Lock()
			defer mu.Unlock()
			listed++
		}
		return false
	})
	for range 10 {
		w.pass()
	}
	w.moves(film, "waiting no-room")
	mu.Lock()
	if listed != 1 {
		t.Errorf("its folder was listed %d times in ten passes", listed)
	}
	mu.Unlock()
	if size() != was-999 {
		t.Errorf("it is of %d bytes, not %d", bytes, was-999)
	}
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 50*storagetest.GB+was-1)
	w.two.Ask(t)
	w.pass()
	w.moves(film, store.MoveMoved)
	w.whole("smaller")
}
