package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C13 of the specification: collections made from enrichment.

// film adds a movie of a year (0: none) that the reference database knows as
// tmdb, in the series of films series ("": none is kept).
func film(t *testing.T, st *store.Store, id string, year int, tmdb, series string) {
	t.Helper()
	// What a film of the same id, deleted by the statement alone, left.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)
	storetest.AddItem(t, st, id, "movie", "The Film "+id, "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = NULLIF($2::int, 0) WHERE id = $1`, id, year)
	if tmdb != "" {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ('tmdb-' || $1::text, $1, 'tmdb', $2)`, id, tmdb)
	}
	if series != "" {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ('series-' || $1::text, $1, 'tmdb-collection', $2)`, id, series)
	}
}

// said is what the reference database says of a series.
func said(name, description string) *store.FilmSeriesDetails {
	return &store.FilmSeriesDetails{Name: name, Description: &description}
}

func settle(t *testing.T, st *store.Store, series string, d *store.FilmSeriesDetails) store.SettledSeries {
	t.Helper()
	out, err := st.SettleFilmSeries(context.Background(), series, d)
	if err != nil {
		t.Fatalf("settle %s: %v", series, err)
	}
	return out
}

// seriesIs is every collection of a series of films: its name, who made it and
// its titles.
func seriesIs(t *testing.T, st *store.Store) string {
	t.Helper()
	return lines(t, st, `SELECT c.name || ' (' || c.madeby || '): ' || COALESCE((SELECT string_agg(n.item_id, ' '
			ORDER BY n.position) FROM com_nalet_katalog_collectionitems n WHERE n.collection_id = c.id), '')
		FROM com_nalet_katalog_collections c WHERE c.filmseries IS NOT NULL ORDER BY c.filmseries`)
}

func wantSeries(t *testing.T, st *store.Store, when, want string) {
	t.Helper()
	if got := seriesIs(t, st); got != want {
		t.Errorf("%s: %q, want %q", when, got, want)
	}
}

// idsOf are the reference ids of a title.
func idsOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return lines(t, st, `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1
		ORDER BY source, id`, id)
}

// Enrichment keeps the id of a film's series among its reference ids, and only
// while the film is the one it asked about; a locked title's too.
func TestTheSeriesOfAFilmIsKeptWithItsIds_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "")
	keep := func(id string, tmdb int64, series, wantBefore string, wantKept bool) {
		t.Helper()
		before, kept, err := st.KeepFilmSeries(ctx, id, tmdb, series, nil)
		if err != nil || before != wantBefore || kept != wantKept {
			t.Errorf("keep %s of %s as %d: %q %v %v, want %q %v", series, id, tmdb, before, kept, err, wantBefore, wantKept)
		}
	}
	keep("a", 11, "900", "", true)
	keep("a", 11, "900", "900", true)
	if got := idsOf(t, st, "a"); got != "tmdb 11\ntmdb-collection 900" {
		t.Errorf("its ids: %q", got)
	}
	keep("a", 12, "901", "", false) // matched to another film meanwhile
	keep("gone", 11, "901", "", false)
	if got := idsOf(t, st, "a"); got != "tmdb 11\ntmdb-collection 900" {
		t.Errorf("an answer about another film changed its ids: %q", got)
	}
	keep("a", 11, "901", "900", true)
	if got := idsOf(t, st, "a"); got != "tmdb 11\ntmdb-collection 901" {
		t.Errorf("in another series: %q", got)
	}
	keep("a", 11, "", "901", true)
	if got := idsOf(t, st, "a"); got != "tmdb 11" {
		t.Errorf("in none: %q", got)
	}

	film(t, st, "locked", 2001, "13", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = 'locked'`)
	keep("locked", 13, "900", "", true)
	if got := idsOf(t, st, "locked"); got != "tmdb 13\ntmdb-collection 900" {
		t.Errorf("a locked title's ids: %q", got)
	}
	storetest.AddItem(t, st, "show", "series", "A Show", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('ts', 'show', 'tmdb', '11')`)
	keep("show", 11, "900", "", false)
	film(t, st, "unmatched", 2001, "", "")
	keep("unmatched", 11, "900", "", false)
}

