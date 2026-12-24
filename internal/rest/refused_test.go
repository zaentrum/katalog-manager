package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Who hands a file over may delete it for the item a refusal names. So one is
// named only when no title of the library plays the file.

// film is the hand-over of the file at p as the film tmdb.
func film(p, tmdb string) map[string]any {
	return map[string]any{"path": p, "type": "movie", "title": "Film", "identity": map[string]any{"tmdb": tmdb}}
}

// namesNobody checks a refusal that names no item, and says why.
func namesNobody(t *testing.T, code int, answer map[string]any, says string) {
	t.Helper()
	if code != http.StatusConflict || keysOf(answer) != "error" || !strings.Contains(fmt.Sprint(answer["error"]), says) {
		t.Errorf("%d %v, want 409 that names no item and says %q", code, answer, says)
	}
}

// namesItem checks a refusal that names the item id.
func namesItem(t *testing.T, code int, answer map[string]any, id any) {
	t.Helper()
	if code != http.StatusConflict || answer["itemId"] != id || strings.Contains(fmt.Sprint(answer["error"]), "Keep the file") {
		t.Errorf("%d %v, want 409 that names %v", code, answer, id)
	}
}

// write gives the file name of the media root contents of its own.
func (f *scanning) write(t *testing.T, name, contents string) string {
	t.Helper()
	path := f.file(t, name)
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The library has the title handed over in another file, and a title a scan made
// plays the file handed over: by the path it plays it at, by a hard link, by a
// symbolic link, or by the file while the title plays it by a link. The answer
// names neither, or that file would be deleted for the other title's.
func TestARefusalNamesNoItemWhenAnotherTitlePlaysTheFile(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		for _, typ := range []string{"movie", "episode"} {
			for _, by := range []string{"the same path", "a hard link", "a symbolic link", "the file, played by a link"} {
				t.Run(fmt.Sprintf("v2 %v, %s by %s", v2, typ, by), func(t *testing.T) {
					f := newScanning(t, v2)
					f.has(t)
					dir, name, body := "movies/Film (2024)/", "Film (2024)", func(p string) map[string]any { return film(p, "5") }
					if typ == "episode" {
						dir, name, body = "series/Show/", "Show.S01E01", func(p string) map[string]any {
							return episodeBody(p, "The Show", map[string]any{"tmdb": "1"}, 1, 1)
						}
					}
					if v2 {
						dir = ""
					}
					code, a := f.ingest(t, body(f.write(t, "Quite another "+typ+" file.mkv", "another file")))
					if code != http.StatusOK || a["created"] != true {
						t.Fatalf("the other title: %d %v", code, a)
					}
					file := f.write(t, dir+name+".mkv", "the file handed over")
					f.scan(t)
					id := f.titleOf(t, file)
					path, link := file, filepath.Join(filepath.Dir(file), "link.mkv")
					says := "a title of the library has this very file, at "
					var err error
					switch by {
					case "the same path":
						says = "is in the library already"
					case "a hard link":
						path, err = link, os.Link(file, link)
					case "a symbolic link":
						path, err = link, os.Symlink(file, link)
					case "the file, played by a link":
						err = os.Symlink(file, link)
						storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE path = $1`, file, link)
						storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2 WHERE arrivalpath = $1`, file, link)
					}
					if err != nil {
						t.Fatal(err)
					}
					was := f.all(t)
					code, a = f.ingest(t, body(path))
					namesNobody(t, code, a, says)
					if got := f.all(t); got != was || f.titleOf(t, map[bool]string{true: link, false: file}[by == "the file, played by a link"]) != id {
						t.Errorf("it was\n%s\nand is\n%s", was, got)
					}
				})
			}
		}
	}
}

// The library has the title in another file, and nobody plays the one handed
// over, though another title's is of its size: the item in the way is named.
func TestARefusalNamesTheItemWhenNoTitlePlaysTheFile(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		f := newScanning(t, v2)
		_, first := f.ingest(t, film(f.write(t, "Film.mkv", "contents 1"), "5"))
		f.write(t, "Third (2020).mkv", "contents 2")
		f.scan(t)
		code, a := f.ingest(t, film(f.write(t, "Again.mkv", "contents 3"), "5"))
		namesItem(t, code, a, first["itemId"])
	}
}

