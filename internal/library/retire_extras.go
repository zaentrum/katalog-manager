package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// An extra's original is deleted only where the deletion gate lets it go
// (ExtraGate), as a title's is: once its folder is recorded (state ready,
// recordedat) for library.retire.delay and verifies, its title not held, the
// file still of the size and quick hash it was taken in with goes to the
// trash, .work/trash/<day>/extra-<extraId>/ (a trash grace of 0 unlinks it there,
// its deletion noted), and the extra keeps no original (sourcepath NULL, sourcedeletedat). An
// extra has no record of its original the gate can read (its folder holds
// its package and extra.json, which says what it was packaged from, never
// the original's essence and streams), so the gate keeps every one today,
// and the pass names them kept, by why; a rule that reads such a record
// later lets them go through the gate, in ExtraGate. Extras get no event:
// their folder never held the original. A removed extra is left to its
// removal. What stops a deletion is said in the log, once.

// ExtraNoRecord is why the deletion gate keeps an extra's original: there
// is no record of it the gate can read.
const ExtraNoRecord = "no record the deletion gate can read"

// ExtrasGated says the retire job's extras step goes through the deletion
// gate (ExtraGate): a client (the deploy tooling's guard) asks it of
// captionReads before it lets originals be deleted.
const ExtrasGated = true

// ExtraGate is the deletion gate of the original of the extra whose folder
// is dir: what keeps it (Unknown, or what it names beyond the spec), nothing
// when it may go. An extra's folder holds no record of its original (no
// essence, no streams), so the gate can't tell what deleting it gives up:
// it keeps every one, Unknown ExtraNoRecord. A rule that reads a record of
// an extra's original reads it here.
func ExtraGate(dir string) (Gate, error) {
	return Gate{Unknown: ExtraNoRecord, unknownCode: keptNoRecord}, nil
}

// extraKept is why the gate g keeps an extra's original, "" when it lets it
// go.
func extraKept(g Gate) string {
	switch {
	case g.Unknown != "":
		return g.Unknown
	case len(g.Beyond()) > 0:
		return SpecHeldOf(g)
	}
	return ""
}

// maxExtrasLooked is how many due extras a pass looks at at most: those the
// gate keeps take no turn of library.retire.rate, so that one kept never
// stands before one it lets go. The bound is taken before the gate, of the
// oldest due: where more than it are kept, a pass reaches none after them,
// and one the gate would let go waits until fewer before it are kept. While
// every extra is kept (ExtraNoRecord) that holds back nothing; a gate that
// lets extras go takes the kept ones out of the query (as the retire job's
// holds are) before it relies on the bound.
const maxExtrasLooked = 1000

// pendingExtra is an extra whose original is due.
type pendingExtra struct {
	id, itemID, path, dir string
	size                  *int64
	qh1                   *string
}

// work names what is at the disk of the original of x (within).
func (x pendingExtra) work() string { return "extra:" + x.id }

