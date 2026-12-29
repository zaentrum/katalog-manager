package storageops

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func (r *rig) pass(name, to string) (*Shown, error) {
	return r.Update(context.Background(), name, store.StorageChange{FinishedTo: &to}, "admin")
}

// What the field may name, and that the set has it at once.
func TestL_C31_WhereAStoragesFinishedTitlesGo(t *testing.T) {
	r := newRig(t)
	r.add("fast")
	r.add("archive")
	refuses := func(name, to, code string) {
		t.Helper()
		_, err := r.pass(name, to)
		refused(t, name+" to "+to, err, code)
		_, err = r.PassPlan(context.Background(), name, to)
		refused(t, "the plan of "+name+" to "+to, err, code)
	}
	refuses("media", "media", storage.RefusedNotFound)
	refuses("media", "none", storage.RefusedNotFound)
	refuses("media", "", storage.RefusedNotFound)
	refuses("none", "media", storage.RefusedNotFound)

	is, err := r.pass("media", "fast")
	if err != nil || is.FinishedTo != "fast" || is.Passing == nil || r.set.Named("media").FinishedTo != "fast" {
		t.Fatalf("%+v, %v", is, err)
	}
	refuses("archive", "media", storage.RefusedPassesOn)
	refuses("fast", "archive", storage.RefusedPassesOn)
	refuses("fast", "media", storage.RefusedPassesOn)
	if _, err := r.pass("archive", "fast"); err != nil {
		t.Errorf("a second one to fast: %v", err)
	}

	// Another field changes nothing of it.
	seven := 7
	if is, err := r.Update(context.Background(), "media", store.StorageChange{LeaveFree: &seven}, "admin"); err != nil || is.FinishedTo != "fast" {
		t.Errorf("after leaveFree: %+v, %v", is, err)
	}
	if err := r.Remove(context.Background(), "fast", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, d := range r.set.All() {
		if d.FinishedTo != storage.Stay {
			t.Errorf("%s names one that was taken out: %s", d.Name, d.FinishedTo)
		}
	}
}

// A storage that is away may be named, and be set back.
func TestL_C31_AStorageThatIsAwayIsNamed(t *testing.T) {
	r := newRig(t)
	r.add("fast")
	defer r.Stall(r.fast)()
	for _, c := range [][2]string{{"media", "fast"}, {"media", "stay"}, {"fast", "media"}, {"fast", "stay"}} {
		if is, err := r.pass(c[0], c[1]); err != nil || is.FinishedTo != c[1] {
			t.Errorf("%s to %s: %+v, %v", c[0], c[1], is, err)
		}
	}
}

// What the change would have go is said before it.
func TestL_C31_WhatTheChangeWouldHaveGo(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.add("fast")
	for _, id := range []string{m1, m2} {
		storetest.AddItem(t, r.st, id, "movie", "Sintel", "")
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recordedat)
			VALUES ($1, $1, 'x.mkv', $2, 'present', now())`, id, 100*gb)
	}
	storetest.AddItem(t, r.st, x1, "album", "Songs", "") // no title that moves
	plan := func(want PassPlan) {
		t.Helper()
		if p, err := r.PassPlan(ctx, "media", "fast"); err != nil || *p != want {
			t.Errorf("%+v, %v, want %+v", p, err, want)
		}
	}
	// 500 GB are free, and 50 of them are left so.
	plan(PassPlan{To: "fast", Titles: 2, Bytes: 200 * gb, Free: 500 * gb, Fits: true})
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, askedfor, bytes, askedby) VALUES ('p', $1, 'new', $2, 'x')`,
		r.set.Named("fast").ID, 251*gb)
	plan(PassPlan{To: "fast", Titles: 2, Bytes: 200 * gb, Free: 500 * gb})
	if p, err := r.PassPlan(ctx, "media", "stay"); err != nil || p != nil {
		t.Errorf("with stay: %+v, %v", p, err)
	}
	if r.set.Named("media").FinishedTo != storage.Stay {
		t.Error("the plan changes the storage")
	}
	// It may be done all the same.
	if is, err := r.pass("media", "fast"); err != nil || *is.Passing != (store.Passing{ToGo: 2}) {
		t.Errorf("%+v, %v", is, err)
	}
}
