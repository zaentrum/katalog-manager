package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C49: the marks a worker looked up are written only while the title, an
// episode's series, has the match they were looked up by: the one of the
// revision its record named, or, of a worker that names none, one made before
// the worker's step began. The marks of the file are written all the same.
func TestKC49MarksLookedUpByAnotherMatchAreLeftOut(t *testing.T) {
	const tidb, black = "intro 10 tidb", "credits 700 blackframe"
	for _, typ := range []string{"movie", "episode"} {
		t.Run(typ, func(t *testing.T) {
			st := storetest.Open(t)
			h, iss := server(t, st, v2Config(t.TempDir()))
			worker, admin := iss.Service(t, "zaentrum-manager"), iss.Admin(t)
			of := "t1" // whose match it is
			storetest.AddItem(t, st, "t1", "movie", "A Film", "")
			if typ == "episode" {
				of = "s1"
				storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 't1'`)
				storetest.AddItem(t, st, "s1", "series", "A Series", "")
				storetest.AddItem(t, st, "n1", "season", "Season 1", "s1")
				storetest.AddItem(t, st, "t1", "episode", "An Episode", "n1")
			}
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
				VALUES ('a1', 't1', '/media/a.mkv', true)`)
			match := func(tmdb int) {
				t.Helper()
				storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, of)
				storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
					VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2)`, of, fmt.Sprint(tmdb))
			}
			revision := func() any {
				t.Helper()
				w := do(h, http.MethodGet, "/api/analyze/items/t1", "", worker)
				var item map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil || w.Code != http.StatusOK {
					t.Fatalf("%d %s %v", w.Code, w.Body, err)
				}
				return item["matchRevision"]
			}
			put := func(what, token string, named any, refused int, want ...string) {
				t.Helper()
				body := map[string]any{"segments": []map[string]any{
					{"kind": "intro", "startMs": 10, "endMs": 40, "source": "tidb"},
					{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}}}
				if named != nil {
					body["matchRevision"] = named
				}
				js, _ := json.Marshal(body)
				w := do(h, http.MethodPut, "/api/segments/items/t1", string(js), token)
				var said struct {
					OfAnotherMatch int `json:"ofAnotherMatch"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &said); err != nil || w.Code != http.StatusOK || said.OfAnotherMatch != refused {
					t.Errorf("%s: %d %s, want %d left out", what, w.Code, w.Body, refused)
				}
				if got := handAndFound(t, st, "t1"); !slices.Equal(got, want) {
					t.Errorf("%s: %v, want %v", what, got, want)
				}
			}
			step := func(status, began string) {
				t.Helper()
				storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = 't1' AND step = 'tidb'`)
				storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, startedat)
					VALUES (gen_random_uuid()::varchar, 't1', 'tidb', $1, now() + $2::interval)`, status, began)
			}

			if got := revision(); got != nil {
				t.Errorf("a title without a match names the revision %v", got)
			}
			put("without a match, none named", worker, nil, 0, tidb, black)

			match(1)
			read := revision()
			if read != 1.0 {
				t.Fatalf("its first match is %v", read)
			}
			put("of the match it has", worker, read, 0, tidb, black)
			match(2)
			put("of the match it had", worker, read, 1, black)
			put("read again", worker, revision(), 0, tidb, black)
			put("an admin's set is the admin's", admin, read, 0, tidb, black)

			step("in_progress", "-1 hour")
			put("none named, begun before the match", worker, nil, 1, black)
			step("in_progress", "1 minute")
			put("none named, begun after it", worker, nil, 0, tidb, black)

			// The end of a look-up by the match it had is none, and that of one by
			// the match it has is.
			ends := func(named any, want string) {
				t.Helper()
				js, _ := json.Marshal(map[string]any{"status": "skipped", "matchRevision": named})
				if w := do(h, http.MethodPut, "/api/analyze/items/t1/steps/tidb", string(js), worker); w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				var got string
				if err := st.Pool().QueryRow(t.Context(), `SELECT status FROM com_nalet_katalog_itemprocessingsteps
					WHERE item_id = 't1' AND step = 'tidb'`).Scan(&got); err != nil || got != want {
					t.Errorf("ended by the match %v the step is %q, want %q: %v", named, got, want, err)
				}
			}
			ends(read, "pending")
			step("in_progress", "0")
			ends(revision(), "skipped")
			step("in_progress", "0")
			ends(nil, "skipped")
			step("in_progress", "0")
			put("of the match it had, while the step runs", worker, read, 1, black)
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
				WHERE item_id = 't1' AND step = 'tidb' AND status = 'pending' AND details = 'new match'`); n != 1 {
				t.Error("marks left out end the look-up")
			}

			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, of)
			put("its match went", worker, 2, 1, black)
		})
	}
}
