package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A file whose name is no UTF-8 on the disk has no name. Whoever asks for names is
// handed out the titles behind those with such a file, in the same claim, however
// many there are: nothing is noted of them, and the log says each once, without its
// path. Whoever doesn't ask is handed them out as before.
func TestL_C38_AFileWithoutANameTakesNoClaimWithIt(t *testing.T) {
	for name, c := range map[string]struct{ route, table, id string }{
		"picture":  {"/api/picture/claim", "com_nalet_katalog_pictureareas", "title"},
		"chapters": {"/api/chapters/claim", "com_nalet_katalog_chapterreads", "title"},
		"captions": {"/api/captions/claim", "com_nalet_katalog_sourcecaptions", "source"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSpeaker(t)
			storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES
				('z1', 'picture.backfill.inflight', '9'), ('z2', 'chapters.backfill.inflight', '9'), ('z3', 'captions.backfill.inflight', '9'),
				('z4', 'captions.backfill', 'on')`)
			arrivals, odd, good := library.PathsOf(s.cfg).Arrivals, map[string]bool{}, map[string]bool{}
			takeIn := func(into map[string]bool, name string) {
				t.Helper()
				id := s.in(s.ask(http.MethodPost, "/api/ingest", map[string]any{"path": s.write(arrivals+"/"+name+".mkv", "the film "+name),
					"type": "movie", "title": name}), "itemId")
				if id == "" {
					t.Fatalf("%s was not taken in: %+v", name, s.answers[len(s.answers)-1])
				}
				into[id] = true
			}
			// whichever end is first, more lie before the good ones than a claim looks at
			for n := range 20 {
				takeIn(odd, fmt.Sprintf("Caf\uFFFD %d", n))
			}
			takeIn(good, "One")
			takeIn(good, "Two")
			for n := range 20 {
				takeIn(odd, fmt.Sprintf("Caf\uFFFD %d", 20+n))
			}
			storetest.Exec(t, s.st, `UPDATE com_nalet_katalog_itemsources SET recordedat = now()`)
			claim := func(limit int) (ids []string) {
				t.Helper()
				s.ask(http.MethodPost, c.route, map[string]any{"worker": "a", "limit": limit})
				a := s.answers[len(s.answers)-1]
				var said struct {
					Items []struct{ ID, ItemID, Path string }
					Idle  string
				}
				if err := json.Unmarshal([]byte(a.body), &said); err != nil || a.status != http.StatusOK {
					t.Fatalf("%d %s", a.status, a.body)
				}
				for _, one := range said.Items {
					if one.ItemID == "" {
						one.ItemID = one.ID
					}
					ids = append(ids, one.ItemID)
					if named := strings.HasPrefix(one.Path, "media:/"); named != (s.header != nil) || !named && !strings.HasPrefix(one.Path, s.dir) {
						t.Errorf("the file is %q", one.Path)
					}
				}
				if len(ids) == 0 && said.Idle == "" {
					t.Errorf("none, and not why: %s", a.body)
				}
				return ids
			}

			s.header = http.Header{filenames.Header: {"1"}}
			said := logged(t, func() {
				for range 2 {
					if ids := claim(1); len(ids) != 1 || !good[ids[0]] {
						t.Errorf("handed out %v, want one of %v", ids, good)
					}
				}
				for range 2 {
					if ids := claim(3); len(ids) != 0 {
						t.Errorf("handed out %v, and only files without a name are left", ids)
					}
				}
			})
			if n := storetest.Count(t, s.st, `SELECT count(*) FROM `+c.table+` WHERE lastclaimedat IS NOT NULL OR claimedat IS NOT NULL OR attempts > 0`); n != 2 {
				t.Errorf("%d titles are noted as handed out, want the two", n)
			}
			if strings.Contains(said, "Caf") || strings.Contains(said, s.dir) {
				t.Errorf("the log says a file: %s", said)
			}
			for id := range odd {
				if c.id == "source" {
					if err := s.st.Pool().QueryRow(t.Context(), `SELECT id FROM com_nalet_katalog_itemsources WHERE item_id = $1`, id).Scan(&id); err != nil {
						t.Fatal(err)
					}
				}
				if n := strings.Count(said, id); n != 1 {
					t.Errorf("the log says %s %d times", id, n)
				}
			}

			s.header = nil
			if ids := claim(3); len(ids) != 3 || !odd[ids[0]] || !odd[ids[1]] || !odd[ids[2]] {
				t.Errorf("with full paths %v are handed out, want three of the others", ids)
			}
		})
	}
}
