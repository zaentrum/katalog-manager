package itemactions

import (
	"context"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// bothForms makes a series whose episodes stand in both forms: "direct" under
// the series, and under a season of it every other one of ids. A second series
// has a season and an episode of its own, "elsewhere", which no action of the
// first reaches.
func bothForms(t *testing.T, st *store.Store, ids ...string) {
	t.Helper()
	storetest.AddItem(t, st, series, "series", "A Series", "")
	storetest.AddItem(t, st, "season", "season", "Season 2", series)
	storetest.AddItem(t, st, "direct", "episode", "Under its series", series)
	for _, id := range ids {
		storetest.AddItem(t, st, id, "episode", id, "season")
	}
	storetest.AddItem(t, st, "other", "series", "Another Series", "")
	storetest.AddItem(t, st, "otherseason", "season", "Season 1", "other")
	storetest.AddItem(t, st, "elsewhere", "episode", "Of another series", "otherseason")
}

// file gives the item its primary file.
func file(t *testing.T, st *store.Store, item, path string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES (gen_random_uuid()::varchar, $1, $2, true)`, item, path)
}

// Packaging a series enqueues every episode of it once, under it or under a
// season of it, and leaves those it left before: one without a file, one
// whose file is a disc image, one whose transcode or package is busy or done,
// one whose original is being deleted or was deleted after packaging, and one
// another episode's file covers.
func TestPackagingASeriesReachesTheEpisodesUnderItsSeasons(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	bothForms(t, st, "seasonal", "nofile", "disc", "busy", "packaged", "retiring", "retired", "covered")
	for _, id := range []string{"direct", "seasonal", "busy", "packaged", "retiring", "elsewhere"} {
		file(t, st, id, "/media/"+id+".mkv")
	}
	file(t, st, "disc", "/media/disc.iso")
	steps := processing.New(st.Pool())
	if err := steps.Upsert(ctx, "busy", "transcode", processing.StatusInProgress, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := steps.Upsert(ctx, "packaged", "package", processing.StatusDone, nil, nil); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, retireeventid, retireeventat)
		VALUES ('s-retiring', 'retiring', 'retiring.mkv', 1, 'retiring', 'ev-1', now()),
		       ('s-retired', 'retired', 'retired.mkv', 1, 'deleted', 'ev-2', now())`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = 's-retiring' WHERE item_id = 'retiring'`)
	if _, err := library.Link(ctx, st.Pool(), "seasonal", "covered"); err != nil {
		t.Fatal(err)
	}
	b := &fakeBus{}
	svc := New(st, config.Config{}, steps, nil)
	svc.events = b

	res, err := svc.PackageItem(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if *res.EpisodesEnqueued != 2 || *res.EpisodesTotal != 9 {
		t.Errorf("package the series: %d enqueued of %d; want 2 of 9", *res.EpisodesEnqueued, *res.EpisodesTotal)
	}
	want := events.TopicAnalyzed + " direct episode transcode package; " + events.TopicAnalyzed + " seasonal episode transcode package"
	if got := b.take(); got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
	for id, want := range map[string]string{
		"direct": "pending sent=true retry=false -", "seasonal": "pending sent=true retry=false -",
		"nofile": "none", "disc": "none", "busy": "in_progress sent=false retry=false -", "packaged": "none",
		"retiring": "none", "retired": "none", "elsewhere": "none",
		"covered": "not_applicable sent=false retry=false " + processing.CoveredReason("seasonal"),
	} {
		if got := transcode(t, st, id); got != want {
			t.Errorf("%s's transcode: %q, want %q", id, got, want)
		}
	}
	// Again: nothing is left to enqueue.
	res, err = svc.PackageItem(ctx, series)
	if err != nil || *res.EpisodesEnqueued != 0 || !strings.HasPrefix(*res.Message, "Nothing to enqueue") || b.take() != "" {
		t.Errorf("package the series again: %+v, %v", res, err)
	}
}

// Validating a series checks every episode of it once, under it or under a
// season of it.
func TestValidatingASeriesChecksTheEpisodesUnderItsSeasons(t *testing.T) {
	st := storetest.Open(t)
	bothForms(t, st, "seasonal", "nofile")
	dir := t.TempDir()
	for _, id := range []string{"direct", "seasonal", "elsewhere"} {
		file(t, st, id, dir+"/"+id+".mkv") // none of them is there
	}
	svc := New(st, config.Config{PackagesRoot: dir}, processing.New(st.Pool()), nil)
	res, err := svc.ValidateItem(context.Background(), series)
	if want := "0 ok, 0 not packaged, 0 stale, 2 source missing, 0 codec mismatch, 0 with findings (of 3 episodes)"; err != nil ||
		res.Message != want {
		t.Errorf("validate the series: %q, %v; want %q", res.Message, err, want)
	}
}
