package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Where the files of an adoption lie when it is reverted. A revert may have stopped at
// any step: what it did is told by the disk, as the journal may lack the last of it. So
// each file is looked for at the three places it may have by then: where the adoption
// put it, in the trash where it was retired since, and where it was before, where a
// revert put it back already. It is asked of all of them before the first one moves: a
// revert that can't go through to its end is refused, not begun.

// The steps of a revert a test is told of (atRevert).
const (
	backEvents    = "the events of what it undoes deleted"
	backRestored  = "an original out of the trash, not journaled"
	backCleaned   = "the originals out of the trash, journaled"
	backMoved     = "a move undone, not journaled"
	backJournaled = "a move undone, journaled"
	backDatabase  = "the database restored, not committed"
	backCommitted = "the database committed, nothing journaled of it"
	backPruned    = "all done, its end not journaled"
)

// atRevert is a test's seam: told of each step of a revert; nil in the service.
var atRevert func(step, path string)

func revertStep(step, path string) {
	if atRevert != nil {
		atRevert(step, path)
	}
}

// goingBack is what a revert of a unit does beside undoing its moves.
type goingBack struct {
	why     string          // it is refused, "" where it can go
	over    bool            // all of it is done but the journal's last line
	folder  string          // where the item's folder lies: published, or staged again
	events  []string        // of the deletions it undoes
	restore []Move          // out of the trash
	asides  []aside         // the folders they lay in
	nowhere map[string]bool // files that came with an original and are nowhere, by their moves' To
	notes   []string        // what its answer names
}

func (g *goingBack) refuse(format string, args ...any) { g.why = fmt.Sprintf(format, args...) }
func (g *goingBack) note(format string, args ...any) {
	g.notes = append(g.notes, fmt.Sprintf(format, args...))
}

// wasOriginal is an original of a unit as the catalog has it: the title's, or an extra's.
type wasOriginal struct {
	what    string // as an answer names it
	size    int64  // below 0 where it is not recorded
	qh1     *string
	deleted bool // its deletion is noted
	lay     bool // in the trash then
	aside   aside
	record  string // the folder of its record, "" for none
}

// is tells the original from another file, by its size and quick hash; by its size
// alone where no quick hash is recorded, which is not sure.
func (o wasOriginal) is() (its func(string) (bool, error), sure bool) {
	if o.qh1 != nil && o.size >= 0 {
		return theOriginal(o.size, o.qh1), true
	}
	return func(path string) (bool, error) {
		fi, err := os.Lstat(path)
		if err != nil {
			return false, notReady(path, err)
		}
		return fi.Mode().IsRegular() && (o.size < 0 || fi.Size() == o.size), nil
	}, false
}

// lies reports whether something lies at path; an error where that can't be told.
func lies(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	_, err := os.Lstat(path)
	if NotThere(err) {
		return false, nil
	}
	if err != nil {
		return false, notReady(path, err)
	}
	return true, nil
}

// oneFile reports whether a and b are two names of one file.
func oneFile(a, b string) bool {
	x, err := os.Lstat(a)
	if err != nil {
		return false
	}
	y, err := os.Lstat(b)
	return err == nil && os.SameFile(x, y)
}

