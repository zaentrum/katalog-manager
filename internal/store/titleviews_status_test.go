package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C33: a title whose steps are all skipped or not applicable is
// NOT_APPLICABLE, not WAITING, and such an episode does not hold its series
// back from DONE; a title with steps that wait, and one without a step, stay
// WAITING. Without a view the CSV's status and overallStatus are the view's
// word, as before.
func TestK_C33_ATitleWhoseStepsDoNotApplyIsNotWaiting(t *testing.T) {
	st := openTitles(t)
	storetest.StatusView(t, st)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, seasonnumber, episodenumber,
		createdat, modifiedat) VALUES
		('na', 'movie', 'A', NULL, NULL, NULL, now(), now()),
		('wait', 'movie', 'B', NULL, NULL, NULL, now(), now()),
		('none', 'movie', 'C', NULL, NULL, NULL, now(), now()),
		('other', 'album', 'D', NULL, NULL, NULL, now(), now()),
		('done', 'series', 'E', NULL, NULL, NULL, now(), now()),
		('done-1', 'episode', 'E', 'done', 1, 1, now(), now()),
		('done-0', 'episode', 'E', 'done', 0, 1, now(), now()),
		('open', 'series', 'F', NULL, NULL, NULL, now(), now()),
		('open-1', 'episode', 'F', 'open', 1, 1, now(), now()),
		('open-2', 'episode', 'F', 'open', 1, 2, now(), now()),
		('never', 'series', 'G', NULL, NULL, NULL, now(), now()),
		('never-1', 'episode', 'G', 'never', 1, 1, now(), now()),
		('empty', 'series', 'H', NULL, NULL, NULL, now(), now())`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES
		('1', 'na', 'analyze', 'skipped'), ('2', 'na', 'package', 'not_applicable'),
		('3', 'wait', 'analyze', 'skipped'), ('4', 'wait', 'package', 'pending'),
		('5', 'other', 'package', 'skipped'),
		('6', 'done-1', 'package', 'done'), ('7', 'done-0', 'package', 'not_applicable'),
		('8', 'open-1', 'package', 'done'),
		('9', 'never-1', 'package', 'skipped'),
		('10', 'empty', 'enrich', 'not_applicable')`)

	ids := []string{"na", "wait", "none", "other", "done-0", "open-2", "done", "open", "never", "empty"}
	statuses, err := st.StatusesOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"na": "NOT_APPLICABLE", "wait": "WAITING", "none": "WAITING",
		"other": "NOT_APPLICABLE", "done-0": "NOT_APPLICABLE", "open-2": "WAITING"} {
		if statuses[id] != want {
			t.Errorf("%s: %q, want %q", id, statuses[id], want)
		}
	}
	numbers, err := st.SeriesNumbersOf(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"done": "DONE", "open": "WAITING", "never": "NOT_APPLICABLE",
		"empty": "NOT_APPLICABLE"} {
		if numbers[id].Status != want {
			t.Errorf("%s: %q, want %q", id, numbers[id].Status, want)
		}
	}

	csv := func(view string) []string {
		t.Helper()
		var rows []string
		err := st.EachTitle(ctx, store.TitleFilter{View: view}, store.TitleOrder{Sort: store.TitlesByTitle}, func() {},
			func(r store.TitleRecord) error {
				status := "none"
				if r.Status != nil {
					status = *r.Status
				}
				rows = append(rows, r.ID+" "+status)
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for view, want := range map[string][]string{
		store.ViewMovies: {"na NOT_APPLICABLE", "wait WAITING", "none WAITING"},
		store.ViewOther:  {"other NOT_APPLICABLE"},
		store.ViewSeries: {"done DONE", "open WAITING", "never NOT_APPLICABLE", "empty NOT_APPLICABLE"},
	} {
		if got := csv(view); !slices.Equal(got, want) {
			t.Errorf("the CSV of %s: %v, want %v", view, got, want)
		}
	}
	// The view's own word, which the list without a view and overallStatus say.
	if got := csv(""); !slices.Contains(got, "na pending") || !slices.Contains(got, "wait queued") {
		t.Errorf("the CSV without a view: %v", got)
	}
	o, err := st.OverallStatusByItem(ctx, "na")
	if err != nil || o == nil || o.OverallStatus == nil || *o.OverallStatus != "pending" {
		t.Errorf("overallStatus: %+v %v", o, err)
	}
}
