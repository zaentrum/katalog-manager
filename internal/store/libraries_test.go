package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C1 of the specification: the catalog's libraries.

// libraries lists the catalog's libraries that are not deleted, by id: "id
// name kind scanmode scaninterval default|-".
func libraries(t *testing.T, st *store.Store) string {
	t.Helper()
	return lines(t, st, `SELECT concat_ws(' ', l.id, quote_literal(l.name), l.kind, l.scanmode, l.scaninterval,
			CASE WHEN EXISTS (SELECT 1 FROM com_nalet_katalog_libraryfolders f WHERE f.library_id = l.id AND f.isdefault)
			THEN 'default' ELSE '-' END)
		FROM com_nalet_katalog_libraries l WHERE l.deletedat IS NULL ORDER BY l.id`)
}

// libraryOf is the library of the item id, "" for none.
func libraryOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return lines(t, st, `SELECT COALESCE(library_id, '') FROM com_nalet_katalog_items WHERE id = $1`, id)
}

// lines are the rows of a query of one text column, one a line.
func lines(t *testing.T, st *store.Store, sql string, args ...any) string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// addOldCatalog gives a catalog from before 061 two movies, a series with a
// season and its episode and an episode right under it, an episode without a
// series, a track and an album, each with a row in every table that hangs off
// it, all last changed long ago.
func addOldCatalog(t *testing.T, st *store.Store) {
	t.Helper()
	for _, i := range [][4]string{{"m1", "movie", "A Film", ""}, {"m2", "movie", "Another Film", ""},
		{"s1", "series", "A Show", ""}, {"s1s1", "season", "Season 1", "s1"}, {"s1e1", "episode", "One", "s1s1"},
		{"s1e2", "episode", "Two", "s1"}, {"e9", "episode", "Alone", ""}, {"t1", "track", "A Song", ""}, {"a1", "album", "Songs", ""}} {
		storetest.AddItem(t, st, i[0], i[1], i[2], i[3])
		storetest.AddFacets(t, st, i[0])
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET createdat = '2001-01-01', modifiedat = '2001-02-03', modifiedby = 'someone'`)
}

// catalogState is everything the catalog holds of its titles but their
// library: each item's row and its rows in the tables that hang off it.
func catalogState(t *testing.T, st *store.Store) string {
	t.Helper()
	out := lines(t, st, `SELECT (to_jsonb(i) - 'library_id')::text FROM com_nalet_katalog_items i ORDER BY id`)
	for _, table := range strings.Split(lines(t, st, `SELECT c.relname::text FROM pg_class c
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'item_id' AND NOT a.attisdropped
		WHERE c.relkind = 'r' AND c.relnamespace = current_schema()::regnamespace ORDER BY 1`), "\n") {
		out += "\n" + table + "\n" + lines(t, st, `SELECT to_jsonb(x)::text FROM `+table+` x ORDER BY 1`)
	}
	return out
}

// placed lists every item with its library.
func placed(t *testing.T, st *store.Store) string {
	t.Helper()
	return lines(t, st, `SELECT concat_ws(' ', id, COALESCE(library_id, '-')) FROM com_nalet_katalog_items ORDER BY id`)
}

const firstLibraries = "movies 'Movies' movies manual 60 default\nshows 'Shows' shows manual 60 default"

const oldCatalogPlaced = "a1 -\ne9 shows\nm1 movies\nm2 movies\ns1 shows\ns1e1 shows\ns1e2 shows\ns1s1 shows\nt1 -"

// The first start on a catalog that holds titles makes "Movies" and "Shows"
// on the default folder, with the scan mode manual, and puts every title into
// the one of its kind, a track and an album into none. Nothing else of a
// title changes, not its modifiedat and none of the rows that hang off it.
// Another start, and the files applied by hand again, change nothing.
func TestLC1TheFirstStartPutsEveryTitleIntoALibrary(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	addOldCatalog(t, st)
	before := catalogState(t, st)
	if ok, err := st.LibrariesReady(ctx); err != nil || ok {
		t.Fatalf("a catalog without 061 has its libraries: %v %v", ok, err)
	}
	made := ""
	for run := 1; run <= 4; run++ {
		if run < 3 {
			if err := st.EnsureLibraries(ctx); err != nil {
				t.Fatalf("start %d: %v", run, err)
			}
		} else {
			storetest.Exec(t, st, migrations.Libraries)
			storetest.Exec(t, st, migrations.FirstLibraries)
		}
		if ok, err := st.LibrariesReady(ctx); err != nil || !ok {
			t.Fatalf("run %d: the catalog has not its libraries: %v %v", run, ok, err)
		}
		if got := libraries(t, st); got != firstLibraries {
			t.Errorf("run %d: the libraries are\n%s\nwant\n%s", run, got, firstLibraries)
		}
		if got := placed(t, st); got != oldCatalogPlaced {
			t.Errorf("run %d: the titles are in\n%s\nwant\n%s", run, got, oldCatalogPlaced)
		}
		if catalogState(t, st) != before {
			t.Errorf("run %d changed something else of the titles", run)
		}
		rows := lines(t, st, `SELECT to_jsonb(l)::text FROM com_nalet_katalog_libraries l ORDER BY 1`) +
			lines(t, st, `SELECT to_jsonb(f)::text FROM com_nalet_katalog_libraryfolders f ORDER BY 1`)
		if made == "" {
			made = rows
		} else if rows != made {
			t.Errorf("run %d changed the libraries:\n%s\nwere\n%s", run, rows, made)
		}
	}
}

// Each first library is made only if the catalog holds a title of its kind; a
// catalog without a title gets none, nor one of tracks alone.
func TestLC1ALibraryIsMadeOnlyForAKindTheCatalogHolds(t *testing.T) {
	for _, c := range []struct{ typ, want string }{
		{"", ""}, {"track", ""},
		{"movie", "movies 'Movies' movies manual 60 default"},
		{"series", "shows 'Shows' shows manual 60 default"},
		{"season", "shows 'Shows' shows manual 60 default"},
		{"episode", "shows 'Shows' shows manual 60 default"},
	} {
		t.Run("holds "+c.typ, func(t *testing.T) {
			st := storetest.OpenBeforeLibraries(t)
			if c.typ != "" {
				storetest.AddItem(t, st, "i1", c.typ, "A Title", "")
			}
			if err := st.EnsureLibraries(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := libraries(t, st); got != c.want {
				t.Errorf("the libraries are %q, want %q", got, c.want)
			}
		})
	}
}

// The first libraries and the titles in them are one transaction: one title
// that can't be put into its library leaves the catalog without any, and the
// next start makes them all.
func TestLC1TheFirstLibrariesAreAllOrNothing(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	addOldCatalog(t, st)
	storetest.Exec(t, st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER refuse BEFORE UPDATE ON com_nalet_katalog_items FOR EACH ROW WHEN (OLD.id = 's1e2')
		EXECUTE FUNCTION refuse()`)
	if err := st.EnsureLibraries(ctx); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("the start answers %v, want the refusal", err)
	}
	if got := libraries(t, st); got != "" {
		t.Errorf("a start that failed left the libraries %s", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id IS NOT NULL`); n != 0 {
		t.Errorf("a start that failed left %d titles in a library", n)
	}
	storetest.Exec(t, st, `DROP TRIGGER refuse ON com_nalet_katalog_items`)
	if err := st.EnsureLibraries(ctx); err != nil {
		t.Fatal(err)
	}
	if got := placed(t, st); got != oldCatalogPlaced {
		t.Errorf("the next start put the titles into\n%s\nwant\n%s", got, oldCatalogPlaced)
	}
}

// Instances that start at once on a live catalog, with a service from before
// 061 that goes on making titles beside them, make one library of a kind, and
// every title has its own.
func TestLC1InstancesThatStartAtOnce(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'i' || n, (ARRAY['movie', 'series', 'episode', 'track'])[1 + n % 4], 'Title ' || n, now(), now()
		FROM generate_series(1, 2000) n`)
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- st.EnsureLibraries(ctx)
		}()
	}
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
				VALUES ($1, $2, 'New', now(), now())`, fmt.Sprintf("new%d", i), []string{"movie", "episode"}[i%2])
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := libraries(t, st); got != firstLibraries {
		t.Errorf("the libraries are\n%s\nwant\n%s", got, firstLibraries)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items
		WHERE library_id IS DISTINCT FROM CASE type WHEN 'movie' THEN 'movies' WHEN 'track' THEN NULL ELSE 'shows' END`); n != 0 {
		t.Errorf("%d of 2040 items are not in the library of their kind", n)
	}
}

