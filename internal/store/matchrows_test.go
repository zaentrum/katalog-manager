package store_test

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C48: the rows of the titles that have an id and none are made at each
// start.

// kcUncounted adds a matched movie whose id the trigger did not see, as a
// restore with the triggers off leaves it.
func kcUncounted(t *testing.T, st *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		kcTitle(t, st, id, "movie")
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_matches WHERE item_id = $1`, id)
	}
}

const kcRows = `SELECT count(*) FROM com_nalet_katalog_matches WHERE item_id = $1`

func TestKC48TheMissingRowsAreMadeAtEachStart(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcUncounted(t, st, "uncounted")
	kcTitle(t, st, "counted", "movie")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET revision = 3, matchedby = 'ADMIN' WHERE item_id = 'counted'`)
	storetest.AddItem(t, st, "unmatched", "movie", "A Title", "")

	if err := st.EnsureMatchChecks(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"uncounted": 1, "counted": 1, "unmatched": 0} {
		if n := storetest.Count(t, st, kcRows, id); n != want {
			t.Errorf("%s has %d rows, want %d", id, n, want)
		}
	}
	for id, want := range map[string]string{"uncounted": "7 1 - - -", "counted": "7 3 - - -"} {
		if got := kcRow(t, st, id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matches
		WHERE item_id = 'uncounted' AND matchedby IS NULL AND matchedat IS NULL AND searched`); n != 1 {
		t.Error("a row made at a start says who made the match, or when, or takes a name later")
	}
}

// K.C48: making the rows waits for no title and no id a writer holds: those are
// left for the next start, and no row is of an id that is gone.
func TestKC48TheMissingRowsBesideWriters(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcUncounted(t, st, "losing", "held", "free")
	beside, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = beside.Rollback(ctx) }()
	for _, sql := range []string{
		`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = 'losing'`,
		`SELECT 1 FROM com_nalet_katalog_items WHERE id = 'held' FOR UPDATE`,
	} {
		if _, err := beside.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	within, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := st.EnsureMatchChecks(within); err != nil {
		t.Fatalf("beside a writer: %v", err)
	}
	for id, want := range map[string]int{"losing": 0, "held": 0, "free": 1} {
		if n := storetest.Count(t, st, kcRows, id); n != want {
			t.Errorf("%s has %d rows beside the writer, want %d", id, n, want)
		}
	}
	if err := beside.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureMatchChecks(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"losing": 0, "held": 1} {
		if n := storetest.Count(t, st, kcRows, id); n != want {
			t.Errorf("%s has %d rows after the writer, want %d", id, n, want)
		}
	}
}

// K.C48: two servers that start at once, beside writers of ids: no start and no
// write fails, and every title with an id has the row of it.
func TestKC48TwoStartsBesideWrites(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	const titles = 300
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 't' || g, 'movie', 'A Title ' || g, now(), now() FROM generate_series(1, $1::int) g`, titles)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT 'e' || g, 't' || g, 'tmdb', g::text FROM generate_series(1, $1::int) g`, titles)
	stop := make(chan struct{})
	var writers, starts sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET externalid = $2
				WHERE item_id = 't' || $1::int`, 1+i%titles, strconv.Itoa(titles+i)); err != nil {
				t.Errorf("a write beside a start: %v", err)
				return
			}
		}
	}()
	for range 20 {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_matches`)
		for range 2 {
			starts.Add(1)
			go func() {
				defer starts.Done()
				if err := st.EnsureMatchChecks(ctx); err != nil {
					t.Errorf("a start: %v", err)
				}
			}()
		}
		starts.Wait()
	}
	close(stop)
	writers.Wait()
	// Any a writer held is made now.
	if err := st.EnsureMatchChecks(ctx); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids e
		LEFT JOIN com_nalet_katalog_matches m ON m.item_id = e.item_id WHERE m.tmdbid IS DISTINCT FROM e.externalid`); n != 0 {
		t.Errorf("%d titles' rows have another id than the title, or none", n)
	}
}

// K.C48: what a start costs on 20,000 titles, with every row to make and with
// none.
func TestKC48WhatTheMissingRowsCost(t *testing.T) {
	if testing.Short() {
		t.Skip("a catalog of 20,000 titles")
	}
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, year, durationms, createdat, modifiedat)
		SELECT 't' || g, 'movie', 'A Title ' || g, 2000, 6000000, now(), now() FROM generate_series(1, 20000) g`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT 'e' || g, 't' || g, 'tmdb', g::text FROM generate_series(1, 20000) g`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_matches`)
	storetest.Exec(t, st, `ANALYZE`)
	start := func() time.Duration {
		began := time.Now()
		if err := st.EnsureMatchChecks(ctx); err != nil {
			t.Fatal(err)
		}
		return time.Since(began)
	}
	all := start()
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matches`); n != 20000 {
		t.Fatalf("%d rows made", n)
	}
	storetest.Exec(t, st, `ANALYZE`)
	none := time.Hour
	for range 5 {
		none = min(none, start())
	}
	t.Logf("20,000 titles: %v with every row to make, %v with none", all, none)
	if none > time.Second {
		t.Errorf("a start with nothing to make took %v", none)
	}
}
