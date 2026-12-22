package scanner

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C3 of the specification: what a scan makes of new files once
// titles were moved between libraries and libraries deleted, and what it says
// of files it could not take in.

// logged is what is logged from now to the end of the test.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

// linesOf are the lines of the log that hold every one of words.
func linesOf(b *bytes.Buffer, words ...string) []string {
	var out []string
lines:
	for _, line := range strings.Split(b.String(), "\n") {
		for _, w := range words {
			if !strings.Contains(line, w) {
				continue lines
			}
		}
		out = append(out, line)
	}
	return out
}

// inOrder is the lines of s, sorted by their bytes.
func inOrder(s string) string {
	lines := strings.Split(s, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// seriesID is the id of the one series of the title in the library.
func seriesID(t *testing.T, st *store.Store, title, library string) string {
	t.Helper()
	var id string
	if err := st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_items
		WHERE type = 'series' AND title = $1 AND library_id = $2`, title, library).Scan(&id); err != nil {
		t.Fatalf("the series %s in %s: %v", title, library, err)
	}
	return id
}

func newLibrary(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	l, err := st.CreateLibrary(context.Background(), store.NewLibrary{Name: name, Kind: "shows"}, "an admin")
	if err != nil {
		t.Fatal(err)
	}
	return l.ID
}

func move(t *testing.T, st *store.Store, id, to string) {
	t.Helper()
	if _, err := st.MoveTitles(context.Background(), []string{id}, to); err != nil {
		t.Fatal(err)
	}
}

// The next episode of a series an admin moved goes to that series, also after
// enrichment gave the series another title.
func TestLC3TheNextEpisodeFollowsAMovedSeries(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.write(t, "series/Another/Another.S01E01.mkv")
	f.scan(t)
	id := seriesID(t, st, "A Show", "shows")
	move(t, st, id, newLibrary(t, st, "Grown ups"))
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'The Show', sorttitle = 'the show' WHERE id = $1`, id)
	f.write(t, "series/A Show/A.Show.S01E02.mkv")
	f.write(t, "series/A Show/A.Show.S01E03E04.mkv")
	f.write(t, "series/Third/Third.S01E01.mkv")
	f.scan(t)
	want := strings.Join([]string{
		"series/A Show/A.Show.S01E01.mkv episode grown-ups The Show -",
		"series/A Show/A.Show.S01E02.mkv episode grown-ups The Show -",
		"series/A Show/A.Show.S01E03E04.mkv episode grown-ups The Show -",
		"series/Another/Another.S01E01.mkv episode shows Another -",
		"series/Third/Third.S01E01.mkv episode shows Third -",
		"A Show episode grown-ups The Show -",
		"Another series shows - -",
		"The Show series grown-ups - -",
		"Third series shows - -",
	}, "\n")
	// The order of the names is the database's collation's: compare without it.
	if got := f.titles(t); inOrder(got) != inOrder(want) {
		t.Errorf("the titles:\n%s\nwant:\n%s", got, want)
	}
}

// A series of the first library comes before a moved one of its name, also when
// its year is one next to the folder's.
func TestLC3TheFirstLibrarysSeriesComesFirst(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show (2004)/A.Show.S01E01.mkv")
	f.scan(t)
	move(t, st, seriesID(t, st, "A Show", "shows"), newLibrary(t, st, "Grown ups"))
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, year, createdat)
		VALUES ('mine', 'series', 'A Show', 'a show', 2005, now())`)
	f.write(t, "series/A Show (2004)/A.Show.S01E02.mkv")
	f.scan(t)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode' AND parent_id = 'mine'`); n != 1 {
		t.Errorf("%d episodes went to the first library's series:\n%s", n, f.titles(t))
	}
}

