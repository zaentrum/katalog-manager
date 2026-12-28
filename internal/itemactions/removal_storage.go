package itemactions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A removal and the storages: a title goes only while the storage it is kept on
// is there, whatever of it is deleted, and a series only while that of each of
// its episodes is. Each storage is asked before the first transaction, again
// before each item's, and once more right before each deletion, which is made
// only where the storage was there all along since the item was looked at
// (steady): what could not be read for a moment is never taken for gone.

// readStorages reads which storage each of the items the removal takes is kept
// on, but for those of the first one.
func (r *removal) readStorages(ctx context.Context) error {
	rows, err := r.conn.Query(ctx, `SELECT i.id, `+store.StorageIDSQL("i")+` FROM com_nalet_katalog_items i
		WHERE i.id = ANY($1) AND `+store.StorageIDSQL("i")+` IS NOT NULL`, r.ids())
	if err != nil {
		return err
	}
	r.on = map[string]string{}
	var id, on string
	_, err = pgx.ForEachRow(rows, []any{&id, &on}, func() error { r.on[id] = on; return nil })
	return err
}

// storageAway refuses the removal of the items when the storage of one of them
// is away, or was since since; nil when each was there.
func (r *removal) storageAway(ctx context.Context, since time.Time, items ...removedItem) *storage.Refused {
	asked := map[string]bool{}
	for _, it := range items {
		on := r.on[it.id]
		if asked[on] {
			continue
		}
		asked[on] = true
		p := library.PathsOf(r.s.cfg).Of(library.Place{ID: it.id, Storage: on})
		if away := storage.WasAway(ctx, since, p.Root); away != nil {
			return storage.RefuseAway(away.Storage)
		}
	}
	return nil
}

// refusedAway is storageAway as the removal answers it.
func (r *removal) refusedAway(ctx context.Context, items []removedItem) *graph.ExtraRefused {
	if away := r.storageAway(ctx, time.Now(), items...); away != nil {
		return asRefused(away)
	}
	return nil
}

// asRefused is a storage's refusal as an item's action answers it.
func asRefused(r *storage.Refused) *graph.ExtraRefused {
	return graph.Refused(r.Status, r.Code, "%s", r.Message)
}

// at has the removal be at the item it from now on, with no transaction open; it
// refuses it when its storage is away.
func (r *removal) at(ctx context.Context, it removedItem) error {
	r.began, r.now = time.Now(), it
	return r.steady(ctx)
}

// steady is nil where the storage of the item the removal is at was there all
// along since at. It is asked right before anything of the item goes.
func (r *removal) steady(ctx context.Context) error {
	if away := r.storageAway(ctx, r.began, r.now); away != nil {
		return &heldUp{away.Code, away.Message}
	}
	return nil
}

// lookAround asks every storage, before a transaction is open, and notes those
// that are away: leftovers are not looked for there.
func (r *removal) lookAround(ctx context.Context) {
	r.began, r.apart = time.Now(), map[string]bool{}
	for _, p := range library.PathsOf(r.s.cfg).Storages() {
		if storage.There(ctx, p.Root) != nil {
			r.apart[p.Root] = true
		}
	}
}
