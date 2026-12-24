package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: the folders of the libraries outside the
// default folder, and the folder an original keeps.

// addVolume mounts the volume name for f, a folder of its own, and answers it.
func addVolume(t *testing.T, f *legacy, name string) string {
	t.Helper()
	dir := t.TempDir()
	if f.s.cfg.LibraryVolumes == nil {
		f.s.cfg.LibraryVolumes = map[string]string{}
	}
	f.s.cfg.LibraryVolumes[name] = dir
	return dir
}

// addFolderOn is addFolder on the volume, the folder's id id.
func addFolderOn(t *testing.T, f *legacy, id, library, kind, volume, path string) {
	t.Helper()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ($1::varchar, $1::varchar, $2)
		ON CONFLICT (id) DO NOTHING`, library, kind)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ($1, $2, $3, $4)`,
		id, library, volume, path)
}

// writeTo writes the file rel under dir, and answers its path.
func writeTo(t *testing.T, dir, rel string) string {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rel), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A folder of a library outside the default folder is read as its library's,
// beside the default folder on the media volume and on a further volume: its
// videos are what the library's kind says, titles of that library. Nothing else
// of the volumes is read, and a scan again makes nothing.
func TestLC5AScanReadsTheFoldersOutsideTheDefaultFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	archive := addVolume(t, f, "archive")
	addFolder(t, st, "kids", "shows", "/kids")
	addFolderOn(t, f, "f-films", "films", "movies", "archive", "/films")
	f.write(t, "A Show/A.Show.S01E01.mkv")
	share := filepath.Dir(f.root)
	files := []string{
		writeTo(t, share, "kids/A Show/A.Show.S01E01.mkv"),
		writeTo(t, archive, "films/A.Thing.S01E02.mkv"),
		writeTo(t, archive, "films/deep/er/A Film (2024).mkv"),
	}
	writeTo(t, share, "other/B Film (2024).mkv")
	writeTo(t, archive, "C Film (2024).mkv")
	numberless := writeTo(t, share, "kids/A Show/Special.mkv")

	res := f.scan(t)
	if res.itemsInserted != 4 || res.filesSeen != 5 {
		t.Errorf("the scan met %d files and made %d titles, want 5 and 4:\n%s", res.filesSeen, res.itemsInserted, f.titles(t))
	}
	for i, want := range []string{"episode kids", "movie films", "movie films"} {
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items i JOIN com_nalet_katalog_playbackassets a
			ON a.item_id = i.id WHERE a.path = $1 AND i.type || ' ' || i.library_id = $2`, files[i], want); n != 1 {
			t.Errorf("%s is no %s:\n%s", files[i], want, f.titles(t))
		}
	}
	if len(res.report) != 1 || res.report[0].Path != numberless {
		t.Errorf("passed over: %+v, want %s", res.report, numberless)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != 2 {
		t.Errorf("%d series, want one of the name in each library", n)
	}
	if again := f.scan(t); again.itemsInserted != 0 || again.itemsUpdated != 4 {
		t.Errorf("a scan again made %d and met %d, want 0 and 4", again.itemsInserted, again.itemsUpdated)
	}
}

// The folders outside the default folder are read also when that is not there.
func TestLC5AFolderIsReadWithoutTheDefaultFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	archive := addVolume(t, f, "archive")
	addFolderOn(t, f, "f-films", "films", "movies", "archive", "/films")
	writeTo(t, archive, "films/A Film (2024).mkv")
	if res := f.scan(t); res.itemsInserted != 1 {
		t.Errorf("the scan made %d titles, want 1", res.itemsInserted)
	}
}

// A folder that is gone, or is empty because nothing is mounted there, takes
// nothing out of the catalog: not its titles, not their extras. A folder that is
// gone is said in one line of the log.
func TestLC5AFolderOutOfReachChangesNothing(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', 'on')`)
	archive := addVolume(t, f, "archive")
	addFolderOn(t, f, "f-films", "films", "movies", "archive", "/films")
	f.write(t, "B Film (2024).mkv")
	dir := filepath.Join(archive, "films")
	writeTo(t, dir, "A Film (2024)/A Film (2024).mkv")
	extra := writeTo(t, dir, "A Film (2024)/trailers/One.mkv")
	f.scan(t)
	extras := func() int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcepath = $1 AND state <> 'missing'`, extra)
	}
	if extras() != 1 {
		t.Fatal("the extra in the library's folder was not taken in")
	}
	away := filepath.Join(archive, "away")
	if err := os.Rename(dir, away); err != nil {
		t.Fatal(err)
	}
	before := f.titles(t)
	said := logged(t)
	f.scan(t)
	if got := linesOf(said, "archive:/films", "films", "passed over"); len(got) != 1 {
		t.Errorf("%d lines say that the folder is gone:\n%s", len(got), said)
	}
	if f.titles(t) != before || extras() != 1 {
		t.Errorf("with the folder gone, %d extras are left and the titles are:\n%s", extras(), f.titles(t))
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if f.titles(t) != before || extras() != 1 {
		t.Errorf("with the folder empty, %d extras are left and the titles are:\n%s", extras(), f.titles(t))
	}
	// With the folder back an extra whose file is gone is missing, as in the
	// default folder.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if extras() != 0 {
		t.Error("an extra whose file went is not missing")
	}
}

// The extras of a show are found in a library's folder too, under the folder
// named series that the library's folder is.
func TestLC5AShowsExtrasInALibrarysFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', 'on')`)
	archive := addVolume(t, f, "archive")
	addFolderOn(t, f, "f-shows", "kids", "shows", "archive", "/shows")
	writeTo(t, archive, "shows/A Show/A.Show.S01E01.mkv")
	extra := writeTo(t, archive, "shows/A Show/trailers/One.mkv")
	f.scan(t)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras x JOIN com_nalet_katalog_items i ON i.id = x.item_id
		WHERE x.sourcepath = $1 AND i.type = 'series'`, extra); n != 1 {
		t.Error("the show's extra was not taken in")
	}
}

// The name of a library's folder, and of one above it, makes no file in it an
// extra, with the convention on and off; a folder of extras in it does.
func TestLC5ALibrarysFolderIsNoFolderOfExtras(t *testing.T) {
	for _, on := range []string{"on", "off"} {
		t.Run(on, func(t *testing.T) {
			st := storetest.Open(t)
			f := newShare(t, st)
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', $1)`, on)
			archive := addVolume(t, f, "archive")
			addFolderOn(t, f, "f-i", "interviews", "movies", "archive", "/Trailers/Interviews")
			addFolderOn(t, f, "f-t", "trailers", "movies", "archive", "/old/Trailers")
			first := writeTo(t, archive, "Trailers/Interviews/A Talk (2024).mkv")
			writeTo(t, archive, "Trailers/Interviews/B/B Talk (2024).mkv")
			writeTo(t, archive, "old/Trailers/C Film (2024).mkv")
			writeTo(t, archive, "Trailers/Interviews/B/Trailers/B.mkv")
			if res := f.scan(t); res.itemsInserted != 3 {
				t.Errorf("the scan made %d titles of the libraries' folders, want 3:\n%s", res.itemsInserted, f.titles(t))
			}
			folder := filepath.Dir(first)
			if why := NoTitleFile(first, folder); why != "" {
				t.Errorf("a title is not given it: %s", why)
			}
			if NoTitleFile(first) == "" || NoTitleFile(filepath.Join(folder, "B/Trailers/B.mkv"), folder) == "" {
				t.Error("an extra is taken for a title's file")
			}
		})
	}
}

