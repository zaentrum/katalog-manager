package store_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// before073 is a catalog without migration 073.
func before073(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN namedby, DROP COLUMN handedover, DROP COLUMN rematch`)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemexternalids DROP COLUMN setby`)
	return st
}

// waitsBehind returns once a backend waits for a lock on table that the
// transaction tx holds.
func waitsBehind(t *testing.T, st *store.Store, tx pgx.Tx) {
	t.Helper()
	var pid int
	if err := tx.QueryRow(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the migration never waits")
		}
	}
}

// Migration 073 waits for the titles in turns: held throughout it is refused and
// applies nothing, and whoever reads them behind it goes on while they are held.
func TestTheHandedOverMigrationGivesWayToTheTitlesReaders(t *testing.T) {
	st := before073(t)
	ctx := context.Background()
	hold := func() pgx.Tx {
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if _, err := tx.Exec(ctx, `SELECT count(*) FROM com_nalet_katalog_items`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	restore := store.SetStyledLockWaits("100ms", 3, 50*time.Millisecond)
	held := hold()
	if err := st.EnsureHandedOver(ctx); err == nil {
		t.Error("it applied while the titles were held throughout")
	}
	_ = held.Rollback(ctx)
	restore()
	if n := storetest.Count(t, st, `SELECT count(*) FROM pg_attribute WHERE attname IN ('namedby', 'setby', 'handedover', 'rematch') AND NOT attisdropped
		AND attrelid IN ('com_nalet_katalog_items'::regclass, 'com_nalet_katalog_itemexternalids'::regclass)`); n != 0 {
		t.Errorf("%d columns of a refused migration", n)
	}

	defer store.SetStyledLockWaits("200ms", 300, 100*time.Millisecond)()
	held = hold()
	applied := make(chan error, 1)
	go func() { applied <- st.EnsureHandedOver(ctx) }()
	waitsBehind(t, st, held)
	read, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := st.Pool().Exec(read, `SELECT count(*) FROM com_nalet_katalog_items`); err != nil {
		t.Fatalf("the read behind the migration: %v", err)
	}
	_ = held.Rollback(ctx)
	if err := <-applied; err != nil {
		t.Fatalf("once the titles are let go: %v", err)
	}
	if ready, err := store.HandedOverReady(ctx, st.Pool()); err != nil || !ready {
		t.Errorf("ready: %v %v", ready, err)
	}
	if err := st.EnsureHandedOver(ctx); err != nil {
		t.Errorf("once more: %v", err)
	}
}

// On a catalog that keeps the series of its films already (migration 072), 073
// changes nothing of them, and says of none where it comes from; a film handed
// over then stays in its series.
func TestTheHandedOverMigrationLeavesTheSeriesOfFilms(t *testing.T) {
	st := before073(t)
	ctx := context.Background()
	for item, n := range map[string]int64{"a": 11, "b": 12} {
		storetest.AddItem(t, st, item, "movie", "Film "+item, "")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('t' || $1::text, $1, 'tmdb', $2)`,
			item, strconv.FormatInt(n, 10))
		if _, kept, err := st.KeepFilmSeries(ctx, item, n, "900", nil); err != nil || !kept {
			t.Fatal(kept, err)
		}
	}
	made, err := st.SettleFilmSeries(ctx, "900", &store.FilmSeriesDetails{Name: "The Nine"})
	if err != nil || !made.Made {
		t.Fatal(made, err)
	}
	if err := st.EnsureHandedOver(ctx); err != nil {
		t.Fatal(err)
	}
	if ready, err := store.HandedOverReady(ctx, st.Pool()); err != nil || !ready {
		t.Fatal(ready, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids e
		JOIN com_nalet_katalog_filmseriesreads r ON r.item_id = e.item_id AND r.readat IS NOT NULL AND NOT r.otherfilm
		WHERE e.source = 'tmdb-collection' AND e.externalid = '900' AND e.setby IS NULL`); n != 2 {
		t.Errorf("%d films in their series, want 2", n)
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET setby = 'file' WHERE item_id = 'b'`)
	if err := store.DropFileMatch(ctx, st.Pool(), "b"); err != nil {
		t.Fatal(err)
	}
	if other, err := st.MatchedToOther(ctx, "b"); err != nil || !other {
		t.Errorf("noted as another film: %v %v", other, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids WHERE item_id = 'b' AND source = 'tmdb-collection'`); n != 1 {
		t.Error("the film left its series")
	}
	if out, err := st.SettleFilmSeries(ctx, "900", nil); err != nil || out.Collection != made.Collection || out.Removed {
		t.Errorf("the collection: %+v %v", out, err)
	}
}

// Without migration 072 the ids of the file's name go all the same.
func TestTheFilesMatchIsDroppedWithoutTheSeriesOfFilms(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_filmseriesreads, com_nalet_katalog_filmseries`)
	storetest.AddItem(t, st, "b", "movie", "Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES ('t', 'b', 'tmdb', '12', 'file'), ('s', 'b', 'tmdb-collection', '900', 'file')`)
	if err := store.DropFileMatch(ctx, st.Pool(), "b"); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids WHERE source = 'tmdb-collection'`); n != 1 {
		t.Error("the film left its series")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids`); n != 1 {
		t.Errorf("%d ids, want its series alone", n)
	}
}

