package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// How a file leaves its place for good. A call of the system that moves one may
// end long after it was made, its share slow or away: by then the database ended
// the transaction it was asked in, and the title may be held, or have another file
// there. So nothing is unlinked at its place, whatever library.trash.grace is:
//
//  1. Where an original goes is noted, and committed (noteMove): from then on one
//     that is nowhere, while the trash is away, is no original that is gone.
//  2. It is renamed, to a name nobody else gives, and used once:
//     <trash>/moving-<8 hex>/<name>, <trash> its folder in the trash. Where that is
//     on another filesystem, the folder is one beside the original,
//     .<sourceId>.trash, hidden from every scan, which the one in the trash names
//     (besideMark).
//  3. The transaction it was asked in is asked everything again (goesStill). Where
//     it ended, or the title may not go any more, the file is put back.
//  4. Its deletion is noted and committed (deleted), asked once more in there, and
//     whether it lay in the trash then (trashpath).
//  5. With a trash grace of 0 it is unlinked, from the trash (finish). Else the
//     purge deletes it there: only what is noted deleted and lay in the trash, and
//     each file only as the one recorded (cleanup.go).
//
// Whoever stops in between leaves the file at its place, in the trash, or, while it
// is put back, under both names: the next pass tells which (whereIs), and finishes
// it or puts it back; so it does with one whose retirement was called off meanwhile
// (strays). A late unlink of the name a file had in the trash finds no other there.

const (
	// movingPrefix begins the name of the folder a file is moved into.
	movingPrefix = "moving-"
	// besideMark is the file of a folder of the trash that says which folder on
	// another filesystem has its files.
	besideMark = ".beside"
	// extraPrefix begins the name of an extra's folder in the trash
	// (ExtraTrashDir).
	extraPrefix = "extra-"
	// backWait is how long putting a file back may wait for the catalog.
	backWait = time.Minute
)

// The steps of a move a test is told of (atMove).
const (
	stepMoving  = "right before the file leaves its place"
	stepMoved   = "it lies in the trash, nothing asked again yet"
	stepAsked   = "asked again, its transaction not over yet"
	stepSettled = "all its files in the trash, its deletion not noted yet"
	stepNoted   = "its deletion noted, nothing cleaned up yet"
	stepLinked  = "put back, its name in the trash there still"
	// of a superseded version's folder (removeVersion)
	stepRemoving = "its removal noted, its folder there still"
	// of an old package's folder (legacyPackage)
	stepLegacy = "right before its folder is looked for"
	// of what goes for good from the trash or the legacy folder (purge)
	stepPurging = "listed to go for good, not asked yet"
)

// atMove is a test's seam: told of each step of the move of the file at path; nil
// in the service.
var atMove func(step, path string)

func moveStep(step, path string) {
	if atMove != nil {
		atMove(step, path)
	}
}

// linkFile, renameFile and renameNew are os.Link, os.Rename and renameOver nothing: a
// test's own, of a share that has no hard links, or of a trash on another filesystem.
var (
	linkFile   = storage.Link
	renameFile = storage.Rename
	renameNew  = renameOverNothing
)

var (
	// errTaken says a file is not put back: something lies at its place.
	errTaken = errors.New("another file at its place")
	// errNoLink says a file is not put back: its file system gives it no second name,
	// has no rename that overwrites nothing (renameNew), and any other could overwrite
	// what comes there meanwhile. A person puts it back.
	// whyByHand says why, after it.
	errNoLink = errors.New("to be put back by hand")
)

// noSuchRename reports whether err says that the filesystem, or the system, has no rename
// that overwrites nothing.
func noSuchRename(err error) bool {
	for _, never := range []error{syscall.EINVAL, syscall.ENOSYS, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		if errors.Is(err, never) {
			return true
		}
	}
	return false
}