// The file handed over is the one the item in the way plays, though its size was
// kept wrong, or an extra's: no item is named.
func TestARefusalNamesNoItemForAFileOfTheLibrary(t *testing.T) {
	for name, extra := range map[string]bool{"the item's own, of another size": false, "an extra's": true} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			body := film(f.write(t, "Film.mkv", "one"), "5")
			_, first := f.ingest(t, body)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 12345`)
			file := body["path"].(string)
			if extra {
				file = f.write(t, "Trailer.mkv", "a trailer")
				storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, sourcepath, registeredby)
					VALUES ('extra', $1, 'trailer', 'Trailer', $2, 'api')`, first["itemId"], file)
			}
			link := filepath.Join(filepath.Dir(file), "Again.mkv")
			if err := os.Link(file, link); err != nil {
				t.Fatal(err)
			}
			code, a := f.ingest(t, film(link, "5"))
			namesNobody(t, code, a, "a title of the library has this very file")
		})
	}
}

// An ingest that does not say how large its file is, or says it wrong, notes the
// size the file has. What one kept without a size before plays is looked at all
// the same, and no item is named for a file that is the only one left, or for a
// folder.
func TestARefusalOfAnIngestThatSaysNoSize(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprint("v2 ", v2), func(t *testing.T) {
			f := newScanning(t, v2)
			own := f.write(t, "a/Film.mkv", "the film's file")
			_, first := f.ingest(t, film(own, "5"))
			file := f.write(t, "a/Another.mkv", "the file handed over")
			another := film(file, "7")
			another["sizeBytes"] = 12345
			if code, a := f.ingest(t, another); code != http.StatusOK {
				t.Fatal(code, a)
			}
			for path, contents := range map[string]string{own: "the film's file", file: "the file handed over"} {
				if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1 AND sizebytes = $2`, path, len(contents)); n != 1 {
					t.Errorf("the size of %s is not kept", path)
				}
			}
			link := filepath.Join(filepath.Dir(file), "link.mkv")
			if err := os.Symlink(file, link); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 0`)
			code, a := f.ingest(t, film(link, "5"))
			namesNobody(t, code, a, "a title of the library has this very file")
			if !v2 {
				code, a = f.ingest(t, film(filepath.Dir(file), "5"))
				namesNobody(t, code, a, "it is no file")
			}
			again := f.write(t, "a/Again.mkv", "a third file")
			code, a = f.ingest(t, film(again, "5"))
			namesItem(t, code, a, first["itemId"])
			if err := os.Remove(own); err != nil {
				t.Fatal(err)
			}
			code, a = f.ingest(t, film(again, "5"))
			namesNobody(t, code, a, "this may be the only one there is")
		})
	}
}