// Where the ids say who set them, the series' id says what the match's does.
func TestTheSeriesIdIsSetByWhoSetTheMatch_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemexternalids ADD COLUMN IF NOT EXISTS setby VARCHAR(20)`)
	film(t, st, "a", 2001, "11", "")
	film(t, st, "b", 2001, "12", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET setby = 'match' WHERE item_id = 'a'`)
	for id, tmdb := range map[string]int64{"a": 11, "b": 12} {
		if _, kept, err := st.KeepFilmSeries(ctx, id, tmdb, "900", nil); err != nil || !kept {
			t.Fatal(id, kept, err)
		}
	}
	if got, want := lines(t, st, `SELECT item_id || ' ' || COALESCE(setby, '-') FROM com_nalet_katalog_itemexternalids
		WHERE source = 'tmdb-collection' ORDER BY item_id`), "a match\nb -"; got != want {
		t.Errorf("set by %q, want %q", got, want)
	}
	// Another sets the same match, and TMDB says the same series of it.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET setby = CASE item_id WHEN 'b' THEN 'match' END
		WHERE source = 'tmdb'`)
	for id, tmdb := range map[string]int64{"a": 11, "b": 12} {
		if before, kept, err := st.KeepFilmSeries(ctx, id, tmdb, "900", nil); err != nil || !kept || before != "900" {
			t.Fatal(id, before, kept, err)
		}
	}
	if got, want := lines(t, st, `SELECT item_id || ' ' || COALESCE(setby, '-') FROM com_nalet_katalog_itemexternalids
		WHERE source = 'tmdb-collection' ORDER BY item_id`), "a -\nb match"; got != want {
		t.Errorf("the match set by another: %q, want %q", got, want)
	}
}

// That a film was matched to another one is noted of a film with a series alone,
// stays through a question that failed and goes with the answer.
func TestTheNoteOfAnotherFilm_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "none", 2001, "12", "")
	noted := func(when, want string) {
		t.Helper()
		got := ""
		for _, id := range []string{"a", "none", "gone"} {
			if other, err := st.MatchedToOther(ctx, id); err != nil {
				t.Fatal(err)
			} else if other {
				got += id
			}
		}
		if got != want {
			t.Errorf("%s: noted of %q, want %q", when, got, want)
		}
	}
	noted("at first", "")
	for _, id := range []string{"a", "none", "gone"} {
		if err := st.NoteOtherFilm(ctx, id); err != nil {
			t.Fatal(id, err)
		}
	}
	noted("noted", "a")
	if err := st.FilmNotRead(ctx, store.UnreadFilm{ID: "a", TmdbID: 11}); err != nil {
		t.Fatal(err)
	}
	noted("a question that failed", "a")
	if _, kept, err := st.KeepFilmSeries(ctx, "a", 11, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	noted("answered", "")

	old := storetest.OpenBeforeLibraries(t)
	if err := old.NoteOtherFilm(ctx, "a"); err != nil {
		t.Error("noted without migration 072: ", err)
	}
	if other, err := old.MatchedToOther(ctx, "a"); err != nil || other {
		t.Error("asked without migration 072: ", other, err)
	}
}

// The database giving up the statement that takes series away as a deadlock is
// no failure: it runs again.
func TestTakingASeriesAwayRunsAgainAfterADeadlock_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET type = 'series' WHERE id = 'a'`)
	storetest.Deadlocks(t, st, 1)
	storetest.Exec(t, st, `CREATE TRIGGER deadlock BEFORE DELETE ON com_nalet_katalog_itemexternalids
		FOR EACH STATEMENT EXECUTE FUNCTION deadlock(1)`)
	if err := st.ForgetOldFilmSeries(ctx); err != nil {
		t.Error("those that are no film: ", err)
	}
	storetest.Exec(t, st, `ALTER SEQUENCE deadlocks RESTART`)
	if err := st.ForgetFilmSeries(ctx, "b"); err != nil {
		t.Error("one film: ", err)
	}
	if got := idsOf(t, st, "a") + ", " + idsOf(t, st, "b"); got != "tmdb 11, tmdb 12" {
		t.Errorf("the ids left: %q", got)
	}
}

// waitsFor starts do while tx, of the session pid, holds what do needs, and
// answers once do waits for it.
func waitsFor(t *testing.T, st *store.Store, pid int, do func() error) (done chan struct{}, err *error) {
	t.Helper()
	done, err = make(chan struct{}), new(error)
	go func() {
		defer close(done)
		*err = do()
	}()
	blockedBy(t, st, pid, done)
	select {
	case <-done:
		t.Fatalf("it did not wait: %v", *err)
	default:
	}
	return done, err
}

