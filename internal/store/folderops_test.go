package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: what adding a folder to a library and
// taking it out changes in the catalog. Where one may lie is the library
// package's (folderrules_db_test.go).

// at is a folder the rules let through.
func at(p store.FolderPlace, moveTitles bool) store.NewFolder {
	return store.NewFolder{MoveTitles: moveTitles,
		Place: func(context.Context, store.Querier, *store.Library) (*store.FolderPlace, error) { return &p, nil }}
}

// refusing is a folder the rules refuse.
var refusing = store.NewFolder{Place: func(context.Context, store.Querier, *store.Library) (*store.FolderPlace, error) {
	return nil, &store.LibraryRefused{Code: store.RefusedFolderReserved}
}}

func folderRows(t *testing.T, st *store.Store) string {
	t.Helper()
	return lines(t, st, `SELECT concat_ws(' ', library_id, COALESCE(volume || ':' || path, 'default'), createdby)
		FROM com_nalet_katalog_libraryfolders ORDER BY 1`)
}

// onDisk gives every title of showsAndFilms its file: one of each kind in the
// folder /share/kids, others beside it and in a folder of a like name.
func onDisk(t *testing.T) *store.Store {
	t.Helper()
	st := showsAndFilms(t)
	for id, path := range map[string]string{"m1": "/share/kids/a/A Film.mkv", "m2": "/share/kids2/Another Film.mkv",
		"s1e1": "/share/kids/A Show/S01E01.mkv", "s1e2": "/share/media/A Show/S01E02.mkv", "e9": "/share/kids/Alone.mkv"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
			VALUES ('file-' || $1::varchar, $1, $2, true, 'primary')`, id, path)
	}
	return st
}

// A folder added changes no title; with moveTitles those made from its files
// move into the library, of its kind alone and a series whole.
func TestLC5AFolderAddedMovesTitlesOnlyWhenAsked(t *testing.T) {
	ctx := context.Background()
	kids := store.FolderPlace{Volume: "media", Path: "/kids", Dir: "/share/kids"}
	for _, c := range []struct {
		library string
		move    bool
		moved   int32
		change  *strings.Replacer
	}{
		{"kids", false, 0, strings.NewReplacer()},
		{"kids", true, 1, strings.NewReplacer("s1 shows", "s1 kids", "s1e1 shows", "s1e1 kids", "s1e2 shows", "s1e2 kids", "s1s1 shows", "s1s1 kids")},
		{"films", true, 1, strings.NewReplacer("m1 movies", "m1 films")},
	} {
		st := onDisk(t)
		before := catalogState(t, st)
		l, moved, err := st.AddLibraryFolder(ctx, c.library, at(kids, c.move), "an admin")
		if err != nil || moved != c.moved || len(l.Folders) != 1 || *l.Folders[0].Path != "/kids" || *l.Folders[0].Volume != "media" {
			t.Fatalf("%+v: %+v, %d moved, %v", c, l, moved, err)
		}
		if got, want := placed(t, st), c.change.Replace(inFirst); got != want {
			t.Errorf("%s, moving %v: the titles are\n%s\nwant\n%s", c.library, c.move, got, want)
		}
		if catalogState(t, st) != before {
			t.Errorf("%s, moving %v: more than the titles' library changed", c.library, c.move)
		}
		if got := folderRows(t, st); !strings.Contains(got, c.library+" media:/kids an admin") {
			t.Errorf("the folders:\n%s", got)
		}
		// Taken out, everything stays where it is.
		titles := placed(t, st)
		l, was, err := st.RemoveLibraryFolder(ctx, c.library, l.Folders[0].ID, "an admin")
		if err != nil || len(l.Folders) != 0 || *was.Path != "/kids" {
			t.Fatalf("taking it out: %+v %+v %v", l, was, err)
		}
		if placed(t, st) != titles || catalogState(t, st) != before {
			t.Errorf("%s: taking the folder out changed a title:\n%s", c.library, placed(t, st))
		}
	}
}

// The default folder given to a library of a kind that has none makes it the
// first of it. Its titles are those of no added folder inside it.
func TestLC5TheDefaultFolderGivenToALibrary(t *testing.T) {
	st := onDisk(t)
	ctx := context.Background()
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE library_id = 'movies'`)
	l, moved, err := st.AddLibraryFolder(ctx, "films", at(store.FolderPlace{Default: true, Dir: "/share", Except: []string{"/share/kids"}}, true), "a")
	if err != nil || moved != 1 || !l.First || !l.Folders[0].Default || l.Folders[0].Volume != nil {
		t.Fatalf("%+v, %d moved, %v", l, moved, err)
	}
	if libraryOf(t, st, "m1") != "movies" || libraryOf(t, st, "m2") != "films" {
		t.Errorf("the titles:\n%s", placed(t, st))
	}
	if first, err := st.FirstLibrary(ctx, "movies"); err != nil || first != "films" {
		t.Errorf("the first movies library is %s, %v", first, err)
	}
	_, _, err = st.RemoveLibraryFolder(ctx, "films", l.Folders[0].ID, "a")
	if got := refusal(t, err); got != store.RefusedFolderDefault {
		t.Errorf("taking the default folder out is refused with %q", got)
	}
}