// whyByHand says why the file at path is moved by nobody but a person: what its second
// name failed for, whose the file is, as another user's gets none on most systems, and
// that there is no other way that overwrites nothing.
func whyByHand(path string, link error) string {
	no := new(os.LinkError)
	if errors.As(link, &no) {
		link = no.Err
	}
	why := fmt.Sprintf("hard link: %v", link)
	if fi, err := storage.Lstat(path); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			why += fmt.Sprintf("; owner: user %d; service: user %d", st.Uid, os.Geteuid())
		}
	}
	return why + "; rename that overwrites nothing: not on this file system"
}

// newMove is the name of the folder one move takes its file into.
func newMove() string { return movingPrefix + NewID()[:8] }

// isMove reports whether the folder at path is one a move takes its file into.
func isMove(path string) bool { return strings.HasPrefix(filepath.Base(path), movingPrefix) }

// isMark reports whether name is that of a besideMark, or of one half written.
func isMark(name string) bool {
	return name == besideMark || strings.HasPrefix(name, "."+besideMark+".tmp-")
}

// aside is where the files of an original lie once they left their places, by the
// name of its folder in the trash: trash, the one its retirement goes to ("" for
// none), those of other days, and those beside it on another filesystem.
type aside struct {
	name, trash, beside string
	older, besides      []string
	err                 error // of a trash that can't be read
}

// asideOf is the aside of the original at place whose folder in the trash is name.
func asideOf(p Paths, name, trash, place string) aside {
	a := aside{name: name, trash: trash}
	if place != "" {
		a.beside = filepath.Join(filepath.Dir(place), besideName(name))
	}
	all := p.TrashTop()
	days, err := storage.ReadDir(all)
	if err != nil && !NotThere(err) {
		a.err = notReady(all, err)
	}
	for _, day := range days {
		dir := filepath.Join(all, day.Name(), name)
		fi, err := storage.Stat(dir)
		if StorageAway(err) != nil {
			a.err = notReady(all, err)
			break
		}
		if err != nil || !fi.IsDir() {
			continue
		}
		if dir != filepath.Clean(trash) {
			a.older = append(a.older, dir)
		}
		beside, err := besideOf(dir)
		if err != nil {
			a.err = notReady(all, err)
			break
		}
		if beside != "" && beside != a.beside {
			a.besides = append(a.besides, beside)
		}
	}
	return a
}

// aside is the aside of the original of rt.
func (rt *retirement) aside(p Paths) aside {
	return asideOf(p, rt.src.ID, trashOf(p, rt), deref(rt.src.ArrivalPath))
}

// besideName is the name of the folder beside an original its files go to, name
// being that of its folder in the trash.
func besideName(name string) string { return "." + name + besideSuffix }

const besideSuffix = ".trash"

// IsBeside reports whether a folder's name is a besideName: no scan reads it, in
// either layout.
func IsBeside(name string) bool {
	of, ok := strings.CutSuffix(name, besideSuffix)
	return ok && len(of) > 1 && of[0] == '.'
}

// markedBeside is the folder beside the original that the folder dir of the trash
// names, "" for none.
func markedBeside(dir string) string {
	beside, _ := besideOf(dir)
	return beside
}

// besideOf is markedBeside, and an error where the storage of the trash went away
// before it said.
func besideOf(dir string) (string, error) {
	b, err := storage.ReadFile(filepath.Join(dir, besideMark))
	if away := StorageAway(err); away != nil {
		return "", away
	}
	beside := strings.TrimSpace(string(b))
	if err != nil || !filepath.IsAbs(beside) || filepath.Base(beside) != besideName(filepath.Base(dir)) {
		return "", nil
	}
	return filepath.Clean(beside), nil
}

// trashes are the folders of a in the trash, and nextTo those beside the original.
func (a aside) trashes() []string { return named(append([]string{a.trash}, a.older...)) }
func (a aside) nextTo() []string  { return named(append([]string{a.beside}, a.besides...)) }

func named(dirs []string) (out []string) {
	for _, dir := range dirs {
		if dir != "" {
			out = append(out, dir)
		}
	}
	return out
}

