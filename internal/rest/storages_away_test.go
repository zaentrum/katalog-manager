package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// keptFilm is a v2 film with its folders, its original and its rows on the
// second storage of its catalog.
func keptFilm(t *testing.T, f *v2Film) *storagetest.Two {
	t.Helper()
	arrived := f.cfg.Roots(true).Arrivals + "/A Film (2024)"
	fast := t.TempDir() + "/fast"
	two := storagetest.New(t, f.st, &f.cfg, fast)
	f.h, f.iss = extrasServer(t, f.st, f.cfg, &kafkaRecorder{})
	f.svc = f.iss.Service(t, "zaentrum-manager")
	two.KeepOnFast(t, f.st, filmItem, f.itemDir, arrived)
	f.itemDir = two.OnFast(f.itemDir)
	return two
}

// refusedAway holds an answer to the refusal of the storage fast that is away.
func refusedAway(t *testing.T, what string, code int, body string) {
	t.Helper()
	var says struct{ Error, Code, Reason string }
	_ = json.Unmarshal([]byte(body), &says)
	want := storage.RefuseAway("fast")
	if code != http.StatusServiceUnavailable || says.Error != want.Message || says.Code != want.Code || says.Reason != storage.WaitsAway {
		t.Errorf("%s: %d %s; want 503 %s %q", what, code, body, want.Code, want.Message)
	}
}

// twoFilms hands Big Buck Bunny over on the storage fast and Sintel on media,
// and answers their ids.
func (f *keeping) twoFilms(t *testing.T) (fast, media string) {
	t.Helper()
	hand := func(root, title string) string {
		t.Helper()
		path := f.arrival(t, root, title+".mkv", title)
		if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": title}); code != http.StatusOK {
			t.Fatalf("%s: %d %v", title, code, answer)
		}
		return f.titleOf(t, path)
	}
	fast, media = hand(f.two.Fast, "Big Buck Bunny"), hand(f.two.Media, "Sintel")
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	return fast, media
}

// sent puts the step of the item where its worker has it: sent, or begun.
func (f *keeping) sent(t *testing.T, item, step, status, details string) {
	t.Helper()
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = $2`, item, step)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status, attempts,
			dispatchedat, details) VALUES (gen_random_uuid()::varchar, localtimestamp, localtimestamp, $1, $2, $3, 1, now(), NULLIF($4, ''))`,
		item, step, status, details)
}

// stepOf is how the step of the item stands.
func (f *keeping) stepOf(t *testing.T, item, step string) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(max(concat_ws(' ', status, attempts, failures, CASE WHEN dispatchedat IS NULL THEN 'unsent' ELSE 'sent' END,
		COALESCE(error, '-'), COALESCE(details, '-'))), 'none') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = $2`, item, step)
}

// A worker is given no title of a storage that is away, whatever step it asks
// for: its steps wait, and no attempt is counted. A title of the other storage
// is handed out.
func TestL_C23_NoWorkerIsGivenATitleOfAnAwayStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f := newKeeping(t)
			fast, media := f.twoFilms(t)
			for _, id := range []string{fast, media} {
				f.sent(t, id, "chapter", "pending", "")
				f.sent(t, id, "silence", "in_progress", "new file")
			}
			ask := func(id string) (int, string) {
				w := do(f.h, http.MethodGet, "/api/analyze/items/"+id, "", f.svc)
				return w.Code, w.Body.String()
			}
			back := way.Take(t, f.two, f.two.Fast)
			if code, body := ask(fast); code != http.StatusServiceUnavailable || decode(t, body)["reason"] != "storage-away" {
				t.Errorf("a title of the storage that is away: %d %s", code, body)
			}
			if code, body := ask(media); code != http.StatusOK {
				t.Errorf("a title of the other storage: %d %s", code, body)
			}
			back()
			for step, want := range map[string]string{"chapter": "pending 1 0 unsent - waits_for=storage-away",
				"silence": "pending 0 0 unsent - waits_for=storage-away; new file"} {
				if got := f.stepOf(t, fast, step); got != want {
					t.Errorf("its %s is %q, want %q", step, got, want)
				}
			}
			if got := f.stepOf(t, media, "silence"); got != "in_progress 1 0 sent - new file" {
				t.Errorf("the other title's is %q", got)
			}
			f.two.Patient(t) // to be given the title writes its record: a slow disk is not away
			if code, body := ask(fast); code != http.StatusOK {
				t.Errorf("with the storage back: %d %s", code, body)
			}
		})
	}
}

// With several storages a worker's record says which one the title is on, with
// what its mark has to say; with one it says nothing of it.
func TestL_C23_TheRecordNamesTheStorage(t *testing.T) {
	f := newKeeping(t)
	fast, media := f.twoFilms(t)
	named := func(id string) string {
		t.Helper()
		w := do(f.h, http.MethodGet, "/api/analyze/items/"+id, "", f.svc)
		lib, _ := decode(t, w.Body.String())["library"].(map[string]any)
		if w.Code != http.StatusOK || lib == nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		is, there := lib["storage"]
		if !there {
			return "none"
		}
		said, _ := json.Marshal(is)
		return string(said)
	}
	want := func(id, name, root string) string {
		said, _ := json.Marshal(map[string]any{"id": id, "name": name, "platform": storagetest.Platform, "root": root})
		return string(said)
	}
	if got, w := named(fast), want(storagetest.FastID, "fast", f.two.Fast); got != w {
		t.Errorf("the storage is %s, want %s", got, w)
	}
	if got, w := named(media), want(storagetest.MediaID, "media", f.two.Media); got != w {
		t.Errorf("the storage is %s, want %s", got, w)
	}
	one := newIngester(t, true)
	path := one.file(t, "Sintel.mkv")
	if code, answer := one.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Sintel"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	w := do(one.h, http.MethodGet, "/api/analyze/items/"+one.titleOf(t, path), "", one.svc)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"storage"`) {
		t.Errorf("with one storage: %d %s", w.Code, w.Body)
	}
}