// A series that moves back and forth while files are taken in is found in
// whichever library it is, and never made a second time.
func TestLC3ASeriesThatMovesDuringAScanStaysOne(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.scan(t)
	id, to := seriesID(t, st, "A Show", "shows"), newLibrary(t, st, "Grown ups")
	stop, moves := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				moves <- nil
				return
			default:
			}
			if _, err := st.MoveTitles(context.Background(), []string{id}, []string{to, "shows"}[i%2]); err != nil {
				moves <- err
				return
			}
		}
	}()
	xs := &walkState{root: f.root}
	for i := range 2000 {
		if got, made := f.s.resolveSeriesParent(context.Background(), st.Pool(), xs, "A Show", ""); made || got != id {
			t.Errorf("episode %d: the series is %q, made anew %v; want %s", i, got, made, id)
			break
		}
	}
	close(stop)
	if err := <-moves; err != nil {
		t.Fatal(err)
	}
}

// A show of another year than the moved series of its name is another show; one
// year apart is the same, as enrichment gives a series its first broadcast's. A
// folder that names no year, and a series that has none, are the same show as
// before.
func TestLC3ARemakeIsNotTheMovedSeries(t *testing.T) {
	for _, c := range []struct {
		name, first, next string
		year              string // what the series' year is made ("": it stays)
		want              string // the next episode's library
	}{
		{"another year", "A Show (1978)", "A Show (2004)", "", "shows"},
		{"the same year", "A Show (1978)", "A Show (1978)", "", "kids"},
		{"a year later", "A Show (2004)", "A Show (2004)", "2005", "kids"},
		{"a year earlier", "A Show (2004)", "A Show (2004)", "2003", "kids"},
		{"two years later", "A Show (2004)", "A Show (2004)", "2006", "shows"},
		{"a folder without a year", "A Show (1978)", "A Show", "", "kids"},
		{"a series without a year", "A Show (1978)", "A Show (2004)", "NULL", "kids"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := storetest.Open(t)
			f := newShare(t, st)
			f.write(t, "series/"+c.first+"/A.Show.S01E01.mkv")
			f.scan(t)
			move(t, st, seriesID(t, st, "A Show", "shows"), newLibrary(t, st, "Kids"))
			if c.year != "" {
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = `+c.year+` WHERE type = 'series'`)
			}
			next := f.write(t, "series/"+c.next+"/A.Show.S01E02.mkv")
			f.scan(t)
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items i JOIN com_nalet_katalog_playbackassets a
				ON a.item_id = i.id WHERE a.path = $1 AND i.library_id = $2`, next, c.want); n != 1 {
				t.Errorf("the next episode is not in %s:\n%s", c.want, f.titles(t))
			}
		})
	}
}

