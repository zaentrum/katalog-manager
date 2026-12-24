package itemactions

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A package step made only to say that its title waits for a subtitle file is
// no packaging under way: packageItem enqueues the title as it would without
// the step, alone and with its series.
func TestAStepThatOnlySaysAWaitKeepsNoPackagingAway(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.AddItem(t, st, series, "series", "A Series", "")
	storetest.AddItem(t, st, episode1, "episode", "Pilot", series)
	for _, id := range []string{"m1", episode1} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES (gen_random_uuid()::varchar, $1::varchar, '/media/' || $1::varchar, true)`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
			VALUES (gen_random_uuid()::varchar, $1, 'transcode', 'skipped')`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, modifiedat, details)
			VALUES (gen_random_uuid()::varchar, $1, 'package', 'pending', NULL, 'waits_for=storage record=item.json')`, id)
	}
	b := &fakeBus{}
	svc := New(st, config.Config{}, processing.New(st.Pool()), nil)
	svc.events = b
	ctx := context.Background()

	res, err := svc.PackageItem(ctx, "m1")
	if err != nil || *res.AlreadyActive || *res.Status != "pending" {
		t.Errorf("package a title that only waits for a file: %+v, %v", res, err)
	}
	if got := b.take(); got != events.TopicAnalyzed+" m1 movie transcode package" {
		t.Errorf("sent %q, want the transcoder's trigger for m1", got)
	}
	res, err = svc.PackageItem(ctx, series)
	if err != nil || res.EpisodesEnqueued == nil || *res.EpisodesEnqueued != 1 {
		t.Errorf("package a series with an episode that only waits for a file: %+v, %v", res, err)
	}
	if got := b.take(); got != events.TopicAnalyzed+" "+episode1+" episode transcode package" {
		t.Errorf("sent %q, want the transcoder's trigger for the episode", got)
	}
}