// What a worker reports failed while its title's storage is away counts neither
// an attempt nor a failure, and the title waits; so does a step the worker says
// waits. On the other storage a failure is one.
func TestL_C23_AFailureWhileTheStorageIsAwayIsNone(t *testing.T) {
	f := newKeeping(t)
	fast, media := f.twoFilms(t)
	report := func(id, step, body string) (int, string) {
		t.Helper()
		w := do(f.h, http.MethodPut, "/api/analyze/items/"+id+"/steps/"+step, body, f.svc)
		return w.Code, w.Body.String()
	}
	failed := `{"status": "failed", "error": "the file can't be read"}`
	f.sent(t, fast, "transcode", "in_progress", "")
	if code, body := report(fast, "transcode", `{"status": "pending", "details": "waits_for=storage-away"}`); code != http.StatusOK ||
		decode(t, body)["reason"] != "storage-away" {
		t.Errorf("a worker that waits: %d %s", code, body)
	}
	if got := f.stepOf(t, fast, "transcode"); got != "pending 0 0 unsent - waits_for=storage-away" {
		t.Errorf("a worker that waits: the step is %q", got)
	}

	back := f.two.Stall(f.two.Fast)
	for _, c := range [][3]string{{"transcode", "", "waits_for=storage-away"}, {"package", "an encode", "waits_for=storage-away"},
		{"chapter", "new file", "waits_for=storage-away; new file"}, {"takein", "", "waits_for=storage-away"}} {
		f.sent(t, fast, c[0], "in_progress", c[1])
		if code, body := report(fast, c[0], failed); code != http.StatusOK || decode(t, body)["status"] != "pending" {
			t.Errorf("%s: %d %s", c[0], code, body)
		}
		if got, want := f.stepOf(t, fast, c[0]), "pending 0 0 unsent - "+c[2]; got != want {
			t.Errorf("%s is %q, want %q", c[0], got, want)
		}
	}
	f.sent(t, fast, "silence", "pending", "")
	w := do(f.h, http.MethodPost, "/api/analyze/items/"+fast+"/fail", `{"reason": "the file can't be read"}`, f.svc)
	if w.Code != http.StatusOK || decode(t, w.Body.String())["reason"] != "storage-away" {
		t.Errorf("the analyzer gives up: %d %s", w.Code, w.Body)
	}
	if got := f.stepOf(t, fast, "silence"); got != "pending 1 0 unsent - waits_for=storage-away" {
		t.Errorf("the analysis is %q", got)
	}
	if got := f.stepOf(t, fast, "scan"); got != "none" {
		t.Errorf("the title's scan is %q", got)
	}
	back()
	// A worker that began meanwhile says so late.
	f.sent(t, fast, "transcode", "in_progress", "")
	report(fast, "transcode", failed)
	if got := f.stepOf(t, fast, "transcode"); !strings.HasPrefix(got, "pending 0 0") {
		t.Errorf("shortly after: %q", got)
	}

	f.sent(t, media, "transcode", "in_progress", "")
	report(media, "transcode", failed)
	if got := f.stepOf(t, media, "transcode"); !strings.HasPrefix(got, "failed 1 1") {
		t.Errorf("on the other storage it is %q, want a failure", got)
	}
}

