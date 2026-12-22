package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: the scan of one library, which a folder it
// was given starts.

func (f *legacy) scanOf(t *testing.T, library string) scanResult {
	t.Helper()
	res, err := f.s.walkOf(context.Background(), func() {}, library)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// titlesOf is how many movies and episodes are in the library.
func (f *legacy) titlesOf(t *testing.T, library string) int {
	t.Helper()
	return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = $1 AND type IN ('movie', 'episode')`, library)
}

// A scan of a library takes in the files of its folders, wherever they lie, and
// no other's; of a first library those of its kind in the default folder, but
// not in another library's folder there.
func TestLC5AScanOfOneLibraryTakesItsFilesAlone(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	archive := addVolume(t, f, "archive")
	addFolder(t, st, "kids", "shows", "/media/kids")
	addFolderOn(t, f, "f-kids", "kids", "shows", "archive", "/kids")
	addFolderOn(t, f, "f-films", "films", "movies", "archive", "/films")
	addFolder(t, st, "films", "movies", "/media/films")
	f.write(t, "A Film (2024).mkv")
	f.write(t, "A Song.mp3")
	f.write(t, "B Show/B.Show.S01E01.mkv")
	f.write(t, "kids/C Show/C.Show.S01E01.mkv")
	f.write(t, "films/D Film (2024).mkv")
	writeTo(t, archive, "kids/C Show/C.Show.S01E02.mkv")
	writeTo(t, archive, "films/E Film (2024).mkv")
	for _, kind := range []string{"movies", "shows"} {
		if _, err := st.FirstLibrary(context.Background(), kind); err != nil {
			t.Fatal(err)
		}
	}
	var all int32
	for _, c := range []struct {
		library string
		made    int32
	}{{"kids", 2}, {"films", 2}, {"movies", 1}, {"shows", 1}, {"none", 0}} {
		res := f.scanOf(t, c.library)
		if all += res.itemsInserted; res.itemsInserted != c.made || res.filesSeen != c.made || f.titlesOf(t, c.library) != int(c.made) {
			t.Errorf("the scan of %s met %d files and made %d titles, want %d:\n%s", c.library, res.filesSeen, res.itemsInserted, c.made, f.titles(t))
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series' AND library_id = 'kids'`); n != 1 {
		t.Errorf("the show in both folders of the library is %d series", n)
	}
	// A scan of every folder finds nothing more but the song.
	if res := f.scan(t); res.itemsInserted != 1 || res.filesSeen != 7 {
		t.Errorf("the scan of every folder met %d and made %d, want 7 and 1:\n%s", res.filesSeen, res.itemsInserted, f.titles(t))
	}
}

// Its job is one like any other: running from the start, done at the end.
func TestLC5TheScanOfALibraryIsAJob(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/kids")
	writeTo(t, filepath.Dir(f.root), "kids/A Show/A.Show.S01E01.mkv")
	f.s.oneLibrary <- struct{}{} // another walks
	var ids []string
	for range 2 {
		id, err := f.s.TriggerLibrary(context.Background(), "kids")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE id = ANY($1) AND status = 'running'`, ids); n != 2 || f.titlesOf(t, "kids") != 0 {
		t.Errorf("%d jobs run while another walks, and %d titles are made", n, f.titlesOf(t, "kids"))
	}
	<-f.s.oneLibrary
	// Both are through once the place can be had again after the second.
	done := func() bool {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE id = ANY($1) AND status = 'done'`, ids) == 2
	}
	for i := 0; i < 100000 && !done(); i++ {
		f.s.oneLibrary <- struct{}{}
		<-f.s.oneLibrary
	}
	if !done() || f.titlesOf(t, "kids") != 1 {
		t.Errorf("the scans are done %v, %d titles", done(), f.titlesOf(t, "kids"))
	}
}

