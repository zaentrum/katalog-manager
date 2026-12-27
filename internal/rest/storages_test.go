package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// keeping is an ingester with a second storage.
type keeping struct {
	*ingester
	two *storagetest.Two
}

func newKeeping(t *testing.T) *keeping {
	t.Helper()
	st := storetest.Open(t)
	v2Layout(t, st)
	dir := t.TempDir()
	cfg := v2Config(dir + "/media")
	two := storagetest.New(t, st, &cfg, dir+"/fast")
	k := &kafkaRecorder{}
	h, iss := extrasServer(t, st, cfg, k)
	return &keeping{two: two, ingester: &ingester{st: st, cfg: cfg, h: h, tok: iss.Addon(t),
		svc: iss.Service(t, "zaentrum-manager"), k: k, v2: true}}
}

// arrival writes a file into the arrivals of the storage whose top is root.
func (f *keeping) arrival(t *testing.T, root, rel, content string) string {
	t.Helper()
	path := filepath.Join(root, ".work/incoming", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// on is the storage each title is noted on, by its type, its title and an
// episode's number.
func (f *keeping) on(t *testing.T) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(string_agg(concat_ws(' ', type, title, episodenumber, COALESCE(n.name, '-')), ', '
			ORDER BY type, title, episodenumber), '')
		FROM com_nalet_katalog_items i LEFT JOIN com_nalet_katalog_storages n ON n.id = i.storage_id`)
}

// A film, a series and every episode a file is of are kept where the file lies,
// also of a series whose other episodes lie elsewhere.
func TestL_C21_WhatIsMadeOfAFileIsKeptOnItsStorage(t *testing.T) {
	f := newKeeping(t)
	hand := func(root, rel string, body map[string]any) {
		t.Helper()
		body["path"] = f.arrival(t, root, rel, rel)
		if code, answer := f.ingest(t, body); code != http.StatusOK || answer["created"] != true {
			t.Fatalf("%s: %d %v", rel, code, answer)
		}
	}
	hand(f.two.Fast, "Big Buck Bunny.mkv", map[string]any{"type": "movie", "title": "Big Buck Bunny"})
	hand(f.two.Media, "Sintel.mkv", map[string]any{"type": "movie", "title": "Sintel"})
	one, another := map[string]any{"tmdb": "1"}, map[string]any{"tmdb": "2"}
	hand(f.two.Media, "Pioneer One S01E01.mkv", episodeBody("", "Pioneer One", one, 1, 1))
	two := episodeBody("", "Pioneer One", one, 1, 2)
	two["episodeEnd"] = 3
	hand(f.two.Fast, "Pioneer One S01E02-E03.mkv", two)
	hand(f.two.Fast, "Another S01E01.mkv", episodeBody("", "Another", another, 1, 1))
	if got, want := f.on(t), "episode Another 1 fast, episode Pioneer One 1 -, episode Pioneer One 2 fast, episode Pioneer One 3 fast, "+
		"movie Big Buck Bunny fast, movie Sintel -, series Another fast, series Pioneer One -"; got != want {
		t.Errorf("the titles are kept on\n%s, want\n%s", got, want)
	}
}

// A file that holds the original of a title of another storage is refused: no
// title moves.
func TestL_C21_AFileForATitleOfAnotherStorageIsRefused(t *testing.T) {
	f := newKeeping(t)
	was := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	if code, answer := f.ingest(t, map[string]any{"path": was, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	// Moved to the other storage by hand: it is there no more, and here.
	if err := os.Remove(was); err != nil {
		t.Fatal(err)
	}
	now := f.arrival(t, f.two.Media, "Big Buck Bunny.mkv", "the original")
	code, answer := f.ingest(t, map[string]any{"path": now, "type": "movie", "title": "Big Buck Bunny"})
	if want := "This title is kept on the storage “fast”. Put the file into its folder “" + f.two.Fast + "/.work/incoming”."; code !=
		http.StatusConflict || answer["error"] != want || answer["code"] != "STORAGE_OTHER" {
		t.Errorf("%d %v, want %s", code, answer, want)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1`, was); n != 1 {
		t.Error("its original is another file now")
	}
	if got := f.on(t); got != "movie Big Buck Bunny fast" {
		t.Errorf("the titles are %s", got)
	}
}