// An extra of a title waits as the title does.
func TestL_C23_AnExtraWaitsForItsStorage(t *testing.T) {
	f := newV2Film(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, attempts)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'transcoding', 1)`, extraX1, filmItem)
	two := keptFilm(t, f)
	extra := func() string {
		t.Helper()
		var is string
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT concat_ws(' ', state, attempts, failures, nextretryat > now(), dispatchedat IS NULL)
			FROM com_nalet_katalog_itemextras`).Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	back := two.Stall(two.Fast)
	w := do(f.h, http.MethodPut, "/api/analyze/extras/"+extraX1+"/steps/transcode", `{"status": "failed", "error": "it can't be read"}`, f.svc)
	if w.Code != http.StatusOK || decode(t, w.Body.String())["status"] != "pending" {
		t.Errorf("a failure: %d %s", w.Code, w.Body)
	}
	if got := extra(); got != "pending 0 0 t t" {
		t.Errorf("the extra is %q", got)
	}
	w = do(f.h, http.MethodGet, "/api/analyze/extras/"+extraX1, "", f.svc)
	if w.Code != http.StatusServiceUnavailable || decode(t, w.Body.String())["reason"] != "storage-away" {
		t.Errorf("its record: %d %s", w.Code, w.Body)
	}
	if got := extra(); got != "pending 0 0 t t" {
		t.Errorf("the extra asked for is %q", got)
	}
	back()
}

// A file of a storage that is away is not taken in, and one that is a copy of an
// original there takes no title over: the original is not gone.
func TestL_C23_NothingIsTakenInFromAnAwayStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f := newKeeping(t)
			fast, _ := f.twoFilms(t)
			next := f.arrival(t, f.two.Fast, "Pioneer One S01E01.mkv", "an episode")
			body := episodeBody(next, "Pioneer One", map[string]any{"tmdb": "1"}, 1, 1)
			copied := f.arrival(t, f.two.Media, "Big Buck Bunny.mkv", "Big Buck Bunny")
			rows := `SELECT string_agg(concat_ws(' ', s.item_id, s.arrivalpath, s.state, a.path), ', ' ORDER BY s.id)
				FROM com_nalet_katalog_itemsources s JOIN com_nalet_katalog_playbackassets a ON a.item_id = s.item_id`
			before, files := f.text(t, rows), storagetest.Files(t, f.two.Fast)
			back := way.Take(t, f.two, f.two.Fast)
			w := do(f.h, http.MethodPost, "/api/ingest", attachBody(t, body), f.tok)
			refusedAway(t, "a file there", w.Code, w.Body.String())
			for _, path := range []string{copied, filepath.Join(f.two.Fast, ".work/incoming/Big Buck Bunny.mkv")} {
				w = do(f.h, http.MethodPost, "/api/ingest", attachBody(t, map[string]any{"path": path, "type": "movie", "title": "Big Buck Bunny"}), f.tok)
				refusedAway(t, path, w.Code, w.Body.String())
			}
			back()
			if now := f.text(t, rows); now != before {
				t.Errorf("the catalog has\n%s\nhad\n%s", now, before)
			}
			if now := storagetest.Files(t, f.two.Fast); now != files {
				t.Errorf("the storage has\n%s\nhad\n%s", now, files)
			}
			if code, answer := f.ingest(t, body); code != http.StatusOK || answer["created"] != true {
				t.Errorf("with the storage back: %d %v", code, answer)
			}
			if got := f.text(t, `SELECT storage_id FROM com_nalet_katalog_items WHERE id = $1`, fast); got != storagetest.FastID {
				t.Errorf("the film is on %s", got)
			}
		})
	}
}

