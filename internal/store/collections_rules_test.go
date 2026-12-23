package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12: a title added where one was removed gets a place of its own,
// at the end.
func TestATitleAddedAfterAGapStandsAtTheEnd_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "b", "m", "y", "z")
	id := made(t, st, "Gap", "m", "y", "z").ID
	if _, err := st.RemoveFromCollection(ctx, id, "y", "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToCollection(ctx, id, []string{"b"}, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := held(t, st, id); got != "m z b" {
		t.Errorf("it holds %q", got)
	}
	if n := storetest.Count(t, st, `SELECT count(DISTINCT position) FROM com_nalet_katalog_collectionitems`); n != 3 {
		t.Errorf("%d places for 3 titles", n)
	}
}

// A change the database gives up as a deadlock runs again; given up three
// times it is refused as busy, nothing changed.
func TestAChangeOfACollectionGivenUpRunsAgain_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c")
	id := made(t, st, "Busy", "a").ID
	storetest.Exec(t, st, `CREATE SEQUENCE tries`)
	storetest.Exec(t, st, `CREATE TABLE give_up (times int)`)
	storetest.Exec(t, st, `INSERT INTO give_up VALUES (1)`)
	storetest.Exec(t, st, `CREATE FUNCTION give_up() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF nextval('tries') <= (SELECT times FROM give_up) THEN
			RAISE EXCEPTION 'deadlock detected' USING ERRCODE = 'deadlock_detected';
		END IF;
		RETURN NULL;
	END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER give_up BEFORE INSERT ON com_nalet_katalog_collectionitems
		FOR EACH STATEMENT EXECUTE FUNCTION give_up()`)

	c, err := st.AddToCollection(ctx, id, []string{"b"}, "admin-1", nil)
	if err != nil {
		t.Fatal("given up once: ", err)
	}
	if *c.Added != 1 || held(t, st, id) != "a b" {
		t.Errorf("added %d, it holds %q", *c.Added, held(t, st, id))
	}

	storetest.Exec(t, st, `UPDATE give_up SET times = 1000`)
	if _, err := st.AddToCollection(ctx, id, []string{"c"}, "admin-1", nil); !errors.Is(err, store.ErrBusy) {
		t.Error("given up each time: ", err)
	}
	if got := held(t, st, id); got != "a b" {
		t.Errorf("it holds %q", got)
	}
}

// The tables keep what the operations keep: one collection for a series of
// films, none the catalog made without one, and no picture of a collection
// that is deleted.
func TestWhatTheTablesOfCollectionsRefuse_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a")
	constraint := func(sql string) string {
		t.Helper()
		_, err := st.Pool().Exec(ctx, sql)
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			return pe.ConstraintName
		}
		if err != nil {
			t.Fatal(err)
		}
		return ""
	}
	catalogs(t, st, "one", "One", "9", "a")
	if got := constraint(`INSERT INTO com_nalet_katalog_collections (id, name, madeby, filmseries)
		VALUES ('two', 'Two', 'catalog', '9')`); got != "idx_collections_filmseries" {
		t.Errorf("a second collection of a series of films is refused by %q", got)
	}
	if got := constraint(`INSERT INTO com_nalet_katalog_collections (id, name, madeby)
		VALUES ('none', 'None', 'catalog')`); got != "collections_of_catalog" {
		t.Errorf("one the catalog made of no series is refused by %q", got)
	}

	hand := made(t, st, "Pictured", "a").ID
	for _, id := range []string{"one", hand} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes)
			VALUES ($1, 'poster', 'image/png', '\x01'), ($1, 'backdrop', 'image/png', '\x02')`, id)
	}
	if err := st.DeleteCollection(ctx, hand, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collectionartwork WHERE collection_id = $1`,
		hand); n != 0 {
		t.Errorf("%d pictures of a deleted collection stay", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collectionartwork`); n != 2 {
		t.Errorf("%d pictures, want those of the other", n)
	}
}