// A hidden folder in a library's folder is passed over, wherever that lies, as a
// volume's trash is; in the default folder it is read as before, but the folder
// beside an original its files go to is not, whichever the layout.
func TestLC5AHiddenFolderInALibrarysFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	archive := addVolume(t, f, "archive")
	addFolderOn(t, f, "f-a", "films", "movies", "archive", "/")
	addFolder(t, st, "kids", "movies", "/media/kids")
	writeTo(t, archive, "A Film (2024).mkv")
	writeTo(t, archive, ".Trash-1000/files/Deleted Film (2024).mkv")
	f.write(t, "kids/B Film (2024).mkv")
	f.write(t, "kids/.trash/Deleted Film (2024).mkv")
	f.write(t, ".more/C Film (2024).mkv")
	f.write(t, ".trash/D Film (2024).mkv")
	f.write(t, "E Film (2024)/.0b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d8e.trash/moving-01234567/Deleted E Film (2024).mkv")
	f.write(t, "E Film (2024)/.0b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d8e.trash/Deleted E Film (2024)-trailer.mkv")
	if res := f.scan(t); res.itemsInserted != 4 || storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets
		WHERE path LIKE '%/Deleted%'`) != 0 {
		t.Errorf("the scan made %d titles, want 4:\n%s", res.itemsInserted, f.titles(t))
	}
}

// With the v2 layout a file arrives in the arrivals alone: a folder outside
// them is not read, and said so.
func TestLC5TheV2LayoutReadsNoFolderOutsideTheArrivals(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	addFolder(t, f.st, "films", "movies", "/media/films")
	f.write(t, "media/films/A Film (2024).mkv", 3000, 'a')
	f.write(t, ".work/incoming/B Film (2024).mkv", 3000, 'b')
	said := logged(t)
	if res := f.scan(t); res.itemsInserted != 1 || len(linesOf(said, "media:/media/films", "outside the arrivals")) != 1 {
		t.Errorf("the scan made %d titles, and said:\n%s", res.itemsInserted, said)
	}
}

// folderOf is the folder the original of the file at path keeps, "-" when it
// is not known.
func (f *v2) folderOf(t *testing.T, path string) string {
	t.Helper()
	var folder string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(folder_id, '-') FROM com_nalet_katalog_itemsources
		WHERE arrivalpath = $1`, path).Scan(&folder); err != nil {
		t.Fatalf("the source at %s: %v", path, err)
	}
	return folder
}

