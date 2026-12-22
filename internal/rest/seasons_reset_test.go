package rest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series' reset leaves out a disc image and an episode without a file. Of an
// episode with a file it brings back a step that did not apply too: nothing
// else does.
func TestAResetOfASeriesLeavesWhatCannotRun(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "file", "episode", "With a file", "n1")
	storetest.AddItem(t, st, "disc", "episode", "A disc image", "n1")
	storetest.AddItem(t, st, "nofile", "episode", "Without a file", "s1")
	all := []string{"file", "disc", "nofile"}
	for _, id := range all {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, error) VALUES
			(gen_random_uuid()::varchar, $1, 'chromaprint', 'failed', 'why'),
			(gen_random_uuid()::varchar, $1, 'silence', 'not_applicable', 'why')`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source)
			VALUES (gen_random_uuid()::varchar, $1, 'intro', 0, 1000, 'chromaprint')`, id)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES
		('a1', 'file', '/media/file.mkv', true), ('a2', 'disc', '/media/disc.ISO', true)`)

	h, iss := server(t, st, testConfig(t.TempDir()))
	w := do(h, http.MethodPost, "/api/analyze/series/s1/reset", "", iss.Service(t, "zaentrum-manager"))
	var body map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	if body["episodes"] != 1.0 || body["stepsReset"] != 2.0 || body["segmentsPurged"] != 1.0 || body["originalsDeleted"] != nil {
		t.Errorf("the reset: %v", body)
	}
	for _, id := range all {
		var chromaprint, silence string
		var marks int
		if err := st.Pool().QueryRow(t.Context(), `SELECT
			(SELECT status FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'chromaprint'),
			(SELECT status FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'silence'),
			(SELECT count(*) FROM com_nalet_katalog_mediasegments WHERE item_id = $1)`, id).Scan(&chromaprint, &silence, &marks); err != nil {
			t.Fatal(err)
		}
		want, wantSilence, left := "failed", "not_applicable", 1
		if id == "file" {
			want, wantSilence, left = "pending", "pending", 0
		}
		if chromaprint != want || silence != wantSilence || marks != left {
			t.Errorf("%s: chromaprint %s, silence %s, %d marks; want %s, %s, %d", id, chromaprint, silence, marks, want, wantSilence, left)
		}
	}
}