// A writer that locks a title's row (SELECT ... FOR UPDATE) and updates it
// later, under way when the first libraries are made: 062 waits for it before
// it holds anything, so the update goes through and both commit.
func TestLC1TheFirstLibrariesWaitForARowAWriterHasLocked(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	addOldCatalog(t, st)
	storetest.Exec(t, st, migrations.Libraries)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = 'm1' FOR UPDATE`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- st.EnsureLibraries(ctx) }()
	for waits, until := 0, time.Now().Add(30*time.Second); waits == 0; time.Sleep(10 * time.Millisecond) {
		waits = storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid)
		if waits == 0 && time.Now().After(until) {
			t.Fatal("062 does not wait for the writer")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = 'Renamed' WHERE id = 'm1'`); err != nil {
		t.Errorf("the writer's update: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("the writer's commit: %v", err)
	}
	if err := <-started; err != nil {
		t.Fatalf("062: %v", err)
	}
	if got := placed(t, st); got != oldCatalogPlaced {
		t.Errorf("the titles are in\n%s\nwant\n%s", got, oldCatalogPlaced)
	}
}

// The first titles of a kind made at once on a new catalog make one library:
// the second waits for the transaction that makes it, and its title goes into
// that one.
func TestLC1TheFirstTitlesAtOnceMakeOneLibrary(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movie, title := "movie", "A Film"
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.InsertIngested(ctx, tx, store.ItemWrite{Type: &movie, Title: &title}); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := st.CreateItem(ctx, store.ItemWrite{Type: &movie, Title: &title})
		second <- err
	}()
	for waits, until := 0, time.Now().Add(30*time.Second); waits == 0; time.Sleep(10 * time.Millisecond) {
		waits = storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid)
		if waits == 0 && time.Now().After(until) {
			t.Fatal("the second title does not wait for the first")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Errorf("the second title: %v", err)
	}
	if got, want := libraries(t, st), "movies 'Movies' movies watch 60 default"; got != want {
		t.Errorf("the libraries are\n%s\nwant %s", got, want)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = 'movies'`); n != 2 {
		t.Errorf("%d of 2 movies are in it", n)
	}
}

// Each way this package makes an item puts a title into the first library of
// its kind, which it makes on a new catalog, with the scan mode watch, and a
// track into none: createItem (CreateItem), an ingest (IngestExternalFile,
// InsertIngested), a series made for an episode (MakeSeries), and the
// statement of a service from before 061, which names no library.
func TestLC1EveryWriterOfTheStoreGivesATitleItsLibrary(t *testing.T) {
	ctx := context.Background()
	write := func(typ string) store.ItemWrite {
		title := "A Title"
		return store.ItemWrite{Type: &typ, Title: &title}
	}
	writers := map[string]func(*testing.T, *store.Store, string) string{
		"CreateItem": func(t *testing.T, st *store.Store, typ string) string {
			i, err := st.CreateItem(ctx, write(typ))
			if err != nil {
				t.Fatal(err)
			}
			return i.ID
		},
		"IngestExternalFile": func(t *testing.T, st *store.Store, typ string) string {
			id, _, err := st.IngestExternalFile(ctx, write(typ), "/media/"+typ+".mkv", 1)
			if err != nil {
				t.Fatal(err)
			}
			return id
		},
		"InsertIngested": func(t *testing.T, st *store.Store, typ string) string {
			id, err := store.InsertIngested(ctx, st.Pool(), write(typ))
			if err != nil {
				t.Fatal(err)
			}
			return id
		},
		"MakeSeries": func(t *testing.T, st *store.Store, typ string) string {
			if typ != "series" {
				return ""
			}
			id, err := store.MakeSeries(ctx, st.Pool(), "A Show", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return id
		},
		"a service from before 061": func(t *testing.T, st *store.Store, typ string) string {
			storetest.AddItem(t, st, "old-"+typ, typ, "A Title", "")
			return "old-" + typ
		},
	}
	for name, make := range writers {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			for typ, want := range map[string]string{"movie": "movies", "series": "shows", "season": "shows", "episode": "shows", "track": ""} {
				id := make(t, st, typ)
				if id == "" {
					continue
				}
				if got := libraryOf(t, st, id); got != want {
					t.Errorf("a %s is in the library %q, want %q", typ, got, want)
				}
			}
			for _, l := range strings.Split(libraries(t, st), "\n") {
				if !strings.HasSuffix(l, " watch 60 default") {
					t.Errorf("a library made on a new catalog: %s, want one with the scan mode watch on the default folder", l)
				}
			}
		})
	}
}

// A season and an episode are in their series' library, also when it is not
// the first; one moved to another series goes into that one's, and an item
// given another type into the library of its new kind. An edit that changes
// neither leaves a title in its library, a library its writer gives stays
// when it is of the title's kind, and one of the other kind does not.
func TestLC1ATitleFollowsItsSeriesAndItsType(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES
		('kids', 'Kids', 'shows'), ('kids-movies', 'Kids movies', 'movies')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, library_id) VALUES
		('s2', 'series', 'Another Show', 'kids'), ('m1', 'movie', 'A Film', 'kids-movies'), ('m2', 'movie', 'Another Film', 'kids')`)
	storetest.AddItem(t, st, "s2s1", "season", "Season 1", "s2")
	storetest.AddItem(t, st, "s2e1", "episode", "One", "s2s1")
	storetest.AddItem(t, st, "s1e1", "episode", "One", "s1")
	expect := func(when string, want map[string]string) {
		t.Helper()
		for id, lib := range want {
			if got := libraryOf(t, st, id); got != lib {
				t.Errorf("%s: %s is in %q, want %q", when, id, got, lib)
			}
		}
	}
	expect("made", map[string]string{"s1": "shows", "s1e1": "shows", "s2": "kids", "s2s1": "kids", "s2e1": "kids",
		"m1": "kids-movies", "m2": "movies"})

	update := func(id string, w store.ItemWrite) {
		t.Helper()
		if _, err := st.UpdateItem(ctx, id, w); err != nil {
			t.Fatal(err)
		}
	}
	title, series, episode, movie, track := "Renamed", "s2", "episode", "movie", "track"
	update("m1", store.ItemWrite{Title: &title, Type: &movie})
	expect("renamed", map[string]string{"m1": "kids-movies"})
	update("s1e1", store.ItemWrite{ParentID: &series})
	expect("moved to another series", map[string]string{"s1e1": "kids"})
	update("m1", store.ItemWrite{Type: &episode})
	expect("a movie that is an episode", map[string]string{"m1": "shows"})
	update("m1", store.ItemWrite{Type: &movie})
	expect("a movie again", map[string]string{"m1": "movies"})
	update("m1", store.ItemWrite{Type: &track})
	expect("a track", map[string]string{"m1": ""})
}

