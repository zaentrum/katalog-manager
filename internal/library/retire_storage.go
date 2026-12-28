package library

import (
	"context"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The retire job, and a list, retire originals of the first storage alone: no
// setting says yet that another storage's may go, so every original there is
// kept. And they retire none while the first storage is away: no title is tried,
// held or failed then, what waits keeps its place and its dates, and the
// clean-up of each other storage goes on.

// OriginalKept is why the original of a title on a further storage is not
// retired.
const OriginalKept = "the title is kept on another storage than the first one, whose originals are never deleted"

// onFirst is the condition that the item i is kept on the first storage.
var onFirst = store.StorageIDSQL("i") + ` IS NULL`

// elsewhere is why no original of the title item is retired, whose file is at
// path (nil: not known), "" where it lies on the first storage.
func (r *Retirer) elsewhere(ctx context.Context, item string, path *string) (string, error) {
	on, err := store.StorageOf(ctx, r.pool, item)
	if err != nil {
		return "", err
	}
	if on != "" || storage.Further(deref(path)) {
		return OriginalKept, nil
	}
	return "", nil
}

// away is why the first storage is not there, "" where it is or none is asked.
func (r *Retirer) away(ctx context.Context) string {
	if away := StorageAway(storage.There(ctx, PathsOf(r.cfg).Root)); away != nil {
		return away.Error()
	}
	return ""
}

// wasAway is why the first storage is away, or was while the retirement of rt
// ran, "" for neither: a retirement that failed then did not fail by itself.
func (r *Retirer) wasAway(ctx context.Context, rt *retirement) string {
	since := rt.began
	if since.IsZero() {
		since = time.Now()
	}
	if away := storage.WasAway(ctx, since, PathsOf(r.cfg).Root); away != nil {
		return away.Error()
	}
	return ""
}