// A title is not taken in under a parent that is none, also one that goes while
// the ingest waits for it: that is the caller's mistake (400), and nothing is
// written. An empty parentId names none.
func TestAnIngestNamesNoParentThatIsGone(t *testing.T) {
	const series = "5e500000-0000-4000-8000-000000000001"
	f := newScanning(t, false)
	storetest.AddItem(t, f.st, series, "series", "Show", "")
	refused := func(code int, a map[string]any, parent string) {
		t.Helper()
		if code != http.StatusBadRequest || keysOf(a) != "error" || a["error"] != "parentId "+parent+" is no item of the catalog" {
			t.Errorf("%d %v, want 400", code, a)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id <> $1`, series); n != 0 {
			t.Errorf("%d titles were made", n)
		}
	}
	body := map[string]any{"path": f.file(t, "Show.S01E01.mkv"), "type": "episode", "title": "Show", "parentId": "gone", "seasonNumber": 1, "episodeNumber": 1}
	code, a := f.ingest(t, body)
	refused(code, a, "gone")
	movie := film(f.file(t, "Film.mkv"), "5")
	movie["parentId"] = "gone"
	code, a = f.ingest(t, movie)
	refused(code, a, "gone")
	body["parentId"] = series
	done := f.behind(t, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `DELETE FROM com_nalet_katalog_items WHERE id = $1`, series); err != nil {
			t.Fatal(err)
		}
	}, body)
	refused(done.code, done.answer, series)
	movie["parentId"] = ""
	if code, a = f.ingest(t, movie); code != http.StatusOK || a["created"] != true {
		t.Errorf("no parent: %d %v", code, a)
	}
}

// While a refusal is made the catalog changes: a title comes to play the file
// handed over by a name of its own, the item in the way is removed, or whoever
// writes the catalog's files does not come to an end. None is named then.
func TestARefusalNamesNoItemForAFileATitleComesToPlay(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(t *testing.T, tx pgx.Tx, first any, link string) error
		ends bool
		says string
	}{
		"a title comes to play it": {do: func(t *testing.T, tx pgx.Tx, _ any, link string) error {
			_, err := tx.Exec(t.Context(), `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('new', 'third', $1, true)`, link)
			return err
		}, ends: true, says: "a title of the library has this very file"},
		"the item in the way goes": {do: func(t *testing.T, tx pgx.Tx, first any, _ string) error {
			for _, sql := range []string{`DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, `DELETE FROM com_nalet_katalog_items WHERE id = $1`} {
				if _, err := tx.Exec(t.Context(), sql, first); err != nil {
					return err
				}
			}
			return nil
		}, ends: true, says: "was removed meanwhile"},
		"someone writes on": {do: func(t *testing.T, tx pgx.Tx, _ any, _ string) error {
			_, err := tx.Exec(t.Context(), `LOCK TABLE com_nalet_katalog_playbackassets IN ROW EXCLUSIVE MODE`)
			return err
		}, says: "are being changed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			_, first := f.ingest(t, film(f.write(t, "Film.mkv", "one"), "5"))
			storetest.AddItem(t, f.st, "third", "movie", "Third", "")
			path := f.write(t, "Again.mkv", "another file")
			link := filepath.Join(filepath.Dir(path), "by another name.mkv")
			if err := os.Link(path, link); err != nil {
				t.Fatal(err)
			}
			tx, err := f.st.Pool().Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := c.do(t, tx, first["itemId"], link); err != nil {
				t.Fatal(err)
			}
			done := make(chan answered, 1)
			go func() {
				code, a := f.ingest(t, film(path, "5"))
				done <- answered{code, a}
			}()
			if c.ends {
				f.waits(t, 1)
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			a := <-done
			namesNobody(t, a.code, a.answer, c.says)
		})
	}
}

// waits is until n of the database's sessions wait for a lock.
func (f *scanning) waits(t *testing.T, n int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); storetest.Count(t, f.st, `SELECT count(DISTINCT l.pid) FROM pg_locks l
		JOIN pg_locks h ON h.pid = ANY(pg_blocking_pids(l.pid)) JOIN pg_class c ON c.oid = COALESCE(l.relation, h.relation)
		WHERE NOT l.granted AND c.relnamespace = current_schema()::regnamespace`) < n; time.Sleep(3 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody waits")
		}
	}
}

// With the v2 layout a copy of an original the library holds, retired or
// replaced, is refused, naming the title. One that is the original itself by
// another name is not: the caller would delete what it plays.
func TestACopyOfAnOriginalNamesItsTitleUnlessItIsTheOriginal(t *testing.T) {
	const (
		packaged   = `UPDATE com_nalet_katalog_playbackassets SET path = '/packages/film/manifest.json', kind = 'packaged', sourceid = NULL WHERE item_id = $1`
		noSize     = `UPDATE com_nalet_katalog_playbackassets SET sizebytes = NULL WHERE item_id = $1`
		deleted    = `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL WHERE item_id = $1`
		retiring   = `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = $1`
		superseded = `UPDATE com_nalet_katalog_itemsources SET state = 'superseded' WHERE item_id = $1`
	)
	for name, c := range map[string]struct {
		sql []string // what became of the original
		is  bool     // the file handed over is the original, by a hard link
		at  bool     // it is handed over at the original's own path
	}{
		"a copy":                           {},
		"a copy, the size of it not kept":  {sql: []string{noSize}},
		"the original by another name":     {is: true},
		"a copy of a retired one":          {sql: []string{packaged, deleted}},
		"a copy where a retired one was":   {sql: []string{packaged, deleted}, at: true},
		"a copy of one being retired":      {sql: []string{packaged, retiring}},
		"one being retired, by its name":   {sql: []string{packaged, retiring}, is: true},
		"a copy of a replaced one":         {sql: []string{packaged, superseded}},
		"the replaced one by another name": {sql: []string{packaged, superseded}, is: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, true)
			original := f.write(t, "Film.mkv", "the original")
			_, first := f.ingest(t, film(original, "5"))
			manifest := filepath.Join(f.cfg.PackagesRoot, "film/manifest.json")
			if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifest, []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, sql := range c.sql {
				storetest.Exec(t, f.st, strings.Replace(sql, "/packages", f.cfg.PackagesRoot, 1), first["itemId"])
			}
			path := original
			if !c.at {
				path = f.write(t, "Another.mkv", "the original")
			}
			if c.is {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(original, path); err != nil {
					t.Fatal(err)
				}
			}
			code, a := f.ingest(t, film(path, "5"))
			if c.is {
				namesNobody(t, code, a, "a title of the library has this very file")
			} else {
				namesItem(t, code, a, first["itemId"])
			}
		})
	}
}