// The first library of a kind is made with the scan mode and interval of the
// other first library. An id is never given again, not a deleted library's,
// and a name not while a library has it, whatever the case of its letters:
// the next free number is added to both.
func TestLC1AFirstLibraryIsNamedByTheNextFreeNumber(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	first := func(kind string) string {
		t.Helper()
		id, err := st.FirstLibrary(ctx, kind)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := st.FirstLibrary(ctx, kind); err != nil || again != id {
			t.Fatalf("the first library of %s is %s, then %s (%v)", kind, id, again, err)
		}
		return id
	}
	if got := first(store.LibraryOfMovies); got != "movies" {
		t.Errorf("the first library of movies is %s", got)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET scanmode = 'schedule', scaninterval = 90 WHERE id = 'movies'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('others', 'SHOWS', 'shows')`)
	if got := first(store.LibraryOfShows); got != "shows-2" {
		t.Errorf("the first library of shows, its name taken, is %s", got)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'movies'`)
	if got := first(store.LibraryOfMovies); got != "movies-2" {
		t.Errorf("the first library of movies after a deleted one is %s", got)
	}
	want := "movies-2 'Movies 2' movies schedule 90 default\nothers 'SHOWS' shows watch 60 -\nshows-2 'Shows 2' shows schedule 90 default"
	if got := libraries(t, st); got != want {
		t.Errorf("the libraries are\n%s\nwant\n%s", got, want)
	}
	if _, err := st.FirstLibrary(ctx, "music"); err == nil {
		t.Error("a library of a kind there is not was made")
	}
}