// A library's scan that waits for one that hangs fails with a reason once that
// one has met no file for as long as it may; while it meets some, it waits.
func TestLC5AScanBehindOneThatHangsFails(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "movies", "/kids")
	f.s.silent = 300 * time.Millisecond
	f.s.oneLibrary <- struct{}{} // the one that hangs
	id, err := f.s.TriggerLibrary(context.Background(), "kids")
	if err != nil {
		t.Fatal(err)
	}
	is := func(status string) bool {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE id = $1 AND status = $2`, id, status) == 1
	}
	for start := time.Now(); time.Since(start) < time.Second; f.s.walked.Store(time.Now().UnixNano()) {
		if !is("running") {
			t.Fatal("it waits no more for one that walks")
		}
	}
	for start := time.Now(); !is("failed"); {
		if time.Since(start) > 30*time.Second {
			t.Fatal("it waits for ever")
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE id = $1 AND errormessage LIKE 'another library''s scan has met no file for%'`, id); n != 1 {
		t.Error("the job does not say why")
	}
	<-f.s.oneLibrary
}

// scansAtOnce scans the folders of each of the libraries ("": every folder) at
// the same time, while each row put into the table takes 20 ms.
func (f *legacy) scansAtOnce(t *testing.T, table string, libraries ...string) {
	t.Helper()
	storetest.Exec(t, f.st, `CREATE FUNCTION slowly() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.02); RETURN NEW; END $$`)
	storetest.Exec(t, f.st, `CREATE TRIGGER slowly BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION slowly()`)
	var all sync.WaitGroup
	for _, l := range libraries {
		all.Add(1)
		go func() {
			defer all.Done()
			if _, err := f.s.walkOf(context.Background(), func() {}, l); err != nil {
				t.Error(err)
			}
		}()
	}
	all.Wait()
}

