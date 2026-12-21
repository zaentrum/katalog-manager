package retry

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A failed step names the series of its title: of an episode under its series
// or under a season of it, and of a season; none for a title of none.
func TestAFailedStepNamesItsSeries(t *testing.T) {
	st := storetest.Open(t)
	add := func(id, typ, title, parent string) {
		t.Helper()
		storetest.AddItem(t, st, id, typ, title, parent)
		put(t, st, id, "transcode", "failed", "")
	}
	add("s1", "series", "A Series", "")
	add("direct", "episode", "Under its series", "s1")
	add("n1", "season", "Season 2", "s1")
	add("seasonal", "episode", "Under its season", "n1")
	add("loose", "season", "A season of no series", "")
	add("ofloose", "episode", "Of a season of no series", "loose")
	add("none", "episode", "Of no series", "")
	add("m1", "movie", "A Film", "")

	o, err := newService(t, st, &bus{}).Overview(context.Background(), "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range o.Failed {
		series := "-"
		if f.SeriesID != nil && f.SeriesTitle != nil {
			series = *f.SeriesID + " " + *f.SeriesTitle
		} else if f.SeriesID != nil || f.SeriesTitle != nil {
			series = "half"
		}
		got[f.ItemID] = series
	}
	for id, want := range map[string]string{
		"direct": "s1 A Series", "seasonal": "s1 A Series", "n1": "s1 A Series",
		"s1": "-", "loose": "-", "ofloose": "-", "none": "-", "m1": "-",
	} {
		if got[id] != want {
			t.Errorf("%s: series %q, want %q", id, got[id], want)
		}
	}
}
