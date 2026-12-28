package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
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
	nowhere map[string]bool // files and folders that are nowhere and stop no revert, by their moves' To
	gone    map[string]bool // the extras whose original is nowhere, by id: whether its deletion is noted
	notes   []string        // what its answer names
	said    map[string]bool // the files in the trash one of the notes names
	back    map[string]bool // where files lay, or lie, that a try before this one put back
	// again: the item's folder is in the library once more since it went back to staging;
	// since is where what was written into it is kept, "" where that is nothing.
	again bool
	since string
}

// lost has the revert go on without what mv moved, which is nowhere.
func (g *goingBack) lost(mv JournalEntry) {
	if g.nowhere == nil {
		g.nowhere = map[string]bool{}
	}
	g.nowhere[mv.To] = true
}

// without has the revert go on without the original of the extra id.
func (g *goingBack) without(id string, deleted bool) {
	if g.gone == nil {
		g.gone = map[string]bool{}
	}
	g.gone[id] = deleted
}

// names has a note name the files at paths, which stay in the trash.
func (g *goingBack) names(paths ...string) {
	if g.said == nil {
		g.said = map[string]bool{}
	}
	for _, path := range paths {
		g.said[path] = true
	}
}

// isBack notes the places of a file that a try before this one put back.
func (g *goingBack) isBack(paths ...string) {
	if g.back == nil {
		g.back = map[string]bool{}
	}
	for _, path := range paths {
		g.back[path] = true
	}
}

// leaves has g name each file of o in the trash that the revert does not put back: once
// it is over nothing tells whose they are. So that nobody looked, the trash being away.
func (m *Migration) leaves(g *goingBack, o wasOriginal) {
	files, err := o.aside.files()
	if err != nil {
		g.note("whether a file of %s lies in the trash cannot be told: %v", o.what, err)
		return
	}
	if len(files) == 0 && o.deleted {
		if why, looked := m.noTrash("a file of "+o.what, o); !looked {
			g.note("%s", why)
		}
	}
	goes := map[string]bool{}
	for _, mv := range g.restore {
		goes[mv.From] = true
	}
	for _, path := range files {
		if !goes[path] && !g.said[path] {
			g.note("%s: stays in the trash: %s", o.what, path)
			g.names(path)
		}
	}
}

func (g *goingBack) refuse(format string, args ...any) { g.why = fmt.Sprintf(format, args...) }
func (g *goingBack) note(format string, args ...any) {
	g.notes = append(g.notes, fmt.Sprintf(format, args...))
}

// wasOriginal is an original of a unit as the catalog has it: the title's, or an extra's.
type wasOriginal struct {
	what    string // as an answer names it
	extra   string // the extra it is of, "" for the title's
	removed bool   // an admin removed that extra
	size    int64  // below 0 where it is not recorded
	qh1     *string
	deleted bool // its deletion is noted
	lay     bool // in the trash then
	aside   aside
	record  string     // the folder of its record, "" for none
	at      *time.Time // when its deletion was noted, nil where that is not recorded
	until   time.Time  // the end of the trash's grace, where at is known
	over    bool       // the grace is over, for certain
}

// graceOf has o deleted at noted, moved into the trash at moved, and says whether the
// trash's grace is over by now. A clock set back before either has it run on.
func (o *wasOriginal) graceOf(moved, noted time.Time, grace time.Duration, now time.Time) {
	o.at, o.until = &noted, trashGrace(moved, noted, grace)
	o.over = !now.Before(o.until)
}

// waited reports whether o is an extra's original that lies in the trash still, for all
// that is known: a trash without it is not the one it went to, or a person took it out.
func (o wasOriginal) waited() bool { return o.extra != "" && o.deleted && o.lay && !o.over }