// Scans at once make one row of a subtitle file.
func TestLC5ScansAtOnceTakeASubtitleOnce(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "films", "movies", "/films")
	for i := range 8 {
		writeTo(t, filepath.Dir(f.root), fmt.Sprintf("films/F%d/F%d (2024).mkv", i, i))
	}
	f.scan(t)
	for i := range 8 {
		writeTo(t, filepath.Dir(f.root), fmt.Sprintf("films/F%d/F%d (2024).en.srt", i, i))
	}
	f.scansAtOnce(t, "com_nalet_katalog_subtitleassets", "", "films", "films")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets`); n != 8 {
		t.Errorf("8 subtitle files are %d rows", n)
	}
}

// Scans at once make an episode a file covers once, linked to its file.
func TestLC5ScansAtOnceMakeACoveredEpisodeOnce(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/kids")
	for i := range 8 {
		writeTo(t, filepath.Dir(f.root), fmt.Sprintf("kids/Show %d/Show S01E01-E02.mkv", i))
	}
	// The files are known, the episodes they cover besides the first are not.
	storetest.Exec(t, st, `CREATE FUNCTION first_alone() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.type = 'episode' AND NEW.episodenumber = 2 THEN RAISE EXCEPTION 'not now'; END IF; RETURN NEW; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER first_alone BEFORE INSERT ON com_nalet_katalog_items FOR EACH ROW EXECUTE FUNCTION first_alone()`)
	f.scan(t)
	storetest.Exec(t, st, `DROP TRIGGER first_alone ON com_nalet_katalog_items`)
	f.scansAtOnce(t, "com_nalet_katalog_items", "", "kids", "kids")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode' AND episodenumber = 2`); n != 8 {
		t.Errorf("8 covered episodes are %d", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE episodenumber = 2 AND coveredby IS NOT NULL`); n != 8 {
		t.Errorf("%d of 8 are linked to their file", n)
	}
}

// A file is met by one path: in a folder that lies inside the default folder by
// a link, in one that two libraries have by two paths, and in one that is the
// default folder.
func TestLC5AFileReachedByTwoPathsIsOneTitle(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	share, err := filepath.EvalSymlinks(filepath.Dir(f.root))
	if err != nil {
		t.Fatal(err)
	}
	archive := addVolume(t, f, "archive")
	writeTo(t, share, "disk1/media/kids/A Film (2024).mkv")
	writeTo(t, share, "disk1/media/B Film (2024).mkv")
	writeTo(t, archive, "deep/films/C Film (2024).mkv")
	for to, at := range map[string]string{share + "/disk1": share + "/data", archive + "/deep": archive + "/by"} {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	f.s.cfg.Share, f.s.cfg.NFSRoot = share, share+"/data/media"
	addFolder(t, st, "kids", "movies", "/disk1/media/kids")
	addFolderOn(t, f, "f-whole", "whole", "movies", "media", "/disk1/media")
	addFolderOn(t, f, "f-one", "one", "movies", "archive", "/deep/films")
	addFolderOn(t, f, "f-two", "two", "movies", "archive", "/by/films")
	said := logged(t)
	if res := f.scan(t); res.itemsInserted != 3 || f.titlesOf(t, "kids") != 1 || f.titlesOf(t, "movies") != 1 || f.titlesOf(t, "one") != 1 {
		t.Errorf("three files are %d titles:\n%s", res.itemsInserted, f.titles(t))
	}
	for _, why := range []string{"it is or holds the default folder", "it is, holds or lies inside archive:/deep/films, by another path"} {
		if len(linesOf(said, why)) == 0 {
			t.Errorf("the log does not say %q:\n%s", why, said)
		}
	}
}

// The disk of the media volume is mounted a second time, as the volume again:
// no link joins the two paths. A folder inside the default folder, given by that
// volume, has its file as its library's title, and once.
func TestLC5AFolderInsideTheDefaultFolderByAnotherVolume(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	share, err := filepath.EvalSymlinks(filepath.Dir(f.root))
	if err != nil {
		t.Fatal(err)
	}
	again := storetest.MountedTwice(t, share)
	if again == "" {
		t.Skip("no disk is mounted twice here: " + storetest.EnvMountedAgain + " says where one is, as in CI")
	}
	f.s.cfg.Share, f.s.cfg.NFSRoot = share, share+"/media"
	f.s.cfg.LibraryVolumes = map[string]string{"again": again}
	writeTo(t, share, "media/kids/A Film (2024).mkv")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	if _, _, err := st.AddLibraryFolder(context.Background(), "kids",
		store.NewFolder{Place: library.NewFolderRules(f.s.cfg).Place("again", "/media/kids")}, "a"); err != nil {
		t.Fatal(err)
	}
	if res := f.scan(t); res.itemsInserted != 1 || f.titlesOf(t, "kids") != 1 {
		t.Errorf("one file is %d titles, %d of Kids, whose folder it is in:\n%s", res.itemsInserted, f.titlesOf(t, "kids"), f.titles(t))
	}
}

// With the v2 layout an episode whose original left its folder counts by the
// folder kept with it, also when that was taken out of its library since: the
// next episode in the default folder is not put into that library.
func TestLC5TheFolderKeptOfAFolderTakenOut(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	addFolder(t, f.st, "kids", "shows", "/.work/incoming/kids")
	first := f.write(t, ".work/incoming/kids/A Show/A.Show.S01E01.mkv", 3000, 'a')
	f.scan(t)
	f.packagedAway(t, first)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE library_id = 'kids'`)
	f.write(t, ".work/incoming/series/A Show/A.Show.S01E02.mkv", 4000, 'b')
	f.scan(t)
	for library, want := range map[string]int{"kids": 1, "shows": 1} {
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode' AND library_id = $1`, library); n != want {
			t.Errorf("%s has %d episodes, want %d", library, n, want)
		}
	}
}

