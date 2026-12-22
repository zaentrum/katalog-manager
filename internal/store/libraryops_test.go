package store_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C3 of the specification: the operations on libraries, and the
// rules the catalog holds of a title's library.

// refusal is the code an operation on libraries was refused with, "" when it
// was not.
func refusal(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	var no *store.LibraryRefused
	if !errors.As(err, &no) {
		t.Fatalf("not a refusal: %v", err)
	}
	return no.Code
}

// showsAndFilms is a catalog of two movies, a series with a season and its
// episode and an episode right under it, an episode without a series and a
// track, in the first libraries, with a second library of each kind.
func showsAndFilms(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	addOldCatalog(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES
		('kids', 'Kids', 'shows'), ('films', 'Films', 'movies')`)
	return st
}

const inFirst = "a1 -\ne9 shows\nm1 movies\nm2 movies\ns1 shows\ns1e1 shows\ns1e2 shows\ns1s1 shows\nt1 -"

func TestLC3ALibraryIsMadeWithAnIDOfItsName(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, c := range []struct{ name, kind, id string }{
		{"Kids movies", "movies", "kids-movies"},
		{"  Kids: movies!  ", "movies", "kids-movies-2"},
		{"Für die Kinder", "shows", "fur-die-kinder"},
		{"4K", "movies", "movies-4k"},
		{"电影", "movies", "movies"},
		{strings.Repeat("abcd ", 11), "shows", "abcd-abcd-abcd-abcd-abcd-abcd-ab"},
		{strings.Repeat("abcd ", 11) + "x", "shows", "abcd-abcd-abcd-abcd-abcd-abcd-2"},
	} {
		l, err := st.CreateLibrary(ctx, store.NewLibrary{Name: c.name, Kind: c.kind}, "an admin")
		if err != nil {
			t.Fatalf("%q: %v", c.name, err)
		}
		if l.ID != c.id || l.Name != strings.TrimSpace(c.name) || l.Kind != c.kind || l.ScanMode != "watch" ||
			l.ScanInterval != 60 || l.First || len(l.Folders) != 0 || l.Titles != 0 {
			t.Errorf("%q is %+v, want the id %s", c.name, l, c.id)
		}
	}
	l, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "Old films", Kind: "movies", ID: str("old"),
		ScanMode: str("schedule"), ScanInterval: i32(10080)}, "an admin")
	if err != nil || l.ID != "old" || l.ScanMode != "schedule" || l.ScanInterval != 10080 {
		t.Fatalf("with everything given: %+v %v", l, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries
		WHERE id = 'old' AND createdby = 'an admin' AND modifiedby = 'an admin'`); n != 1 {
		t.Error("who made it is not kept")
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'old'`)
	before := libraries(t, st)
	for _, c := range []struct {
		n    store.NewLibrary
		code string
	}{
		{store.NewLibrary{Name: "  ", Kind: "movies"}, store.RefusedLibraryName},
		{store.NewLibrary{Name: strings.Repeat("ü", 61), Kind: "movies"}, store.RefusedLibraryName},
		{store.NewLibrary{Name: "KIDS MOVIES", Kind: "shows"}, store.RefusedLibraryNameTaken},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str("Kids")}, store.RefusedLibraryID},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str("1st")}, store.RefusedLibraryID},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str("")}, store.RefusedLibraryID},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str(strings.Repeat("a", 33))}, store.RefusedLibraryID},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str("kids-movies")}, store.RefusedLibraryIDTaken},
		{store.NewLibrary{Name: "New", Kind: "movies", ID: str("old")}, store.RefusedLibraryIDTaken},
		{store.NewLibrary{Name: "New", Kind: "movies", ScanInterval: i32(0)}, store.RefusedScanInterval},
		{store.NewLibrary{Name: "New", Kind: "movies", ScanInterval: i32(10081)}, store.RefusedScanInterval},
		{store.NewLibrary{Name: "New", Kind: "music"}, store.RefusedLibraryKind},
	} {
		_, err := st.CreateLibrary(ctx, c.n, "an admin")
		if got := refusal(t, err); got != c.code {
			t.Errorf("%+v is refused with %q, want %s", c.n, got, c.code)
		}
	}
	if got := libraries(t, st); got != before {
		t.Errorf("a refusal changed the libraries:\n%s", got)
	}
}

func TestLC3TheCatalogKeepsFiftyLibraries(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for i := 1; i <= 50; i++ {
		if _, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "Films " + strconv.Itoa(i), Kind: "movies"}, "a"); err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "One more", Kind: "movies"}, "a")
	if got := refusal(t, err); got != store.RefusedLibraryLimit {
		t.Errorf("the 51st is refused with %q", got)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'films-1'`)
	if _, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "One more", Kind: "movies"}, "a"); err != nil {
		t.Errorf("a deleted library counts: %v", err)
	}
}

