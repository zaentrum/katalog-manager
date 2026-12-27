package itemactions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newStored is a catalog of the layout v2 with a second storage, which keeps
// Big Buck Bunny: f.old is the film's file there.
func newStored(t *testing.T) (*replacing, *storagetest.Two) {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/old", PackagesRoot: dir + "/packages", LibraryRoot: dir + "/media",
		WorkRoot: dir + "/media/.work", ArrivalsRoot: dir + "/media/.work/incoming", ExtrasRoot: dir + "/media/.work/extras"}
	two := storagetest.New(t, st, &cfg, dir+"/fast")
	f := &replacing{st: st, cfg: cfg, dir: dir, re: &fakeReencoder{res: graph.ReencodeResult{Titles: 1, Reencoded: 1}}}
	f.svc = New(st, cfg, processing.New(st.Pool()), nil).WithReencoder(f.re)
	f.old = f.write(t, "fast/.work/incoming/Big Buck Bunny.mkv", 1000)
	storetest.AddItem(t, st, bunny, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, storagetest.FastID, bunny)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, librarypath, sizebytes, state)
		VALUES ('0b6c0000-0000-4000-8000-000000000003', $1, 'Big Buck Bunny.mkv', $2, 'Big Buck Bunny.mkv', 1000, 'present')`, bunny, f.old)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-bunny', $1, $2, 1000, true, 'primary', '0b6c0000-0000-4000-8000-000000000003')`, bunny, f.old)
	return f, two
}

// What replaces a title's file lies on the title's storage: its .work/replace is
// taken, a file of another storage is refused and says where it has to be.
func TestL_C21_WhatReplacesAFileLiesOnTheTitlesStorage(t *testing.T) {
	f, two := newStored(t)
	replace := func(rel string) error {
		_, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.write(t, rel, 5000)})
		return err
	}
	for _, rel := range []string{"media/.work/replace/Big Buck Bunny.mov", "media/.work/incoming/Big Buck Bunny.mov"} {
		no := sourceRefusal(t, replace(rel))
		if want := "This title is kept on the storage “fast”. Put the file into its folder “" + two.Fast + "/.work/replace”."; no.Code !=
			"STORAGE_OTHER" || no.Message != want {
			t.Errorf("%s: %s %q, want %q", rel, no.Code, no.Message, want)
		}
		if gone(filepath.Join(f.dir, rel)) {
			t.Errorf("%s is gone", rel)
		}
	}
	link := filepath.Join(two.Fast, ".work/replace/elsewhere")
	if err := os.Symlink(filepath.Join(f.dir, "media/.work/replace"), link); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: link + "/Big Buck Bunny.mov"})
	if no := sourceRefusal(t, err); no.Message != library.OtherStorage {
		t.Errorf("a link to another storage: %q", no.Message)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, f.old); n != 1 {
		t.Fatal("the film plays another file")
	}
	if err := replace("fast/.work/replace/Big Buck Bunny.mov"); err != nil {
		t.Fatalf("from its own storage: %v", err)
	}
	var now string
	if err := f.st.Pool().QueryRow(asOperator, `SELECT path FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny'`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if !library.Within(two.Fast, now) {
		t.Errorf("the film plays %s, which is not on its storage", now)
	}
}