// extrasWhere are the extras x that where, with args, tells.
func (r *Retirer) extrasWhere(ctx context.Context, where string, args ...any) ([]pendingExtra, error) {
	rows, err := r.pool.Query(ctx, `SELECT x.id, x.item_id, x.sourcepath, COALESCE(x.recordpath, ''), x.sourcesize, x.sourceqh1
		FROM com_nalet_katalog_itemextras x WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (x pendingExtra, err error) {
		return x, row.Scan(&x.id, &x.itemID, &x.path, &x.dir, &x.size, &x.qh1)
	})
}

// extras deletes the originals of the extras that are due and the deletion
// gate lets go, at most n, and names those it keeps (Kept, KeptExtra): it
// answers how many were deleted and how many failed.
func (r *Retirer) extras(ctx context.Context, p Paths, set Settings, now time.Time, n int) (done, failed int, err error) {
	due, err := r.extrasWhere(ctx, `x.state = 'ready' AND x.recordedat IS NOT NULL AND x.sourcepath IS NOT NULL AND x.removedat IS NULL
		  AND x.recordedat + make_interval(secs => $1::float8) <= $2::timestamptz
		  AND NOT COALESCE((SELECT i.retirehold OR NOT (`+onFirst+`) FROM com_nalet_katalog_items i WHERE i.id = x.item_id), false)
		ORDER BY x.recordedat, x.id
		LIMIT $3`, set.RetireDelay.Seconds(), now, maxExtrasLooked)
	if err != nil {
		return 0, 0, fmt.Errorf("the extras' originals due: %w", err)
	}
	var errs []error
	kept := map[string]int{}
	told := map[string]keptTogether{}
	// also of a pass that stops half way
	defer func() { r.tellKeptExtras(ctx, told) }()
	for _, x := range due {
		if ctx.Err() != nil || done+failed >= n || dblock.Lost(ctx) != nil {
			break
		}
		// the deletion gate first: what keeps it, nothing of it touched
		gate := r.extraGate
		if gate == nil {
			gate = ExtraGate
		}
		g, err := gate(x.dir)
		if err == nil {
			if why := extraKept(g); why != "" {
				r.keep(Kept{SourceID: x.id, ItemID: x.itemID, Why: why, For: KeptExtra})
				kept[why]++
				if codes := g.keepsFor(); len(codes) > 0 {
					k := told[strings.Join(codes, " ")]
					told[strings.Join(codes, " ")] = keptTogether{codes, append(k.ids, x.id)}
				}
				continue
			}
			letGo(ctx, r.pool, "com_nalet_katalog_itemextras", x.id)
		}
		if err == nil {
			clock := r.patience()
			_, err = within(ctx, r, x.work(), clock, func(ctx context.Context) (any, error) {
				return nil, r.retireExtra(ctx, p, set, now, x, clock)
			})
		}
		if err != nil {
			failed++
			r.say("extra:"+x.id, fmt.Sprintf("the original of extra %s is not deleted: %v", x.id, err))
			errs = append(errs, fmt.Errorf("extra %s: %w", x.id, err))
			continue
		}
		r.say("extra:"+x.id, "")
		done++
	}
	for why, k := range kept {
		r.say("extras:"+why, fmt.Sprintf("%d extras' originals are kept: %s", k, why))
	}
	return done, failed, errors.Join(errs...)
}

// keptTogether are the extras a pass keeps for one reason, as its codes.
type keptTogether struct{ codes, ids []string }

// tellKeptExtras notes why the gate keeps the originals of the extras of kept,
// which tells it of those it is new of. It changes nothing else of them, and
// where it can't be written the next pass writes it.
func (r *Retirer) tellKeptExtras(ctx context.Context, kept map[string]keptTogether) {
	for _, k := range kept {
		if _, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemextras SET keptfor = $2
			WHERE id = ANY($1) AND sourcepath IS NOT NULL AND keptfor IS DISTINCT FROM $2`, k.ids, k.codes); err != nil && ctx.Err() == nil {
			log.Printf("library: why the originals of %d extras are kept could not be noted: %v", len(k.ids), err)
		}
	}
}

// beforeExtraMove is a test's seam: called right before an extra's original
// is checked against its record the second time and moved; nil in the
// service.
var beforeExtraMove func()

