package scanner

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C1 of the specification: the scanner and the first libraries.

// inLibrary counts the items of the type typ in the library lib.
func inLibrary(t *testing.T, st *store.Store, typ, lib string) int {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = $1 AND library_id = $2`, typ, lib)
}

// A scan of a new install makes the first library of a kind when it meets a
// file of it, with the scan mode watch, and every title it makes is in the
// one of its kind: a movie, a series, its episodes, and an episode made for a
// file of several. An audio file makes no library.
func TestLC1AScanMakesTheFirstLibraries(t *testing.T) {
	st := storetest.Open(t)
	f := newLegacy(t, st)
	count := func() int {
		t.Helper()
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries l
			JOIN com_nalet_katalog_libraryfolders d ON d.library_id = l.id AND d.isdefault WHERE l.scanmode = 'watch'`)
	}
	f.write(t, "a song.mp3")
	f.scan(t)
	if n := count(); n != 0 {
		t.Fatalf("a scan of an audio file made %d libraries", n)
	}
	f.write(t, "A Film (2024).mkv")
	f.scan(t)
	if n := count(); n != 1 || inLibrary(t, st, "movie", "movies") != 1 {
		t.Fatalf("a scan of a movie: %d libraries, %d movies in movies", n, inLibrary(t, st, "movie", "movies"))
	}
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.write(t, "series/A Show/A.Show.S01E02E03.mkv")
	f.scan(t)
	if n := count(); n != 2 {
		t.Errorf("a scan of a show: %d libraries, want 2", n)
	}
	if s, e := inLibrary(t, st, "series", "shows"), inLibrary(t, st, "episode", "shows"); s != 1 || e != 3 {
		t.Errorf("in shows: %d series and %d episodes, want 1 and 3", s, e)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'track' AND library_id IS NOT NULL`); n != 0 {
		t.Error("a track is in a library")
	}
}

// A scan that meets a file of a kind makes its first library when none has
// the default folder, also when the file makes no title: the catalog knows it
// already, in another library, where the scan leaves it.
func TestLC1AScanOfAKnownFileMakesTheFirstLibrary(t *testing.T) {
	st := storetest.Open(t)
	f := newLegacy(t, st)
	f.write(t, "A Film (2024).mkv")
	f.scan(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'kids'`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_libraryfolders`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'movies'`)
	if res := f.scan(t); res.itemsInserted != 0 || res.itemsUpdated != 1 {
		t.Fatalf("the scan made %d titles and met %d", res.itemsInserted, res.itemsUpdated)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries l
		JOIN com_nalet_katalog_libraryfolders d ON d.library_id = l.id AND d.isdefault WHERE l.id = 'movies-2'`); n != 1 {
		t.Error("the scan made no first library of movies")
	}
	if inLibrary(t, st, "movie", "kids") != 1 {
		t.Error("the scan moved a title to another library")
	}
}

// Without migration 061 a scan takes files in as before.
func TestLC1AScanWithoutTheLibrariesTakesFilesIn(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	root := t.TempDir()
	f := &legacy{st: st, root: root, s: New(st, config.Config{NFSRoot: root}, processing.New(st.Pool()), nil)}
	f.write(t, "A Film (2024).mkv")
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	if res := f.scan(t); res.itemsInserted != 2 {
		t.Errorf("the scan made %d titles, want 2", res.itemsInserted)
	}
	if ok, err := st.LibrariesReady(context.Background()); err != nil || ok {
		t.Errorf("the catalog has its libraries: %v %v", ok, err)
	}
}
