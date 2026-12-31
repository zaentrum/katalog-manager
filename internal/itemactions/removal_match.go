package itemactions

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// What the caller of a removal says of the item's match (change K.C50): what they
// saw of it, and that the item's file is not what it was matched to.

// refusesNow is why the removal is refused for that as the item id stands, before
// anything is looked at on disk.
func (r *removal) refusesNow(ctx context.Context, id string) error {
	if r.ask.None() {
		return nil
	}
	h, ok, err := store.ReadMatch(ctx, r.conn, id)
	if err != nil || !ok {
		return err
	}
	return h.Refuses(r.ask)
}

// holdSeries has tx, which removes it, hold its series before it, where askedMatch
// will look at that one's match.
func (r *removal) holdSeries(ctx context.Context, tx pgx.Tx, it removedItem) error {
	if r.ask.None() || r.res.ItemsRemoved > 0 {
		return nil
	}
	return store.HoldSeries(ctx, tx, it.id)
}

// askedMatch looks at the match once more in tx, which removes the first item of
// the removal and holds that one's row: the match stays what it is until the item
// is gone. Right before its rows go, and so before its first file does. Of a
// series the first is an episode of it, whose match is the series': what was seen is
// the series' then.
//
// Where the file is not what it was matched to, tx says that this is missing, of
// each episode the file is of: those the file covers besides stay in the catalog,
// without it. The fact goes with the item or not at all: a removal that is refused
// or fails tells nothing, and one asked for again after a stop tells it as the
// item goes.
func (r *removal) askedMatch(ctx context.Context, tx pgx.Tx, it removedItem) error {
	if r.ask.None() || r.res.ItemsRemoved > 0 {
		return nil
	}
	h, err := store.HoldMatch(ctx, tx, it.id)
	if err == nil && it.id != r.asked.id {
		h, _, err = store.ReadMatch(ctx, tx, r.asked.id)
	}
	if err != nil {
		return err
	}
	if err := h.Refuses(r.ask); err != nil || !r.ask.FileWrong {
		return err
	}
	source, err := h.Source()
	if err != nil {
		return err
	}
	covered, err := store.CoveredBy(ctx, tx, it.id)
	if err != nil {
		return err
	}
	if err := store.TellFileWrong(ctx, tx, h, store.FileIsOther, source, false); err != nil {
		return err
	}
	for _, id := range covered {
		of, _, err := store.ReadMatch(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := store.TellFileWrong(ctx, tx, of, store.FileIsOther, source, true); err != nil {
			return err
		}
	}
	return nil
}