// A file met by a scan in a folder that a library was given, or that was taken
// out of one, since the scan began is not made a title of the library it was.
func TestLC5AFolderThatChangesDuringAScan(t *testing.T) {
	for what, c := range map[string]struct{ before, change, wrong string }{
		"added": {"", `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('new', 'kids', 'media', '/media/kids')`, "movies"},
		"taken out": {`INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('old', 'kids', 'media', '/media/kids')`,
			`DELETE FROM com_nalet_katalog_libraryfolders WHERE id = 'old'`, "kids"},
	} {
		t.Run(what, func(t *testing.T) {
			st := storetest.Open(t)
			f := newShare(t, st)
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
			if c.before != "" {
				storetest.Exec(t, st, c.before)
			}
			path := f.write(t, "kids/A Film (2024).mkv")
			f.write(t, "B Film (2024).mkv")
			said, changed := logged(t), false
			res, err := f.s.walk(context.Background(), func() {
				if !changed {
					changed = true
					storetest.Exec(t, st, c.change)
				}
			})
			if err != nil || res.itemsInserted != 1 || f.titlesOf(t, "movies") != 1 || f.titlesOf(t, "kids") != 0 {
				t.Errorf("the scan made %d titles, %v:\n%s", res.itemsInserted, err, f.titles(t))
			}
			if got := linesOf(said, path, "left to the next scan"); len(got) != 1 {
				t.Errorf("%d lines say so:\n%s", len(got), said)
			}
			f.scan(t)
			if f.titlesOf(t, c.wrong) == 2 || f.titlesOf(t, "movies")+f.titlesOf(t, "kids") != 2 {
				t.Errorf("after the next scan:\n%s", f.titles(t))
			}
		})
	}
}

// Scans at once make a show one series, in a library's folder and in the
// default folder.
func TestLC5ScansAtOnceMakeOneSeries(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/kids")
	for _, e := range []string{"1", "2", "3", "4", "5", "6"} {
		writeTo(t, filepath.Dir(f.root), "kids/Show "+e+"/Show.S01E01.mkv")
		f.write(t, "Show "+e+"/Show "+e+" S01E01.mkv")
	}
	var all sync.WaitGroup
	for range 6 {
		all.Add(1)
		go func() {
			defer all.Done()
			if _, err := f.s.walk(context.Background(), func() {}); err != nil {
				t.Error(err)
			}
		}()
	}
	all.Wait()
	for _, library := range []string{"kids", "shows"} {
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series' AND library_id = $1`, library); n != 6 {
			t.Errorf("%s has %d series, want 6:\n%s", library, n, f.titles(t))
		}
	}
}

// A scan says of each folder it walks whether it could be reached, and why
// not, and of no other's.
func TestLC5AScanSaysWhichFolderItReached(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	archive := addVolume(t, f, "archive")
	for id, path := range map[string]string{"full": "/full", "empty": "/empty", "new": "/new", "gone": "/gone"} {
		addFolderOn(t, f, id, "films", "movies", "archive", path)
	}
	addFolderOn(t, f, "tape", "films", "movies", "tapes", "/films")
	addFolderOn(t, f, "other", "others", "movies", "archive", "/other")
	writeTo(t, archive, "full/A Film (2024).mkv")
	left := writeTo(t, archive, "empty/B Film (2024).mkv")
	for _, d := range []string{"new", "other"} {
		if err := os.Mkdir(filepath.Join(archive, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.scan(t)
	if err := os.Remove(left); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraryfolders SET reachable = NULL`)
	f.scanOf(t, "films")
	state := func() string {
		rows, err := st.Pool().Query(context.Background(), `SELECT concat_ws(' ', CASE WHEN isdefault THEN 'default' ELSE id END, COALESCE(reachable::text, '-'), unreachablereason)
			FROM com_nalet_katalog_libraryfolders ORDER BY 1`)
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
		return strings.Join(out, "\n")
	}
	want := `empty false The folder is empty, but the catalog knows files in it.
full true
gone false The folder can't be reached.
new true
other -
tape false The volume “tapes” is not mounted.`
	if got := state(); got != want {
		t.Errorf("after a scan of the library:\n%s\nwant\n%s", got, want)
	}
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "C Film (2024).mkv")
	f.scan(t)
	if got, want := state(), "default true\n"+strings.Replace(want, "other -", "other true", 1); got != want {
		t.Errorf("after a scan of every folder:\n%s\nwant\n%s", got, want)
	}
}