// What an admin did with a collection while its settling waited for it is seen:
// the settling goes by the titles it holds then.
func TestASettlingReadsTheCollectionOnceItHoldsIt_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	settle(t, st, "900", said("S", ""))
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_collections SET modifiedat = now();
		DELETE FROM com_nalet_katalog_collectionitems WHERE item_id = 'b'`)
	var out store.SettledSeries
	done, failed := waitsFor(t, st, pid, func() (err error) {
		out, err = st.SettleFilmSeries(ctx, "900", nil)
		return err
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if *failed != nil || !out.Changed {
		t.Errorf("settled: %+v %v", out, *failed)
	}
	wantSeries(t, st, "a title taken out meanwhile", "S (catalog): a b")
}

// A record written while a settling waited is behind all the same: the mark is
// of the moment it is made, not of the settling's start.
func TestTheMarkIsOfTheMomentItIsMade_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "slow", 2002, "12", "900")
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = title WHERE id = 'slow'`)
	done, failed := waitsFor(t, st, pid, func() error {
		_, err := st.SettleFilmSeries(ctx, "900", said("S", ""))
		return err
	})
	var written time.Time
	if err := tx.QueryRow(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = clock_timestamp() WHERE id = 'slow'
		RETURNING modifiedat`).Scan(&written); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if *failed != nil {
		t.Fatal(*failed)
	}
	var marked time.Time
	if err := st.Pool().QueryRow(ctx, `SELECT modifiedat FROM com_nalet_katalog_items WHERE id = 'slow'`).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked.After(written) {
		t.Errorf("marked at %v, its record is of %v", marked, written)
	}
}

// An admin's change of a series' collection, and its deletion, hold the titles
// before the collection's rows, in the order a deletion of titles does: they
// wait for a title held, and hold none of those rows meanwhile.
func TestAnAdminHoldsTheTitlesOfASeriesFirst_L_C13(t *testing.T) {
	ctx := context.Background()
	for what, do := range map[string]func(st *store.Store, id string) error{
		"move": func(st *store.Store, id string) error {
			_, err := st.MoveInCollection(ctx, id, "show", 1, "admin-1", nil)
			return err
		},
		"remove": func(st *store.Store, id string) error {
			_, err := st.RemoveFromCollection(ctx, id, "a", "admin-1", nil)
			return err
		},
		"delete": func(st *store.Store, id string) error { return st.DeleteCollection(ctx, id, "admin-1", nil) },
	} {
		t.Run(what, func(t *testing.T) {
			st := storetest.Open(t)
			film(t, st, "a", 2001, "11", "900")
			film(t, st, "b", 2002, "12", "900")
			storetest.AddItem(t, st, "show", "series", "A Show", "")
			id := settle(t, st, "900", said("S", "")).Collection
			if _, err := st.AddToCollection(ctx, id, []string{"show"}, "admin-1", nil); err != nil {
				t.Fatal(err)
			}
			tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = title WHERE id = 'show'`)
			done, failed := waitsFor(t, st, pid, func() error { return do(st, id) })
			if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_collectionitems WHERE collection_id = $1
				FOR UPDATE NOWAIT`, id); err != nil {
				t.Errorf("it holds the collection's rows before the titles: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			<-done
			if *failed != nil {
				t.Error(*failed)
			}
		})
	}
}

// Two films of a series make its collection, in the order of their release,
// with the reference database's name and description; one film, or no name,
// makes none.
func TestTwoFilmsOfASeriesMakeItsCollection_L_C13(t *testing.T) {
	st := storetest.Open(t)
	film(t, st, "c", 2003, "13", "900")
	if out := settle(t, st, "900", said("A Series", "About it.")); out != (store.SettledSeries{}) {
		t.Errorf("one film: %+v", out)
	}
	film(t, st, "x", 1999, "99", "901")
	film(t, st, "a", 2001, "11", "900")
	if out := settle(t, st, "900", nil); out != (store.SettledSeries{}) {
		t.Errorf("without a name: %+v", out)
	}
	wantSeries(t, st, "before", "")

	out := settle(t, st, "900", said("  A\nSeries ", " About it.\nMore. "))
	if !out.Made || out.Collection == "" {
		t.Fatalf("two films: %+v", out)
	}
	wantSeries(t, st, "two films", "A Series (catalog): a c")
	c := read(t, st, out.Collection)
	if c.Description == nil || *c.Description != "About it.\nMore." || c.FilmSeries == nil || *c.FilmSeries != "900" {
		t.Errorf("made as %+v", c)
	}
	again := settle(t, st, "900", said("A Series", "About it.\nMore."))
	if again != (store.SettledSeries{Collection: out.Collection}) {
		t.Errorf("settled again: %+v", again)
	}
	if now := read(t, st, out.Collection); !now.ModifiedAt.Equal(c.ModifiedAt) {
		t.Error("changing nothing changed it")
	}

	// One that joins is added at its place.
	film(t, st, "b", 2002, "12", "900")
	if out := settle(t, st, "900", nil); !out.Changed {
		t.Errorf("a film joins: %+v", out)
	}
	wantSeries(t, st, "a film joins", "A Series (catalog): a b c")

	// Another name, no description; one that is not said stays.
	settle(t, st, "900", &store.FilmSeriesDetails{Name: "Renamed"})
	if c := read(t, st, out.Collection); c.Name != "Renamed" || c.Description == nil {
		t.Errorf("renamed, the description not said: %+v", c)
	}
	settle(t, st, "900", said("", ""))
	if c := read(t, st, out.Collection); c.Name != "Renamed" || c.Description != nil {
		t.Errorf("no name said, no description: %+v", c)
	}
	settle(t, st, "900", said(strings.Repeat("ä", 200), strings.Repeat("ü", 3000)))
	if c := read(t, st, out.Collection); c.Name != strings.Repeat("ä", 120) || *c.Description != strings.Repeat("ü", 2000) {
		t.Error("a long name or description is not cut to what a collection holds")
	}
}

// By year; within one by the day of release; then a film without a year, by
// title.
func TestTheFilmsStandInTheOrderOfTheirRelease_L_C13(t *testing.T) {
	st := storetest.Open(t)
	film(t, st, "z", 0, "1", "900")
	film(t, st, "y", 0, "2", "900")
	film(t, st, "bdec", 2001, "3", "900")
	film(t, st, "xfeb", 2001, "4", "900")
	film(t, st, "first", 1990, "5", "900")
	film(t, st, "anoday", 2001, "6", "900")
	day := func(id string, tmdb int64, d string) {
		t.Helper()
		released, err := time.Parse(time.DateOnly, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, kept, err := st.KeepFilmSeries(context.Background(), id, tmdb, "900", &released); err != nil || !kept {
			t.Fatal(id, kept, err)
		}
	}
	day("bdec", 3, "2001-12-01")
	day("xfeb", 4, "2001-02-01")
	day("z", 1, "1980-01-01") // its year is what the catalog says: none
	settle(t, st, "900", said("S", ""))
	wantSeries(t, st, "ordered", "S (catalog): first xfeb bdec anoday y z")

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 1980 WHERE id = 'bdec'`)
	if off, _, err := st.UnsettledSeries(context.Background()); err != nil || !slices.Equal(off, []string{"900"}) {
		t.Errorf("a year corrected is not found: %v %v", off, err)
	}
	settle(t, st, "900", nil)
	wantSeries(t, st, "a year corrected", "S (catalog): bdec first xfeb anoday y z")
}

