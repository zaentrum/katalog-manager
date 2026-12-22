package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: a file handed over lies in any library's
// folder.

// libraryFolder adds the folder path of the volume, of the id id, to a new
// library of the kind.
func libraryFolder(t *testing.T, st *store.Store, id, name, kind, volume, path string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES (lower($1::varchar), $1::varchar, $2)
		ON CONFLICT (id) DO NOTHING`, name, kind)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ($1, lower($2), $3, $4)`, id, name, volume, path)
}

// newVolumes is newIngester with the media volume at the folder that holds the
// media root, and the further volume archive; it answers that one's folder.
func newVolumes(t *testing.T) (*ingester, string) {
	t.Helper()
	st, dir, archive := storetest.Open(t), t.TempDir(), t.TempDir()
	cfg := testConfig(dir)
	cfg.Share, cfg.LibraryVolumes = dir, map[string]string{"archive": archive}
	k := &kafkaRecorder{}
	h, iss := extrasServer(t, st, cfg, k)
	return &ingester{st: st, cfg: cfg, h: h, tok: iss.Addon(t), svc: iss.Service(t, "zaentrum-manager"), k: k}, archive
}

func writeAt(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A file in a folder of a library is handed over as one under the media root
// is, and its title is that library's: a movie, and an episode with the series
// made for it, on the media volume and on a further one. A series of the same
// identity in another library is not its series; one of its own library is.
func TestLC5AFileIsHandedOverInALibrarysFolder(t *testing.T) {
	f, archive := newVolumes(t)
	libraryFolder(t, f.st, "f-films", "Films", "movies", "archive", "/films")
	libraryFolder(t, f.st, "f-kids", "Kids", "shows", "media", "/media/kids")
	film := map[string]any{"path": writeAt(t, archive+"/films/A/A.mkv"), "type": "movie", "title": "A Film"}
	if code, answer := f.ingest(t, film); code != http.StatusOK || answer["created"] != true {
		t.Fatalf("a movie in a library's folder: %d %v", code, answer)
	}
	// The same file, its path written another way.
	film["path"] = archive + "/films/B/../A//A.mkv"
	if code, answer := f.ingest(t, film); code != http.StatusOK || answer["created"] != false {
		t.Errorf("the movie again: %d %v", code, answer)
	}
	ids := map[string]any{"tvdb": "1001"}
	var series []any
	for i, path := range []string{f.file(t, "Show.S01E01.mkv"), f.file(t, "kids/Show.S01E01.mkv"), f.file(t, "kids/Show.S01E02.mkv")} {
		code, answer := f.ingest(t, episodeBody(path, "Show", ids, 1, max(i, 1)))
		if code != http.StatusOK || answer["created"] != true {
			t.Fatalf("the episode %s: %d %v", path, code, answer)
		}
		series = append(series, answer["seriesId"])
	}
	if series[0] == series[1] || series[1] != series[2] {
		t.Errorf("the series of the default folder's episode and of the library's two: %v", series)
	}
	for typ, want := range map[string]string{"movie": "films 1", "series": "kids 1, shows 1", "episode": "kids 2, shows 1"} {
		var got string
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT string_agg(l || ' ' || n, ', ' ORDER BY l) FROM (
			SELECT library_id AS l, count(*) AS n FROM com_nalet_katalog_items WHERE type = $1 GROUP BY 1) x`, typ).Scan(&got); err != nil ||
			got != want {
			t.Errorf("the items of the type %s are in %q, want %q (%v)", typ, got, want, err)
		}
	}
	// An episode handed over by its series is that series', wherever it lies.
	parent := map[string]any{"path": f.file(t, "kids/Show.S01E03.mkv"), "type": "episode", "title": "Show", "parentId": series[0],
		"seasonNumber": 1, "episodeNumber": 3}
	if code, answer := f.ingest(t, parent); code != http.StatusOK || storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items
		WHERE id = $1 AND library_id = 'shows' AND parent_id = $2`, answer["itemId"], series[0]) != 1 {
		t.Errorf("an episode by its series: %d %v", code, answer)
	}
}

// What a scan would not take from the folder is refused, naming the library,
// and so is a path in no folder: of no library, on a volume that is not
// mounted, or that leads out of the folder. Nothing is made.
func TestLC5AnIngestIsHeldToTheLibrariesFolders(t *testing.T) {
	f, archive := newVolumes(t)
	libraryFolder(t, f.st, "f-films", "Films", "movies", "archive", "/films")
	libraryFolder(t, f.st, "f-kids", "Kids", "shows", "media", "/media/kids")
	libraryFolder(t, f.st, "f-tapes", "Tapes", "movies", "tapes", "/")
	for _, c := range []struct {
		body map[string]any
		says string
	}{
		{map[string]any{"path": f.file(t, "kids/A.mkv"), "type": "movie", "title": "A"},
			`media:/media/kids is a folder of the library "Kids", which holds shows: a file in it is an episode, and not a movie`},
		{episodeBody(writeAt(t, archive+"/films/S01E01.mkv"), "Show", map[string]any{"tvdb": "1"}, 1, 1),
			`archive:/films is a folder of the library "Films", which holds movies: a file in it is a movie, and not an episode`},
		{map[string]any{"path": writeAt(t, archive+"/other/A.mkv"), "type": "movie", "title": "A"},
			"path must be under the media or packages root, or in a folder of a library"},
		{map[string]any{"path": archive + "/films/../other/A.mkv", "type": "movie", "title": "A"}, "path must be under"},
		{map[string]any{"path": f.cfg.NFSRoot + "/../elsewhere/A.mkv", "type": "movie", "title": "A"}, "path must be under"},
		{map[string]any{"path": "/tapes/A.mkv", "type": "movie", "title": "A"}, "path must be under"},
	} {
		if code, answer := f.ingest(t, c.body); code != http.StatusBadRequest || !strings.HasPrefix(answer["error"].(string), c.says) {
			t.Errorf("%v: %d %v, want 400 saying %q", c.body["path"], code, answer, c.says)
		}
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 0 {
		t.Errorf("%d items were made", n)
	}
	song := map[string]any{"path": f.file(t, "kids/A Song.mp3"), "type": "track", "title": "A Song"}
	if code, answer := f.ingest(t, song); code != http.StatusOK || answer["created"] != true {
		t.Errorf("an audio file is a track everywhere: %d %v", code, answer)
	}
}

// With the v2 layout an ingest is held to the arrivals, and its original keeps
// the folder it was handed over in, also once its record is written, which takes
// the place it had from its row.
func TestLC5AnIngestKeepsTheFolderWithTheV2Layout(t *testing.T) {
	f := newIngester(t, true)
	libraryFolder(t, f.st, "f-kids", "Kids", "movies", "media", "/.work/incoming/kids")
	f.cfg.Share = filepath.Dir(f.cfg.NFSRoot)
	h, iss := extrasServer(t, f.st, f.cfg, f.k)
	f.h, f.tok = h, iss.Addon(t)
	for rel, want := range map[string]string{"A.mkv": "default", "kids/B.mkv": "f-kids"} {
		path := f.file(t, rel)
		if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": rel}); code != http.StatusOK {
			t.Fatalf("%s: %d %v", rel, code, answer)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1 AND folder_id = $2`,
			path, want); n != 1 {
			t.Errorf("the original %s does not keep the folder %s", rel, want)
		}
	}
	// One that moved into the library's folder is handed over again.
	from, to := filepath.Join(f.cfg.ArrivalsRoot, "A.mkv"), filepath.Join(f.cfg.ArrivalsRoot, "kids", "A.mkv")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if code, answer := f.ingest(t, map[string]any{"path": to, "type": "movie", "title": "A"}); code != http.StatusOK || answer["created"] != false {
		t.Fatalf("the moved original: %d %v", code, answer)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1 AND folder_id = 'f-kids'`,
		to); n != 1 {
		t.Error("the moved original does not keep the folder it lies in now")
	}
}

// The record of a version takes from its original's row where it arrived; the
// folder is kept, of an original that had none too.
func TestLC5ARecordKeepsTheFolderOfItsOriginal(t *testing.T) {
	for name, c := range map[string]struct{ has, want string }{
		"not known": {"NULL", "default"}, "a folder": {"'f-taken-out'", "f-taken-out"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newV2Film(t)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET folder_id = `+c.has)
			if code, answer := f.complete(t, f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))); code != http.StatusOK {
				t.Fatalf("packaging-complete: %d %v", code, answer)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = $1 AND librarypath IS NULL
				AND folder_id = $2`, filmSource, c.want); n != 1 {
				t.Errorf("the original does not keep the folder %s", c.want)
			}
		})
	}
}
