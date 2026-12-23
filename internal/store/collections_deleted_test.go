package store_test

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12: an admin's deletion of a collection of a series of films is
// kept, by the series' id, for the catalog to make none for it again (change
// L.C13 asks MayMakeCollection).
func TestADeletedCollectionOfASeriesIsNotMadeAgain_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a")
	may := func(series string) bool {
		t.Helper()
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		ok, err := store.MayMakeCollection(ctx, tx, series)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	kept := func() string {
		t.Helper()
		return lines(t, st, `SELECT concat_ws(' ', filmseries, deletedby, deletedat > now() - interval '1 minute')
			FROM com_nalet_katalog_collectionsdeleted ORDER BY filmseries`)
	}

	if !may("86311") {
		t.Error("a series with no collection, none deleted: not to be made")
	}
	catalogs(t, st, "x", "A Series", "86311", "a")
	if may("86311") {
		t.Error("a series that has its collection is to be made again")
	}

	// A deletion refused keeps nothing.
	stale := "stale"
	refused(t, st.DeleteCollection(ctx, "x", "admin-1", &stale), store.RefusedCollectionChanged, "what was not seen")
	// Nor one the database does not finish: both are one transaction.
	storetest.Exec(t, st, `CREATE FUNCTION stays() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		RAISE EXCEPTION 'it stays';
	END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER stays BEFORE DELETE ON com_nalet_katalog_collections
		FOR EACH STATEMENT EXECUTE FUNCTION stays()`)
	if err := st.DeleteCollection(ctx, "x", "admin-1", nil); err == nil {
		t.Fatal("deleted though the database refused it")
	}
	if got := kept(); got != "" {
		t.Errorf("a deletion rolled back keeps %q", got)
	}
	storetest.Exec(t, st, `DROP TRIGGER stays ON com_nalet_katalog_collections`)

	if err := st.DeleteCollection(ctx, "x", "admin-7", nil); err != nil {
		t.Fatal(err)
	}
	if got := kept(); got != "86311 admin-7 t" {
		t.Errorf("kept: %q", got)
	}
	if may("86311") {
		t.Error("the collection an admin deleted is to be made again")
	}
	if !may("86312") {
		t.Error("another series is not to be made")
	}

	// One of no series of films leaves nothing.
	if err := st.DeleteCollection(ctx, made(t, st, "By hand", "a").ID, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := kept(); got != "86311 admin-7 t" {
		t.Errorf("kept after one of no series: %q", got)
	}

	// One made by hand since is of its series still, and the later deletion is
	// the one kept.
	catalogs(t, st, "y", "A Series", "86311", "a")
	name := "Its Own Name"
	if _, err := st.UpdateCollection(ctx, "y", &name, nil, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteCollection(ctx, "y", "admin-8", nil); err != nil {
		t.Fatal(err)
	}
	if got := kept(); got != "86311 admin-8 t" {
		t.Errorf("kept after the second: %q", got)
	}
}