// files are the files that lie in a.
func (a aside) files() ([]string, error) {
	if a.err != nil {
		return nil, a.err
	}
	var out []string
	for _, dir := range append(a.trashes(), a.nextTo()...) {
		in := []string{dir}
		for i := 0; i < len(in); i++ {
			entries, err := storage.ReadDir(in[i])
			if NotThere(err) {
				continue
			}
			if err != nil {
				return nil, notReady(in[i], err)
			}
			for _, e := range entries {
				switch path := filepath.Join(in[i], e.Name()); {
				case i == 0 && e.IsDir() && isMove(path):
					in = append(in, path)
				case e.Type().IsRegular() && !isMark(e.Name()) && !IsArtefact(e.Name()):
					out = append(out, path)
				}
			}
		}
	}
	return out, nil
}

// all are the files of the name base that lie in a and is takes for the one (nil: any).
func (a aside) all(base string, is func(string) (bool, error)) (out []string, err error) {
	files, err := a.files()
	for _, path := range files {
		if filepath.Base(path) != base {
			continue
		}
		if is != nil {
			if it, err := is(path); err != nil {
				return nil, err
			} else if !it {
				continue
			}
		}
		out = append(out, path)
	}
	return out, err
}

// find is where the file of the name base ("": of any) lies in a that is takes for the
// one (nil: any), "" where there is none.
func (a aside) find(base string, is func(string) (bool, error)) (string, error) {
	files, err := a.files()
	for _, path := range files {
		if base != "" && filepath.Base(path) != base {
			continue
		}
		if is == nil {
			return path, nil
		}
		if it, err := is(path); err != nil {
			return "", err
		} else if it {
			return path, nil
		}
	}
	return "", err
}

// unasked is the file of the name base in a that was moved and nothing asked of it
// after: it lies where a move left it.
func (a aside) unasked(base string) (string, error) {
	return a.find(base, func(path string) (bool, error) { return isMove(filepath.Dir(path)), nil })
}

// theOriginal tells the original recorded with size and qh1 from another file.
func theOriginal(size int64, qh1 *string) func(string) (bool, error) {
	return func(path string) (bool, error) {
		fi, err := storage.Lstat(path)
		if err != nil {
			return false, notReady(path, err)
		}
		if fi.Size() != size || qh1 == nil {
			return false, nil
		}
		_, got, err := QH1(path)
		if err != nil {
			return false, notReady(path, err)
		}
		return got == *qh1, nil
	}
}

// whereIs is where the original lies that belongs at place, as is tells it (nil:
// any file of its name): at place, or in a, "" where it is nowhere. One that a stop
// left under both names, while it was put back, has its place alone after. An
// unanswered where it lies in a and another file at its place, which a person has
// to tell.
func whereIs(place string, a aside, is func(string) (bool, error)) (string, error) {
	fi, err := storage.Lstat(place)
	if err != nil && !NotThere(err) {
		return "", notReady(place, err)
	}
	in, failed := a.find(filepath.Base(place), is)
	switch {
	case failed != nil:
		return "", failed
	case err != nil:
		return in, nil
	case in == "":
		return place, nil
	}
	twin, err := storage.Lstat(in)
	if err != nil {
		return "", notReady(in, err)
	}
	if os.SameFile(fi, twin) {
		if err := storage.Remove(in); err != nil {
			return "", notReady(in, err)
		}
		a.clean()
		return place, nil
	}
	if is != nil && fi.Mode().IsRegular() {
		if it, err := is(place); err != nil {
			return "", err
		} else if it {
			return place, nil // the one in the trash goes with it
		}
	}
	return "", takenFrom(in)
}

// takenFrom says that the original in the trash at in can't go back.
func takenFrom(in string) error {
	return &unanswered{msg: fmt.Sprintf("original in the trash: %s; at its place: another file", in)}
}

// locate notes where the original of rt lies (at), "" where it is nowhere.
func (r *Retirer) locate(rt *retirement) (err error) {
	if place := deref(rt.src.ArrivalPath); place != "" {
		rt.at, err = whereIs(place, rt.aside(PathsOf(r.cfg)), theOriginal(rt.src.SizeBytes, rt.src.QH1))
	}
	return err
}

