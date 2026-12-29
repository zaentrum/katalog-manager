package store_test

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A title deleted by a service from before migration 086, which does not know
// the records, takes them with it.
func TestARemovedMarksRecordGoesWithItsTitle(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_removedmarks (item_id, kind) VALUES ('m1', 'intro')`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'm1'`)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_removedmarks`); n != 0 {
		t.Errorf("%d records left of a title that is gone", n)
	}
}