// An old original that is kept is handed over again: it is refused, and named no
// item for, as it was kept on purpose and no other file is the caller's.
func TestAKeptOriginalHandedOverAgainNamesNoItem(t *testing.T) {
	f := newScanning(t, true)
	path := f.write(t, "Film (2024).mkv", "the original")
	_, first := f.ingest(t, film(path, "5"))
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = NULL, path = '/elsewhere.mkv' WHERE item_id = $1`, first["itemId"])
	moved := filepath.Join(filepath.Dir(path), "Moved (2024).mkv")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if code, a := f.ingest(t, film(moved, "5")); code != http.StatusOK || a["itemId"] != first["itemId"] {
		t.Fatalf("moved: %d %v", code, a)
	}
	for _, state := range []string{library.SourcePresent, library.SourceRetiring, library.SourceSuperseded} {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET state = $1`, state)
		code, a := f.ingest(t, film(moved, "5"))
		namesNobody(t, code, a, "is an old original of item")
	}
}

// takes writes in tx what a scan writes when it takes the file at path in: its
// title, its row and its source.
func (f *scanning) takes(t *testing.T, tx pgx.Tx, path string) string {
	t.Helper()
	const id = "f1000000-0000-4000-8000-0000000000aa"
	size, qh1, err := library.QH1(path)
	if err != nil {
		t.Fatal(err)
	}
	for sql, args := range map[string][]any{
		`INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, namedby) VALUES ($1, 'movie', 'Film', 'film', 'file')`: {id},
		`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('aa', $1, $2, true)`:                {id, path},
	} {
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	src, err := library.PathsOf(f.cfg).AddSource(t.Context(), tx, id, path, size, qh1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE com_nalet_katalog_playbackassets SET sourceid = $1 WHERE id = 'aa'`, src.ID); err != nil {
		t.Fatal(err)
	}
	return id
}

// The file is taken in while an ingest of it has seen no title there yet: before
// it asks for an original at the path, and before it asks for one of the file's
// contents. It is answered as that title, which takes the identity.
func TestAFileTakenInWhileItIsIngestedIsItsTitle(t *testing.T) {
	lock := func(t *testing.T, f *scanning) pgx.Tx {
		tx, err := f.st.Pool().Begin(t.Context())
		if err == nil {
			_, err = tx.Exec(t.Context(), `LOCK TABLE com_nalet_katalog_itemsources IN ACCESS EXCLUSIVE MODE`)
		}
		if err != nil {
			t.Error(err)
		}
		return tx
	}
	for name, byContents := range map[string]bool{"by its path": false, "by its contents": true} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, true)
			path := f.file(t, "Film (2024).mkv")
			tx := lock(t, f)
			done := make(chan answered, 1)
			go func() {
				code, a := f.ingest(t, film(path, "5"))
				done <- answered{code, a}
			}()
			f.waits(t, 1)
			for n := 0; byContents && storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
				WHERE query LIKE '%itemsources%sizebytes = $1 AND qh1 = $2%' AND pid IN (SELECT pid FROM pg_locks WHERE NOT granted AND relation = 'com_nalet_katalog_itemsources'::regclass)`) == 0; n++ {
				if n == 10 {
					t.Fatal("the ingest never asks for an original of the file's contents")
				}
				// The next one in the queue has the table once the ingest is a
				// question further.
				next := make(chan pgx.Tx, 1)
				go func() { next <- lock(t, f) }()
				f.waits(t, 2)
				_ = tx.Commit(t.Context())
				tx = <-next
				f.waits(t, 1)
			}
			id := f.takes(t, tx, path)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if a := <-done; a.code != http.StatusOK || a.answer["itemId"] != id || a.answer["created"] != false || f.idsBy(t, id) != "tmdb 5 handover" {
				t.Errorf("%d %v, its ids %q: want the title taken in meanwhile, %s", a.code, a.answer, f.idsBy(t, id), id)
			}
		})
	}
}

