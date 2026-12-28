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

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// Whether an original that is not where it was left it in its retirement, or its
// disk is away: what the scan of a folder takes for not ready says nothing of an
// original, and no deletion is noted of one by it.

// unanswered is what a disk did not answer, or what can't be told while it is
// away: nothing is known of the original, which is asked again later. byHand says that
// a person has to put it back (errNoLink).
type unanswered struct {
	msg    string
	byHand bool
}

func (e *unanswered) Error() string { return e.msg }

// byHand reports whether err says that a person has to put a file back.
func byHand(err error) bool {
	later := new(unanswered)
	return errors.Is(err, errNoLink) || errors.As(err, &later) && later.byHand
}

// notReady is the unanswered of the disk of path, which said err.
func notReady(path string, err error) error {
	return &unanswered{msg: fmt.Sprintf("disk of %s: not ready (%v)", path, err)}
}

// surelyNot is nil where what is not at path is certainly not there: root,
// which it lies under, is there and holds something, and the last folder there
// is on the way can be read and holds something, unless it is the folder
// mayBeEmpty ("" for none). Else its disk may be away, as that of a mount point
// left empty, and nothing is told by it.
func surelyNot(root, path, mayBeEmpty string) error {
	_, err := HoldsSome(root)
	if err == nil { // an empty root is the last folder on the way
		_, err = EndOf(path, func(fi os.FileInfo) bool {
			empty, err := storage.Stat(mayBeEmpty)
			return err == nil && os.SameFile(fi, empty)
		})
	}
	if err != nil {
		return notReady(root, err)
	}
	return nil
}

// trashOf is the folder in the trash the files of rt go to, "" when the catalog
// does not say: the one noted, or the one that has the folder noted (moving).
func trashOf(p Paths, rt *retirement) string {
	if to := rt.src.moving(); to != "" {
		return filepath.Dir(to)
	}
	if trash := deref(rt.src.TrashPath); trash != "" || rt.src.RetireEventAt == nil {
		return trash
	}
	return p.TrashDir(*rt.src.RetireEventAt, rt.src.ID)
}

// NotInTheTrash is what the row of an original noted as deleted says, as its error, where
// its file did not lie in the trash then: nobody can tell where it is. The purge adds
// where it finds it since (turnedUp).
const NotInTheTrash = "file: not in the trash when its deletion was noted"

// turnedUp has the row of the original whose folder in the trash is name say that its
// file lies there, at path, though it was noted as deleted while it did not.
func (r *Retirer) turnedUp(ctx context.Context, name, path string) error {
	table, id := "com_nalet_katalog_itemsources", name
	if of, is := strings.CutPrefix(name, extraPrefix); is {
		table, id = "com_nalet_katalog_itemextras", of
	}
	_, err := r.pool.Exec(ctx, `UPDATE `+table+` SET error = $2, modifiedat = now()
		WHERE id = $1 AND error IS DISTINCT FROM $2`, id, clip(NotInTheTrash+"; in the trash since: "+path, 500))
	return err
}

// tellWait is how long a retirement waits for word of an original that is nowhere.
const tellWait = 24 * time.Hour

// left is nil where the original of rt, which is neither where it was nor in the
// trash, is certainly gone, and nobody may have moved it elsewhere. An unanswered
// where that can't be told: its disk is away, or that of the trash it went to, or
// its title is at work; tellWait after it was claimed, a kept: no title stays
// retiring for ever.
func (r *Retirer) left(ctx context.Context, p Paths, rt *retirement) error {
	err := r.wentBefore(ctx, p, rt)
	later := new(unanswered)
	if at := rt.src.RetireEventAt; errors.As(err, &later) && at != nil && r.now().Sub(*at) > tellWait {
		return &kept{fmt.Sprintf("%s; not told within %s: the original is kept in the catalog", later.msg, tellWait)}
	}
	return err
}