// original looks for the original o, which the adoption moved from old to where place is
// now ("" for one it did not move), and has g put it back from the trash, or says why it
// can't be: nothing but the file recorded is taken for one that was deleted.
func (m *Migration) original(g *goingBack, o wasOriginal, place, old string, link bool) error {
	is, sure := o.is()
	placed, err := lies(place)
	if err != nil {
		return err
	}
	before, err := lies(old)
	if err != nil {
		return err
	}
	itsOld := false
	if before {
		if itsOld, err = is(old); err != nil {
			return err
		}
	}
	if o.deleted {
		g.asides = append(g.asides, o.aside)
	}
	if itsOld && !placed && !link {
		return nil // put back by a revert that stopped, or by a person
	}
	in, err := o.aside.find(filepath.Base(place), is)
	if err == nil && in == "" && sure { // renamed since
		in, err = o.aside.find("", is)
	}
	if err != nil {
		if itsOld && !placed {
			return nil
		}
		g.refuse("whether %s is in the trash cannot be told: %v", o.what, err)
		return nil
	}
	itsPlace := false
	if placed {
		if itsPlace, err = is(place); err != nil {
			return err
		}
	}
	switch {
	case placed && in != "" && !itsPlace && !oneFile(place, in):
		g.refuse("%s lies in the trash: %s; at its place: another file: %s; take that one away, then revert again", o.what, in, place)
	case placed && o.deleted && !itsPlace:
		g.refuse("at the place of %s: another file: %s; %s", o.what, place, m.noTrash(o.what, o.aside, o.lay))
	case placed:
		if !itsPlace {
			g.note("%s: %s: not the file recorded (its size, its quick hash)", o.what, place)
		}
		in = "" // a second name of it goes with the retire job
	case in != "" && itsOld && !oneFile(in, old):
		return nil // the one in the trash is a copy of it
	case in != "" && !o.deleted:
		g.refuse("%s is not retired and lies in the trash: %s; put back by the next pass of the retire job, or by hand: "+
			"revert again after", o.what, in)
	case in != "":
	case before && (itsOld || !o.deleted):
		if !itsOld {
			g.note("%s: %s: not the file recorded (its size, its quick hash)", o.what, old)
		}
		return nil
	default:
		others, err := o.aside.all(filepath.Base(place), nil)
		switch {
		case err != nil:
			return err
		case len(others) > 0:
			g.refuse("%s: of its name in the trash: %s: not the file recorded (its size, its quick hash)", o.what, strings.Join(others, ", "))
		case o.deleted:
			g.refuse("%s", m.noTrash(o.what, o.aside, o.lay))
		default:
			g.refuse("%s is neither at its place nor in the trash: it is gone, or its disk is away", o.what)
		}
	}
	if g.why != "" {
		return nil
	}
	if before && !(link && oneFile(old, orElse(in, place))) {
		g.refuse("%s can't go back: at its old place: another file: %s", o.what, old)
		return nil
	}
	if in == "" {
		if !sure && o.deleted {
			g.note("%s: told by its name and size alone, no quick hash recorded: %s", o.what, place)
		}
		return nil
	}
	if !sure {
		all, err := o.aside.all(filepath.Base(place), is)
		if err != nil {
			return err
		}
		if len(all) > 1 {
			g.refuse("%s: no quick hash recorded, and several files of its name and size in the trash: %s", o.what, strings.Join(all, ", "))
			return nil
		}
		g.note("%s: told by its name and size alone, no quick hash recorded: %s", o.what, in)
	}
	g.restore = append(g.restore, Move{Kind: MoveOriginal, From: in, To: place})
	return nil
}