// A scan keeps with each original the folder it lies in: the default folder,
// or the added one by its id. One that moved is of the folder it lies in now;
// one taken in before the catalog kept folders gets its own once it is met
// again with its source missing. A folder taken out of its library stays the
// folder of what came from it.
func TestLC5AScanKeepsTheFolderOfAnOriginal(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	addFolder(t, f.st, "films", "movies", "/.work/incoming/films")
	var id string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_libraryfolders WHERE NOT isdefault`).
		Scan(&id); err != nil {
		t.Fatal(err)
	}
	own := f.write(t, ".work/incoming/A Film (2024).mkv", 3000, 'a')
	added := f.write(t, ".work/incoming/films/B Film (2024).mkv", 3000, 'b')
	old := f.write(t, ".work/incoming/films/Old (1990).mkv", 3000, 'o')
	storetest.AddItem(t, f.st, "01d01d01-0000-4000-8000-000000000001", "movie", "Old", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a-old', $1, $2, true)`,
		"01d01d01-0000-4000-8000-000000000001", old)
	f.scan(t)
	for path, want := range map[string]string{own: "default", added: id, old: id} {
		if got := f.folderOf(t, path); got != want {
			t.Errorf("%s keeps the folder %q, want %q", path, got, want)
		}
	}
	moved := filepath.Join(filepath.Dir(added), "A Film (2024).mkv")
	if err := os.Rename(own, moved); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.folderOf(t, moved); got != id {
		t.Errorf("the original that moved keeps the folder %q, want %q", got, id)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE id = $1`, id)
	f.scan(t)
	if got := f.folderOf(t, added); got != id {
		t.Errorf("once the folder is out of its library, its original keeps %q, want %q", got, id)
	}
}

// packagedAway leaves the series' original as its record does: in the library,
// its place among the arrivals gone from its row and its file from the arrivals.
func (f *v2) packagedAway(t *testing.T, path string) {
	t.Helper()
	kept := filepath.Join(f.share, "series/a-show/versions/1/original.mkv")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE path = $1`, path, kept)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, librarypath = NULL, recordedat = now()
		WHERE arrivalpath = $1`, path, kept)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// With the v2 layout the packaged episodes of a moved series keep the folder
// they came from: the next episode of the default folder goes to it also where
// its library has a folder of its own, and one of that library's own folder is
// no reason to take a file of the default folder in there.
func TestLC5AMovedSeriesPackagedBesideAnAddedFolder(t *testing.T) {
	for _, c := range []struct {
		name, first string
		unknown     bool
		series      int
	}{
		{"from the default folder", "series/A Show", false, 1},
		{"from the library's folder", "kids/A Show", false, 2},
		// As before the catalog kept the folder: nothing says it is the
		// default folder's, and the library has one of its own.
		{"from a folder not known", "series/A Show", true, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newV2(t)
			f.s.cfg.Share = f.share
			addFolder(t, f.st, "kids", "shows", "/.work/incoming/kids")
			first := f.write(t, ".work/incoming/"+c.first+"/A.Show.S01E01.mkv", 3000, 'a')
			f.scan(t)
			if strings.HasPrefix(c.first, "series") {
				move(t, f.st, seriesID(t, f.st, "A Show", "shows"), "kids")
			}
			f.packagedAway(t, first)
			if c.unknown {
				storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET folder_id = NULL`)
			}
			f.write(t, ".work/incoming/series/A Show/A.Show.S01E02.mkv", 4000, 'b')
			f.scan(t)
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != c.series {
				t.Errorf("%d series, want %d", n, c.series)
			}
		})
	}
}

// A catalog without migration 065 is scanned as before.
func TestLC5AScanWithoutTheFoldersMigration(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemsources DROP COLUMN folder_id`)
	f.write(t, ".work/incoming/series/A Show/A.Show.S01E01.mkv", 3000, 'a')
	f.write(t, ".work/incoming/series/A Show/A.Show.S01E02.mkv", 3000, 'b')
	if res := f.scan(t); res.itemsInserted != 2 || res.failed != 0 {
		t.Errorf("the scan made %d and failed %d, want 2 and 0", res.itemsInserted, res.failed)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p JOIN com_nalet_katalog_itemsources s
		ON s.id = p.sourceid`); n != 2 {
		t.Errorf("%d titles name their source, want 2", n)
	}
}