// Fewer than two films left take the collection away, with no word of an
// admin's deletion: it is made again once there are two.
func TestFewerThanTwoFilmsTakeTheCollectionAway_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, leave := range []struct{ how, sql string }{
		{"deleted", `DELETE FROM com_nalet_katalog_items WHERE id = 'b'`},
		{"another type", `UPDATE com_nalet_katalog_items SET type = 'series' WHERE id = 'b'`},
		{"another film", `UPDATE com_nalet_katalog_itemexternalids SET externalid = '77' WHERE item_id = 'b' AND source = 'tmdb'`},
	} {
		t.Run(leave.how, func(t *testing.T) {
			for _, id := range []string{"a", "b"} {
				storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
			}
			film(t, st, "a", 2001, "11", "900")
			film(t, st, "b", 2002, "12", "")
			if _, kept, err := st.KeepFilmSeries(ctx, "b", 12, "900", nil); err != nil || !kept {
				t.Fatal(kept, err)
			}
			if out := settle(t, st, "900", said("S", "")); !out.Made {
				t.Fatalf("not made: %+v", out)
			}
			if err := st.AskedFilmSeries(ctx, "900"); err != nil {
				t.Fatal(err)
			}
			if err := st.ReadFilmSeries(ctx, "900"); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, st, leave.sql)
			if err := st.ForgetOldFilmSeries(ctx); err != nil {
				t.Fatal(err)
			}
			if leave.how == "another film" {
				// The old series stays until TMDB said which one the new film has.
				if got := idsOf(t, st, "b"); !strings.Contains(got, "tmdb-collection 900") {
					t.Errorf("gone before TMDB answered: %q", got)
				}
				if _, _, err := st.KeepFilmSeries(ctx, "b", 77, "", nil); err != nil {
					t.Fatal(err)
				}
			}
			if got := idsOf(t, st, "b"); leave.how != "deleted" && strings.Contains(got, "tmdb-collection") {
				t.Errorf("it keeps the series: %q", got)
			}
			off, _, err := st.UnsettledSeries(ctx)
			if err != nil || !slices.Equal(off, []string{"900"}) {
				t.Fatalf("not found: %v %v", off, err)
			}
			if out := settle(t, st, "900", nil); out != (store.SettledSeries{Removed: true}) {
				t.Errorf("settled: %+v", out)
			}
			wantSeries(t, st, "one left", "")
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collectionsdeleted`); n != 0 {
				t.Error("the catalog's own removal counts as an admin's")
			}
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'c'`)
			film(t, st, "c", 2003, "13", "900")
			if _, due, err := st.UnsettledSeries(ctx); err != nil || !slices.Equal(due, []string{"900"}) {
				t.Errorf("two again: due %v %v", due, err)
			}
			settle(t, st, "900", said("S", ""))
			wantSeries(t, st, "two again", "S (catalog): a c")
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'c'`)
			settle(t, st, "900", nil)
		})
	}
}

// Two copies of a film are one film: they make no collection, and are both in
// the one there is.
func TestTwoCopiesOfAFilmAreOne_L_C13(t *testing.T) {
	st := storetest.Open(t)
	film(t, st, "a1", 2001, "11", "900")
	film(t, st, "a2", 2001, "11", "900")
	if out := settle(t, st, "900", said("S", "")); out.Made {
		t.Error("two copies make a collection")
	}
	if due, err := st.FilmSeriesDue(context.Background(), "900", true); err != nil || due {
		t.Error("asked about for two copies", err)
	}
	film(t, st, "b", 2002, "12", "900")
	settle(t, st, "900", said("S", ""))
	wantSeries(t, st, "two films", "S (catalog): a1 a2 b")
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'b'`)
	if out := settle(t, st, "900", nil); !out.Removed {
		t.Errorf("two copies left: %+v", out)
	}
}