// movedAway reports whether the original of rt lies in the trash.
func (rt *retirement) movedAway() bool { return rt.at != "" && rt.at != deref(rt.src.ArrivalPath) }

// noteMove notes that the original of rt is about to go into the trash, and answers
// the name of the folder it goes into there, which its row has as its trashpath from
// now on: committed before it moves, by whoever holds its claim still.
func (r *Retirer) noteMove(ctx context.Context, p Paths, rt *retirement) (string, error) {
	s, move := *rt.src, newMove()
	trash := trashOf(p, rt)
	if trash == "" {
		return "", errors.New("the catalog does not say where its trash is")
	}
	to := filepath.Join(trash, move)
	tag, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET trashpath = $2, modifiedat = now()
		WHERE id = $1 AND state = 'retiring' AND retireeventid IS NOT DISTINCT FROM $3`, s.ID, to, s.RetireEventID)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		if err := r.claimedStill(ctx, rt); err != nil {
			return "", err
		}
		return "", errors.New("where it goes could not be noted")
	}
	s.TrashPath = &to
	rt.src = &s // its caller has the other
	return move, nil
}

// moving is the folder of the trash the original of the source s went to, or was
// about to, "" where nothing says that it left its place.
func (s *Source) moving() string {
	if to := deref(s.TrashPath); isMove(to) {
		return to
	}
	return ""
}

// take moves the file at path into the folder move of a, and answers where it lies
// then.
func (a aside) take(path, move string) (string, error) {
	moveStep(stepMoving, path)
	if a.trash == "" {
		return "", errors.New("the catalog does not say where its trash is")
	}
	to, err := moveApart(path, a.trash, move)
	if !errors.Is(err, syscall.EXDEV) {
		return to, err
	}
	// said before it goes, so that what a stop leaves there is found
	if err := MkdirAll(a.trash); err != nil {
		return "", fmt.Errorf("the trash %s cannot be made: %v", a.trash, err)
	}
	if err := WriteFile(filepath.Join(a.trash, besideMark), []byte(a.beside+"\n")); err != nil {
		return "", fmt.Errorf("the trash %s cannot be written: %v", a.trash, err)
	}
	if to, err = moveApart(path, a.beside, move); err != nil {
		a.clean()
	}
	return to, err
}

// moveApart renames the file at path into the folder move of dir, its own.
func moveApart(path, dir, move string) (string, error) {
	in := filepath.Join(dir, move)
	if err := MkdirAll(in); err != nil {
		return "", fmt.Errorf("the trash %s cannot be made: %v", dir, err)
	}
	to := filepath.Join(in, filepath.Base(path))
	if err := renameFile(path, to); err != nil {
		if _, gone := storage.Lstat(to); gone != nil { // else it went, and its answer was lost
			_ = storage.Remove(in)
			_ = storage.Remove(dir)
			return "", err
		}
	}
	return to, nil
}

// clean removes the folders of a that hold nothing but what operating systems drop
// there. The one beside the original stays named in the trash while the folder it lies
// in is not there either: its disk may be away, and a file in it is found by that name
// alone.
func (a aside) clean() {
	var empty func(dir string)
	empty = func(dir string) {
		entries, _ := storage.ReadDir(dir)
		for _, e := range entries {
			switch path := filepath.Join(dir, e.Name()); {
			case IsArtefact(e.Name()) || isMark(e.Name()) && e.Name() != besideMark:
				_ = storage.RemoveAll(path)
			case e.IsDir() && isMove(path):
				empty(path)
			}
		}
		_ = storage.Remove(dir)
	}
	for _, dir := range a.nextTo() {
		empty(dir)
	}
	for _, dir := range a.trashes() {
		if beside := markedBeside(dir); beside != "" {
			_, err := storage.Lstat(beside)
			if _, above := storage.Stat(filepath.Dir(beside)); NotThere(err) && above == nil {
				_ = storage.Remove(filepath.Join(dir, besideMark))
			}
		}
		empty(dir)
		_ = storage.Remove(filepath.Dir(dir)) // its day, once empty
	}
}

// putIn puts the file at in back at place, under root, over nothing: errTaken where
// something lies there. It gets its place as a second name and loses the other
// after, so that a stop leaves it under one at least. Where it gets no second name (a
// share without them, or a file of another user's, which Linux links for its owner
// alone where fs.protected_hardlinks is set) it is renamed, if the filesystem has a
// rename that fails where something is (renameNew); else it stays where it is
// (errNoLink): no look at the place keeps any other rename from overwriting what comes
// there after it.
func putIn(in, place, root string) error {
	dir := filepath.Dir(place)
	if _, err := storage.Stat(dir); NotThere(err) {
		// pruned since; not to be made on another disk, its own being away
		if _, err := storage.Stat(root); err != nil {
			return notReady(root, err)
		}
		if same, err := sameFilesystem(in, dir); err != nil {
			return err
		} else if !same {
			return notReady(root, errors.New("another disk than the trash's"))
		}
		if err := MkdirAll(dir); err != nil {
			return err
		}
	}
	if err := linkFile(in, place); err != nil {
		there, taken := storage.Lstat(place)
		mine, gone := storage.Lstat(in)
		switch {
		case taken == nil && NotThere(gone):
			return nil // another put it back
		case taken == nil && (gone != nil || !os.SameFile(there, mine)):
			return errTaken
		case taken == nil: // it has both names already
		case !NotThere(taken):
			return taken
		case gone != nil:
			return gone
		default:
			for _, never := range []error{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.EMLINK, syscall.EXDEV} {
				if errors.Is(err, never) {
					return putNew(in, place, err)
				}
			}
			return err
		}
	}
	moveStep(stepLinked, place)
	return storage.Remove(in)
}

// putNew is putIn of a file that gets no second name, for link.
func putNew(in, place string, link error) error {
	err := renameNew(in, place)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrExist):
		return errTaken
	case noSuchRename(err), errors.Is(err, syscall.EXDEV):
		return fmt.Errorf("%w; %s", errNoLink, whyByHand(in, link))
	}
	return err
}

// underTitle has do go on under the title's lock, in a transaction of its own that
// outlives ctx: what was moved is put back whoever gave the retirement up. What do
// asks it keeps, and nothing is written in it.
func (r *Retirer) underTitle(ctx context.Context, itemID string, do func(context.Context, pgx.Tx) error) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), backWait)
	defer stop()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	wait := lookWait
	if r.fileWait > 0 {
		wait = r.fileWait
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, max(1, wait.Milliseconds()))); err != nil {
		return err
	}
	if err := endIdle(ctx, tx, r.limits.idle); err != nil {
		return err
	}
	if err := LockItem(ctx, tx, itemID); err != nil {
		return err
	}
	return do(ctx, tx)
}

// putBack puts the original of rt, where it lies in the trash, and the files that
// went with it back at their places. One whose deletion was noted meanwhile stays,
// as whoever noted it has it; a file put at its place since, which a late call took
// for it, goes back all the same. Where the original can't go back it is an
// unanswered, saying where it lies: the next pass asks again.
func (r *Retirer) putBack(ctx context.Context, rt *retirement) error {
	s, p, place := rt.src, PathsOf(r.cfg), deref(rt.src.ArrivalPath)
	root, err := r.originalRootOf(p, rt, place)
	if err != nil {
		return err
	}
	a := rt.aside(p)
	err = r.underTitle(ctx, s.ItemID, func(ctx context.Context, tx pgx.Tx) error {
		var state string
		err := tx.QueryRow(ctx, `SELECT state FROM com_nalet_katalog_itemsources WHERE id = $1`, s.ID).Scan(&state)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if state == SourceDeleted {
			if rt.movedAway() && !wasIts(rt.at, rt.seen, s.SizeBytes, s.QH1) {
				if err := putIn(rt.at, place, root); err != nil {
					return err
				}
				log.Printf("library: a file that took the place of original %s of item %s is put back: %s", s.ID, s.ItemID, place)
			}
			return r.notOurs(rt, state)
		}
		if rt.movedAway() {
			if err := putIn(rt.at, place, root); err != nil {
				return err
			}
			log.Printf("library: original %s of item %s is put back: %s", s.ID, s.ItemID, place)
			rt.at = place
		}
		return r.restBack(ctx, tx, p, rt, a)
	})
	a.clean()
	theirs := new(retireFailed)
	switch {
	case err == nil || errors.As(err, &theirs):
		return err
	case !rt.movedAway(): // the original is where it was
		log.Printf("library: the files beside original %s of item %s are not put back: %v", s.ID, s.ItemID, err)
		return nil
	case errors.Is(err, errTaken):
		err = takenFrom(rt.at)
	default:
		err = &unanswered{fmt.Sprintf("original in the trash: %s; not put back: %v", rt.at, err), errors.Is(err, errNoLink)}
		if !byHand(err) {
			return err
		}
	}
	r.noteAside(ctx, s, a, rt.at, err)
	return err
}

// noteAside notes that the original s lies in the trash at in and can't go back, for
// why, in its row and in the log: a person has to see to it.
func (r *Retirer) noteAside(ctx context.Context, s *Source, a aside, in string, why error) {
	to := a.trashOfFile(in)
	if dir := filepath.Dir(in); isMove(dir) {
		to = filepath.Join(to, filepath.Base(dir))
	}
	if _, err := r.pool.Exec(context.WithoutCancel(ctx), `UPDATE com_nalet_katalog_itemsources SET error = $2, trashpath = $3,
			modifiedat = now()
		WHERE id = $1 AND state <> 'deleted' AND (error IS DISTINCT FROM $2 OR trashpath IS DISTINCT FROM $3)`,
		s.ID, clip(why.Error(), 500), to); err != nil {
		log.Printf("library: that original %s lies in the trash could not be noted: %v", s.ID, err)
	}
	r.say("aside:"+s.ID, fmt.Sprintf("original %s of item %s: %v", s.ID, s.ItemID, why))
}

// trashOfFile is the folder in the trash of the file at path, which lies in a: the
// one that names the folder beside the original, where it lies in that.
func (a aside) trashOfFile(path string) string {
	for _, dir := range a.trashes() {
		if beside := markedBeside(dir); Within(dir, path) || beside != "" && Within(beside, path) {
			return dir
		}
	}
	return a.trash
}

// restBack puts the files that lie in a beside the original of rt back: where they
// were taken from, where a row of its title has one of that name, or beside it.
// One that can't go back stays, said in the log: its content is in the record.
func (r *Retirer) restBack(ctx context.Context, tx pgx.Tx, p Paths, rt *retirement, a aside) error {
	files, err := a.files()
	if err != nil || len(files) == 0 {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT path FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 AND path IS NOT NULL ORDER BY id`,
		rt.src.ItemID)
	if err != nil {
		return err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	places := map[string]string{}
	for _, path := range paths {
		places[filepath.Base(path)] = path
	}
	from := map[string]string{}
	for path, in := range rt.went {
		from[in] = path
	}
	for _, in := range files {
		place := from[in]
		if place == "" {
			place = places[filepath.Base(in)]
		}
		if place == "" {
			place = filepath.Join(filepath.Dir(deref(rt.src.ArrivalPath)), filepath.Base(in))
		}
		root, err := r.originalRootOf(p, rt, place)
		if err == nil {
			err = putIn(in, place, root)
		}
		if err != nil {
			r.say("beside:"+place, fmt.Sprintf("%s, which went with original %s of item %s, is not put back, and lies in the trash: %s: %v",
				place, rt.src.ID, rt.src.ItemID, in, err))
		}
	}
	return nil
}

