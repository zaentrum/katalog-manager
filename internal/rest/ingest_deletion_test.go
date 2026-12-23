package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An ingest that read its file, and waits with its row while a deletion takes
// the file, by the same path or another, makes no title of it, nor of another
// file that lies there by then. One whose file stays is taken in.
func TestAnIngestThatWaitedForADeletionMakesNoTitleOfAFileGone(t *testing.T) {
	for name, c := range map[string]struct {
		linked        bool
		goes, another bool
	}{
		"another path":         {linked: true, goes: true},
		"the same path":        {goes: true},
		"another file by then": {linked: true, goes: true, another: true},
		"it stays":             {linked: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newV2Film(t)
			arrivals := f.cfg.Roots(true).Arrivals
			dir := filepath.Join(arrivals, "A Film (2024)")
			file := filepath.Join(dir, "Late.mkv")
			librarytest.Write(t, file, bytes.Repeat([]byte("late film "), 100))
			librarytest.Write(t, filepath.Join(dir, "beside.txt"), []byte("x"))
			if err := os.Symlink(dir, filepath.Join(arrivals, "linked")); err != nil {
				t.Fatal(err)
			}
			path := file
			if c.linked {
				path = filepath.Join(arrivals, "linked", "Late.mkv")
			}
			look, err := library.LookOf(t.Context(), f.st.Pool(), f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			g, err := library.GoingAt(file, nil)
			if err != nil {
				t.Fatal(err)
			}
			ingested := make(chan *httptest.ResponseRecorder, 1)
			hold, err := look.Delete(t.Context(), f.st.Pool(), g, func() error {
				go func() {
					ingested <- do(f.h, http.MethodPost, "/api/ingest", `{"path": "`+path+`", "type": "movie", "title": "Late"}`, f.svc)
				}()
				if c.linked { // one of the same path waits for the name first
					storetest.Waiting(t, f.st)
				}
				if !c.goes {
					return nil
				}
				if c.another {
					librarytest.Write(t, file+".new", []byte("another film"))
					return os.Rename(file+".new", file)
				}
				return os.Remove(file)
			})
			if err != nil || hold.Why != "" {
				t.Fatalf("the deletion: %+v, %v", hold, err)
			}
			w := <-ingested
			want, titles := http.StatusOK, 1
			if c.goes {
				want, titles = http.StatusConflict, 0
				if !c.linked { // it may not have read the file yet
					want = w.Code
				}
			}
			if w.Code != want {
				t.Errorf("the ingest: %d %s; want %d", w.Code, w.Body, want)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title = 'Late'`); n != titles {
				t.Errorf("%d titles are made; want %d (%s)", n, titles, w.Body)
			}
		})
	}
}

// An ingest of an original that moved, which someone else is changing, or which
// the database gives up as a deadlock each time, is refused (409) and to be made
// again. It names no item apart, the file being no copy of another, and changes
// nothing; made again it finds the title.
func TestAnIngestOfAMovedOriginalSomeoneElseChangesIsToBeMadeAgain(t *testing.T) {
	const dead = `CREATE FUNCTION dead() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no' USING ERRCODE = '40P01'; END $$;
		CREATE TRIGGER dead BEFORE UPDATE ON com_nalet_katalog_itemsources FOR EACH ROW EXECUTE FUNCTION dead()`
	for name, busy := range map[string]bool{"changed meanwhile": false, "deadlocks": true} {
		t.Run(name, func(t *testing.T) {
			f := newIngester(t, true)
			path := f.file(t, "Film (2024).mkv")
			_, first := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Film"})
			moved := filepath.Join(filepath.Dir(path), "Moved (2024).mkv")
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"path": moved, "type": "movie", "title": "Film"}
			ctx := t.Context()
			at := func() int {
				return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets a JOIN com_nalet_katalog_itemsources s USING (item_id)
					WHERE a.item_id = $1 AND a.path = $2 AND s.arrivalpath = $2`, first["itemId"], path)
			}
			var code int
			var answer map[string]any
			if busy {
				storetest.Exec(t, f.st, dead)
				code, answer = f.ingest(t, body)
				storetest.Exec(t, f.st, `DROP TRIGGER dead ON com_nalet_katalog_itemsources`)
			} else {
				tx, err := f.st.Pool().Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				var pid int
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = $1`, first["itemId"]); err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					code, answer = f.ingest(t, body)
				}()
				for end := time.Now().Add(30 * time.Second); storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
					WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("the ingest never waits")
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				<-done
				storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET state = 'present'`)
			}
			if code != http.StatusConflict || keysOf(answer) != "error" || !strings.Contains(fmt.Sprint(answer["error"]), "hand it over again") {
				t.Errorf("%d %v, want 409, no item named, and to be made again", code, answer)
			}
			if at() != 1 {
				t.Error("its asset and its source do not name the old place both")
			}
			if code, answer := f.ingest(t, body); code != http.StatusOK || answer["itemId"] != first["itemId"] || answer["created"] != false {
				t.Errorf("made again: %d %v, want %v", code, answer, first["itemId"])
			}
		})
	}
}