// An original that lies in a folder added is of that folder from then on; one
// gone from there, one elsewhere and one of a folder of a like name are not.
// Taken out, the folder's id stays with it.
func TestLC5AFolderAddedIsItsOriginalsFolder(t *testing.T) {
	st := onDisk(t)
	ctx := context.Background()
	for id, row := range map[string][2]string{"in": {"/share/kids/1.mkv", "present"}, "gone": {"/share/kids/2.mkv", "deleted"},
		"like": {"/share/kids2/3.mkv", "present"}, "other": {"/share/media/4.mkv", "present"}} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, folder_id)
			VALUES ($1, 'm1', 'x.mkv', $2, 1, $3, 'default')`, id, row[0], row[1])
	}
	l, _, err := st.AddLibraryFolder(ctx, "films", at(store.FolderPlace{Volume: "media", Path: "/kids", Dir: "/share/kids"}, false), "a")
	if err != nil {
		t.Fatal(err)
	}
	folder := l.Folders[0].ID
	want := "gone default\nin " + folder + "\nlike default\nother default"
	kept := func() string {
		return lines(t, st, `SELECT id || ' ' || folder_id FROM com_nalet_katalog_itemsources WHERE folder_id IS NOT NULL ORDER BY id`)
	}
	if got := kept(); got != want {
		t.Errorf("the originals' folders:\n%s\nwant\n%s", got, want)
	}
	if _, _, err := st.RemoveLibraryFolder(ctx, "films", folder, "a"); err != nil {
		t.Fatal(err)
	}
	if got := kept(); got != want {
		t.Errorf("with the folder taken out:\n%s\nwant\n%s", got, want)
	}
}

// A refusal changes nothing: no folder, no title, and no library where it was
// to be the first folder of one.
func TestLC5AFolderRefusedChangesNothing(t *testing.T) {
	st := onDisk(t)
	ctx := context.Background()
	l, _, err := st.AddLibraryFolder(ctx, "films", at(store.FolderPlace{Volume: "media", Path: "/kids", Dir: "/share/kids"}, false), "a")
	if err != nil {
		t.Fatal(err)
	}
	folder, before := l.Folders[0].ID, libraries(t, st)+folderRows(t, st)+placed(t, st)
	for what, c := range map[string]struct {
		do   func() error
		code string
	}{
		"a library that is not there": {func() error {
			_, _, err := st.AddLibraryFolder(ctx, "none", refusing, "a")
			return err
		}, store.RefusedNotFound},
		"a folder the rules refuse": {func() error {
			_, _, err := st.AddLibraryFolder(ctx, "films", refusing, "a")
			return err
		}, store.RefusedFolderReserved},
		"a new library's": {func() error {
			_, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "New", Kind: "movies", Folder: &refusing}, "a")
			return err
		}, store.RefusedFolderReserved},
		"taking out of a library that is not there": {func() error {
			_, _, err := st.RemoveLibraryFolder(ctx, "none", folder, "a")
			return err
		}, store.RefusedNotFound},
		"taking out another library's": {func() error {
			_, _, err := st.RemoveLibraryFolder(ctx, "kids", folder, "a")
			return err
		}, store.RefusedNotFound},
	} {
		if got := refusal(t, c.do()); got != c.code {
			t.Errorf("%s is refused with %q, want %s", what, got, c.code)
		}
	}
	if got := libraries(t, st) + folderRows(t, st) + placed(t, st); got != before {
		t.Errorf("a refusal changed the catalog:\n%s", got)
	}
	n, err := st.CreateLibrary(ctx, store.NewLibrary{Name: "New", Kind: "movies",
		Folder: &store.NewFolder{Place: at(store.FolderPlace{Volume: "archive", Path: "/films", Dir: "/archive/films"}, false).Place}}, "a")
	if err != nil || n.ID != "new" || len(n.Folders) != 1 || *n.Folders[0].Volume != "archive" {
		t.Errorf("a library with its first folder: %+v, %v", n, err)
	}
}

// What a scan found of a folder is kept, and since when it can't be reached
// stays the first time in a row.
func TestLC5WhetherAFolderIsReachedIsKept(t *testing.T) {
	st := onDisk(t)
	ctx := context.Background()
	l, _, err := st.AddLibraryFolder(ctx, "films", at(store.FolderPlace{Volume: "media", Path: "/kids", Dir: "/share/kids"}, false), "a")
	if err != nil {
		t.Fatal(err)
	}
	id := l.Folders[0].ID
	state := func() string {
		return lines(t, st, `SELECT concat_ws(' ', CASE WHEN isdefault THEN 'default' ELSE 'added' END, COALESCE(reachable::text, '-'),
				COALESCE(unreachablereason, '-'), COALESCE((unreachablesince = '2020-01-01')::text, '-'))
			FROM com_nalet_katalog_libraryfolders ORDER BY 1`)
	}
	for i, c := range []struct{ folder, why, want string }{
		{id, "", "added true - -\ndefault - - -\ndefault - - -"},
		{id, "gone", "added false gone false\ndefault - - -\ndefault - - -"},
		{id, "empty", "added false empty true\ndefault - - -\ndefault - - -"},
		{store.DefaultFolder, "", "added false empty true\ndefault true - -\ndefault true - -"},
		{id, "", "added true - -\ndefault true - -\ndefault true - -"},
	} {
		if err := st.FolderReached(ctx, c.folder, c.why); err != nil {
			t.Fatal(err)
		}
		if got := state(); got != c.want {
			t.Errorf("%d: %s\nwant %s", i, got, c.want)
		}
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraryfolders SET unreachablesince = '2020-01-01' WHERE unreachablesince IS NOT NULL`)
	}
}