func TestLC3ALibraryIsChanged(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	l, err := st.UpdateLibrary(ctx, "kids", store.LibraryChange{Name: str(" KIDS ")}, "an admin")
	if err != nil || l.Name != "KIDS" || l.ScanMode != "watch" || l.ScanInterval != 60 {
		t.Fatalf("renamed: %+v %v", l, err)
	}
	l, err = st.UpdateLibrary(ctx, "kids", store.LibraryChange{ScanMode: str("manual"), ScanInterval: i32(5)}, "an admin")
	if err != nil || l.Name != "KIDS" || l.ScanMode != "manual" || l.ScanInterval != 5 || l.ID != "kids" || l.Kind != "shows" {
		t.Fatalf("its scans: %+v %v", l, err)
	}
	before := libraries(t, st)
	for _, c := range []struct {
		id   string
		c    store.LibraryChange
		code string
	}{
		{"nothing", store.LibraryChange{Name: str("New")}, store.RefusedNotFound},
		{"", store.LibraryChange{Name: str("New")}, store.RefusedNotFound},
		{"kids", store.LibraryChange{Name: str("")}, store.RefusedLibraryName},
		{"kids", store.LibraryChange{Name: str("films")}, store.RefusedLibraryNameTaken},
		{"kids", store.LibraryChange{ScanInterval: i32(0)}, store.RefusedScanInterval},
	} {
		_, err := st.UpdateLibrary(ctx, c.id, c.c, "an admin")
		if got := refusal(t, err); got != c.code {
			t.Errorf("%s is refused with %q, want %s", c.id, got, c.code)
		}
	}
	if got := libraries(t, st); got != before {
		t.Errorf("a refusal changed the libraries:\n%s", got)
	}
}

