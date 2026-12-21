package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series counts the episodes of all its seasons, each once, those directly
// under it and those under a season; a season its own; other types none. A
// title with a file counts the tracks its tracks field lists, and 0 while it
// has none; a series, a season and an album have no tracks. A list counts
// each of its items.
func TestItemCounts(t *testing.T) {
	st := filmWithTracks(t) // m1: 4 tracks; s1: a series
	storetest.AddItem(t, st, "n1", "season", "Season 1", "s1")
	storetest.AddItem(t, st, "n2", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "e1", "episode", "One", "n1")
	storetest.AddItem(t, st, "e2", "episode", "Two", "n1")
	storetest.AddItem(t, st, "e3", "episode", "Three", "n2")
	storetest.AddItem(t, st, "e4", "episode", "Under the series", "s1")
	storetest.AddItem(t, st, "s2", "series", "An Empty Series", "")
	storetest.AddItem(t, st, "m2", "movie", "A Film without Tracks", "")
	storetest.AddItem(t, st, "a1", "album", "An Album", "")
	storetest.AddItem(t, st, "t1", "track", "A Song", "a1")
	if _, err := st.RecordSourceTracks(context.Background(), "e1", map[string][]model.SourceTrack{
		"audio": {{Kind: "audio", Ordinal: 0}},
	}); err != nil {
		t.Fatal(err)
	}

	const fields = `{ id episodeCount trackCount }`
	for id, want := range map[string]string{
		"s1": `{"id":"s1","episodeCount":4,"trackCount":null}`,
		"s2": `{"id":"s2","episodeCount":0,"trackCount":null}`,
		"n1": `{"id":"n1","episodeCount":2,"trackCount":null}`,
		"n2": `{"id":"n2","episodeCount":1,"trackCount":null}`,
		"m1": `{"id":"m1","episodeCount":null,"trackCount":4}`,
		"m2": `{"id":"m2","episodeCount":null,"trackCount":0}`,
		"e1": `{"id":"e1","episodeCount":null,"trackCount":1}`,
		"a1": `{"id":"a1","episodeCount":null,"trackCount":null}`,
		"t1": `{"id":"t1","episodeCount":null,"trackCount":0}`,
	} {
		if got := query(t, st, `{ item(id: "`+id+`") `+fields+` }`); got != `{"item":`+want+`}` {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}

	// The count is the number of rows the list gives.
	if got := query(t, st, `{ item(id: "m1") { tracks { ordinal } } }`); strings.Count(got, `"ordinal"`) != 4 {
		t.Errorf("the tracks of m1: %s", got)
	}

	list := query(t, st, `{ items `+fields+` }`)
	for _, want := range []string{
		`{"id":"s1","episodeCount":4,"trackCount":null}`,
		`{"id":"n1","episodeCount":2,"trackCount":null}`,
		`{"id":"m1","episodeCount":null,"trackCount":4}`,
		`{"id":"m2","episodeCount":null,"trackCount":0}`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the list has no %s: %s", want, list)
		}
	}

	// Without migration 037 nobody knows how many tracks a title has.
	base := storetest.OpenBase(t)
	withItemView(t, base)
	storetest.AddItem(t, base, "m1", "movie", "A Film", "")
	if got := query(t, base, `{ item(id: "m1") `+fields+` }`); got != `{"item":{"id":"m1","episodeCount":null,"trackCount":null}}` {
		t.Errorf("without 037: %s", got)
	}
}