// beside looks for a file that came with one of the originals of, which the adoption
// moved from old to where place is now, and has g put it back from the trash. It is told
// by the copy its original's record has. One told by its name alone, and one that is
// nowhere, g names: neither stops a revert.
func (m *Migration) beside(g *goingBack, of []wasOriginal, mv JournalEntry, place string) error {
	what, base := "a file that came with its original", filepath.Base(place)
	placed, err := lies(place)
	if err != nil {
		return err
	}
	before, err := lies(mv.From)
	if err != nil {
		return err
	}
	copied := func(path string) (bool, error) {
		for _, o := range of {
			if o.record == "" {
				continue
			}
			if its, err := keptIn(o.record, path); err != nil || its {
				return its, err
			}
		}
		return false, nil
	}
	in, retired := "", false
	var others []string
	whose := map[string]bool{} // whether the original is deleted that each of others went with
	deleted := false
	for _, o := range of {
		deleted = deleted || o.deleted
		if in != "" {
			continue
		}
		if in, err = o.aside.find(base, copied); err == nil && in == "" {
			var named []string
			named, err = o.aside.all(base, nil)
			for _, path := range named {
				others, whose[path] = append(others, path), o.deleted
			}
		}
		if err != nil {
			if before && !placed {
				return nil // put back already
			}
			g.refuse("whether %s is in the trash cannot be told: %s: %v", what, place, err)
			return nil
		}
		retired = o.deleted
	}
	switch {
	case placed:
		its, err := copied(place)
		if err != nil {
			return err
		}
		if in != "" && !its && !oneFile(place, in) {
			g.refuse("%s lies in the trash: %s; at its place: another file: %s; take that one away, then revert again", what, in, place)
			return nil
		}
		if deleted && !its {
			g.note("%s: told by its name alone, its record has no copy of it: %s", what, place)
		}
		in = ""
	case before && (in == "" || !oneFile(in, mv.From)):
		// put back by a revert that stopped, or by a person
		if in != "" {
			if its, err := copied(mv.From); err != nil {
				return err
			} else if !its {
				g.note("%s stays in the trash: %s; at its old place: another file: %s", what, in, mv.From)
			}
		}
		return nil
	case in == "" && len(others) == 1:
		in, retired = others[0], whose[others[0]]
		g.note("%s: told by its name alone, its record has no copy of it: %s", what, in)
	case in == "":
		if g.nowhere == nil {
			g.nowhere = map[string]bool{}
		}
		g.nowhere[mv.To] = true
		if len(others) > 1 {
			g.note("%s is not put back: %s: several of its name in the trash, its record has a copy of none: %s", what, mv.From,
				strings.Join(others, ", "))
		} else {
			g.note("%s is not put back: %s: neither at its place nor in the trash", what, mv.From)
		}
		return nil
	}
	if in != "" && !retired {
		g.refuse("%s lies in the trash, its original not retired: %s; put back by the next pass of the retire job, or by hand: "+
			"revert again after", what, in)
		return nil
	}
	if before && !(mv.Kind == MoveLink && oneFile(mv.From, orElse(in, place))) {
		g.refuse("%s can't go back: at its old place: another file: %s", what, mv.From)
		return nil
	}
	if in != "" {
		g.restore = append(g.restore, Move{Kind: mv.Kind, From: in, To: place})
	}
	return nil
}

// folderBack asks whether a move of a package's folder, of the item's, or of what was
// left of an old package can be undone: it lies at place, and nothing at its old one; or
// it was undone already.
func folderBack(g *goingBack, mv JournalEntry, place string) error {
	placed, err := lies(place)
	if err != nil {
		return err
	}
	before, err := lies(mv.From)
	switch {
	case err != nil:
		return err
	case placed && before:
		g.refuse("the %s move of %s can't be undone: at its old place: %s", mv.Kind, place, mv.From)
	case !placed && !before:
		g.refuse("the %s move of %s can't be undone: it is not there, nor at its old place, %s", mv.Kind, place, mv.From)
	}
	return nil
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// extraBefore is the size and quick hash the extra id had before the adoption, as before
// says: a deletion of one that was nowhere takes the hash from its row (noteExtra).
func (b *unitBefore) extraBefore(id string) (size *int64, qh1 *string) {
	for _, x := range b.Extras {
		var was struct {
			ID   string  `json:"id"`
			Size *int64  `json:"sourcesize"`
			QH1  *string `json:"sourceqh1"`
		}
		if json.Unmarshal(x, &was) == nil && was.ID == id {
			return was.Size, was.QH1
		}
	}
	return nil, nil
}

// folderNow is where the folder of the unit u lies: at its place, or staged again by a
// revert that stopped; "" where it is at neither.
func folderNow(u *Unit) (string, error) {
	for _, dir := range []string{u.ItemDir, u.StagedDir} {
		there, err := lies(dir)
		if err != nil {
			return "", err
		}
		if there {
			return filepath.Clean(dir), nil
		}
	}
	return "", nil
}

// allBack reports whether nothing lies any more where the adoption's moves put it.
func allBack(moves []JournalEntry) bool {
	for _, mv := range moves {
		if _, err := os.Lstat(mv.To); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}