// backWith puts back what of rt lies in the trash, its retirement stopping for err,
// and answers what is to be said of it: first where it lies when it can't go back,
// as a row's text is cut.
func (r *Retirer) backWith(ctx context.Context, rt *retirement, err error) error {
	if !rt.movedAway() {
		return err
	}
	back := r.putBack(ctx, rt)
	if later := new(unanswered); errors.As(back, &later) {
		return &unanswered{fmt.Sprintf("%s; %v", later.msg, err), later.byHand}
	} else if back != nil {
		return back
	}
	return err
}

// sameMoved reports whether the file at path is the one seen, moved since: a rename
// counts as a change of it.
func sameMoved(path string, seen os.FileInfo) bool {
	now, err := storage.Lstat(path)
	return err == nil && seen != nil && os.SameFile(now, seen) && now.Size() == seen.Size() && now.ModTime().Equal(seen.ModTime())
}

// wasIts reports whether the file in the trash at at is the original it was moved
// for: the one seen at its place, or, where nobody saw it, the one recorded with
// size and qh1. One that can't be told is taken for another, which goes back.
func wasIts(at string, seen os.FileInfo, size int64, qh1 *string) bool {
	if seen != nil {
		return sameMoved(at, seen)
	}
	its, err := theOriginal(size, qh1)(at)
	return err == nil && its
}