func TestL_C21_ALinkToAnotherStorageIsRefused(t *testing.T) {
	f := newKeeping(t)
	to := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	link := filepath.Join(f.two.Media, ".work/incoming/Big Buck Bunny.mkv")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, link); err != nil {
		t.Fatal(err)
	}
	if code, answer := f.ingest(t, map[string]any{"path": link, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusBadRequest ||
		answer["error"] != library.OtherStorage {
		t.Errorf("%d %v", code, answer)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 0 {
		t.Errorf("%d titles were made of it", n)
	}
}

// A worker that asks for a title's record is given no folder while the storage
// has no room for its step, or is away: the step waits, and no attempt is
// counted.
func TestL_C22_NoWorkerIsGivenAFolderWithoutRoom(t *testing.T) {
	f := newKeeping(t)
	path := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	id := f.titleOf(t, path)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = $1`, 10*storagetest.GB)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status, attempts, dispatchedat)
		VALUES ('c', localtimestamp, localtimestamp, $1, 'chapter', 'done', 1, NULL),
			('t', localtimestamp, localtimestamp, $1, 'transcode', 'pending', 2, now())`, id)
	step := func() string {
		t.Helper()
		return f.text(t, `SELECT concat_ws(' ', status, attempts, failures, COALESCE(details, '-'), dispatchedat IS NOT NULL)
			FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'transcode'`)
	}
	asks := func(what string, code int, reason any, want string) {
		t.Helper()
		w := do(f.h, http.MethodGet, "/api/analyze/items/"+id, "", f.svc)
		if w.Code != code || decode(t, w.Body.String())["reason"] != reason {
			t.Errorf("%s: %d %s, want %d %v", what, w.Code, w.Body.String(), code, reason)
		}
		if got := step(); got != want {
			t.Errorf("%s: the step is %s, want %s", what, got, want)
		}
	}
	f.two.Room(f.two.Fast, 1000*storagetest.GB, 69*storagetest.GB) // 5 % stay free, 20 GB are needed
	asks("without room", http.StatusServiceUnavailable, "no-room", "pending 2 0 waits_for=no-room f")
	back := f.two.Stall(f.two.Fast)
	asks("without an answer", http.StatusServiceUnavailable, "storage-away", "pending 2 0 waits_for=storage-away f")
	back()
	f.two.Room(f.two.Fast, 1000*storagetest.GB, 71*storagetest.GB)
	asks("with room", http.StatusOK, nil, "pending 2 0 - f")
}

// An extra waits as a title does: pending, due again, and no failure counted.
func TestL_C22_NoExtraIsHandedOutWithoutRoom(t *testing.T) {
	f := newKeeping(t)
	film := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	if code, answer := f.ingest(t, map[string]any{"path": film, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	trailer := filepath.Join(f.two.Fast, ".work/extras/trailer.mov")
	if err := os.WriteFile(trailer, []byte("a trailer"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := do(f.h, http.MethodPost, "/api/extras", `{"itemId": "`+f.titleOf(t, film)+`", "path": "`+trailer+`", "kind": "trailer"}`, f.svc)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /api/extras: %d %s", w.Code, w.Body.String())
	}
	id, _ := decode(t, w.Body.String())["extraId"].(string)
	extra := func() string {
		t.Helper()
		return f.text(t, `SELECT concat_ws(' ', state, failures, nextretryat > now(), dispatchedat IS NOT NULL) FROM com_nalet_katalog_itemextras`)
	}
	f.two.Room(f.two.Fast, 1000*storagetest.GB, 50*storagetest.GB)
	if w := do(f.h, http.MethodGet, "/api/analyze/extras/"+id, "", f.svc); w.Code != http.StatusServiceUnavailable ||
		decode(t, w.Body.String())["reason"] != "no-room" {
		t.Errorf("without room: %d %s", w.Code, w.Body.String())
	}
	if got := extra(); got != "pending 0 t f" {
		t.Errorf("the extra is %s", got)
	}
	f.two.Room(f.two.Fast, 1000*storagetest.GB, 60*storagetest.GB)
	if w := do(f.h, http.MethodGet, "/api/analyze/extras/"+id, "", f.svc); w.Code != http.StatusOK {
		t.Errorf("with room: %d %s", w.Code, w.Body.String())
	}
}