// The same ingest sent several times at once, with and without a scan: each is
// answered with the one title that is made of the file.
func TestIngestsOfOneFileAtOnceAreOneTitle(t *testing.T) {
	const files, times = 25, 8
	for _, scan := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a scan %v", scan), func(t *testing.T) {
			refused := 0
			// A test of its own for each file closes its connections with it.
			one := func(t *testing.T, n int) {
				f := newScanning(t, true)
				path := f.write(t, fmt.Sprintf("Film %d (2024).mkv", n), strings.Repeat(fmt.Sprint(n), 400000))
				h, iss := extrasServer(t, f.st, f.cfg, &kafkaRecorder{})
				tok := iss.Addon(t)
				raw, _ := json.Marshal(film(path, "5"))
				var wg sync.WaitGroup
				answers := make([]answered, times)
				start := make(chan struct{})
				for i := range times {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						time.Sleep(time.Duration(i) * time.Millisecond)
						w := do(h, http.MethodPost, "/api/ingest", string(raw), tok)
						answers[i].code = w.Code
						_ = json.Unmarshal(w.Body.Bytes(), &answers[i].answer)
					}()
				}
				if scan {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, _ = f.s.Trigger(context.Background(), "nfs", model.ScanBy{})
					}()
				}
				close(start)
				wg.Wait()
				f.scanned(t)
				id := f.titleOf(t, path)
				for _, a := range answers {
					if a.code != http.StatusOK || a.answer["itemId"] != id {
						if refused++; refused < 4 {
							t.Errorf("%d %v, want %s", a.code, a.answer, id)
						}
					}
				}
			}
			for n := range files {
				t.Run(fmt.Sprint(n), func(t *testing.T) { one(t, n) })
			}
			if refused > 0 {
				t.Errorf("%d of %d ingests are not answered with the file's title", refused, files*times)
			}
		})
	}
}

// The title a hand-over found at a path is there still only when the original
// there is that one's.
func TestTheTitleAtAPathIsTheOneItsOriginalIsOf(t *testing.T) {
	f := newScanning(t, true)
	path := f.file(t, "Film (2024).mkv")
	_, first := f.ingest(t, film(path, "5"))
	id := fmt.Sprint(first["itemId"])
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere.mkv' WHERE item_id = $1`, id)
	for found, want := range map[string]string{id: id, "another": ""} {
		if err := pgx.BeginFunc(t.Context(), f.st.Pool(), func(tx pgx.Tx) error {
			got, err := titleAt(t.Context(), tx, path, found, true)
			if got != want {
				t.Errorf("found %s: %q, want %q", found, got, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// The season an episode is in goes to another series while the episode is handed
// over: it goes to the series named, and the one it was in meanwhile, which the
// scan made and which is empty now, goes.
func TestAnEpisodeWhoseSeasonMovesMeanwhileGoesToTheSeriesNamed(t *testing.T) {
	const second, season = "5e500000-0000-4000-8000-000000000002", "5ea50000-0000-4000-8000-000000000001"
	f := newScanning(t, false)
	path := f.file(t, "series/Show/Show.S01E01.mkv")
	f.scan(t)
	f.has(t)
	id := f.titleOf(t, path)
	storetest.AddItem(t, f.st, second, "series", "Show", "")
	storetest.AddItem(t, f.st, season, "season", "Season 1", f.seriesOf(t, id))
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET namedby = 'file' WHERE id = ANY($1)`, []string{second, season})
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, id, season)
	done := f.behind(t, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, season, second); err != nil {
			t.Fatal(err)
		}
	}, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
	if done.code != http.StatusOK || done.answer["itemId"] != id || f.place(t, id) != older+" S1E1" {
		t.Errorf("%d %v; it is %s", done.code, done.answer, f.place(t, id))
	}
}
