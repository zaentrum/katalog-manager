package library

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A title may be kept on a storage another instance made and this one does not
// know yet: that one is away, by its name, and never by its id.
func TestL_C21_AStorageNotKnownYetIsNamed(t *testing.T) {
	const later = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	st := storetest.Open(t)
	dir := t.TempDir()
	cfg := config.Config{LibraryRoot: dir + "/media", WorkRoot: dir + "/media/.work", ArrivalsRoot: dir + "/media/.work/incoming"}
	storagetest.New(t, st, &cfg, dir+"/fast")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ($1, 'archive', false, 5, 'wait')`, later)
	storetest.AddItem(t, st, "m1", "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, later)
	no, err := PathsOf(cfg).Elsewhere(context.Background(), st.Pool(), "m1", dir+"/media/.work/incoming/a.mkv",
		func(p Paths) string { return p.Arrivals })
	if err != nil || no == nil || no.Code != storage.RefusedAway || no.Message != "The storage “archive” is away. Nothing was changed." {
		t.Errorf("%+v, %v", no, err)
	}
	if no, err := PathsOf(cfg).AwayOf(context.Background(), st.Pool(), "m1"); err != nil || no == nil ||
		no.Message != "The storage “archive” is away. Nothing was changed." {
		t.Errorf("what would change its files: %+v, %v", no, err)
	}
	// What has no name at hand has none, and never the words for one not known.
	if no := RefusedAway(storage.There(context.Background(), storage.UnknownRoot(later)+"/movies")); no == nil ||
		no.Message != "The storage of this title is away." {
		t.Errorf("without its name: %+v", no)
	}
}