// Attached subtitles of as many titles removed at once lose their files, all of
// them: none is kept for another's removal.
func TestSubtitlesOfSeveralTitlesRemovedAtOnceGo(t *testing.T) {
	f := packagedFilm(t)
	addon := f.iss.Addon(t)
	type attached struct{ id, item, path string }
	var subs []attached
	for i, lang := range []string{"de", "en", "fr", "it", "es", "pt"} {
		w := do(f.h, http.MethodPost, "/api/library/items/"+filmItem+"/subtitles",
			attachBody(t, map[string]any{"language": lang, "origin": "provider", "content": germanSRT}), addon)
		var a struct {
			Sub library.Subtitle `json:"subtitle"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusCreated {
			t.Fatalf("attach: %d %s", w.Code, w.Body)
		}
		s := attached{id: a.Sub.ID, item: fmt.Sprintf("0f0f0f0f-0000-4000-8000-00000000000%d", i+1)}
		storetest.AddItem(t, f.st, s.item, "movie", "Film", "")
		if err := f.st.Pool().QueryRow(t.Context(), `UPDATE com_nalet_katalog_subtitleassets SET item_id = $2 WHERE id = $1 RETURNING path`,
			s.id, s.item).Scan(&s.path); err != nil {
			t.Fatal(err)
		}
		subs = append(subs, s)
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	var all sync.WaitGroup
	for _, s := range subs {
		all.Add(1)
		go func() {
			defer all.Done()
			if err := library.Detach(t.Context(), f.st.Pool(), f.cfg, s.item, s.id, "", true); err != nil {
				t.Errorf("%s: %v", s.item, err)
			}
		}()
	}
	all.Wait()
	for _, s := range subs {
		if _, err := os.Stat(s.path); err == nil {
			t.Errorf("%s stays", s.path)
		}
	}
	if strings.Contains(said.String(), "stays") {
		t.Error(said.String())
	}
}

// A subtitle's file goes though its deletion ended as a deadlock first, with a
// writer of the title's file that then waits for the title.
func TestASubtitlesFileGoesAfterADeadlock(t *testing.T) {
	f := packagedFilm(t)
	w := do(f.h, http.MethodPost, "/api/library/items/"+filmItem+"/subtitles",
		attachBody(t, map[string]any{"language": "de", "origin": "provider", "content": germanSRT}), f.iss.Admin(t))
	var id, path string
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT id, path FROM com_nalet_katalog_subtitleassets WHERE origin = 'provider'`).
		Scan(&id, &path); err != nil {
		t.Fatalf("attach: %d %s; %v", w.Code, w.Body, err)
	}
	tx, err := f.st.Pool().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	// the deletion is the one that is given up
	for _, sql := range []string{`SET LOCAL deadlock_timeout = '1min'`, `UPDATE com_nalet_katalog_playbackassets SET path = path`} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	done := make(chan error, 1)
	go func() { done <- library.Detach(t.Context(), f.st.Pool(), f.cfg, filmItem, id, "", true) }()
	for deadline := time.Now().Add(time.Minute); storetest.Count(t, f.st, `SELECT count(*) FROM pg_locks WHERE NOT granted
		AND relation = 'com_nalet_katalog_playbackassets'::regclass`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the deletion never waited")
		}
	}
	if err := library.LockItem(t.Context(), tx, filmItem); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || strings.Contains(said.String(), "stays") {
		t.Errorf("%v; %s", err, said.String())
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the file is there")
	}
}

// A subtitle whose file is gone already is removed without a word.
func TestASubtitleWhoseFileIsGoneIsRemoved(t *testing.T) {
	f := packagedFilm(t)
	w := do(f.h, http.MethodPost, "/api/library/items/"+filmItem+"/subtitles",
		attachBody(t, map[string]any{"language": "de", "origin": "provider", "content": germanSRT}), f.iss.Admin(t))
	var id, path string
	if err := f.st.Pool().QueryRow(t.Context(), `SELECT id, path FROM com_nalet_katalog_subtitleassets WHERE origin = 'provider'`).
		Scan(&id, &path); err != nil {
		t.Fatalf("attach: %d %s; %v", w.Code, w.Body, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	if err := library.Detach(t.Context(), f.st.Pool(), f.cfg, filmItem, id, "", true); err != nil || strings.Contains(said.String(), "stays") {
		t.Errorf("%v; %s", err, said.String())
	}
}