// goesStill asks again, once the original of rt lies in the trash, whether it goes:
// that it is the one read (seen), the package on the disk, and, last, in the
// transaction tx, the catalog (lastAsk). What tx was asked before it kept only if it
// lives: one that ended answers nothing.
func (r *Retirer) goesStill(ctx context.Context, tx pgx.Tx, rt *retirement) error {
	place := deref(rt.src.ArrivalPath)
	why := ""
	if !sameMoved(rt.at, rt.seen) {
		why = "original on the disk: changed since it was read"
	} else if rt.stood.changed(filepath.Dir(place)) {
		why = "package on the disk: changed since it was read"
	}
	err := r.lastAsk(ctx, tx, rt)
	called, theirs := new(off), new(retireFailed)
	switch {
	case errors.As(err, &called) || errors.As(err, &theirs):
		return err
	case err != nil:
		return &unanswered{msg: fmt.Sprintf("title after the move of its original: no answer (%v)", err)}
	case why != "":
		return &kept{fmt.Sprintf("the original %s stays: %s", place, why)}
	}
	return nil
}

// finish ends the retirement of rt, its deletion noted: with a trash grace of 0 its
// files go, from the trash; and the folders they left empty are pruned. What a stop
// leaves of it is the purge's.
func (r *Retirer) finish(ctx context.Context, p Paths, set Settings, rt *retirement) {
	moveStep(stepNoted, deref(rt.src.ArrivalPath))
	gone := set.TrashGrace == 0
	// a check of the title that failed since its deletion was noted keeps the
	// files in the trash, where the purge asks again
	if gone {
		why, err := KeptForCheck(context.WithoutCancel(ctx), r.pool, rt.src.ItemID)
		if err != nil {
			why = err.Error()
		}
		if why != "" {
			gone = false
			r.say("trash:"+rt.src.ID, fmt.Sprintf("the trash keeps original %s of item %s: %s", rt.src.ID, rt.src.ItemID, why))
		}
	}
	if gone {
		a := rt.aside(p)
		if rt.movedAway() {
			_ = storage.Remove(rt.at)
		}
		record := SourceDir(rt.itemDir, rt.src.ID)
		for _, sc := range rt.sidecars {
			in := rt.went[sc.path]
			if in == "" && !sc.kept { // moved by a pass that stopped
				in, _ = a.find(filepath.Base(sc.path), func(path string) (bool, error) { return keptIn(record, path) })
			}
			if in != "" {
				_ = storage.Remove(in)
			}
		}
		a.clean()
	}
	for dir, root := range rt.pruned {
		pruneEmpty(dir, root)
	}
}

