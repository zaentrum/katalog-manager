package extras

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An extra lies on its title's storage, and holds the room that was asked for
// it there.
func TestL_C21_AnExtraLiesOnItsTitlesStorage(t *testing.T) {
	f := newFixture(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	f.cfg.LibraryRoot, f.cfg.WorkRoot, f.cfg.ArrivalsRoot, f.cfg.ExtrasRoot = f.dir+"/lib", f.dir+"/lib/.work",
		f.dir+"/lib/.work/incoming", f.dir+"/lib/.work/extras"
	two := storagetest.New(t, f.st, &f.cfg, f.dir+"/fast")
	f.svc = New(f.st, f.cfg, policy, events.ProducerOn(f.w))
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, storagetest.FastID, film)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, askedfor, bytes, askedby)
		VALUES ('p', $1, $2, 'extra', 6000, $3)`, storagetest.FastID, film, admin.Subject)

	other := f.write(t, "lib/.work/extras/trailer.mov", 2000)
	_, err := f.svc.AddExtra(asAdmin(), graph.AddExtraRequest{ItemID: film, Path: other, Kind: "trailer"})
	want := "This title is kept on the storage “fast”. Put the file into its folder “" + two.Fast + "/.work/extras”."
	if no := refusal(t, err); no.Code != "STORAGE_OTHER" || no.Message != want {
		t.Errorf("%s %q, want %q", no.Code, no.Message, want)
	}
	link := filepath.Join(two.Fast, ".work/extras/link.mov")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.AddExtra(asAdmin(), graph.AddExtraRequest{ItemID: film, Path: link, Kind: "trailer"})
	if no := refusal(t, err); no.Message != library.OtherStorage {
		t.Errorf("a link to another storage: %q", no.Message)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras`); n != 0 {
		t.Fatalf("%d extras were taken in", n)
	}

	x := f.add(t, "fast/.work/extras/trailer.mov")
	var place string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT askedfor || ' ' || bytes FROM com_nalet_katalog_storageplaces
		WHERE item_id = $1`, film).Scan(&place); err != nil || place != "extra:"+x.ID+" 4000" {
		t.Errorf("the room held is %q, %v", place, err)
	}
}