// Of a series of more than 500 films the first 500 by release are in it.
func TestASeriesCollectionHolds500FilmsAtMost_L_C13(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, year, createdat, modifiedat)
		SELECT 'f' || n, 'movie', 'F', 1000 + n, now(), now() FROM generate_series(1, 503) n`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT s || n, 'f' || n, s, CASE s WHEN 'tmdb' THEN n::text ELSE '900' END
		FROM generate_series(1, 503) n, unnest(ARRAY['tmdb', 'tmdb-collection']) s`)
	out := settle(t, st, "900", said("S", ""))
	if c := read(t, st, out.Collection); c.Titles != 500 || c.TitleIDs[0] != "f1" || c.TitleIDs[499] != "f500" {
		t.Errorf("it holds %d, %s to %s", c.Titles, c.TitleIDs[0], c.TitleIDs[len(c.TitleIDs)-1])
	}
	if off, _, err := st.UnsettledSeries(context.Background()); err != nil || len(off) != 0 {
		t.Errorf("a full one is settled for ever: %v %v", off, err)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'f7'`)
	settle(t, st, "900", nil)
	if c := read(t, st, out.Collection); c.Titles != 500 || c.TitleIDs[499] != "f501" {
		t.Errorf("one left: %d, the last %s", c.Titles, c.TitleIDs[len(c.TitleIDs)-1])
	}
}

// One an admin changed is left alone and gets no twin; handed back, it is set
// anew. One an admin deleted is not made again.
func TestAnAdminsWordOnASeriesCollectionStays_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	id := settle(t, st, "900", said("S", "Said.")).Collection
	for range 2 {
		if err := st.AskedFilmSeries(ctx, "900"); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReadFilmSeries(ctx, "900"); err != nil {
		t.Fatal(err)
	}
	name := "An Admin's"
	if _, err := st.UpdateCollection(ctx, id, &name, nil, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	film(t, st, "c", 2003, "13", "900")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseries SET readat = now() - interval '9 days'`)
	unasked := func(when string) {
		t.Helper()
		if out := settle(t, st, "900", said("S", "New.")); out.Made || out.Changed || out.Removed || out.Collection != "" {
			t.Errorf("%s: settled %+v", when, out)
		}
		off, due, err := st.UnsettledSeries(ctx)
		if err != nil || len(off)+len(due) != 0 {
			t.Errorf("%s: to settle: %v %v %v", when, off, due, err)
		}
		if due, err := st.FilmSeriesDue(ctx, "900", true); err != nil || due {
			t.Errorf("%s: to be asked about: %v", when, err)
		}
	}
	unasked("by hand")
	wantSeries(t, st, "by hand", "An Admin's (hand): a b")
	if err := st.SetCatalogsPicture(ctx, id, "poster", "image/png", []byte("p"), "u"); err != nil {
		t.Fatal(err)
	}
	if read(t, st, id).Poster {
		t.Error("one made by hand was given a picture")
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id IN ('b', 'c')`)
	unasked("by hand, one film left")
	wantSeries(t, st, "by hand, one film left", "An Admin's (hand): a")

	film(t, st, "b", 2002, "12", "900")
	if _, err := st.ReleaseCollection(ctx, id, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, due, err := st.UnsettledSeries(ctx); err != nil || !slices.Equal(due, []string{"900"}) {
		t.Errorf("handed back: due %v %v", due, err)
	}
	if out := settle(t, st, "900", said("S", "New.")); out.Collection != id || !out.Changed {
		t.Errorf("handed back: %+v", out)
	}
	wantSeries(t, st, "handed back", "S (catalog): a b")

	if err := st.DeleteCollection(ctx, id, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	unasked("deleted")
	wantSeries(t, st, "deleted", "")
}

// A series whose name another collection has gets none until the name is free,
// and one there keeps the name it has, while its films follow.
func TestANameTakenBySomeoneElse_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	hand := made(t, st, "the series", "a").ID
	if out := settle(t, st, "900", said("The Series", "")); out != (store.SettledSeries{NameTaken: true}) {
		t.Errorf("the name taken: %+v", out)
	}
	wantSeries(t, st, "the name taken", "")
	if got := held(t, st, hand); got != "a" {
		t.Errorf("the collection by hand holds %q", got)
	}
	if err := st.DeleteCollection(ctx, hand, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if out := settle(t, st, "900", said("The Series", "")); !out.Made {
		t.Errorf("the name free: %+v", out)
	}
	made(t, st, "Its New Name")
	film(t, st, "c", 2003, "13", "900")
	if out := settle(t, st, "900", said("Its New Name", "Text.")); !out.NameTaken || !out.Changed {
		t.Errorf("the new name taken: %+v", out)
	}
	wantSeries(t, st, "the new name taken", "The Series (catalog): a b c")
}

// Of two that settle a series at the same moment one makes its collection, and
// the other adds its film to it.
func TestTwoSettleASeriesAtOnce_L_C13(t *testing.T) {
	st := storetest.Open(t)
	for _, id := range []string{"slow", "a"} {
		film(t, st, id, 2001, "1"+id, "900")
	}
	var first, second store.SettledSeries
	one, two := twoAtOnce(t, st, func() (err error) {
		first, err = st.SettleFilmSeries(context.Background(), "900", said("S", ""))
		return err
	}, func() (err error) {
		film(t, st, "b", 2002, "12", "900")
		second, err = st.SettleFilmSeries(context.Background(), "900", said("S", ""))
		return err
	})
	if one != nil || two != nil || !first.Made || second.Made || !second.Changed || first.Collection != second.Collection {
		t.Errorf("the first %+v %v, the second %+v %v", first, one, second, two)
	}
	wantSeries(t, st, "both", "S (catalog): a slow b")
}

// A film deleted while its collection is settled is in none after, and the
// database giving one of the two up breaks neither.
func TestAFilmDeletedWhileItsSeriesIsSettled_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, id := range []string{"a", "slow", "z"} {
		film(t, st, id, 2001, "1"+id, "900")
	}
	one, two := twoAtOnce(t, st, func() error {
		_, err := st.DeleteItem(ctx, "slow", store.Deletion{By: "admin-1"})
		return err
	}, func() error {
		_, err := st.SettleFilmSeries(ctx, "900", said("S", ""))
		return err
	})
	if one != nil || two != nil {
		t.Fatal(one, two)
	}
	wantSeries(t, st, "one deleted", "S (catalog): a z")

	film(t, st, "n", 2002, "12", "900")
	storetest.Deadlocks(t, st, 1)
	if out := settle(t, st, "900", nil); !out.Changed {
		t.Errorf("given up once: %+v", out)
	}
	wantSeries(t, st, "given up once", "S (catalog): a z n")
}

// The films matched before are named for asking, each once: not one that was
// read, one that failed only after an hour, one matched anew again.
func TestTheFilmsMatchedBeforeAreAsked_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "")
	film(t, st, "b", 2002, " 12 ", "")
	film(t, st, "c", 2003, "13", "")
	film(t, st, "odd", 2003, "no-number", "")
	film(t, st, "none", 2003, "", "")
	storetest.AddItem(t, st, "show", "series", "A Show", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES
		('ts', 'show', 'tmdb', '11'), ('zz-second', 'a', 'tmdb', '99')`)
	unread := func(when string, limit int, want string) {
		t.Helper()
		films, err := st.UnreadFilms(ctx, limit)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range films {
			got = append(got, fmt.Sprintf("%s=%d", f.ID, f.TmdbID))
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("%s: %q, want %q", when, g, want)
		}
	}
	unread("at first", 10, "a=11 b=12 c=13")
	unread("two at most", 2, "a=11 b=12")
	if _, kept, err := st.KeepFilmSeries(ctx, "a", 11, "", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	if _, kept, err := st.KeepFilmSeries(ctx, "b", 12, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	if err := st.FilmNotRead(ctx, store.UnreadFilm{ID: "c", TmdbID: 13}); err != nil {
		t.Fatal(err)
	}
	if err := st.FilmNotRead(ctx, store.UnreadFilm{ID: "gone", TmdbID: 14}); err != nil {
		t.Error("a film deleted meanwhile: ", err)
	}
	unread("read, and one failed", 10, "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseriesreads SET triedat = now() - interval '61 minutes'`)
	unread("an hour later", 10, "c=13")

	// Matched to another film: the new one's series is asked for, and the old one
	// stays until the answer. A question about the old one that failed says nothing.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '22' WHERE id = 'tmdb-b'`)
	if err := st.ForgetOldFilmSeries(ctx); err != nil {
		t.Fatal(err)
	}
	if got := idsOf(t, st, "b"); got != "tmdb 22\ntmdb-collection 900" {
		t.Errorf("matched anew: %q", got)
	}
	unread("matched anew", 10, "b=22 c=13")
	if _, kept, err := st.KeepFilmSeries(ctx, "b", 22, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	for _, id := range []int64{12, 22} {
		if err := st.FilmNotRead(ctx, store.UnreadFilm{ID: "b", TmdbID: id}); err != nil {
			t.Fatal(err)
		}
	}
	unread("answered meanwhile", 10, "c=13")
	// Nor does one about an id of the film that is not its match.
	if err := st.FilmNotRead(ctx, store.UnreadFilm{ID: "a", TmdbID: 99}); err != nil {
		t.Fatal(err)
	}
	unread("another id of it failed", 10, "c=13")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseriesreads SET triedat = now() - interval '61 minutes'`)
	unread("answered meanwhile, an hour later", 10, "c=13")
}

// What was read of a series is asked for again as a film of it is enriched,
// once a day; what did not come, once an hour.
func TestASeriesIsAskedAboutNoMoreThanNeeded_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	due := func(when string, enriched, pass bool) {
		t.Helper()
		if got, err := st.FilmSeriesDue(ctx, "900", true); err != nil || got != enriched {
			t.Errorf("%s: as a film is enriched %v %v, want %v", when, got, err, enriched)
		}
		if _, got, err := st.UnsettledSeries(ctx); err != nil || (len(got) == 1) != pass {
			t.Errorf("%s: in a pass %v %v, want %v", when, got, err, pass)
		}
	}
	due("never asked", true, true)
	if err := st.AskedFilmSeries(ctx, "900"); err != nil {
		t.Fatal(err)
	}
	due("asked, no answer", false, false)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseries SET triedat = now() - interval '61 minutes'`)
	due("an hour later", true, true)
	settle(t, st, "900", said("S", ""))
	if err := st.ReadFilmSeries(ctx, "900"); err != nil {
		t.Fatal(err)
	}
	due("read", false, false)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseries SET readat = now() - interval '25 hours'`)
	due("a day later", true, false)
}

// The records of the films name their collection: they are behind when it is
// made, renamed, reordered or gone, whoever did it, and no other change of it
// touches them.
func TestTheRecordsOfTheFilmsFollowTheirCollection_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "900")
	film(t, st, "b", 2002, "12", "900")
	film(t, st, "other", 2002, "19", "")
	storetest.AddItem(t, st, "show", "series", "A Show", "")
	behind := func(when, want string) {
		t.Helper()
		if got := strings.ReplaceAll(lines(t, st, `SELECT id FROM com_nalet_katalog_items
			WHERE modifiedat > '2020-01-01' ORDER BY id`), "\n", " "); got != want {
			t.Errorf("%s: behind %q, want %q", when, got, want)
		}
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = '2019-01-01'`)
	}
	behind("at first", "a b other show")
	id := settle(t, st, "900", said("S", "")).Collection
	behind("made", "a b")
	settle(t, st, "900", said("S", "Text."))
	behind("described", "")
	settle(t, st, "900", said("T", "Text."))
	behind("renamed", "a b")
	name, text := "By Hand", "Other text."
	do := func(what string, _ *store.Collection, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(what, err)
		}
	}
	c, err := st.UpdateCollection(ctx, id, &name, nil, "x", nil)
	do("rename", c, err)
	behind("renamed by an admin", "a b")
	c, err = st.UpdateCollection(ctx, id, nil, &text, "x", nil)
	do("describe", c, err)
	behind("described by an admin", "")
	c, err = st.AddToCollection(ctx, id, []string{"show"}, "x", nil)
	do("add", c, err)
	behind("a show added", "a b")
	c, err = st.MoveInCollection(ctx, id, "b", 1, "x", nil)
	do("move", c, err)
	behind("moved", "a b")
	c, err = st.RemoveFromCollection(ctx, id, "a", "x", nil)
	do("remove", c, err)
	behind("removed", "a b")
	c, err = st.ReleaseCollection(ctx, id, "x", nil)
	do("release", c, err)
	settle(t, st, "900", nil)
	behind("handed back", "a b")
	if err := st.DeleteCollection(ctx, id, "x", nil); err != nil {
		t.Fatal(err)
	}
	behind("deleted by an admin", "a b")
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_collectionsdeleted`)
	settle(t, st, "900", said("S", ""))
	behind("made again", "a b")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '901' WHERE id = 'series-b'`)
	settle(t, st, "900", nil)
	behind("the catalog's removal", "a b")

	// A theme by hand is in no record.
	theme := made(t, st, "Theme", "a", "b").ID
	c, err = st.UpdateCollection(ctx, theme, &text, nil, "x", nil)
	do("rename a theme", c, err)
	if err := st.DeleteCollection(ctx, theme, "x", nil); err != nil {
		t.Fatal(err)
	}
	behind("a theme", "")
}

