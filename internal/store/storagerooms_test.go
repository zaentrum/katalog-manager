package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Whoever asks for room for a title that is held waits for it alone: another title gets
// its room meanwhile.
func TestL_C27_WhoAsksForRoomHoldsUpNobody(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.AddItem(t, st, "m2", "movie", "Another", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ('a', 'media', true, 5, 'wait'), ('b', 'fast', false, 5, 'wait')`)
	ask := func(ctx context.Context, p store.StoragePlace) error {
		_, there, err := st.Promise(ctx, p, "", true, func(int64) bool { return true })
		if err == nil && !there {
			err = errors.New("no room is promised")
		}
		return err
	}
	for _, own := range []store.StoragePlace{{Storage: "a", ItemID: "m1", Bytes: 5}, {Storage: "b", ItemID: "m1", Bytes: 5, AskedFor: "move"}} {
		held, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.HoldTitle(ctx, held, []string{"m1"}); err != nil {
			t.Fatal(err)
		}
		waits := make(chan error, 1)
		go func() { waits <- ask(ctx, own) }()
		for storetest.Count(t, st, `SELECT count(*) FROM pg_locks l JOIN pg_locks r ON r.pid = l.pid AND r.relation = 'com_nalet_katalog_items'::regclass
			WHERE NOT l.granted`) == 0 {
			select {
			case err := <-waits:
				t.Fatalf("it did not wait for its title: %v", err)
			case <-time.After(5 * time.Millisecond):
			}
		}
		soon, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := ask(soon, store.StoragePlace{Storage: "a", ItemID: "m2", Bytes: 5}); err != nil {
			t.Errorf("another title waits too: %v", err)
		}
		cancel()
		if err := held.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-waits; err != nil {
			t.Error(err)
		}
	}
}
