package rest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series' reset sends the analyzer one event for each episode with
// something to run, as a retry does, and notes the steps as sent.
func TestAResetOfASeriesSendsItsEpisodes(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "direct", "episode", "Under its series", "s1")
	storetest.AddItem(t, st, "seasonal", "episode", "Under its season", "n1")
	storetest.AddItem(t, st, "nosteps", "episode", "Never analyzed", "s1")
	storetest.AddItem(t, st, "nofile", "episode", "Without a file", "s1")
	for _, id := range []string{"direct", "seasonal", "nosteps"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1::varchar, $1::varchar, '/media/' || $1::varchar || '.mkv', true)`, id)
	}
	for _, id := range []string{"direct", "seasonal", "nofile"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, attempts) VALUES
			(gen_random_uuid()::varchar, $1, 'silence', 'done', 1), (gen_random_uuid()::varchar, $1, 'tidb', 'done', 1)`, id)
	}

	bus := &sent{}
	h, iss := serverWith(t, st, testConfig(t.TempDir()), bus)
	if w := do(h, http.MethodPost, "/api/analyze/series/s1/reset", "", iss.Service(t, "zaentrum-manager")); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	var got []string
	for _, m := range bus.msgs {
		got = append(got, m.Topic+" "+m.Event.ItemID+" "+m.Event.Status+" "+m.Event.Type)
	}
	slices.Sort(got)
	want := []string{events.TopicEnriched + " direct retry episode", events.TopicEnriched + " seasonal retry episode"}
	if !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE status = 'pending' AND dispatchedat IS NOT NULL AND item_id IN ('direct', 'seasonal')`); n != 4 {
		t.Errorf("%d steps noted as sent, want 4", n)
	}
}