func (r *Retirer) wentBefore(ctx context.Context, p Paths, rt *retirement) error {
	s := rt.src
	path := deref(s.ArrivalPath)
	if path == "" {
		return &unanswered{msg: "place of the original: not known"}
	}
	if _, err := storage.Lstat(path); err == nil {
		return &unanswered{msg: fmt.Sprintf("original %s: there again", path)}
	} else if !NotThere(err) {
		return notReady(path, err)
	}
	if in, err := rt.aside(p).find(filepath.Base(path), theOriginal(s.SizeBytes, s.QH1)); err != nil {
		return err
	} else if in != "" { // moved since it was looked for: nothing of it is asked yet
		return &unanswered{msg: fmt.Sprintf("original in the trash: %s", in)}
	}
	if to := s.moving(); to != "" { // a trash that is away, or mounted empty, has it still
		if err := surelyNot(p.TrashTop(), to, ""); err != nil {
			return err
		}
		if err := movedThere(rt.aside(p), to); err != nil {
			return err
		}
	}
	root, err := r.originalRootOf(p, rt, path)
	if err != nil {
		return &kept{err.Error()}
	}
	if err := r.goneFrom(ctx, root, path); err != nil {
		return err
	}
	// a packager moves an original into the folder of the version it makes, and
	// the catalog hears of it after
	var busy bool
	if err := r.pool.QueryRow(ctx, `SELECT NOT `+originalStepsOver("$1", "$2"), s.ItemID, processing.OriginalSteps).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return &unanswered{msg: fmt.Sprintf("original %s: not there, its title at work", path)}
	}
	return nil
}

// movedThere is nil where the folder to of the trash, made for the one move of an
// original, is there, or the one of its name beside the original's place: the file that
// is in neither left it since. Else an unanswered: a trash that is not mounted may hold
// what another title's move made in its place, and tells nothing by it.
func movedThere(a aside, to string) error {
	for _, dir := range append([]string{filepath.Dir(to)}, a.nextTo()...) {
		if there, err := lies(filepath.Join(dir, filepath.Base(to))); err != nil || there {
			return err
		}
	}
	return &unanswered{msg: fmt.Sprintf("folder of the trash it went to: not there: %s", to)}
}

// failed is fail of err, or, where err says that a disk did not answer, wait. One
// that said why already (retireFailed) is left as it is.
func (r *Retirer) failed(ctx context.Context, rt *retirement, err error) error {
	if said := new(retireFailed); errors.As(err, &said) {
		return err
	}
	if later := new(unanswered); errors.As(err, &later) {
		return r.wait(ctx, rt, err.Error())
	}
	return r.fail(ctx, rt, err.Error())
}

// unrecorded ends the retirement of rt whose event could not be written, as err
// says: it waits where the library is away, and else it fails.
func (r *Retirer) unrecorded(ctx context.Context, rt *retirement, err error) error {
	const msg = "the event cannot be recorded: %v; the original is kept"
	if away := new(Away); errors.As(err, &away) {
		return r.wait(ctx, rt, fmt.Sprintf(msg, away)) // short: what follows is kept
	}
	return r.fail(ctx, rt, fmt.Sprintf(msg, err))
}

// recording is a test's seam: called right before the event of a retirement is
// written into the title's folder.
var recording = func() {}

// wait leaves the retirement of rt as it stands, to be gone on with later: its
// original stays where it is, and nothing says that it went. It asks no disk, and
// the job leaves it alone for a while (rests). Once ctx ended it says nothing, as fail.
func (r *Retirer) wait(ctx context.Context, rt *retirement, msg string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s := rt.src
	msg += "; asked again later"
	rt.why = msg
	// one whose claim is another's by now, or that is over, is that one's to tell
	tag, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET error = $2, modifiedat = now()
		WHERE id = $1 AND state IN ('present', 'superseded', 'retiring')
		  AND ($3::text IS NULL OR retireeventid = $3::text)`, s.ID, clip(msg, 500), s.RetireEventID)
	if err != nil {
		log.Printf("library: that the retirement of original %s waits could not be noted: %v", s.ID, err)
	}
	// no failure of the step, which has so many attempts and no more
	if rt.superseded == "" && (err != nil || tag.RowsAffected() > 0) {
		if err := r.steps.Upsert(ctx, s.ItemID, processing.StepRetire, processing.StatusPending, nil, &msg); err != nil {
			log.Printf("library: that the retire step of item %s waits could not be noted: %v", s.ItemID, err)
		}
	}
	r.rests(s.ID)
	r.say("source:"+s.ID, fmt.Sprintf("original %s of item %s is not deleted: %s", s.ID, s.ItemID, msg))
	return &retireFailed{msg: fmt.Sprintf("original %s of item %s: %s", s.ID, s.ItemID, msg), waits: true}
}
