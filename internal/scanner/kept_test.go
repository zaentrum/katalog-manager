package scanner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What a scan makes of a file is kept on the storage the file lies on.
func TestL_C21_WhatAScanMakesIsKeptWhereItsFileLies(t *testing.T) {
	v := newV2(t)
	two := storagetest.New(t, v.st, &v.cfg, t.TempDir()+"/fast")
	s := New(v.st, v.cfg, processing.New(v.st.Pool()), nil)
	for top, want := range map[string]string{two.Media: "", two.Fast: storagetest.FastID} {
		path := writeTo(t, top, ".work/incoming/"+bunny)
		id, err := s.newItem(context.Background(), path, "movie", "Big Buck Bunny", nil, nil, nil, nil, int64(len(".work/incoming/"+bunny)), true, "", false)
		if err != nil || id == "" {
			t.Fatalf("%q, %v", id, err)
		}
		if on, err := store.StorageOf(context.Background(), v.st.Pool(), id); err != nil || on != want {
			t.Errorf("the film of %s is kept on %q, %v; want %q", path, on, err, want)
		}
	}
}

// The original of a title of another storage may be the only one there is: with
// the title's own gone it is no copy, and the scan says where it belongs. Beside
// its own it is one.
func TestL_C21_AnOriginalOnAnotherStorageIsNoCopyWhereItsOwnIsGone(t *testing.T) {
	v := newV2(t)
	two := storagetest.New(t, v.st, &v.cfg, t.TempDir()+"/fast")
	f := &legacy{st: v.st, root: v.cfg.ArrivalsRoot, s: New(v.st, v.cfg, processing.New(v.st.Pool()), nil)}
	if _, err := f.st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	setSettle(t, f.st, "0")
	writeTo(t, f.root, bunny)
	if _, files := f.scanned(t, "movies"); files != "added added "+bunny {
		t.Fatalf("the first scan lists\n%s", files)
	}
	// Its title is kept on fast, and the file was moved here by hand.
	own := filepath.Join(two.Fast, ".work/incoming", bunny)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, storagetest.FastID)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $1`, own)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1`, own)
	lists := func(what, kind, reason string) {
		t.Helper()
		job, err := f.s.TriggerLibrary(context.Background(), "movies", model.ScanByAdmin("anna"))
		if err != nil {
			t.Fatal(err)
		}
		ended(t, f.st, job)
		files, _, err := f.st.ScanFiles(context.Background(), store.ScanFileFilter{Scan: job, AtOnce: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range files {
			if x.Outcome == "passed" && x.Kind == kind && x.Path == bunny && x.Reason != nil && *x.Reason == reason && x.ItemID != nil {
				return
			}
		}
		t.Errorf("%s: the scan does not list it as %s, but %s", what, kind, listed(t, f.st, job))
	}
	folder := filepath.Join(two.Fast, ".work/incoming")
	lists("its own gone", "wrong-storage", "This title is kept on the storage “fast”. Put the file into its folder “"+folder+"”.")
	writeTo(t, folder, bunny)
	lists("its own there", "copy", "This is a copy of a file the library already has.")
	back := two.Stall(two.Fast)
	two.Ask(t)
	lists("its own not known", "wrong-storage", "This title is kept on the storage “fast”. Put the file into its folder “"+folder+"”.")
	back()
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, own); n != 1 ||
		storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`) != 1 {
		t.Error("the title follows the file, or another was made of it")
	}
}