// Whoever writes a title and then its ids goes on while migration 073 waits for
// the title: it takes the two tables in that order too.
func TestTheHandedOverMigrationTakesTheTitlesBeforeTheirIDs(t *testing.T) {
	st := before073(t)
	ctx := context.Background()
	const id = "f1000000-0000-4000-8000-000000000001"
	storetest.AddItem(t, st, id, "movie", "Film", "")
	defer store.SetStyledLockWaits("60s", 1, 0)()
	writer, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = 'The Film' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() { applied <- st.EnsureHandedOver(ctx) }()
	waitsBehind(t, st, writer)
	if err := store.AddExternalIDs(ctx, writer, id, map[string]string{"tmdb": "1"}); err != nil {
		t.Errorf("the ids of a title written: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Errorf("the writer: %v", err)
	}
	if err := <-applied; err != nil {
		t.Errorf("the migration: %v", err)
	}
}

// A title is not put under a parent that is gone, also one that goes while the
// edit waits for it, and stays as it was: no person's. One it has already, and
// that is gone, keeps nobody from changing the rest.
func TestAnEditNamesNoParentThatIsGone(t *testing.T) {
	const id, was, now = "e0100000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000002"
	parent, title := was, "Pilot"
	edit := store.ItemWrite{Title: &title, ParentID: &parent}
	setup := func(t *testing.T) *store.Store {
		st := storetest.Open(t)
		storetest.AddItem(t, st, was, "series", "Show", "")
		storetest.AddItem(t, st, now, "series", "The Show", "")
		storetest.AddItem(t, st, id, "episode", "Show", now)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET namedby = 'file'`)
		return st
	}
	refused := func(t *testing.T, st *store.Store, err error) {
		t.Helper()
		if !errors.Is(err, store.ErrNoParent) {
			t.Errorf("%v, want it refused", err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND parent_id = $2 AND title = 'Show'
			AND namedby = 'file'`, id, now); n != 1 {
			t.Error("it is not as it was")
		}
	}
	t.Run("gone", func(t *testing.T) {
		st := setup(t)
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, was)
		_, err := st.UpdateItem(t.Context(), id, edit)
		refused(t, st, err)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, id, was)
		if i, err := st.UpdateItem(t.Context(), id, edit); err != nil || i == nil || i.Title != title {
			t.Errorf("under the one it has: %v %v", i, err)
		}
	})
	t.Run("going", func(t *testing.T) {
		st := setup(t)
		tx, err := st.Pool().Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(t.Context(), `DELETE FROM com_nalet_katalog_items WHERE id = $1`, was); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := st.UpdateItem(context.Background(), id, edit)
			done <- err
		}()
		waitsBehind(t, st, tx)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		refused(t, st, <-done)
	})
	t.Run("there", func(t *testing.T) {
		st := setup(t)
		if _, err := st.UpdateItem(t.Context(), id, edit); err != nil ||
			storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND parent_id = $2 AND namedby = 'person'`, id, was) != 1 {
			t.Errorf("a parent that is there: %v", err)
		}
	})
}

// A title is not made under a parent that is gone, also one that goes while it
// is made. An empty parent names none, as that of an edit does, which takes the
// title from under its own.
func TestATitleIsMadeUnderNoParentThatIsGone(t *testing.T) {
	const series = "5e500000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	storetest.AddItem(t, st, series, "series", "Show", "")
	typ, title, parent, none := "episode", "Pilot", "gone", ""
	refused := func(err error) {
		t.Helper()
		if !errors.Is(err, store.ErrNoParent) || storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title = 'Pilot'`) != 0 {
			t.Errorf("%v, want it refused", err)
		}
	}
	_, err := st.CreateItem(t.Context(), store.ItemWrite{Type: &typ, Title: &title, ParentID: &parent})
	refused(err)
	i, err := st.CreateItem(t.Context(), store.ItemWrite{Type: &typ, Title: &typ, ParentID: &none})
	if err != nil {
		t.Fatal("no parent: ", err)
	}
	parent = series
	if i, err = st.UpdateItem(t.Context(), i.ID, store.ItemWrite{ParentID: &parent}); err != nil || i.ParentID == nil || *i.ParentID != series {
		t.Fatalf("put under its series: %+v %v", i, err)
	}
	if i, err = st.UpdateItem(t.Context(), i.ID, store.ItemWrite{ParentID: &none}); err != nil || i.ParentID == nil || *i.ParentID != "" {
		t.Errorf("taken from under it: %+v %v", i, err)
	}
	tx, err := st.Pool().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `DELETE FROM com_nalet_katalog_items WHERE id = $1`, series); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.CreateItem(context.Background(), store.ItemWrite{Type: &typ, Title: &title, ParentID: &parent})
		done <- err
	}()
	waitsBehind(t, st, tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused(<-done)
}

// An edit that is refused leaves the title as it was: it is no person's. One
// that is made is.
func TestARefusedEditMakesATitleNoPersons(t *testing.T) {
	st := storetest.Open(t)
	const id, series, other = "e0100000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000002"
	storetest.AddItem(t, st, series, "series", "Show", "")
	storetest.AddItem(t, st, other, "series", "Other", "")
	storetest.AddItem(t, st, id, "episode", "Show", series)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET namedby = 'file', rematch = true, recordedat = now() WHERE id = $1`, id)
	by := func(who string) int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND namedby = $2 AND rematch = ($2 = 'file')`, id, who)
	}
	parent, movie, n := other, "movie", int32(5)
	for what, w := range map[string]store.ItemWrite{"another parent": {ParentID: &parent}, "another type": {Type: &movie}} {
		if _, err := st.UpdateItem(t.Context(), id, w); !errors.Is(err, store.ErrRecordedIdentity) {
			t.Errorf("%s: %v, want it refused", what, err)
		}
		if by("file") != 1 {
			t.Errorf("%s: refused, and a person's", what)
		}
	}
	if _, err := st.UpdateItem(t.Context(), id, store.ItemWrite{EpisodeNumber: &n}); err != nil || by("person") != 1 {
		t.Errorf("another number: %v, a person's: %d", err, by("person"))
	}
}
