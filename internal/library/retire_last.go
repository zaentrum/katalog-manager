package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// What a retirement asks last, right before its original is moved. Reading the
// original and its package whole takes hours, and meanwhile the title may be
// held, the policy set back, another version of it complete, or a file of the
// package gone. The catalog is asked in the transaction that keeps its files
// still while the original moves, under the title's lock: who changes one of
// these comes before the question, or after the move.

// off is a retirement called off once its event is recorded: a person holds the
// title, or what the event goes by is not the title's any more. Its event is
// taken back, and its source is what it was before it was claimed.
type off struct{ why string }

func (e *off) Error() string { return e.why }

// standing is what was seen of a version's folder before it was read: every
// folder of it, and the records that say it is whole.
type standing struct {
	seen  map[string]os.FileInfo
	bytes int64 // of its files
}

// standingOf looks at the version's folder dir.
func standingOf(dir string) (standing, error) {
	s := standing{seen: map[string]os.FileInfo{}}
	err := storage.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			s.seen[path] = fi
		} else {
			s.bytes += fi.Size()
		}
		return nil
	})
	for _, name := range []string{PackageFile, CompleteFile, SumsFile, VersionFile} {
		if err != nil {
			break
		}
		path := filepath.Join(dir, name)
		s.seen[path], err = storage.Lstat(path)
	}
	return s, err
}

// changed says whether the folder is not as it was seen: a file of it came,
// went or took another's place, or one of its records changed. No file of the
// package is read again. The folder but ("" for none) is not looked at: the one an
// original was moved out of, which changed it.
func (s standing) changed(but string) bool {
	if len(s.seen) == 0 {
		return true
	}
	for _, path := range slices.Sorted(maps.Keys(s.seen)) {
		if path == but {
			continue
		}
		// opened, that a share asks its server and not what it remembers
		f, err := storage.Open(path)
		if err != nil {
			return true
		}
		now, err := f.Stat()
		_ = f.Close()
		if err != nil || !sameInfo(now, s.seen[path]) {
			return true
		}
	}
	return false
}

// calledOffNow says why the retirement rt is called off, as q reads the catalog
// now, whether its event is recorded or not: the policy keeps originals again (of
// a retirement on its word), the title is held, its pipeline reads the original
// again, or another version of it than the one asked about is complete; "" when
// it goes on.
func (r *Retirer) calledOffNow(ctx context.Context, q Querier, rt *retirement) (string, error) {
	if rt.superseded != "" {
		return r.supersededCalledOff(ctx, q, rt)
	}
	// one an admin's list recorded goes on the admin's word, whoever finishes it
	if rt.auth.Policy && (rt.by == "" || rt.by == RetiredBy) {
		set, err := ReadSettings(ctx, q)
		if err != nil {
			return "", err
		}
		if !set.DeleteOriginals() {
			return "library.originals is keep: the original is kept", nil
		}
	}
	var held, busy bool
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT retirehold FROM com_nalet_katalog_items WHERE id = $1), false),
		NOT `+originalStepsOver("$1", "$2"), rt.src.ItemID, processing.OriginalSteps).Scan(&held, &busy)
	switch {
	case err != nil:
		return "", err
	case held:
		return "the title holds its originals (retirehold): the original is kept", nil
	case busy:
		return "the title's pipeline reads its original again: the retirement waits for it", nil
	}
	if rt.checked {
		if failed, err := originalFailed(ctx, q, rt.src.ID); err != nil {
			return "", err
		} else if failed {
			return "the last check of the original failed: it is kept", nil
		}
	}
	switch {
	case rt.ver == nil:
		return "", nil
	}
	now, err := Current(ctx, q, rt.src.ItemID)
	switch {
	case err != nil:
		return "", err
	case now == nil:
		return "the title has no complete version any more: the original is kept", nil
	case now.ID != rt.ver.ID:
		return "version " + now.ID + " of the title is complete meanwhile, not version " + rt.ver.ID + ": it is looked at again", nil
	case rt.checked && now.FailedAt != nil:
		return "the last check of version " + now.ID + " of the title failed: the original is kept", nil
	}
	return "", nil
}

// lastAsk asks the catalog once more whether the original of rt goes, in the
// transaction tx its file is moved in, which has the title's lock
// (LockItem) and keeps the title's row as it reads it.
func (r *Retirer) lastAsk(ctx context.Context, tx pgx.Tx, rt *retirement) error {
	if err := r.claimedIn(ctx, tx, rt); err != nil {
		return err
	}
	// a hold set now waits until the file moved, or is seen here
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR SHARE NOWAIT`, rt.src.ItemID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &off{"the title is not in the catalog any more"}
	case err != nil:
		return fmt.Errorf("the title can't be asked now: %w", err)
	}
	if why, err := r.calledOffNow(ctx, tx, rt); err != nil {
		return err
	} else if why != "" {
		return &off{why}
	}
	return ctx.Err()
}

// claimedIn is claimedStill as tx reads the catalog, and that its original lies
// where rt has it.
func (r *Retirer) claimedIn(ctx context.Context, tx pgx.Tx, rt *retirement) error {
	s := rt.src
	var state string
	var event, path *string
	err := tx.QueryRow(ctx, `SELECT state, retireeventid, arrivalpath FROM com_nalet_katalog_itemsources WHERE id = $1`, s.ID).
		Scan(&state, &event, &path)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return r.notOurs(rt, "gone")
	case err != nil:
		return err
	case state != SourceRetiring || event == nil || *event != deref(s.RetireEventID):
		return r.notOurs(rt, state)
	case deref(path) != deref(s.ArrivalPath):
		return &off{"the original lies elsewhere now: it is looked at again"}
	}
	return ctx.Err()
}