// Once the remake is in the first library, the next episodes of both go each to
// the show of the year their folder names, or of one next to it.
func TestLC3AMovedSeriesAndItsRemakeGoOnApart(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show (1978)/A.Show.S01E01.mkv")
	f.scan(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 1979 WHERE type = 'series'`)
	move(t, st, seriesID(t, st, "A Show", "shows"), newLibrary(t, st, "Kids"))
	f.write(t, "series/A Show (2004)/A.Show.S01E01.mkv")
	f.scan(t)
	f.write(t, "series/A Show (1978)/A.Show.S01E02.mkv")
	f.write(t, "series/A Show (2004)/A.Show.S01E02.mkv")
	f.scan(t)
	want := strings.Join([]string{
		"series/A Show (1978)/A.Show.S01E01.mkv episode kids A Show 1979",
		"series/A Show (1978)/A.Show.S01E02.mkv episode kids A Show 1979",
		"series/A Show (2004)/A.Show.S01E01.mkv episode shows A Show 2004",
		"series/A Show (2004)/A.Show.S01E02.mkv episode shows A Show 2004",
		"A Show series kids - -",
		"A Show series shows - -",
	}, "\n")
	if got := f.titles(t); inOrder(got) != inOrder(want) {
		t.Errorf("the titles:\n%s\nwant:\n%s", got, want)
	}
}

// Of two moved series of one name the one made first is taken, in every scan,
// whichever was moved or written last.
func TestLC3OfTwoMovedSeriesTheOldestIsTaken(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.scan(t)
	first := seriesID(t, st, "A Show", "shows")
	move(t, st, first, newLibrary(t, st, "Grown ups"))
	// A second series of the name, made later, with an episode of the
	// default folder, in a library whose id sorts before the other's.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, scantitle, createdat)
		VALUES ('0-later', 'series', 'A Show', 'a show', 'a show', now() + interval '1 minute')`)
	storetest.AddItem(t, st, "0-later-e", "episode", "x", "0-later")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('x', '0-later-e', $1, true)`, filepath.Join(f.root, "series/A Show/x.S03E01.mkv"))
	move(t, st, "0-later", newLibrary(t, st, "All"))
	for i, rel := range []string{"A.Show.S01E02.mkv", "A.Show.S01E03.mkv"} {
		f.write(t, "series/A Show/"+rel)
		f.scan(t)
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode' AND parent_id = $1`, first); n != i+2 {
			t.Errorf("after %s the oldest series has %d episodes, want %d:\n%s", rel, n, i+2, f.titles(t))
		}
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = now() + interval '1 hour' WHERE id = '0-later'`)
	}
}

// Another library's series of the same name whose episodes are of that
// library's own folder is another series, also once it was moved on to a
// library without a folder.
func TestLC3AnAddedFoldersSeriesIsNotTheDefaultFolders(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media/kids")
	f.write(t, "kids/A Show/A.Show.S01E01.mkv")
	f.write(t, "kids/Other/Other.S01E01.mkv")
	f.scan(t)
	move(t, st, seriesID(t, st, "Other", "kids"), newLibrary(t, st, "Grown ups"))
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.write(t, "series/Other/Other.S01E01.mkv")
	f.scan(t)
	want := strings.Join([]string{
		"kids/A Show/A.Show.S01E01.mkv episode kids A Show -",
		"kids/Other/Other.S01E01.mkv episode grown-ups Other -",
		"series/A Show/A.Show.S01E01.mkv episode shows A Show -",
		"series/Other/Other.S01E01.mkv episode shows Other -",
	}, "\n")
	if got := f.titles(t); !strings.HasPrefix(got, want) {
		t.Errorf("the titles:\n%s\nwant first:\n%s", got, want)
	}
}

// A moved series whose library has a folder of its own is found by an episode
// the catalog knows to lie in the default folder.
func TestLC3AMovedSeriesBesideAnAddedFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.scan(t)
	addFolder(t, st, "kids", "shows", "/media/kids")
	move(t, st, seriesID(t, st, "A Show", "shows"), "kids")
	f.write(t, "series/A Show/A.Show.S01E02.mkv")
	f.scan(t)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != 1 {
		t.Errorf("%d series:\n%s", n, f.titles(t))
	}
}

// With the v2 layout a packaged episode's original lies in the library, and
// nothing says where it arrived: the moved series is found all the same.
func TestLC3AMovedSeriesPackagedWithTheV2Layout(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	f.write(t, ".work/incoming/series/A Show/A.Show.S01E01.mkv", 3000, 'a')
	f.scan(t)
	move(t, f.st, seriesID(t, f.st, "A Show", "shows"), newLibrary(t, f.st, "Grown ups"))
	kept := filepath.Join(f.share, "shows/a-show/sources/1/original.mkv")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1`, kept)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $1, librarypath = NULL, recordedat = now()`, kept)
	if err := os.Remove(filepath.Join(f.share, ".work/incoming/series/A Show/A.Show.S01E01.mkv")); err != nil {
		t.Fatal(err)
	}
	f.write(t, ".work/incoming/series/A Show/A.Show.S01E02.mkv", 4000, 'b')
	f.scan(t)
	if s, e := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`),
		storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode' AND library_id = 'grown-ups'`); s != 1 || e != 2 {
		t.Errorf("%d series, %d episodes in its library, want 1 and 2", s, e)
	}
}

