package store_test

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series is packaged when it has an episode and every one of them is,
// whether they stand under it, under a season of it, or both.
func TestASeriesIsPackagedByTheEpisodesOfBothForms(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	add := func(id, typ, parent string) {
		t.Helper()
		storetest.AddItem(t, st, id, typ, id, parent)
	}
	packaged := func(id string) {
		t.Helper()
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec)
			VALUES (gen_random_uuid()::varchar, $1::varchar, '/packages/' || $1::varchar, 'hvc1.2.4.L120')`, id)
	}
	// Only seasons, only its own, both, and a season with no episode.
	for _, s := range []string{"seasons", "own", "both", "empty"} {
		add(s, "series", "")
	}
	add("seasons-1", "season", "seasons")
	add("seasons-e1", "episode", "seasons-1")
	add("own-e1", "episode", "own")
	add("both-e1", "episode", "both")
	add("both-1", "season", "both")
	add("both-e2", "episode", "both-1")
	add("empty-1", "season", "empty")
	is := func(want map[string]bool) {
		t.Helper()
		for id, w := range want {
			got, err := st.ItemIsPackaged(ctx, id, "series")
			if err != nil || got != w {
				t.Errorf("%s is packaged: %v, %v; want %v", id, got, err, w)
			}
		}
	}
	packaged("own-e1")
	packaged("both-e1")
	is(map[string]bool{"seasons": false, "own": true, "both": false, "empty": false})
	packaged("seasons-e1")
	packaged("both-e2")
	is(map[string]bool{"seasons": true, "own": true, "both": true, "empty": false})

	// Its episodes counted once each.
	counts, err := st.EpisodeCounts(ctx, []string{"seasons", "own", "both", "empty"})
	if err != nil || len(counts) != 3 || counts["seasons"] != 1 || counts["own"] != 1 || counts["both"] != 2 {
		t.Errorf("the episode counts: %v, %v", counts, err)
	}
}
