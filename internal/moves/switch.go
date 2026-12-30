package moves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The switch: the copy gets the folder's name on the new storage, and the title
// that storage. Everything that takes long was done before. Under the title's lock
// its folders are asked once more when they changed last, which a file that came,
// went or was written anew alters, and not file by file.
//
// The catalog's transaction is written first, then the copy is renamed, then the
// transaction ends. Stopped before its end, the title lies where it lay, whole, and
// a copy at the new place is nobody's: the next run puts it into the trash there.

// switches is how often a switch is tried while others hold the title's rows.
const switches = 10

func (r *run) print(ctx context.Context, q store.Querier) (string, error) {
	return store.TitlePrint(ctx, q, r.ids)
}

// change switches the title, whose folders were listed as now and whose files the
// catalog had as print, once no one else holds it.
func (r *run) change(ctx context.Context, now []tree, print string) error {
	for try := 1; ; try++ {
		err := r.switchTo(ctx, now, print)
		if !store.HeldUp(err) {
			return err
		}
		if try == switches {
			return &held{store.MoveForTurn, true}
		}
		if err := sleep(ctx, r.s.look); err != nil {
			return err
		}
		if err := r.goesOn(ctx); err != nil {
			return err
		}
	}
}

// hold takes the lock of the titles ids and their rows in tx, or is an error others
// hold them by (store.HeldUp); and it is one where another instance may have the
// moves meanwhile.
func hold(ctx context.Context, tx pgx.Tx, ids []string) error {
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
		return err
	}
	for _, id := range slices.Sorted(slices.Values(ids)) {
		if err := library.LockItem(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := store.HoldTitle(ctx, tx, ids); err != nil {
		return err
	}
	return dblock.Lost(ctx)
}

// rewrite gives the title in tx its new storage, and its paths their new beginning.
func (r *run) rewrite(ctx context.Context, tx pgx.Tx) error {
	var folders []store.MovedFolder
	for i := range r.src {
		f := store.MovedFolder{From: r.src[i], To: r.dst[i]}
		if i == 0 && r.but != "" {
			f.But = filepath.Join(f.From, r.but)
		}
		folders = append(folders, f)
	}
	if err := store.MovePaths(ctx, tx, folders); err != nil {
		return err
	}
	to := r.to.ID
	if r.to.IsFirst() {
		to = ""
	}
	return store.MoveItems(ctx, tx, to, r.ids)
}

func (r *run) switchTo(ctx context.Context, now []tree, print string) error {
	tx, err := r.s.st.Pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := hold(ctx, tx, r.ids); err != nil {
		return err
	}
	r.s.at("held")
	if err := r.same(ctx, tx, now, print); err != nil {
		return err
	}

	// From here on it is written.
	if err := r.rewrite(ctx, tx); err != nil {
		return err
	}
	if r.all {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full'
			WHERE item_id = ANY($1) AND state = 'complete'`, r.ids, r.since); err != nil {
			return err
		}
	}
	// every original the move carried was read, and was what is on record
	for from, sum := range r.carried {
		if err := library.NoteOriginalCarried(ctx, tx, r.originals[from].ID, r.since, sum); err != nil {
			return err
		}
	}
	// what this reading did not clear, kept before it or meanwhile, has the field
	// leave the title where it is
	if r.m.By == store.ByField {
		if why, file, err := library.Failing(ctx, tx, r.pl.ID); err != nil {
			return err
		} else if why != "" {
			return &stays{store.StaysDamaged, why, file}
		}
	}
	if err := store.MoveRoomOver(ctx, tx, r.pl.ID); err != nil {
		return err
	}
	if there, err := store.MoveSwitched(ctx, tx, r.m); err != nil {
		return err
	} else if !there {
		return &over{"it was ended"}
	}
	r.s.at("written to the catalog")
	if err := errors.Join(ctx.Err(), dblock.Lost(ctx), storage.There(ctx, r.src[0], r.dst[0])); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // what is begun here is ended
	undo, err := r.place(now)
	if err != nil {
		r.putBack(undo)
		return err
	}
	r.s.at("renamed")
	if err := dblock.Lost(ctx); err != nil {
		r.putBack(undo)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		// Whether it was written is asked of the row, and a transaction that still
		// ends is waited for: only where it surely was not, and no other instance is
		// at work, does the copy go back. Where that can't be told all stays as it is,
		// the copy and the old folder: the next run finds what the catalog says.
		written, no := r.s.st.MoveWritten(ctx, r.m.ID, r.s.commits)
		if no != nil {
			return &unsure{err, no} // and not tried again (change)
		} else if !written {
			if dblock.Lost(ctx) == nil {
				r.putBack(undo)
			}
			return err
		}
	}
	r.s.at("switched")
	log.Printf("moves: title %s lies on %s now; its folder on %s stays for %s", r.m.ItemID, r.to.Name, r.from.Name, Kept)
	return nil
}

// same is nil while the title, held in tx, is the one that was copied: it is still
// to be moved, lies where it lay, is finished, and nothing of its folders changed. A
// file that is overwritten in its place, with no other name on the way, leaves its
// folder's time as it was and is not seen here: that rests on no code of this service
// or of its workers writing a title's file like that.
func (r *run) same(ctx context.Context, tx pgx.Tx, now []tree, print string) error {
	pl, err := library.PlaceOf(ctx, tx, r.m.ItemID)
	if errors.Is(err, library.ErrNoItem) {
		return &over{"the title was removed"}
	} else if err != nil {
		return err
	}
	covered, err := library.CoversOf(ctx, tx, pl.ID)
	if err != nil {
		return err
	}
	if len(covered) == 0 {
		covered = []string{pl.ID}
	}
	if pl != r.pl || !slices.Equal(covered, r.ids) {
		return &held{reason: store.MoveForTurn}
	}
	waits, err := library.Finished(ctx, tx, r.set, r.pl, r.ids, r.s.now())
	if err != nil {
		return err
	}
	if err := unfinished(waits); err != nil {
		return err
	}
	if is, err := r.print(ctx, tx); err != nil {
		return err
	} else if is != print {
		return errAgain
	}
	for i, t := range now {
		if len(t.dirs) == 0 {
			if _, err := storage.Lstat(r.src[i]); err == nil {
				return errAgain
			} else if !library.NotThere(err) {
				return err
			}
		}
		for d, changed := range t.dirs {
			fi, err := storage.Lstat(filepath.Join(r.src[i], d))
			if library.NotThere(err) || err == nil && !fi.ModTime().Equal(changed) {
				return errAgain
			} else if err != nil {
				return err
			}
		}
	}
	return nil
}

// renamed is a folder or a file that got another name.
type renamed struct{ from, to string }

// place gives the copies the names of the title's folders on the new storage. What
// lies there already, as an older catalog that was restored has left it, goes into
// the trash there. A series' folder may be there before the series is, for its
// episodes: its files are renamed into it one by one, its record last. It answers
// what it renamed, also with an error.
func (r *run) place(now []tree) (done []renamed, err error) {
	move := func(from, to string) error {
		if err := storage.Rename(from, to); err != nil {
			return err
		}
		done = append(done, renamed{from, to})
		return nil
	}
	in := r.s.files.On(r.to)
	for i, dst := range r.dst {
		if len(now[i].dirs) == 0 { // nothing comes, and what lies there may be all there is
			continue
		}
		if err := storage.MkdirAll(filepath.Dir(dst), library.DirMode); err != nil {
			return done, err
		}
		but := ""
		if i == 0 {
			but = r.but
		}
		var lies []string // what of it is there
		all, err := storage.ReadDir(dst)
		if err != nil && !library.NotThere(err) {
			return done, err
		}
		for _, e := range all {
			if e.Name() != but {
				lies = append(lies, e.Name())
			}
		}
		if len(lies) > 0 {
			aside := in.MovedDir(r.s.now(), r.ids[i], r.m.ID)
			if err := storage.MkdirAll(aside, library.DirMode); err != nil {
				return done, err
			}
			for _, name := range lies {
				if err := move(filepath.Join(dst, name), filepath.Join(aside, name)); err != nil {
					return done, err
				}
			}
			r.s.at("aside")
		}
		if err == nil && len(all) == len(lies) { // empty now, in the way of the rename
			if err := storage.Remove(dst); err != nil {
				return done, err
			}
		}
		if err != nil || len(all) == len(lies) {
			if err := move(r.at[i], dst); err != nil {
				return done, err
			}
		} else {
			mine, err := storage.ReadDir(r.at[i])
			if err != nil {
				return done, err
			}
			slices.SortStableFunc(mine, func(a, b fs.DirEntry) int { return last(a.Name()) - last(b.Name()) })
			for _, e := range mine {
				if err := move(filepath.Join(r.at[i], e.Name()), filepath.Join(dst, e.Name())); err != nil {
					return done, err
				}
				r.s.at("one by one")
			}
			if err := storage.SyncDir(dst); err != nil {
				return done, err
			}
		}
		if err := storage.SyncDir(filepath.Dir(dst)); err != nil {
			return done, err
		}
	}
	return done, nil
}

// last has a title's record come after everything else.
func last(name string) int {
	if name == library.ItemFile {
		return 1
	}
	return 0
}

// putBack gives what place renamed the names it had. What can't be is left: the
// catalog names the old folder, and the next run finds it.
func (r *run) putBack(done []renamed) {
	for _, d := range slices.Backward(done) {
		if err := storage.MkdirAll(filepath.Dir(d.from), library.DirMode); err != nil {
			r.s.say("back "+r.m.ItemID, fmt.Sprintf("a copy of title %s on %s stays where it is for now: %v", r.m.ItemID, r.to.Name, err))
			return
		}
		if err := storage.Rename(d.to, d.from); err != nil {
			r.s.say("back "+r.m.ItemID, fmt.Sprintf("a copy of title %s on %s stays where it is for now: %v", r.m.ItemID, r.to.Name, err))
			return
		}
	}
}
