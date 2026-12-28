package storageops

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Stall is Stalls.Stall; the storage has answered once it is back.
func (r *rig) Stall(root string) (back func()) {
	over := r.Stalls.Stall(root)
	return func() { over(); storagetest.Answers(r.set, root) }
}

// kept is what the catalog keeps of the storage id: "state size free".
func (r *rig) kept(id string) string {
	r.t.Helper()
	var s string
	if err := r.st.Pool().QueryRow(context.Background(), `SELECT concat_ws(' ', state, sizebytes, freebytes)
		FROM com_nalet_katalog_storages WHERE id = $1`, id).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

// The watch asks every storage, one that does not answer as well, and keeps what
// it said. The others are asked meanwhile.
func TestL_C23_TheWatchKeepsHowEachStorageIs(t *testing.T) {
	r := newRig(t)
	fast, archive := r.add("fast"), r.add("archive")
	ctx, was := context.Background(), map[string]string{}
	r.look(ctx, was)
	there := fmt.Sprintf("%s %d %d", storage.Connected, 1000*gb, 500*gb)
	if r.kept(fast.ID) != there || r.kept(archive.ID) != there {
		t.Errorf("connected storages are kept as %q and %q", r.kept(fast.ID), r.kept(archive.ID))
	}
	back := r.Stall(r.fast)
	for range 3 {
		began := time.Now()
		if r.look(ctx, was); time.Since(began) > 5*time.Second {
			t.Errorf("a round took %v", time.Since(began))
		}
	}
	if got := r.kept(fast.ID); got != fmt.Sprintf("%s %d %d", storage.IsAway, 1000*gb, 500*gb) || r.kept(archive.ID) != there {
		t.Errorf("with one that does not answer they are kept as %q and %q", got, r.kept(archive.ID))
	}
	// Titles that wait for it are told so though they ask for no room.
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, fast.ID)
	if step, waits, err := r.StepRoom(ctx, m1); step != "" || waits != storage.WaitsAway || err != nil {
		t.Errorf("a title that asks for no room: %q waits for %q, %v", step, waits, err)
	}
	if waiting, err := r.Waiting(ctx, m1); !waiting || err != nil {
		t.Errorf("the title waits: %v, %v", waiting, err)
	}
	back()
	r.look(ctx, was)
	if got := r.kept(fast.ID); got != there {
		t.Errorf("once it is back it is kept as %q", got)
	}
	if waiting, err := r.Waiting(ctx, m1); waiting || err != nil {
		t.Errorf("the title still waits: %v, %v", waiting, err)
	}
}

// A storage that answers again and still has a deletion to carry out is away: the
// log says why, once, and it can't be taken out.
func TestL_C23_AStorageThatOwesADeletionIsAway(t *testing.T) {
	r := newRig(t)
	fast, ctx, was := r.add("fast"), context.Background(), map[string]string{}
	r.look(ctx, was)
	path := filepath.Join(r.fast, ".work/incoming/Sintel.mkv")
	if err := os.WriteFile(path, []byte("a film"), 0o644); err != nil {
		t.Fatal(err)
	}
	owed, server := r.Hold(func(op, at string) bool { return op == "remove" && at == path }), r.Stall(r.fast)
	var said strings.Builder // written by this goroutine alone
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	r.look(ctx, was)
	server()
	if err := storage.Remove(path); err == nil {
		t.Fatal("the deletion came back")
	}
	for range 3 {
		r.look(ctx, was)
	}
	const why = "storages: fast is away a deletion from before is still open\n"
	if strings.Count(said.String(), why) != 1 || strings.Count(said.String(), "\n") != 2 {
		t.Errorf("the log says\n%swant once\n%s", said.String(), why)
	}
	if d := r.set.Named("fast"); d.State().Word != storage.IsAway || r.kept(fast.ID) != fmt.Sprintf("%s %d %d", storage.IsAway, 1000*gb, 500*gb) {
		t.Errorf("the storage is %+v, kept as %q", d.State(), r.kept(fast.ID))
	}
	refused(t, "taking it out", r.Remove(ctx, "fast", "admin"), storage.RefusedAway)
	owed()
	for range 100 {
		if _, err := os.Lstat(path); err != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	storagetest.Answers(r.set, r.fast)
	r.look(ctx, was)
	if _, err := os.Lstat(path); err == nil || r.set.Named("fast").Connected() != nil {
		t.Errorf("once it has come back: %v, %+v", err, r.set.Named("fast").State())
	}
}

// The way out while a storage's server is off for long: its volume is taken out of
// the settings. Its titles stay in the catalog, on a storage that is away, and it
// is itself again once the volume is back.
func TestL_C23_AVolumeTakenOutOfTheSettingsIsAStorageThatIsAway(t *testing.T) {
	r := newRig(t)
	fast, ctx := r.add("fast"), context.Background()
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, fast.ID)
	mounted := r.cfg
	without := mounted
	without.LibraryVolumes, without.Storages = map[string]string{}, &storage.Set{}
	s := New(r.st, without)
	s.look(ctx, map[string]string{})
	if d := without.Storages.ByID(fast.ID); d == nil || d.Connected() == nil || without.Storages.Named("media").Connected() != nil {
		t.Fatalf("the storages are %+v", without.Storages.All())
	}
	if _, waits, err := s.StepRoom(ctx, m1); waits != storage.WaitsAway || err != nil {
		t.Errorf("its title waits for %q, %v", waits, err)
	}
	refused(t, "taking it out", s.Remove(ctx, "fast", "admin"), storage.RefusedAway)
	if on, err := store.StorageOf(ctx, r.st.Pool(), m1); on != fast.ID || err != nil {
		t.Errorf("its title is on %q, %v", on, err)
	}
	back := mounted
	back.Storages = &storage.Set{}
	s = New(r.st, back)
	s.look(ctx, map[string]string{})
	if d := back.Storages.ByID(fast.ID); d == nil || d.Connected() != nil {
		t.Errorf("once the volume is back the storage is %+v", d)
	}
}

// With one storage the watch asks nothing of it, and keeps nothing.
func TestL_C23_TheWatchAsksNothingOfOneStorage(t *testing.T) {
	r := newRig(t)
	was := files(t, r.media)
	defer r.Stall(r.media)()
	began := time.Now()
	r.look(context.Background(), map[string]string{})
	if time.Since(began) > 200*time.Millisecond+r.limit {
		t.Errorf("a round took %v", time.Since(began))
	}
	if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_storages`); n != 0 || files(t, r.media) != was {
		t.Errorf("%d storages are kept, and the library holds %s", n, files(t, r.media))
	}
}