// retireExtra deletes the original of the extra x, verified first: moved into the
// trash, asked again, noted, and with a trash grace of 0 unlinked there, as a
// title's is (retire_move.go). Where it stops after the move the original is put
// back, now or by the next pass (strays): nothing claims an extra's.
func (r *Retirer) retireExtra(ctx context.Context, p Paths, set Settings, now time.Time, x pendingExtra, clock *patience) error {
	root, err := r.rootOf(p, x.path)
	if err != nil {
		return err
	}
	clock.reads(bytesOf(x.dir))
	a := x.aside(p, now)
	at := ""
	seen, statErr := storage.Lstat(x.path)
	switch {
	case NotThere(statErr):
		// Gone by itself, not away with its disk, nor in the trash still: what is
		// left of it is its folder, which must hold.
		if in, err := a.find(filepath.Base(x.path), nil); err != nil {
			return err
		} else if in != "" {
			return fmt.Errorf("its original lies in the trash: %s", in)
		}
		if err := r.goneFrom(ctx, root, x.path); err != nil {
			return err
		}
		if _, err := VerifyExtra(x.dir, set.Verify == VerifyFull); err != nil {
			return fmt.Errorf("its original is gone, and its folder does not verify: %v", err)
		}
	case statErr != nil:
		return statErr
	default:
		if x.size == nil {
			return fmt.Errorf("its original %s was taken in without its size; nothing is deleted", x.path)
		}
		if err := isRecordedOriginal(x.path, *x.size, x.qh1); err != nil {
			return err
		}
		if x.dir == "" {
			return errors.New("the catalog does not say where its folder is; nothing is deleted")
		}
		if _, err := VerifyExtra(x.dir, set.Verify == VerifyFull); err != nil {
			return fmt.Errorf("its folder does not verify (%s): %v; the original is kept", set.Verify, err)
		}
		// its identity again, right before it is moved: a file put in its place
		// while its folder was verified is not the original
		if beforeExtraMove != nil {
			beforeExtraMove()
		}
		if err := isRecordedOriginal(x.path, *x.size, x.qh1); err != nil {
			return err
		}
		look, err := r.lookOf(ctx)
		if err != nil {
			return err
		}
		own := func(h Holder) bool { return h.Kind == HolderExtra && h.ID == x.id }
		var in pgx.Tx
		first := func(ctx context.Context, tx pgx.Tx) error {
			in = tx
			return LockItem(ctx, tx, x.itemID)
		}
		hold, err := r.takeAway(ctx, look, x.path, filepath.Join(x.dir, PackageFile), own, first, func() error {
			if err := r.extraGoes(ctx, in, x); err != nil {
				return err
			}
			to, err := a.take(x.path, newMove())
			if err != nil {
				return fmt.Errorf("%s cannot be moved into the trash %s: %v", x.path, a.trash, err)
			}
			at = to
			moveStep(stepMoved, x.path)
			if err := r.extraGoesStill(ctx, in, x, at, seen); err != nil {
				return err
			}
			moveStep(stepAsked, x.path)
			return nil
		})
		if at == "" {
			a.clean()
		}
		switch {
		case err != nil:
			return r.extraBack(ctx, p, x, a, at, seen, err)
		case hold.Why != "":
			return fmt.Errorf("its original %s stays: %s", x.path, hold.Why)
		case at == "": // gone right before it was moved
			return fmt.Errorf("its original %s is not there any more", x.path)
		}
	}
	moveStep(stepSettled, x.path)
	if err := r.noteExtra(ctx, now, x, at, seen); err != nil {
		return r.extraBack(ctx, p, x, a, at, seen, err)
	}
	moveStep(stepNoted, x.path)
	if at != "" && set.TrashGrace == 0 {
		// a check of its title that failed keeps the file in the trash, where
		// the purge asks again
		if why, err := KeptForCheck(context.WithoutCancel(ctx), r.pool, x.itemID); err != nil {
			r.say("trash:"+x.id, fmt.Sprintf("the trash keeps %s: %v", at, err))
		} else if why != "" {
			r.say("trash:"+x.id, fmt.Sprintf("the trash keeps %s: %s", at, why))
		} else {
			_ = storage.Remove(at)
			a.clean()
		}
	}
	pruneEmpty(filepath.Dir(x.path), root)
	r.say("aside:"+x.id, "")
	return nil
}

// aside is where the original of x lies once it left its place, moved at now.
func (x pendingExtra) aside(p Paths, now time.Time) aside {
	return asideOf(p, extraPrefix+x.id, p.ExtraTrashDir(now, x.id), x.path)
}