// is tells the original from another file, by its size and quick hash; by its size
// alone where no quick hash is recorded, which is not sure.
func (o wasOriginal) is() (its func(string) (bool, error), sure bool) {
	if o.qh1 != nil && o.size >= 0 {
		return theOriginal(o.size, o.qh1), true
	}
	return func(path string) (bool, error) {
		fi, err := storage.Lstat(path)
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
	_, err := storage.Lstat(path)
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
	x, err := storage.Lstat(a)
	if err != nil {
		return false
	}
	y, err := storage.Lstat(b)
	return err == nil && os.SameFile(x, y)
}

// original looks for the original o, which the adoption moved from old to where place is
// now ("" for one it did not move), and has g put it back from the trash, or says why it
// can't be: nothing but the file recorded is taken for one that was deleted. An extra's
// that is nowhere stops no revert (goingBack.gone) once the trash's grace is over; until
// then its file may only be out of reach (waited).
func (m *Migration) original(g *goingBack, o wasOriginal, place, old string) error {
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
	in, err := o.aside.find(filepath.Base(place), is)
	if err == nil && in == "" && sure { // renamed since
		in, err = o.aside.find("", is)
	}
	if err != nil {
		if itsOld && !placed {
			return nil // put back already; what else lies there is named as unknown (leaves)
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
		why, _ := m.noTrash(o.what, o)
		g.refuse("at the place of %s: another file: %s; %s", o.what, place, why)
	case !sure && in != "" && o.deleted && placed && !oneFile(place, in):
		g.refuse("%s: no quick hash recorded, and two files of its size, which is it cannot be told: %s, %s; "+
			"take the other away, then revert again", o.what, in, place)
	case !sure && in != "" && !placed && itsOld && !oneFile(old, in):
		g.refuse("%s: no quick hash recorded, and two files of its size, which is it cannot be told: %s, %s; "+
			"take the other away, then revert again", o.what, in, old)
	case placed:
		if !itsPlace {
			g.note("%s: %s: not the file recorded (its size, its quick hash)", o.what, place)
		}
		if in != "" && !oneFile(place, in) {
			in = ""
		} // else a stop left it under both names, and the trash's goes
	case in != "" && itsOld && !oneFile(in, old):
		return nil // the one in the trash is a copy of it
	case in != "" && !o.deleted:
		g.refuse("%s is not retired and lies in the trash: %s; put back by the next pass of the retire job, or by hand: "+
			"revert again after", o.what, in)
	case in != "":
	case before && (itsOld || !o.deleted):
		if !itsOld {
			g.note("%s: %s: not the file recorded (its size, its quick hash)", o.what, old)
		} else if !sure {
			g.note("%s: told by its name and size alone, no quick hash recorded: %s", o.what, old)
		}
		return nil
	default:
		others, err := o.aside.all(filepath.Base(place), nil)
		switch {
		case err != nil:
			return err
		case o.extra != "" && o.removed && !o.deleted:
			g.note("%s, which was removed since, is neither at its place nor in the trash", o.what)
			g.without(o.extra, false)
			return nil
		case o.waited():
			why, _ := m.noTrash(o.what, o)
			if len(others) > 0 {
				why += "; of its name there: not the file recorded: " + strings.Join(others, ", ")
			}
			g.refuse("%s", why)
		case len(others) > 0 && o.extra != "" && o.deleted:
			g.note("%s: of its name in the trash: %s: not the file recorded (its size, its quick hash)", o.what, strings.Join(others, ", "))
			g.names(others...)
			g.without(o.extra, true)
			return nil
		case len(others) > 0:
			g.refuse("%s: of its name in the trash: %s: not the file recorded (its size, its quick hash)", o.what, strings.Join(others, ", "))
		case o.deleted:
			why, looked := m.noTrash(o.what, o)
			if o.extra == "" || !looked {
				g.refuse("%s", why)
				return nil
			}
			g.note("%s", why)
			g.without(o.extra, true)
			return nil
		default:
			g.refuse("%s is neither at its place nor in the trash: it is gone, or its disk is away", o.what)
		}
	}
	if g.why != "" {
		return nil
	}
	if before && !oneFile(old, orElse(in, place)) {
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
		if in == "" || !oneFile(place, in) {
			return beforeIsIts(g, what, mv.From, place, before)
		} // else a stop left it under both names, and the trash's goes
		retired = true
	case before && (in == "" || !oneFile(in, mv.From)):
		// put back by a revert that stopped, or by a person
		went := "" // the folder of the trash its original went to
		for _, o := range of {
			if o.deleted && o.lay {
				went = orElse(went, o.aside.trash)
			}
		}
		if in == "" && (went == "" || len(others) > 0 || g.back[mv.To]) {
			return nil // no other than the one there; or named as one that stays (leaves)
		}
		if its, err := copied(mv.From); err != nil || its {
			return err
		}
		if in == "" {
			g.note("%s: expected in the trash: %s; found: no; at its old place: another file: %s", what, went, mv.From)
			return nil
		}
		g.note("%s stays in the trash: %s; at its old place: another file: %s", what, in, mv.From)
		g.names(in)
		return nil
	case in == "" && len(others) == 1:
		in, retired = others[0], whose[others[0]]
		g.note("%s: told by its name alone, its record has no copy of it: %s", what, in)
	case in == "":
		empty := ""
		for _, o := range of {
			if len(others) > 0 || !o.deleted {
				continue
			}
			o.lay = true // of a file beside its original nothing says it
			why, looked := m.noTrash(what+", "+mv.From+",", o)
			if !looked {
				g.refuse("%s", why)
				return nil
			}
			if strings.Contains(why, trashEmpty) {
				empty = "; " + why
			}
		}
		g.lost(mv)
		g.names(others...)
		if len(others) > 1 {
			g.note("%s is not put back: %s: several of its name in the trash, its record has a copy of none: %s", what, mv.From,
				strings.Join(others, ", "))
		} else {
			g.note("%s is not put back: %s: neither at its place nor in the trash%s", what, mv.From, empty)
		}
		return nil
	}
	if in != "" && !retired {
		g.refuse("%s lies in the trash, its original not retired: %s; put back by the next pass of the retire job, or by hand: "+
			"revert again after", what, in)
		return nil
	}
	if err := beforeIsIts(g, what, mv.From, in, before); err != nil || g.why != "" {
		return err
	}
	g.restore = append(g.restore, Move{Kind: mv.Kind, From: in, To: place})
	return nil
}

// beforeIsIts refuses a file that goes back to old where another lies (before): one that
// a stop left under both names, now being the other, is the same.
func beforeIsIts(g *goingBack, what, old, now string, before bool) error {
	if before && !oneFile(old, now) {
		g.refuse("%s can't go back: at its old place: another file: %s", what, old)
	}
	return nil
}

// folderBack asks whether a move of a package's folder, of the item's, or of what was
// left of an old package can be undone: it lies at place, and nothing at its old one; or
// it was undone already. That of an extra that was removed may be nowhere: it is deleted
// after its grace.
func folderBack(g *goingBack, mv JournalEntry, place string, removed map[string]bool) error {
	placed, err := lies(place)
	if err != nil {
		return err
	}
	if mv.Kind == MovePublish && g.again {
		return nil // back in staging; what is in the library again is not it
	}
	before, err := lies(mv.From)
	if err == nil && !placed && !before {
		for id, is := range removed {
			if is && slices.Contains(strings.Split(filepath.ToSlash(place), "/"), id) {
				g.note("the package of extra %s is not put back: %s: deleted since the extra was removed", id, place)
				g.lost(mv)
				return nil
			}
		}
	}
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
// revert that stopped; "" where it is at neither. again says that it is staged, and
// something at its place all the same: a folder without the item's record.
func folderNow(u *Unit) (dir string, again bool, err error) {
	record := map[string]bool{}
	var at []string
	for _, dir := range []string{u.ItemDir, u.StagedDir} {
		there, err := lies(dir)
		if err != nil {
			return "", false, err
		}
		if there {
			at = append(at, filepath.Clean(dir))
			if record[dir], err = lies(filepath.Join(dir, ItemFile)); err != nil {
				return "", false, err
			}
		}
	}
	switch {
	case len(at) == 0:
		return "", false, nil
	case len(at) == 2 && !record[u.ItemDir] && record[u.StagedDir]:
		return at[1], true, nil
	}
	return at[0], false, nil
}

// writtenSince looks through the folder dir of an item that is staged again: other is a
// file in it that is no event and no record, "" for none, and some whether it holds
// events or records.
func writtenSince(dir string) (other string, some bool, err error) {
	err = storage.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return notReady(path, err)
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		top, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if !d.Type().IsRegular() || top != "events" && top != "metadata" && filepath.Ext(path) != ".json" && d.Name() != SumsFile {
			other = path
			return fs.SkipAll
		}
		some = true
		return nil
	})
	return other, some, err
}

// sinceDir is a new folder beside the run's journal for what was written into the folder
// of the item id after it went back to staging.
func (m *Migration) sinceDir(id string) (string, error) {
	for n := 1; ; n++ {
		dir := filepath.Join(m.Dir, "since", id, strconv.Itoa(n))
		if there, err := lies(dir); err != nil || !there {
			return dir, err
		}
	}
}

// removeEmpty removes the folder dir and those in it, as far as they hold nothing.
func removeEmpty(dir string) {
	entries, _ := storage.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			removeEmpty(filepath.Join(dir, e.Name()))
		}
	}
	_ = storage.Remove(dir)
}

// allBack reports whether nothing lies any more where the adoption's moves put it, the
// item's folder folder aside where that is there again.
func allBack(moves []JournalEntry, folder string, again bool) bool {
	for _, mv := range moves {
		if again && filepath.Clean(mv.To) == filepath.Clean(folder) {
			continue
		}
		if _, err := storage.Lstat(mv.To); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}
