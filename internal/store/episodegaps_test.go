package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C40: a new day, at 00:00 UTC, makes an episode missing without anything
// being read.
func TestK_C40_ADayMakesAnEpisodeMissing(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "s1", "series", "Pellam Bay", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', 's1', 'tmdb', '20')`)
	if err := st.SaveEpisodeList(ctx, "s1", "20", false, []store.ListedEpisode{
		{Season: 1, Episode: 1, Title: "Arrival", AirDate: "2026-12-27"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := func(now string) (int32, bool) {
		when, err := time.Parse(time.RFC3339, now)
		if err != nil {
			t.Fatal(err)
		}
		st.SetClock(func() time.Time { return when })
		g, err := st.SeriesGapsOf(ctx, []string{"s1"})
		if err != nil {
			t.Fatal(err)
		}
		l, err := st.EpisodeListsOf(ctx, []string{"s1"})
		if err != nil {
			t.Fatal(err)
		}
		page, err := st.EpisodeGaps(ctx, store.GapFilter{}, store.GapOrder{}, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		if g["s1"].Gaps == nil || page.Total != *g["s1"].Gaps {
			t.Fatalf("%s: the list of all has %d, the series %v", now, page.Total, g["s1"].Gaps)
		}
		return *g["s1"].Gaps, l["s1"].Absent[0].Aired
	}
	// Late on the day it airs, and that day in a zone far to the east.
	for _, now := range []string{"2026-12-27T23:59:59Z", "2026-12-28T11:00:00+13:00"} {
		if n, aired := at(now); n != 0 || aired {
			t.Errorf("%s: %d missing, aired %t; want none, not aired", now, n, aired)
		}
	}
	for _, now := range []string{"2026-12-28T00:00:00Z", "2026-12-27T13:00:00-11:00"} {
		if n, aired := at(now); n != 1 || !aired {
			t.Errorf("%s: %d missing, aired %t; want 1, aired", now, n, aired)
		}
	}
}