// What a role may do to the items it may do to the libraries: the read side's
// reads the two tables and changes nothing, and a role the catalog gives
// nothing reads neither.
func TestLC1TheReadSideMayReadTheLibraries(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	tag := make([]byte, 6)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	reader, other := "Reader-"+hex.EncodeToString(tag), "other_"+hex.EncodeToString(tag)
	for _, role := range []string{reader, other} {
		storetest.Exec(t, st, `CREATE ROLE "`+role+`"`)
		t.Cleanup(func() {
			storetest.Exec(t, st, `DROP OWNED BY "`+role+`"`)
			storetest.Exec(t, st, `DROP ROLE "`+role+`"`)
		})
	}
	storetest.Exec(t, st, `GRANT SELECT ON com_nalet_katalog_items TO "`+reader+`"`)
	if err := st.EnsureLibraries(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The scans' files (L.C6, migration 066) as well.
	if err := st.EnsureLibraryScans(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{store.LibrariesTable, store.LibraryFoldersTable, "com_nalet_katalog_scanfiles"} {
		if got, want := lines(t, st, `SELECT concat_ws(' ', has_table_privilege($1, $3, 'SELECT'),
				has_table_privilege($1, $3, 'INSERT, UPDATE, DELETE'), has_table_privilege($2, $3, 'SELECT'))`, reader, other, table),
			"t f f"; got != want {
			t.Errorf("%s: the reader reads, writes, and another reads: %s, want %s", table, got, want)
		}
	}
	if got := lines(t, st, `SELECT has_column_privilege($1, 'com_nalet_katalog_items', 'library_id', 'SELECT')::text`, reader); got != "true" {
		t.Error("the reader may not read a title's library")
	}
}
