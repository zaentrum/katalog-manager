package rest

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change 6.C27: createdat is when an item was added, by which the newest added
// are listed, and a series' reset leaves it.
func TestASeriesResetKeepsTheDateAnEpisodeWasAdded_6_C27(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "Season 1", "s1")
	storetest.AddItem(t, st, "direct", "episode", "Under its series", "s1")
	storetest.AddItem(t, st, "seasonal", "episode", "Under its season", "n1")
	for _, id := range []string{"direct", "seasonal"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1::varchar, $1::varchar, '/media/' || $1::varchar || '.mkv', true)`, id)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET createdat = '2020-01-02 03:04:05'`)

	h, iss := serverWith(t, st, testConfig(t.TempDir()), &sent{})
	w := do(h, http.MethodPost, "/api/analyze/series/s1/reset", "", iss.Service(t, "zaentrum-manager"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"episodes":2`) {
		t.Fatalf("reset: %d %s, want 200 with 2 episodes", w.Code, w.Body.String())
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items
		WHERE createdat <> '2020-01-02 03:04:05'`); n != 0 {
		t.Errorf("%d items' added dates rewritten, want 0", n)
	}
}
