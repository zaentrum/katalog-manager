package itemactions

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The place asked for a better file is the title's once the file is its own.
func TestL_C22_AFileThatReplacesAnotherHoldsThePlaceAskedForIt(t *testing.T) {
	f, _ := newStored(t)
	p, err := storageops.New(f.st, f.cfg).TakePlace(asOperator,
		storageops.Wanted{ItemID: bunny, Use: storageops.UseReplace, Bytes: 5000, Promise: true, By: operator})
	if err != nil || p.ID == "" {
		t.Fatalf("the place is %+v, %v", p, err)
	}
	places := func(want string) {
		t.Helper()
		var got string
		if err := f.st.Pool().QueryRow(asOperator, `SELECT string_agg(concat_ws(' ', id = $1, item_id, COALESCE(askedfor, 'its steps'), bytes), ', ')
			FROM com_nalet_katalog_storageplaces`, p.ID).Scan(&got); err != nil || got != want {
			t.Errorf("promised is %s, %v; want %s", got, err, want)
		}
	}
	places("t " + bunny + " replace 15000")
	// What was promised to its steps before is of the old file.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, bytes, askedby)
		SELECT 'old', storage_id, item_id, 2000, 'katalog-manager' FROM com_nalet_katalog_storageplaces`)
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny,
		Path: f.write(t, "fast/.work/replace/Big Buck Bunny.mov", 5000)})
	if err != nil || !res.Replaced {
		t.Fatalf("%+v, %v", res, err)
	}
	places("t " + bunny + " its steps 10000")
}