// Of many that add folders at once each sees those before it: the rules are
// asked one after another.
func TestLC5FoldersAddedAtOnceSeeOneAnother(t *testing.T) {
	st := onDisk(t)
	ctx := context.Background()
	const n = 8
	seen := make(chan string, n)
	for range n {
		go func() {
			_, _, err := st.AddLibraryFolder(ctx, "films", store.NewFolder{
				Place: func(ctx context.Context, q store.Querier, l *store.Library) (*store.FolderPlace, error) {
					added, err := store.AddedFolders(ctx, q)
					if err != nil || len(added) > 0 {
						return nil, &store.LibraryRefused{Code: store.RefusedFolderTaken}
					}
					// Time for the others to ask too, were they let.
					if _, err := q.Exec(ctx, `SELECT pg_sleep(0.3)`); err != nil {
						return nil, err
					}
					return &store.FolderPlace{Volume: "media", Path: "/kids", Dir: "/share/kids"}, nil
				}}, "a")
			seen <- fmt.Sprint(err)
		}()
	}
	taken := 0
	for range n {
		if err := <-seen; err == store.RefusedFolderTaken {
			taken++
		} else if err != "<nil>" {
			t.Error(err)
		}
	}
	if taken != n-1 {
		t.Errorf("%d of %d were refused, want all but one:\n%s", taken, n, folderRows(t, st))
	}
}
