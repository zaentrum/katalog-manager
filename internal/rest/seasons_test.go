package rest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series' reset resets every episode of it once, under it or under a season
// of it, and leaves as they are those it left before: one another episode's
// file covers, and one whose original is being deleted or was deleted after
// packaging.
func TestAResetOfASeriesReachesTheEpisodesUnderItsSeasons(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "direct", "episode", "Under its series", "s1")
	for _, id := range []string{"seasonal", "covered", "retiring", "retired"} {
		storetest.AddItem(t, st, id, "episode", id, "n1")
	}
	storetest.AddItem(t, st, "s2", "series", "Another Series", "")
	storetest.AddItem(t, st, "n2", "season", "Season 1", "s2")
	storetest.AddItem(t, st, "elsewhere", "episode", "Of another series", "n2")
	all := []string{"direct", "seasonal", "covered", "retiring", "retired", "elsewhere"}
	for _, id := range all {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
			VALUES (gen_random_uuid()::varchar, $1, 'chromaprint', 'done')`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source)
			VALUES (gen_random_uuid()::varchar, $1, 'intro', 0, 1000, 'chromaprint')`, id)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES
		('a1', 'direct', '/media/direct.mkv', true), ('a2', 'seasonal', '/media/seasonal.mkv', true),
		('a3', 'retiring', '/media/retiring.mkv', true), ('a4', 'elsewhere', '/media/elsewhere.mkv', true)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, retireeventid, retireeventat)
		VALUES ('s-retiring', 'retiring', 'retiring.mkv', 1, 'retiring', 'ev-1', '2026-10-06 10:00:00+00'),
		       ('s-retired', 'retired', 'retired.mkv', 1, 'deleted', 'ev-2', '2026-10-06 11:00:00+00')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = 's-retiring' WHERE id = 'a3'`)
	// The link alone: Link would rewrite the covered episode's steps.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'seasonal' WHERE id = 'covered'`)

	h, iss := server(t, st, testConfig(t.TempDir()))
	w := do(h, http.MethodPost, "/api/analyze/series/s1/reset", "", iss.Service(t, "zaentrum-manager"))
	var body map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	if body["episodes"] != 2.0 || body["stepsReset"] != 2.0 || body["segmentsPurged"] != 2.0 || body["originalsDeleted"] != 2.0 ||
		body["message"] != "2 episodes are left as they are: their originals were deleted after packaging (the last: event ev-2, "+
			"2026-10-06T11:00:00Z), and the analyzer reads the original" {
		t.Errorf("the reset: %v", body)
	}
	for _, id := range all {
		reset := id == "direct" || id == "seasonal"
		steps := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND status = 'pending'`, id)
		marks := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_mediasegments WHERE item_id = $1`, id)
		if reset && (steps != 1 || marks != 0) {
			t.Errorf("%s is not reset: %d steps pending, %d marks", id, steps, marks)
		}
		if !reset && (steps != 0 || marks != 1) {
			t.Errorf("%s is reset: %d steps pending, %d marks", id, steps, marks)
		}
	}
}