// extraGoes asks the catalog, in the transaction tx that has the lock of its title,
// whether the original of x goes: it is its extra's still, recorded and not
// removed, its title not held, and originals are deleted.
func (r *Retirer) extraGoes(ctx context.Context, tx pgx.Tx, x pendingExtra) error {
	var held, its bool
	err := tx.QueryRow(ctx, `SELECT retirehold FROM com_nalet_katalog_items WHERE id = $1 FOR SHARE NOWAIT`, x.itemID).Scan(&held)
	if err != nil {
		return fmt.Errorf("its title can't be asked now: %w", err)
	}
	if held {
		return errors.New("its title holds its originals (retirehold): the original is kept")
	}
	set, err := ReadSettings(ctx, tx)
	if err != nil {
		return err
	}
	if !set.DeleteOriginals() {
		return errors.New("library.originals is keep: the original is kept")
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras
		WHERE id = $1 AND sourcepath = $2 AND state = 'ready' AND recordedat IS NOT NULL AND removedat IS NULL)`, x.id, x.path).
		Scan(&its); err != nil {
		return err
	}
	if !its {
		return errors.New("the extra changed meanwhile: it is looked at again")
	}
	return ctx.Err()
}

// extraGoesStill asks again once the original of x, seen at its place before, lies
// in the trash at at: that it is that file, its folder, and the catalog, in tx.
func (r *Retirer) extraGoesStill(ctx context.Context, tx pgx.Tx, x pendingExtra, at string, seen os.FileInfo) error {
	if !sameMoved(at, seen) {
		return fmt.Errorf("its original %s stays: it changed meanwhile", x.path)
	}
	if _, err := VerifyExtra(x.dir, false); err != nil {
		return fmt.Errorf("its folder does not verify (%s): %v; the original is kept", VerifyChain, err)
	}
	return r.extraGoes(ctx, tx, x)
}

// noteExtra notes the original of x as deleted, which lies in the trash at at, ""
// where it is gone: asked once more in the transaction that notes it. Of one that is
// gone the quick hash goes too, as nothing else of the row tells that it did not lie
// in the trash: a purge takes no file for it then, should the trash have been away. Its
// error says it to an admin.
func (r *Retirer) noteExtra(ctx context.Context, now time.Time, x pendingExtra, at string, seen os.FileInfo) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, x.itemID); err != nil {
		return err
	}
	if at != "" {
		if err := endIdle(ctx, tx, r.limits.idle); err != nil {
			return err
		}
		if err := r.extraGoesStill(ctx, tx, x, at, seen); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemextras SET sourcepath = NULL, sourcedeletedat = $3,
			sourceqh1 = CASE WHEN $4 THEN sourceqh1 END, error = CASE WHEN $4 THEN error ELSE $5 END, modifiedat = now()
		WHERE id = $1 AND sourcepath = $2`, x.id, x.path, now, at != "", NotInTheTrash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("the extra changed meanwhile: it is looked at again")
	}
	return tx.Commit(ctx)
}

// extraBack puts the original of x back, which lies in the trash at at ("" where it
// does not), its retirement stopping for err, and answers what is to be said of it.
// One noted as deleted meanwhile stays, unless it is another file than the one seen.
func (r *Retirer) extraBack(ctx context.Context, p Paths, x pendingExtra, a aside, at string, seen os.FileInfo, err error) error {
	if at == "" {
		return err
	}
	stays := false
	root, back := r.rootOf(p, x.path)
	if back == nil {
		back = r.underTitle(ctx, x.itemID, func(ctx context.Context, tx pgx.Tx) error {
			var noted bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras WHERE id = $1 AND sourcepath IS NULL
				AND sourcedeletedat IS NOT NULL)`, x.id).Scan(&noted); err != nil {
				return err
			}
			if stays = noted && x.size != nil && wasIts(at, seen, *x.size, x.qh1); stays {
				return nil
			}
			return putIn(at, x.path, root)
		})
	}
	a.clean()
	if errors.Is(back, errTaken) {
		back = takenFrom(at)
	}
	if back != nil {
		r.say("aside:"+x.id, fmt.Sprintf("the original of extra %s is not put back: %v", x.id, back))
		return errors.Join(err, back)
	}
	if !stays {
		log.Printf("library: the original of extra %s is put back: %s", x.id, x.path)
	}
	return err
}

// strayExtra puts back the original of x where it lies in the trash: its deletion
// is not noted, and nothing goes on with it.
func (r *Retirer) strayExtra(ctx context.Context, p Paths, x pendingExtra) error {
	a := x.aside(p, r.now())
	at, err := whereIs(x.path, a, nil)
	if err != nil || at == "" || at == x.path {
		return err
	}
	return r.extraBack(ctx, p, x, a, at, nil, nil)
}
