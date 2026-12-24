package library

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A package step made only to say that its title waits for a subtitle file is
// no work of the pipeline: an adopt is not kept from the title by it, as it is
// by a package the pipeline enqueued.
func TestAStepThatOnlySaysAWaitKeepsNoAdoptAway(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for id, step := range map[string]string{
		"waits":    `NULL, 'waits_for=storage record=item.json'`,
		"enqueued": `now(), NULL`,
	} {
		storetest.AddItem(t, st, id, "movie", "Film "+id, "")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
			VALUES (gen_random_uuid()::varchar, $1, 'transcode', 'done')`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, modifiedat, details)
			VALUES (gen_random_uuid()::varchar, $1, 'package', 'pending', `+step+`)`, id)
	}
	if why, err := busyItem(ctx, st.Pool(), "waits"); err != nil || why != "" {
		t.Errorf("a title that only waits for a file: %q, %v; want it not busy", why, err)
	}
	if why, err := busyItem(ctx, st.Pool(), "enqueued"); err != nil || why == "" {
		t.Errorf("a title whose package waits for the packager: %q, %v; want it busy", why, err)
	}
}
