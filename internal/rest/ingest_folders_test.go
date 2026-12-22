package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// A file handed over by a path through a link is of the library whose folder
// holds it, not of the one its path reads as: a link in the default folder into a
// library's folder, one back, and one from a library's into another's. The
// volume may be reached by a link itself.
func TestLC5AFileHandedOverThroughALink(t *testing.T) {
	f, archive := newVolumes(t)
	away := t.TempDir()
	if err := os.Symlink(archive, away+"/archive"); err != nil {
		t.Fatal(err)
	}
	f.cfg.LibraryVolumes["archive"] = away + "/archive"
	libraryFolder(t, f.st, "f-adults", "Adults", "movies", "archive", "/adults")
	libraryFolder(t, f.st, "f-kids", "Kids", "movies", "media", "/media/kids")
	f.file(t, "films/B.mkv")
	f.file(t, "kids/C.mkv")
	for from, to := range map[string]string{f.cfg.NFSRoot + "/grown": archive + "/adults", archive + "/adults/films": f.cfg.NFSRoot + "/films",
		archive + "/adults/kids": f.cfg.NFSRoot + "/kids", archive + "/adults/far": away} {
		writeAt(t, to+"/x")
		if err := os.MkdirAll(filepath.Dir(from), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	writeAt(t, archive+"/adults/A.mkv")
	writeAt(t, away+"/D.mkv")
	for path, want := range map[string]string{
		f.cfg.NFSRoot + "/grown/A.mkv":             "adults",
		away + "/archive/adults/films/B.mkv":       "movies",
		away + "/archive/adults/kids/C.mkv":        "kids",
		away + "/archive/adults/far/D.mkv":         "adults", // it leads into no library's folder
		f.cfg.NFSRoot + "/grown/not-yet-there.mkv": "adults",
	} {
		code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "A"})
		if code != http.StatusOK {
			t.Fatalf("%s: %d %v", path, code, answer)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND library_id = $2`,
			answer["itemId"], want); n != 1 {
			t.Errorf("%s is no title of %s", path, want)
		}
	}
}

// The folders are read again once the ingest has its locks: one added to a
// library, or taken out of it, while it waited counts as it is then.
func TestLC5AFolderThatChangesWhileAnIngestWaits(t *testing.T) {
	f, archive := newVolumes(t)
	libraryFolder(t, f.st, "f-films", "Films", "movies", "archive", "/films")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	for _, c := range []struct {
		path, change string
		code         int
		in           string
	}{
		{f.file(t, "kids/A.mkv"), `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f-kids', 'kids', 'media', '/media/kids')`,
			http.StatusOK, "kids"},
		{writeAt(t, archive+"/films/B.mkv"), `DELETE FROM com_nalet_katalog_libraryfolders WHERE id = 'f-films'`, http.StatusBadRequest, ""},
	} {
		tx, err := f.st.Pool().Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_ingest'))`); err != nil {
			t.Fatal(err)
		}
		type said struct {
			code   int
			answer map[string]any
		}
		done := make(chan said, 1)
		go func() {
			code, answer := f.ingest(t, map[string]any{"path": c.path, "type": "movie", "title": "A"})
			done <- said{code, answer}
		}()
		for deadline := time.Now().Add(time.Minute); storetest.Count(t, f.st, `SELECT count(*) FROM pg_locks WHERE NOT granted
			AND locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`) == 0; {
			if time.Now().After(deadline) {
				t.Fatal("the ingest never waited")
			}
		}
		storetest.Exec(t, f.st, c.change)
		_ = tx.Rollback(t.Context())
		got := <-done
		if got.code != c.code || storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = $1`, c.in) !=
			map[bool]int{true: 1, false: 0}[c.in != ""] {
			t.Errorf("%s: %d %v, want %d and the library %q", c.path, got.code, got.answer, c.code, c.in)
		}
	}
}

// With the v2 layout an original handed over by a link's path keeps the folder
// that holds it.
func TestLC5AnIngestThroughALinkKeepsTheFolderThatHoldsTheFile(t *testing.T) {
	f := newIngester(t, true)
	libraryFolder(t, f.st, "f-kids", "Kids", "movies", "media", "/.work/incoming/kids")
	f.cfg.Share = filepath.Dir(f.cfg.NFSRoot)
	h, iss := extrasServer(t, f.st, f.cfg, f.k)
	f.h, f.tok = h, iss.Addon(t)
	f.file(t, "kids/A.mkv")
	if err := os.Symlink(filepath.Join(f.cfg.ArrivalsRoot, "kids"), filepath.Join(f.cfg.ArrivalsRoot, "small")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.cfg.ArrivalsRoot, "small", "A.mkv")
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "A"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources s JOIN com_nalet_katalog_items i ON i.id = s.item_id
		WHERE s.arrivalpath = $1 AND s.folder_id = 'f-kids' AND i.library_id = 'kids'`, path); n != 1 {
		t.Error("the original does not keep the folder that holds it, or its title is not that library's")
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
