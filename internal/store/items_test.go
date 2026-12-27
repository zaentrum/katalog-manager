package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Episodes of one creation date are listed by their id, so that pages read by
// offset give each of them once.
func TestEpisodesOfOneCreationDateArePagedOnceEach(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_items AS SELECT id, createdat, createdby, modifiedat,
		modifiedby, type, title, sorttitle, year, description, rating, durationms, parent_id, seasonnumber,
		episodenumber, tagline, NULL::varchar AS posterurl, NULL::varchar AS backdropurl, NULL::bigint AS runtimemin,
		NULL::varchar AS yeartext FROM com_nalet_katalog_items`)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	// Put in out of the order of their ids; one is newer than the rest.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, createdat, modifiedat)
		SELECT 'e' || lpad((n * 7 % 900)::text, 3, '0'), 'episode', 'Part', 's1', timestamp '2026-01-01', now()
		FROM generate_series(0, 899) n`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET createdat = timestamp '2026-01-02' WHERE id = 'e500'`)
	want := []string{"e500"}
	for n := range 900 {
		if n != 500 {
			want = append(want, fmt.Sprintf("e%03d", n))
		}
	}
	series, episode := "s1", "episode"
	var got []string
	for offset := 0; offset < len(want); offset += 200 {
		rows, err := st.ListItems(context.Background(), store.ItemFilter{
			Type: &episode, SeriesID: &series, Limit: 200, Offset: int32(offset)})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			got = append(got, r.ID)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%d episodes in the pages, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("episode %d of the pages is %s, want %s", i, got[i], want[i])
		}
	}
}