// The libraries are listed by name, each with its movies or its series.
func TestLC3TheLibrariesAreListed(t *testing.T) {
	st := showsAndFilms(t)
	all, err := st.Libraries(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range all {
		got = append(got, strings.Join([]string{l.ID, strconv.Itoa(int(l.Titles)), strconv.FormatBool(l.First),
			strconv.Itoa(len(l.Folders))}, " "))
	}
	if want := "films 0 false 0|kids 0 false 0|movies 2 true 1|shows 1 true 1"; strings.Join(got, "|") != want {
		t.Errorf("the libraries are %s, want %s", strings.Join(got, "|"), want)
	}
}

// A movie moves into a movies library, a series with its seasons and episodes
// into a shows library; all of one call move or none.
func TestLC3TitlesAreMoved(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	before := catalogState(t, st)
	for _, c := range []struct {
		ids  []string
		to   string
		code string
	}{
		{[]string{"s1e1"}, "kids", store.RefusedTitleNotMovable},
		{[]string{"s1s1"}, "kids", store.RefusedTitleNotMovable},
		{[]string{"e9"}, "kids", store.RefusedTitleNotMovable},
		{[]string{"m1"}, "kids", store.RefusedLibraryKind},
		{[]string{"s1"}, "films", store.RefusedLibraryKind},
		{[]string{"t1"}, "films", store.RefusedLibraryKind},
		{[]string{"m1", "nothing"}, "films", store.RefusedNotFound},
		{[]string{"m1"}, "nothing", store.RefusedNotFound},
		{[]string{"m1", "s1"}, "films", store.RefusedLibraryKind},
	} {
		_, err := st.MoveTitles(ctx, c.ids, c.to)
		if got := refusal(t, err); got != c.code {
			t.Errorf("%v into %s is refused with %q, want %s", c.ids, c.to, got, c.code)
		}
	}
	if got := placed(t, st); got != inFirst {
		t.Fatalf("a refused move moved:\n%s", got)
	}
	move := func(want int32, to string, ids ...string) {
		t.Helper()
		if n, err := st.MoveTitles(ctx, ids, to); err != nil || n != want {
			t.Errorf("%v into %s: %d moved (%v), want %d", ids, to, n, err, want)
		}
	}
	move(1, "kids", "s1", "s1")
	move(1, "films", "m1")
	move(1, "films", "m1", "m2")
	move(0, "films", "m1", "m2")
	move(0, "films")
	want := "a1 -\ne9 shows\nm1 films\nm2 films\ns1 kids\ns1e1 kids\ns1e2 kids\ns1s1 kids\nt1 -"
	if got := placed(t, st); got != want {
		t.Errorf("the titles are in\n%s\nwant\n%s", got, want)
	}
	if catalogState(t, st) != before {
		t.Error("a move changed something else of the titles")
	}
}

// A library that holds titles is deleted only with the library of its kind
// they move to; no title and nothing of one is deleted.
func TestLC3ALibraryIsDeletedOnlyEmptyOrWithWhereItsTitlesGo(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	before := catalogState(t, st)
	libs := libraries(t, st)
	for _, c := range []struct {
		id   string
		to   *string
		code string
	}{
		{"movies", nil, store.RefusedLibraryNotEmpty},
		{"shows", nil, store.RefusedLibraryNotEmpty},
		{"movies", str("movies"), store.RefusedLibraryNotEmpty},
		{"movies", str("kids"), store.RefusedLibraryKind},
		{"shows", str("films"), store.RefusedLibraryKind},
		{"movies", str("nothing"), store.RefusedNotFound},
		{"nothing", nil, store.RefusedNotFound},
		{"", nil, store.RefusedNotFound},
	} {
		_, err := st.DeleteLibrary(ctx, c.id, c.to, "an admin")
		if got := refusal(t, err); got != c.code {
			t.Errorf("deleting %q is refused with %q, want %s", c.id, got, c.code)
		}
	}
	if got := libraries(t, st); got != libs || placed(t, st) != inFirst {
		t.Fatalf("a refused delete changed something:\n%s\n%s", got, placed(t, st))
	}
	if n, err := st.DeleteLibrary(ctx, "shows", str("kids"), "an admin"); err != nil || n != 1 {
		t.Fatalf("deleting shows: %d moved, %v", n, err)
	}
	if n, err := st.DeleteLibrary(ctx, "movies", str("films"), "an admin"); err != nil || n != 2 {
		t.Fatalf("deleting movies: %d moved, %v", n, err)
	}
	want := "a1 -\ne9 kids\nm1 films\nm2 films\ns1 kids\ns1e1 kids\ns1e2 kids\ns1s1 kids\nt1 -"
	if got := placed(t, st); got != want {
		t.Errorf("the titles are in\n%s\nwant\n%s", got, want)
	}
	if catalogState(t, st) != before {
		t.Error("deleting a library changed or deleted something of the titles")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders f
		JOIN com_nalet_katalog_libraries l ON l.id = f.library_id WHERE l.deletedat IS NOT NULL`); n != 0 {
		t.Errorf("%d folders of deleted libraries are left", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries
		WHERE deletedat IS NOT NULL AND modifiedby = 'an admin'`); n != 2 {
		t.Errorf("%d libraries are kept as deleted, want 2", n)
	}
	if _, err := st.DeleteLibrary(ctx, "movies", nil, "an admin"); refusal(t, err) != store.RefusedNotFound {
		t.Errorf("a deleted library is deleted again: %v", err)
	}
}

// The last library of a kind goes once it is empty, and the catalog makes a
// new first one, with another id, when a title of the kind comes.
func TestLC3TheLastLibraryOfAKindGoesOnceEmpty(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	if _, err := st.DeleteLibrary(ctx, "movies", nil, "a"); refusal(t, err) != store.RefusedLibraryNotEmpty {
		t.Fatalf("the last library with a title: %v", err)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items`)
	if _, err := st.DeleteLibrary(ctx, "movies", nil, "a"); err != nil {
		t.Fatalf("the last library, empty: %v", err)
	}
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	if got := libraryOf(t, st, "m2"); got != "movies-2" {
		t.Errorf("the next movie is in %q", got)
	}
}

// The catalog refuses, of any writer, a library there is not, a library of
// the other kind, and a season or an episode leaving its series' library; a
// series and a season take what is in them along.
func TestLC3TheCatalogHoldsATitlesLibrary(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind, deletedat) VALUES ('gone', 'Gone', 'movies', now())`)
	refuse := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err == nil {
			t.Errorf("%s is not refused", what)
		}
	}
	for _, lib := range []string{"nothing", "gone", "kids"} {
		refuse("a movie moved into "+lib, `UPDATE com_nalet_katalog_items SET library_id = $1 WHERE id = 'm1'`, lib)
	}
	for _, lib := range []string{"nothing", "gone"} {
		refuse("a movie made in "+lib, `INSERT INTO com_nalet_katalog_items (id, type, title, library_id)
			VALUES ('new-`+lib+`', 'movie', 'New', $1)`, lib)
		refuse("an episode made in "+lib, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, library_id)
			VALUES ('ep-`+lib+`', 'episode', 'New', 's1', $1)`, lib)
	}
	refuse("an episode leaving alone", `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 's1e2'`)
	refuse("a season leaving alone", `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 's1s1'`)
	if got := placed(t, st); got != inFirst {
		t.Fatalf("a refused write moved:\n%s", got)
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 's1'`)
	want := "a1 -\ne9 shows\nm1 movies\nm2 movies\ns1 kids\ns1e1 kids\ns1e2 kids\ns1s1 kids\nt1 -"
	if got := placed(t, st); got != want {
		t.Errorf("the series' library changed, the titles are in\n%s\nwant\n%s", got, want)
	}

	// A season given to a series of another library takes its episodes there.
	storetest.AddItem(t, st, "s2", "series", "Another Show", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET parent_id = 's2' WHERE id = 's1s1'`)
	for id, lib := range map[string]string{"s1s1": "shows", "s1e1": "shows", "s1e2": "kids"} {
		if got := libraryOf(t, st, id); got != lib {
			t.Errorf("after the season moved, %s is in %q, want %q", id, got, lib)
		}
	}
}

// Two libraries of one kind never both have the default folder; one of each
// kind may, and a deleted library's counts no more.
func TestLC3OneLibraryOfAKindHasTheDefaultFolder(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	give := func(lib string) error {
		_, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, isdefault)
			VALUES (gen_random_uuid()::varchar, $1, true)`, lib)
		return err
	}
	for _, lib := range []string{"films", "kids"} {
		if err := give(lib); err == nil {
			t.Errorf("%s has the default folder beside the first of its kind", lib)
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('f', 'films', 'media', '/media/films')`)
	if _, err := st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_libraryfolders SET isdefault = true WHERE id = 'f'`); err == nil {
		t.Error("a folder became the default one beside the first of its kind")
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'movies'`)
	if err := give("films"); err != nil {
		t.Errorf("once the first library of movies is gone: %v", err)
	}
}

// 063 on a catalog that has its libraries writes nothing of a title or a
// library, and is applied again when 061 was, which puts its own function and
// trigger back.
func TestLC3TheRulesAreAppliedToACatalogWithLibraries(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	addOldCatalog(t, st)
	storetest.Exec(t, st, migrations.Libraries)
	storetest.Exec(t, st, migrations.FirstLibraries)
	state := func() string {
		t.Helper()
		return catalogState(t, st) + placed(t, st) + libraries(t, st)
	}
	before := state()
	held := func() bool {
		t.Helper()
		_, err := st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_items SET library_id = 'nothing' WHERE id = 'm1'`)
		if err == nil {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'movies' WHERE id = 'm1'`)
		}
		return err != nil
	}
	for run := 1; run <= 2; run++ {
		if err := st.EnsureLibraries(ctx); err != nil {
			t.Fatal(err)
		}
		if state() != before {
			t.Errorf("start %d changed the catalog", run)
		}
		if !held() {
			t.Errorf("start %d: a library there is not is taken", run)
		}
		before = state()
		storetest.Exec(t, st, migrations.Libraries)
		if held() {
			t.Fatal("061 applied again keeps 063's rules: the test asks nothing")
		}
		before = state()
	}
}

// waits fails unless done is still open after a while.
func waits(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s did not wait: %v", what, err)
	case <-time.After(400 * time.Millisecond):
	}
}

func ends(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

// A title made while its series moves, or while the library it would go into
// is deleted, waits for that and goes where it leads.
func TestLC3ATitleMadeDuringAMoveOrADelete(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	insert := func(id, typ, parent string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id)
				VALUES ($1, $2, 'New', NULLIF($3, ''))`, id, typ, parent)
			done <- err
		}()
		return done
	}
	during := func(sql, id, typ, parent, want string) {
		t.Helper()
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		done := insert(id, typ, parent)
		waits(t, id, done)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		ends(t, id, done)
		if got := libraryOf(t, st, id); got != want {
			t.Errorf("%s is in %q, want %q", id, got, want)
		}
	}
	during(`UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 's1'`, "s1e3", "episode", "s1", "kids")
	during(`SELECT 1 FROM com_nalet_katalog_libraries WHERE id = 'movies' FOR UPDATE;
		UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'movies'`, "m3", "movie", "", "movies-2")
}

// A delete that moves the titles waits for an episode being made under one of
// them, and takes it along.
func TestLC3ADeleteWaitsForATitleBeingMade(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id)
		VALUES ('s1e3', 'episode', 'New', 's1')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.DeleteLibrary(ctx, "shows", str("kids"), "an admin")
		done <- err
	}()
	waits(t, "the delete", done)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ends(t, "the delete", done)
	if got := libraryOf(t, st, "s1e3"); got != "kids" {
		t.Errorf("the episode made meanwhile is in %q", got)
	}
}