// goneFrom is surelyNot of a file the catalog had at path, under root: its own
// folder, root aside, may be empty, as the file that went left it so, unless the
// catalog has another file there, which is not there either then. One above that is
// empty is taken for one a disk is mounted on.
func (r *Retirer) goneFrom(ctx context.Context, root, path string) error {
	last := filepath.Dir(filepath.Clean(path))
	if _, err := storage.Lstat(last); NotThere(err) || last == filepath.Clean(root) || !Within(root, last) {
		return surelyNot(root, path, "")
	}
	sql := `SELECT arrivalpath AS path FROM com_nalet_katalog_itemsources WHERE state IN ('present', 'retiring', 'superseded')
		UNION ALL SELECT path FROM com_nalet_katalog_playbackassets`
	var extras bool
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_itemextras') IS NOT NULL`).Scan(&extras); err != nil {
		return err
	}
	if extras {
		sql += ` UNION ALL SELECT sourcepath FROM com_nalet_katalog_itemextras WHERE removedat IS NULL`
	}
	var others bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM (`+sql+`) f
		WHERE left(f.path, length($1::text) + 1) = $1::text || '/' AND f.path <> $2::text)`, last, path).Scan(&others); err != nil {
		return err
	}
	if others {
		last = ""
	}
	return surelyNot(root, path, last)
}

// strays puts back the files in the trash of originals that are not retired: one
// moved by a call that ended after its retirement was called off, whoever made it
// having stopped, and an extra's, which nothing claims while it goes. It answers
// how many it looked at; what can't go back it says in the log, and what a person has
// to put back is an error.
func (r *Retirer) strays(ctx context.Context, p Paths) (int, error) {
	all := p.TrashTop()
	days, err := storage.ReadDir(all)
	if NotThere(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var sources, extras []string
	for _, day := range days {
		entries, _ := storage.ReadDir(filepath.Join(all, day.Name()))
		for _, e := range entries {
			if id, is := strings.CutPrefix(e.Name(), extraPrefix); is && e.IsDir() {
				extras = append(extras, id)
			} else if e.IsDir() {
				sources = append(sources, e.Name())
			}
		}
	}
	n := 0
	var errs []error
	failed := func(key, what string, err error) {
		r.say("aside:"+key, fmt.Sprintf("%s: %v", what, err))
		if byHand(err) {
			errs = append(errs, fmt.Errorf("%s: %v", what, err))
		}
	}
	if len(sources) > 0 {
		list, err := querySources(ctx, r.pool, `SELECT `+sourceCols+` FROM com_nalet_katalog_itemsources
			WHERE id = ANY($1) AND state IN ('present', 'superseded') AND arrivalpath IS NOT NULL ORDER BY id`, sources)
		if err != nil {
			return 0, fmt.Errorf("the originals in the trash: %w", err)
		}
		for _, s := range list {
			if ctx.Err() != nil || r.hangs(s.ID) || dblock.Lost(ctx) != nil {
				continue
			}
			n++
			if err := r.straySource(ctx, p, s); err != nil {
				failed(s.ID, fmt.Sprintf("original %s of item %s", s.ID, s.ItemID), err)
			}
		}
	}
	if len(extras) > 0 {
		list, err := r.extrasWhere(ctx, `x.id = ANY($1) AND x.sourcepath IS NOT NULL AND x.removedat IS NULL ORDER BY x.id`, extras)
		if err != nil {
			return n, fmt.Errorf("the extras' originals in the trash: %w", err)
		}
		for _, x := range list {
			if ctx.Err() != nil || r.hangs(x.work()) || dblock.Lost(ctx) != nil {
				continue
			}
			n++
			if err := r.strayExtra(ctx, p, x); err != nil {
				failed(x.id, "the original of extra "+x.id, err)
			}
		}
	}
	return n, errors.Join(append(errs, ctx.Err())...)
}

// straySource puts back what lies in the trash of the source s, which is not being
// retired.
func (r *Retirer) straySource(ctx context.Context, p Paths, s *Source) error {
	pl, err := PlaceOf(ctx, r.pool, s.ItemID)
	if err != nil {
		return err
	}
	rt := &retirement{src: s, itemDir: p.ItemDir(pl)}
	a := rt.aside(p)
	if rt.at, err = whereIs(*s.ArrivalPath, a, nil); err != nil {
		if in, _ := a.find(filepath.Base(*s.ArrivalPath), nil); in != "" && statOK(*s.ArrivalPath) {
			r.noteAside(ctx, s, a, in, takenFrom(in))
			return nil
		}
		return err
	}
	if files, err := a.files(); err != nil || len(files) == 0 {
		return err
	}
	return r.putBack(ctx, rt)
}