// A file that waits to replace a title's and has its name in the arrivals already is
// no new title, whoever hands it over; one that only shares its name with such a
// file is.
func TestL_C23_AFileThatWaitsToReplaceAnotherIsNotTakenIn(t *testing.T) {
	f := newKeeping(t)
	f.twoFilms(t)
	waits := f.arrival(t, f.two.Fast, "../replace/of-a-title/Pioneer One.mkv", "a better file")
	f.arrival(t, f.two.Fast, "../replace/Elephants Dream.mkv", "another file")
	arrived := filepath.Join(f.two.Fast, ".work/incoming/Pioneer One.mkv")
	if err := os.Link(waits, arrived); err != nil {
		t.Fatal(err)
	}
	hand := func(path, title string) (int, map[string]any) {
		return f.ingest(t, map[string]any{"path": path, "type": "movie", "title": title})
	}
	if code, answer := hand(arrived, "Pioneer One"); code != http.StatusConflict || answer["itemId"] != nil ||
		answer["error"] != "This file waits to replace the file of a title." {
		t.Errorf("%d %v, want it refused", code, answer)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 2 {
		t.Errorf("%d titles, want 2", n)
	}
	if code, answer := hand(f.arrival(t, f.two.Fast, "Elephants Dream.mkv", "a film"), "Elephants Dream"); code != http.StatusOK {
		t.Errorf("a file of the same name: %d %v", code, answer)
	}
	if err := os.Remove(waits); err != nil { // it waits for nothing any more
		t.Fatal(err)
	}
	if code, answer := hand(arrived, "Pioneer One"); code != http.StatusOK || answer["created"] != true {
		t.Errorf("once it does not wait: %d %v", code, answer)
	}
}

// What a packager made is neither taken nor refused while the storage is away:
// it stays where it is, with the original in it, and is handed over again.
func TestL_C23_AHandOverWaitsForItsStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f := newV2Film(t)
			two := keptFilm(t, f)
			complete := f.version(t, filmVersion, filmPackage)
			before := storagetest.Files(t, two.Fast)
			rows := func() int {
				return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE id = $1 AND state = 'building'`, filmVersion)
			}
			back := way.Take(t, two, two.Fast)
			w := do(f.h, http.MethodPost, "/api/items/"+filmItem+"/packaging-complete", f.payload(filmVersion, filmPackage, complete), f.svc)
			back()
			refusedAway(t, "packaging-complete", w.Code, w.Body.String())
			if rows() != 1 {
				t.Error("the version is not being built any more")
			}
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage has\n%s\nhad\n%s", now, before)
			}
			if code, m := f.complete(t, f.payload(filmVersion, filmPackage, complete)); code != http.StatusOK {
				t.Errorf("handed over again: %d %v", code, m)
			}
		})
	}
}

// A hand-over that is refused while its storage is there drops what was made, as
// with one storage.
func TestL_C23_ARefusedHandOverIsDroppedOnItsStorage(t *testing.T) {
	f := newV2Film(t)
	two := keptFilm(t, f)
	f.version(t, filmVersion, filmPackage)
	dir := library.VersionDir(f.itemDir, filmVersion)
	if code, m := f.complete(t, f.payload(filmVersion, filmPackage, "sha256:"+strings.Repeat("0", 64))); code != http.StatusUnprocessableEntity {
		t.Fatalf("a broken chain: %d %v", code, m)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("a refused version stays in the record: %v", err)
	}
	if files := storagetest.Files(t, two.Media); strings.Contains(files, "master.m3u8") {
		t.Errorf("it went to the other storage:\n%s", files)
	}
}

// A subtitle is neither attached nor removed while the title's storage is away.
func TestL_C23_NoSubtitleIsAttachedOrRemovedOnAnAwayStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f := packagedFilm(t)
			two := keptFilm(t, f)
			mine := f.attachTo(t, filmItem, f.svc)
			rows, files := f.rowsOf(t, filmItem), storagetest.Files(t, two.Fast)
			back := way.Take(t, two, two.Fast)
			w := do(f.h, http.MethodPost, "/api/library/items/"+filmItem+"/subtitles",
				attachBody(t, map[string]any{"language": "eng", "origin": "transcribed", "content": germanSRT}), f.svc)
			refusedAway(t, "attach", w.Code, w.Body.String())
			path := fmt.Sprintf("/api/library/items/%s/subtitles/%s", filmItem, mine.ID)
			w = do(f.h, http.MethodDelete, path, "", f.svc)
			refusedAway(t, "remove", w.Code, w.Body.String())
			back()
			if now := f.rowsOf(t, filmItem); now != rows {
				t.Errorf("the rows are\n%s\nwere\n%s", now, rows)
			}
			if now := storagetest.Files(t, two.Fast); now != files {
				t.Fatalf("the storage has\n%s\nhad\n%s", now, files)
			}
			if w = do(f.h, http.MethodDelete, path, "", f.svc); w.Code != http.StatusNoContent {
				t.Errorf("with the storage back: %d %s", w.Code, w.Body)
			}
		})
	}
}