// What the catalog tells others of a title names it: its series of films does
// not.
func TestAnEventNamesNoSeriesOfFilms_L_C13(t *testing.T) {
	st := storetest.Open(t)
	film(t, st, "a", 2001, "11", "900")
	of, err := store.IdentitiesOf(context.Background(), st.Pool(), []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if ids := of["a"].ExternalIDs; len(ids) != 1 || ids["tmdb"] != "11" {
		t.Errorf("the ids told: %v", ids)
	}
}

// ---- migration 072 ----

// Migration 072 goes onto a catalog with titles, changes none and can be run
// again. Without it, or without 070, a film's series is kept with its ids, and
// no collection is made.
func TestMigration072OnACatalogWithTitles_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	film(t, st, "a", 2001, "11", "")
	film(t, st, "b", 2002, "12", "")
	storetest.AddItem(t, st, "s", "series", "A Show", "")
	ready := func(when string, want bool) {
		t.Helper()
		if ok, err := st.FilmSeriesReady(ctx); err != nil || ok != want {
			t.Fatalf("%s: ready %v %v", when, ok, err)
		}
	}
	ready("without both", false)
	if _, kept, err := st.KeepFilmSeries(ctx, "a", 11, "900", nil); err != nil || !kept {
		t.Error("kept without the migrations: ", kept, err)
	}
	if got := idsOf(t, st, "a"); got != "tmdb 11\ntmdb-collection 900" {
		t.Errorf("kept without the migrations: %q", got)
	}
	if err := st.ForgetFilmSeries(ctx, "a"); err != nil {
		t.Error("forgotten without the migrations: ", err)
	}
	if _, err := st.SettleFilmSeries(ctx, "900", said("S", "")); !errors.Is(err, store.ErrNoCollections) {
		t.Error("settled without 070: ", err)
	}
	before := lines(t, st, `SELECT to_jsonb(i)::text FROM com_nalet_katalog_items i ORDER BY id`)
	for range 2 {
		if err := st.EnsureFilmSeries(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ready("without 070", false)
	if err := st.EnsureCollections(ctx); err != nil {
		t.Fatal(err)
	}
	ready("with both", true)
	if after := lines(t, st, `SELECT to_jsonb(i)::text FROM com_nalet_katalog_items i ORDER BY id`); after != before {
		t.Errorf("the titles changed:\n%s\nwere\n%s", after, before)
	}
	if films, err := st.UnreadFilms(ctx, 10); err != nil || len(films) != 2 {
		t.Errorf("to be asked: %v %v", films, err)
	}
	if _, kept, err := st.KeepFilmSeries(ctx, "a", 11, "900", nil); err != nil || !kept {
		t.Fatal(kept, err)
	}
	storetest.Exec(t, st, migrations.FilmSeries)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_filmseriesreads`); n != 1 {
		t.Errorf("run again it holds %d", n)
	}
}

// A collection of 070 is changed and handed back by an admin though 072 is
// missing.
func TestAnAdminNeedsNoMigration072_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	if err := st.EnsureCollections(ctx); err != nil {
		t.Fatal(err)
	}
	movies(t, st, "a", "b")
	catalogs(t, st, "x", "S", "900", "a", "b")
	name := "T"
	if _, err := st.UpdateCollection(ctx, "x", &name, nil, "admin-1", nil); err != nil {
		t.Error(err)
	}
	if c, err := st.ReleaseCollection(ctx, "x", "admin-1", nil); err != nil || c.MadeBy != "catalog" {
		t.Error(c, err)
	}
	if err := st.DeleteCollection(ctx, "x", "admin-1", nil); err != nil {
		t.Error(err)
	}
}

func TestMigration072WaitsForAWriterAndGivesUp_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a")
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = 'Held' WHERE id = 'a'`)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = st.EnsureFilmSeries(ctx)
	}()
	blockedBy(t, st, pid, done)
	<-done
	if err == nil {
		t.Fatal("it went through while a writer held the titles")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()
		AND tablename LIKE 'com_nalet_katalog_filmseries%'`); n != 0 {
		t.Errorf("%d of its tables are there after it gave up", n)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureFilmSeries(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestTheReadSideMayReadTheFilmSeries_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	tag := make([]byte, 6)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	reader := "Reader-" + hex.EncodeToString(tag)
	storetest.Exec(t, st, `CREATE ROLE "`+reader+`"`)
	t.Cleanup(func() {
		storetest.Exec(t, st, `DROP OWNED BY "`+reader+`"`)
		storetest.Exec(t, st, `DROP ROLE "`+reader+`"`)
	})
	storetest.Exec(t, st, `GRANT SELECT ON com_nalet_katalog_items TO "`+reader+`"`)
	if err := st.EnsureFilmSeries(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"com_nalet_katalog_filmseriesreads", "com_nalet_katalog_filmseries"} {
		if got := lines(t, st, `SELECT concat_ws(' ', has_table_privilege($1, $2, 'SELECT'),
			has_table_privilege($1, $2, 'INSERT, UPDATE, DELETE'))`, reader, table); got != "t f" {
			t.Errorf("%s: the reader reads, writes: %s", table, got)
		}
	}
}
