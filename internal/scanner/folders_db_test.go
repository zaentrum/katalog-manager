package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C2 of the specification: a library's kind says what a file is.

// newShare is a catalog whose media volume is a folder, its default folder
// media in it.
func newShare(t *testing.T, st *store.Store) *legacy {
	t.Helper()
	share := t.TempDir()
	root := filepath.Join(share, "media")
	return &legacy{st: st, root: root,
		s: New(st, config.Config{NFSRoot: root, Share: share}, processing.New(st.Pool()), nil)}
}

// addFolder gives the library id, of the kind, made when there is none, the
// folder path on the media volume.
func addFolder(t *testing.T, st *store.Store, id, kind, path string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ($1::varchar, $1::varchar, $2)
		ON CONFLICT (id) DO NOTHING`, id, kind)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES (gen_random_uuid()::varchar, $1, 'media', $2)`, id, path)
}

// titles lists the catalog's titles but its seasons, a line each:
// "file|- type library series|- year|-", by the file's place under root, then
// by the title.
func (f *legacy) titles(t *testing.T) string {
	t.Helper()
	rows, err := f.st.Pool().Query(context.Background(), `SELECT concat_ws(' ',
			COALESCE(replace(a.path, $1, ''), i.title), i.type, COALESCE(i.library_id, '-'),
			COALESCE(s.title, '-'), COALESCE(s.year::text, '-'))
		FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_playbackassets a ON a.item_id = i.id AND a.isprimary
		LEFT JOIN com_nalet_katalog_items s ON s.id = i.parent_id
		WHERE i.type <> 'season'
		ORDER BY a.path NULLS LAST, i.title, i.library_id`, f.root+"/")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// passedOver lists the scan's notes, "kind file reason", by file.
func (f *legacy) passedOver(res scanResult) string {
	var out []string
	for _, n := range res.report {
		out = append(out, n.Kind+" "+strings.TrimPrefix(n.Path, f.root+"/")+" "+n.Reason)
	}
	return strings.Join(out, "\n")
}

const noNumber = "The file's name numbers no episode. Name it like “Pioneer One S01E02”."

// In the default folder a file's name and path say what it is, as before. In
// an added folder the library's kind says it: in a shows library's every video
// is an episode of the show its path names, and one whose name numbers no
// episode is passed over; in a movies library's every video is a movie,
// whatever its name. A series is found by its name within its library.
func TestLC2ALibrarysKindSaysWhatAFileIs(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media/kids")
	addFolder(t, st, "films", "movies", "/media/films")
	for _, rel := range []string{
		"A Film (2024).mkv",
		"series/Old Show/Old.Show.S01E01.mkv",
		"films/A.Thing.S01E02.mkv",
		"films/series/Another/Part.mkv",
		"kids/Loose.Show.S02E03.mkv",
		"kids/My Show (2005)/My.Show.S01E01.mkv",
		"kids/My Show (2005)/Season 1/My.Show.S01E02.mkv",
		"kids/My Show (2005)/Special.mkv",
		"kids/Old Show/Old.Show.S01E02.mkv",
		"kids/series/Named/x.S01E01.mkv",
		"kids/A Song.mp3",
	} {
		f.write(t, rel)
	}
	res := f.scan(t)
	want := strings.Join([]string{
		"A Film (2024).mkv movie movies - -",
		"films/A.Thing.S01E02.mkv movie films - -",
		"films/series/Another/Part.mkv movie films - -",
		"kids/A Song.mp3 track - - -",
		"kids/Loose.Show.S02E03.mkv episode kids Loose Show -",
		"kids/My Show (2005)/My.Show.S01E01.mkv episode kids My Show 2005",
		"kids/My Show (2005)/Season 1/My.Show.S01E02.mkv episode kids My Show 2005",
		"kids/Old Show/Old.Show.S01E02.mkv episode kids Old Show -",
		"kids/series/Named/x.S01E01.mkv episode kids Named -",
		"series/Old Show/Old.Show.S01E01.mkv episode shows Old Show -",
		"Loose Show series kids - -",
		"My Show series kids - -",
		"Named series kids - -",
		"Old Show series kids - -",
		"Old Show series shows - -",
	}, "\n")
	if got := f.titles(t); got != want {
		t.Errorf("the titles:\n%s\nwant:\n%s", got, want)
	}
	skipped := model.ScanNoteNoEpisodeNumber + " kids/My Show (2005)/Special.mkv " + noNumber
	if got := f.passedOver(res); got != skipped {
		t.Errorf("passed over:\n%s\nwant:\n%s", got, skipped)
	}
	again := f.scan(t)
	if again.itemsInserted != 0 || f.titles(t) != want || f.passedOver(again) != skipped {
		t.Errorf("a scan again: %d made, passed over %q, the titles:\n%s", again.itemsInserted, f.passedOver(again), f.titles(t))
	}
}

// A show is named by the folder under the library's folder, also when the
// library's folder itself lies under a folder named series.
func TestLC2AShowIsNamedUnderItsLibrarysFolder(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media/series/kids")
	f.write(t, "series/kids/Great Show/x.S01E01.mkv")
	f.write(t, "series/kids/Flat.Show.S01E01.mkv")
	f.write(t, "series/kids/tv/In Tv/x.S01E01.mkv")
	f.scan(t)
	got := f.titles(t)
	for _, want := range []string{
		"series/kids/Flat.Show.S01E01.mkv episode kids Flat Show -",
		"series/kids/Great Show/x.S01E01.mkv episode kids Great Show -",
		"series/kids/tv/In Tv/x.S01E01.mkv episode kids In Tv -",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
}

// A folder that is or holds the folder the scan walks says nothing of its
// files: in the default folder they are what their names say, as before.
func TestLC2AFolderAroundTheDefaultFolderSaysNothing(t *testing.T) {
	for _, path := range []string{"/media", "/"} {
		st := storetest.Open(t)
		f := newShare(t, st)
		addFolder(t, st, "kids", "shows", path)
		f.write(t, "A Film (2024).mkv")
		res := f.scan(t)
		if got, want := f.titles(t), "A Film (2024).mkv movie movies - -"; got != want || len(res.report) != 0 {
			t.Errorf("a folder %s: %q, passed over %q", path, got, f.passedOver(res))
		}
	}
}

// A file in an added folder makes no first library: the catalog makes one for
// a file of its default folder alone.
func TestLC2AnAddedFolderMakesNoFirstLibrary(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	addFolder(t, st, "kids", "shows", "/media/kids")
	addFolder(t, st, "films", "movies", "/media/films")
	f.write(t, "kids/A Show/A.Show.S01E01.mkv")
	f.write(t, "films/A Film (2024).mkv")
	f.scan(t)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries`); n != 2 {
		t.Errorf("%d libraries, want the two with folders", n)
	}
}

// A scan never moves a title: a file the catalog knows stays what it is when
// its folder becomes another library's, and a series an admin moved gets no
// empty twin from the files the catalog knows.
func TestLC2AKnownFileStaysWhatItIs(t *testing.T) {
	st := storetest.Open(t)
	f := newShare(t, st)
	f.write(t, "kids/A Film (2024).mkv")
	f.write(t, "series/A Show/A.Show.S01E01.mkv")
	f.scan(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('others', 'Others', 'shows')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'others' WHERE type IN ('series', 'episode')`)
	addFolder(t, st, "kids", "shows", "/media/kids")
	before := f.titles(t)
	res := f.scan(t)
	if got := f.titles(t); got != before || res.itemsInserted != 0 || len(res.report) != 0 {
		t.Errorf("the scan made %d, passed over %q, the titles:\n%s\nwere:\n%s", res.itemsInserted, f.passedOver(res), got, before)
	}
}

// An installation that updates sees no title change its kind, its series or
// its match by itself, and nothing is taken in or processed anew: the scan
// after the update meets what the scan before it met.
func TestLC2AnUpdateChangesNoTitle(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	f := newShare(t, st)
	for _, rel := range []string{"A Film (2024).mkv", "kids/A.Thing.S01E02.mkv", "series/A Show/A.Show.S01E01.mkv",
		"series/A Show/Special.mkv", "tv/Another.S01E01E02.mkv"} {
		f.write(t, rel)
	}
	f.scan(t)
	state := func() string {
		t.Helper()
		var out []string
		for _, q := range []string{
			`SELECT count(*) || ' items ' || md5(string_agg(concat_ws(' ', id, type, title, parent_id, seasonnumber,
				episodenumber, year, coveredby), ';' ORDER BY id)) FROM com_nalet_katalog_items`,
			`SELECT count(*) || ' ids' FROM com_nalet_katalog_itemexternalids`,
			`SELECT count(*) || ' steps ' || COALESCE(md5(string_agg(to_jsonb(p)::text, ';' ORDER BY p.id)), '')
				FROM com_nalet_katalog_itemprocessingsteps p`,
		} {
			var s string
			if err := st.Pool().QueryRow(context.Background(), q).Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
	}
	before := state()
	if err := st.EnsureLibraries(context.Background()); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		res := f.scan(t)
		if got := state(); got != before || res.itemsInserted != 0 || len(res.report) != 0 {
			t.Errorf("scan %d after the update made %s, passed over %q:\n%s\nwas:\n%s", run,
				strconv.Itoa(int(res.itemsInserted)), f.passedOver(res), got, before)
		}
	}
}

// With the v2 layout an original that moved into a shows library's folder is
// followed, also when its name numbers no episode: it is a title's already.
func TestLC2AMovedOriginalIsFollowed(t *testing.T) {
	f := newV2(t)
	f.s.cfg.Share = f.share
	old := f.write(t, ".work/incoming/A Film (2024).mkv", 3000, 'a')
	f.scan(t)
	addFolder(t, f.st, "kids", "shows", "/.work/incoming/kids")
	moved := filepath.Join(filepath.Dir(old), "kids", "A Film (2024).mkv")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	res := f.scan(t)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, moved); n != 1 ||
		len(res.report) != 0 || res.itemsInserted != 0 {
		t.Errorf("the moved original: %d assets at its new place, %d titles made, %d notes", n, res.itemsInserted, len(res.report))
	}
}
