package extras

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newStored is a catalog of the layout v2 with a second storage, which keeps
// the film.
func newStored(t *testing.T) (*fixture, *storagetest.Two) {
	t.Helper()
	f := newFixture(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	f.cfg.LibraryRoot, f.cfg.WorkRoot, f.cfg.ArrivalsRoot, f.cfg.ExtrasRoot = f.dir+"/lib", f.dir+"/lib/.work",
		f.dir+"/lib/.work/incoming", f.dir+"/lib/.work/extras"
	two := storagetest.New(t, f.st, &f.cfg, f.dir+"/fast")
	f.svc = New(f.st, f.cfg, policy, events.ProducerOn(f.w))
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, storagetest.FastID, film)
	return f, two
}

// saysAway holds err to the refusal of the storage fast that is away.
func saysAway(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: done, while its storage is away", what)
	}
	want := storage.RefuseAway("fast")
	if no := refusal(t, err); no.Code != want.Code || no.Message != want.Message || no.Status != want.Status {
		t.Errorf("%s: %d %s %q, want %s %q", what, no.Status, no.Code, no.Message, want.Code, want.Message)
	}
}

// An extra is neither added to a title of a storage that is away nor removed
// from it.
func TestL_C23_NoExtraIsAddedOrRemovedOnAnAwayStorage(t *testing.T) {
	const recorded = "bbbbbbbb-0000-4000-8000-000000000001"
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f, two := newStored(t)
			own := library.PathsOf(f.cfg).On(two.Set.Named("fast"))
			dir := library.ExtraDir(own.MovieDir(film), recorded)
			librarytest.WriteExtra(t, dir, librarytest.Extra{ExtraID: recorded, PackageID: library.NewID(), CreatedAt: "2026-10-06T10:00:00Z"})
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, recordpath,
				packagepath, recordedat, packagedat) VALUES ($1, $2, 'featurette', 'Featurette', 'api', 'ready', $3, $3, now(), now())`,
				recorded, film, dir)
			next := f.write(t, "fast/.work/extras/trailer.mov", 2000)
			before := storagetest.Files(t, two.Fast)
			back := way.Take(t, two, two.Fast)
			_, added := f.svc.AddExtra(asAdmin(), graph.AddExtraRequest{ItemID: film, Path: next, Kind: "trailer"})
			_, removed := f.svc.RemoveExtra(asAdmin(), recorded, "a duplicate")
			back()
			saysAway(t, "AddExtra", added)
			saysAway(t, "RemoveExtra", removed)
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage has\n%s\nhad\n%s", now, before)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE removedat IS NULL`); n != 1 {
				t.Errorf("the title has %d extras, want its one", n)
			}
			if x, err := f.svc.RemoveExtra(asAdmin(), recorded, "a duplicate"); err != nil || x.RemovedAt == nil {
				t.Errorf("with the storage back: %+v, %v", x, err)
			}
		})
	}
}

// What a removed extra left is deleted a day later, but not while its storage is
// away: it stays owed.
func TestL_C23_ARemovedExtrasPackageStaysWhileItsStorageIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f, two := newStored(t)
			own := library.PathsOf(f.cfg).On(two.Set.Named("fast"))
			x := f.add(t, "fast/.work/extras/trailer.mov")
			for _, dir := range []string{own.ExtraInboxDir(x.ID), own.ExtraStagingDir(x.ID)} {
				librarytest.Write(t, filepath.Join(dir, "renditions.json"), []byte("{}"))
			}
			if _, err := f.svc.RemoveExtra(asAdmin(), x.ID, "a duplicate"); err != nil {
				t.Fatal(err)
			}
			due := func() {
				storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET removedat = now() - interval '25 hours',
					nextretryat = now() - interval '1 hour'`)
			}
			due()
			before := storagetest.Files(t, two.Fast)
			back := way.Take(t, two, two.Fast)
			n, _ := f.svc.DeleteRemovedPackages(context.Background())
			back()
			if now := storagetest.Files(t, two.Fast); now != before {
				t.Fatalf("the storage has\n%s\nhad\n%s", now, before)
			}
			if owed := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE nextretryat IS NOT NULL`); n != 0 || owed != 1 {
				t.Errorf("%d are done, and %d owed", n, owed)
			}
			due()
			if n, err := f.svc.DeleteRemovedPackages(context.Background()); err != nil || n != 1 {
				t.Errorf("with the storage back: %d, %v", n, err)
			}
			for _, dir := range []string{own.ExtraInboxDir(x.ID), own.ExtraStagingDir(x.ID)} {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Errorf("%s is left: %v", dir, err)
				}
			}
		})
	}
}

// An extra on a storage that is away is sent to no worker, and its worker's
// silence is no failure; one on the other storage goes on.
func TestL_C23_AnExtraIsNotSentWhileItsStorageIsAway(t *testing.T) {
	f, two := newStored(t)
	ctx := context.Background()
	const there, silent, silentThere = "e0000000-0000-4000-8000-000000000001", "e0000000-0000-4000-8000-000000000002",
		"e0000000-0000-4000-8000-000000000003"
	x := f.add(t, "fast/.work/extras/trailer.mov")
	f.w.take()
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET state = 'pending', dispatchedat = NULL, nextretryat = now() - interval '1 second'`)
	for id, of := range map[string][2]string{there: {episode, "pending"}, silent: {film, "packaging"}, silentThere: {episode, "packaging"}} {
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, heartbeatat)
			VALUES ($1, $2, 'trailer', 'Trailer', 'api', $4, $3, now() - interval '30 hours')`, id, of[0], of[1], "/e/"+id)
	}
	back := two.Stall(two.Fast)
	if n, err := f.svc.Reap(ctx); err != nil || n != 1 {
		t.Errorf("Reap: %d, %v; want the other storage's alone", n, err)
	}
	if n, err := f.svc.SendDue(ctx); err != nil || n != 1 || f.triggers(t)[there] == nil {
		t.Errorf("SendDue: %d, %v; want the other storage's alone", n, err)
	}
	if got := line(t, f.st, silent); got != "packaging 0 - retry=false sent=false" {
		t.Errorf("the one that is silent: %s", got)
	}
	back()
	if n, err := f.svc.SendDue(ctx); err != nil || n != 1 || f.triggers(t)[x.ID] == nil {
		t.Errorf("with the storage back: %d, %v", n, err)
	}
}