// After a first library was deleted with the library its titles went to, a
// scan makes no other first library, and a running show stays one.
func TestLC3AFirstLibraryDeletedSplitsNoShow(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.scan(t)
	to := newLibrary(t, st, "All shows")
	if _, err := st.DeleteLibrary(context.Background(), "shows", &to, "an admin"); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	f.write(t, "series/A Show/A.Show.S01E02.mkv")
	f.write(t, "series/New/New.S01E01.mkv")
	f.scan(t)
	want := strings.Join([]string{
		"series/A Show/A.Show.S01E01.mkv episode all-shows A Show -",
		"series/A Show/A.Show.S01E02.mkv episode all-shows A Show -",
		"series/New/New.S01E01.mkv episode all-shows New -",
		"A Show series all-shows - -",
		"New series all-shows - -",
	}, "\n")
	if got := f.titles(t); got != want {
		t.Errorf("the titles:\n%s\nwant:\n%s", got, want)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE deletedat IS NULL`); n != 1 {
		t.Errorf("%d libraries, want one", n)
	}
}

// A file the catalog refuses is named in the log with why, and the scan says
// how many there were; the others are taken in.
func TestLC3AScanSaysWhatItCouldNotTakeIn(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	said := logged(t)
	storetest.Exec(t, st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'not this one'; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER refuse BEFORE INSERT ON com_nalet_katalog_items FOR EACH ROW
		WHEN (NEW.title LIKE 'Bad%') EXECUTE FUNCTION refuse()`)
	bad := f.write(t, "Bad Film (2024).mkv")
	f.write(t, "Bad Other (2024).mkv")
	f.write(t, "Good Film (2024).mkv")
	scan := func() *model.ScanJob {
		t.Helper()
		ctx := context.Background()
		job, err := st.StartScanJob(ctx, "nfs", Runner())
		if err != nil {
			t.Fatal(err)
		}
		f.s.runScan(ctx, job.ID)
		job, err = st.GetScanJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	job := scan()
	if job.Status != "done" || job.ItemsInserted == nil || *job.ItemsInserted != 1 || job.ErrorMessage == nil ||
		*job.ErrorMessage != "2 files could not be taken in; the log names each" {
		t.Errorf("the scan: %+v, its error %v", job, job.ErrorMessage)
	}
	if got := linesOf(said, bad, "not this one"); len(got) != 1 {
		t.Errorf("%d lines name %s:\n%s", len(got), bad, said)
	}
	storetest.Exec(t, st, `DROP TRIGGER refuse ON com_nalet_katalog_items`)
	if job := scan(); job.ErrorMessage != nil || job.ItemsInserted == nil || *job.ItemsInserted != 2 {
		t.Errorf("the next scan: %+v, its error %v", job, job.ErrorMessage)
	}
}

// The new files of a library deleted while the scan walks are named in the
// log: they are taken in by no other library.
func TestLC3ALibraryDeletedDuringAScan(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media/kids")
	addFolder(t, st, "films", "movies", "/media/films")
	files := []string{f.write(t, "films/A Film (2024).mkv"), f.write(t, "kids/A Show/A.Show.S01E01.mkv")}
	said := logged(t)
	gone := false
	res, err := f.s.walk(context.Background(), func() {
		if !gone {
			gone = true
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id IN ('kids', 'films')`)
		}
	})
	if err != nil || res.itemsInserted != 0 {
		t.Fatalf("the scan made %d: %v", res.itemsInserted, err)
	}
	for _, path := range files {
		if got := linesOf(said, path, "there is no library"); len(got) != 1 {
			t.Errorf("%d lines name %s:\n%s", len(got), path, said)
		}
	}
}

// The folders of the libraries a scan does not read are said in one line of
// the log a scan, however many files it meets.
func TestLC3IgnoredFoldersAreSaidOnceAScan(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media")
	addFolder(t, st, "old", "movies", "/elsewhere")
	addFolder(t, st, "good", "movies", "/media/good")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('x', 'old', 'archive', '/films')`)
	f.write(t, "A Film (2024).mkv")
	f.write(t, "Another Film (2024).mkv")
	f.write(t, "good/Third Film (2024).mkv")
	said := logged(t)
	f.scan(t)
	got := linesOf(said, "media:/media (kids)", "media:/elsewhere (old)", "archive:/films (old)")
	if len(got) != 1 || strings.Contains(got[0], "good") || len(linesOf(said, "archive:/films")) != 1 {
		t.Errorf("the log says of the folders:\n%s", said)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE NOT isdefault AND library_id <> 'good'`)
	said.Reset()
	f.scan(t)
	if said.Len() != 0 {
		t.Errorf("with every folder read the log says:\n%s", said)
	}
}
