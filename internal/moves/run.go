package moves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// How a move ends that does not come to its switch. held waits for its reason, and
// begins anew, or goes on with the copy it keeps; stays is a title that doesn't
// move, why, and the path of the file it is for, "" for none; over is a move there is
// not any more.
type (
	held struct {
		reason string
		keep   bool
	}
	stays struct{ reason, why, file string }
	over  struct{ why string }
)

func (e *held) Error() string  { return "it waits: " + e.reason }
func (e *stays) Error() string { return "it stays: " + e.why }
func (e *over) Error() string  { return "it is over: " + e.why }

// inFolder is path as whoever ordered the move is told it, which names no storage: its
// path in the title's folder, in the folder of an episode its file covers after that
// episode's id, and of a file that lies in neither its name.
func (r *run) inFolder(path string) string {
	if path == "" {
		return ""
	}
	if rel := r.within(path); rel != "" {
		return rel
	}
	return filepath.Base(path)
}

// within is path in the title's folder, also of a file of its copy, under way or not:
// "" where it lies in neither.
func (r *run) within(path string) string {
	if name := filepath.Base(path); isPart(name) {
		path = filepath.Join(filepath.Dir(path), strings.TrimSuffix(name[1:], partSuffix))
	}
	for _, dirs := range [][]string{r.src, r.at, r.dst} {
		for i, dir := range dirs {
			if rel, err := filepath.Rel(dir, path); err == nil && rel != "." && filepath.IsLocal(rel) {
				if i > 0 {
					rel = filepath.Join(r.ids[i], rel)
				}
				return rel
			}
		}
	}
	return ""
}

// Run carries out what is ordered, in one instance at a time, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	for {
		if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			s.say("", err.Error())
		} else if err == nil {
			s.say("", "")
		}
		if sleep(ctx, s.every) != nil {
			return
		}
	}
}

// Pass carries out what can be carried out now: titles that lie on another storage than
// the catalog says are looked for (search), a minute at a time, old folders whose time is
// over go, copies nothing wants go, and the titles that wait are moved, one after the
// other; where none of them can go, the next finished title of a storage that passes its
// own on (passOn). With one storage it asks nothing.
func (s *Service) Pass(ctx context.Context) error {
	if !s.set.Several() {
		return nil
	}
	if ok, err := s.st.StorageMovesReady(ctx); err != nil || !ok {
		return err
	}
	some, err := s.st.MovesIn(ctx, store.MoveWaiting, store.MoveCopying, store.MoveChecking, store.MoveMoved, store.MoveOver)
	if err != nil {
		return err
	}
	search, err := s.searchDue(ctx)
	if err != nil {
		return err
	}
	if len(some) == 0 && !search && !s.copies(ctx) {
		if due, err := s.passDue(ctx); err != nil || !due {
			return err
		}
	}
	// The lock is held on a connection of its own: the work asks the pool.
	conn, err := dblock.Open(ctx, s.st.Pool(), dblock.Moves, 0)
	if errors.Is(err, dblock.ErrNoPlace) {
		return nil
	} else if err != nil {
		return err
	}
	defer conn.Close()
	var mine bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('katalog-moves/run/' || current_schema()))`).
		Scan(&mine); err != nil || !mine {
		return err
	}
	ctx = dblock.Under(ctx, conn)
	s.began = time.Now()
	tried := map[string]bool{}
	for {
		if search {
			if err := s.search(ctx); err != nil {
				return err
			}
			search = s.looks != nil // it goes on once the others had their turn
		}
		if err := s.tidy(ctx); err != nil {
			return err
		}
		ran, err := s.next(ctx, tried)
		if err != nil || !ran && !search {
			return err
		}
	}
}

// tidy is what is done beside the moves, also while one waits for its hours.
func (s *Service) tidy(ctx context.Context) error {
	if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
		return err
	}
	now := s.now()
	maps.DeleteFunc(s.stayed, func(_ string, until time.Time) bool { return !now.Before(until) })
	return errors.Join(s.takeBack(ctx), s.leave(ctx), s.sweep(ctx))
}

// next moves the first title that may move: of those that are ordered, and where none of
// them may, one that is found and ordered now (passOn). tried are those of this pass.
func (s *Service) next(ctx context.Context, tried map[string]bool) (ran bool, err error) {
	for {
		open, err := s.st.MovesIn(ctx, store.MoveWaiting, store.MoveCopying, store.MoveChecking)
		if err != nil {
			return false, err
		}
		due, err := s.passDue(ctx)
		if err != nil || len(open) == 0 && !due {
			return false, err
		}
		set, err := library.ReadSettings(ctx, s.st.Pool())
		if err != nil {
			return false, err
		}
		if !s.inHours(set) {
			s.restAll()
			return false, s.st.MovesWait(ctx, store.MoveForHours, nil, store.MoveForRetry)
		}
		if ran, err := s.first(ctx, open, set, tried); err != nil || ran || !due {
			return ran, err
		}
		if ordered, err := s.passOn(ctx, set); err != nil || !ordered {
			return false, err
		}
	}
}

// first moves the first title of open that may move, and says of each before it what it
// waits for, and of each behind it that others are before it. One that was looked
// at is left alone for a while (Service.retry).
func (s *Service) first(ctx context.Context, open []store.StorageMove, set library.Settings, tried map[string]bool) (ran bool, err error) {
	isOpen := func(id string) bool {
		return slices.ContainsFunc(open, func(m store.StorageMove) bool { return m.ID == id })
	}
	maps.DeleteFunc(s.tried, func(_ string, was time.Time) bool { return time.Since(was) >= s.retry })
	maps.DeleteFunc(s.failed, func(id string, _ failure) bool { return !isOpen(id) })
	maps.DeleteFunc(s.small, func(id string, _ string) bool { return !isOpen(id) })
	var seen []string
	for _, m := range open {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return false, err
		}
		seen = append(seen, m.ID)
		if s.rests(m) {
			continue
		}
		if was, ok := s.tried[m.ID]; ok && time.Since(was) < s.retry || tried[m.ID] && s.retry == 0 {
			continue
		}
		s.tried[m.ID], tried[m.ID] = time.Now(), true
		r, err := s.begin(ctx, m, set)
		if err == nil {
			if there, err := s.st.MoveIs(ctx, m.ID, store.MoveCopying, ""); err != nil || !there {
				return err == nil, err
			}
			if err := s.st.MovesWait(ctx, store.MoveForTurn, seen, waitReasons...); err != nil {
				return false, err
			}
			log.Printf("moves: title %s goes from %s to %s", m.ItemID, r.from.Name, r.to.Name)
			err = r.noRoom(r.carry(ctx))
			s.wrote(r, err)
			s.tried[m.ID] = time.Now()
			return true, s.ended(ctx, r, err)
		}
		if err := s.ended(ctx, &run{s: s, m: m, to: s.set.ByID(m.To)}, err); err != nil {
			return false, err
		}
	}
	return false, nil
}

// inHours reports whether titles move now: never in a window that can't be read.
func (s *Service) inHours(set library.Settings) bool {
	w, err := library.ParseWindow(set.MoveWindow)
	return err == nil && w.Contains(s.now())
}

// ended notes how the run r ended with err, and answers what ends the pass: a lost
// lock, after which nothing is written, and a catalog that does not answer.
func (s *Service) ended(ctx context.Context, r *run, err error) error {
	if stop := errors.Join(ctx.Err(), dblock.Lost(ctx)); stop != nil {
		return stop
	}
	id := r.m.ItemID
	var waits *held
	var stay *stays
	var no *over
	if r.m.By == store.ByField && errors.As(err, &waits) && (waits.reason == store.MoveForWork || waits.reason == store.MoveForOriginal) {
		// Nobody waits for it: it is found again once it is finished, and holds no
		// place among the few that wait until then.
		err = &over{"it is not finished any more"}
	} else if away := library.StorageAway(err); r.m.By == store.ByField && away != nil && away.Storage != r.m.FromName && away.Storage != r.m.ToName {
		// It is of a third storage: those behind it don't wait for that.
		err = &over{"whether it is finished can't be told: " + away.Why}
	}
	switch err := s.judged(r.m, err); {
	case err == nil:
		return nil
	case errors.As(err, &no):
		if r.m.By == store.ByField {
			s.notNow(id, notYetMost)
		}
		log.Printf("moves: the move of title %s to %s is over: %s", id, r.m.ToName, no.why)
		if err := s.st.EndMove(ctx, r.m.ID); err != nil {
			return err
		}
	case errors.As(err, &stay):
		log.Printf("moves: title %s stays on %s and does not go to %s: %s: %s", id, r.m.FromName, r.m.ToName, stay.reason, stay.why)
		file := r.inFolder(stay.file)
		if stay.reason == store.StaysFailed { // it may be of no file of the title
			file = r.within(stay.file)
		}
		if _, err := s.st.TitleStays(ctx, r.m.ID, stay.reason, file); err != nil {
			return err
		}
	case errors.As(err, &waits):
		if _, err := s.st.MoveIs(ctx, r.m.ID, store.MoveWaiting, waits.reason); err != nil || waits.keep {
			return err
		}
	default: // a storage is away
		_, err := s.st.MoveIs(ctx, r.m.ID, store.MoveWaiting, store.MoveForStorage)
		return err
	}
	// Nothing goes on with its copy. How much there is to do is known from now on, and
	// a move that waits for room is asked with it (begin).
	if r.from != nil || r.m.Copied > 0 {
		r.m.Copied, r.m.ReadBack = 0, 0
		if _, err := s.st.MoveRuns(ctx, r.m); err != nil {
			return err
		}
	}
	if err := store.MoveRoomOver(ctx, s.st.Pool(), id); err != nil {
		return err
	}
	if r.to == nil {
		return nil
	}
	if err := s.dropCopies(ctx, r.to, r.m); err != nil && library.StorageAway(err) == nil {
		s.say("copy "+id, fmt.Sprintf("the copy of title %s on %s can't be deleted yet: %v", id, r.to.Name, err))
	}
	return nil
}

// run is the move of one title, under way.
type run struct {
	s        *Service
	m        store.StorageMove
	pl       library.Place
	ids      []string // the title, and the episodes its file covers
	from, to *storage.Disk
	// src are the title's folders, at their copies and dst their new places: its
	// own first. but is what does not go with it, a series' episodes.
	src, at, dst []string
	but          string
	set          library.Settings

	reading, writing, checking portion
	reads, checks              meter

	// have is what of each folder is copied and read back, as it was in the old
	// one, and dirs the folders that were made for it.
	have []map[string]file
	dirs []map[string]bool
	sums map[string]string // what the record says of a file's hash, by its path
	// originals are those the move carries and can hold against something, by
	// their path, and carried the hash of each that was copied as it should be.
	originals map[string]*library.Source
	carried   map[string]string
	// done is how many bytes of whole files are copied, and all says that this run
	// read each file: what was copied by one before it is not read again.
	done int64
	all  bool
	// open is how much of what is copied is written and not synced, and refused says
	// that the new storage refused a write.
	open    int64
	refused bool
	// begun says that the copy was begun, and known what the catalog had of the
	// title's files when its record was read.
	begun bool
	known string

	since, looked, asked time.Time
}

// begin finds whether the move m may run now: what it waits for, or why it does
// not run, is the error.
func (s *Service) begin(ctx context.Context, m store.StorageMove, set library.Settings) (*run, error) {
	r := &run{s: s, m: m, set: set, from: s.set.ByID(m.From), to: s.set.ByID(m.To), sums: map[string]string{}, all: true,
		originals: map[string]*library.Source{}, carried: map[string]string{},
		reading: portion{firstPortion}, writing: portion{firstPortion}, checking: portion{firstPortion}}
	if r.to == nil && m.ToName == "" {
		return nil, &over{"there is no such storage any more"}
	}
	pl, err := library.PlaceOf(ctx, s.st.Pool(), m.ItemID)
	var unplaced *library.Unplaced
	switch {
	case errors.Is(err, library.ErrNoItem):
		return nil, &over{"the title was removed"}
	case errors.As(err, &unplaced) && m.By == store.ByField: // it is listed with why it doesn't go
		return nil, &stays{reason: store.StaysFileGone, why: unplaced.Reason}
	case errors.As(err, &unplaced):
		return nil, &over{unplaced.Reason}
	case err != nil:
		return nil, err
	}
	if holder, err := library.HolderOf(ctx, s.st.Pool(), m.ItemID); err != nil {
		return nil, err
	} else if holder != "" {
		return nil, &over{"the file of episode " + holder + " covers it now"}
	}
	r.pl, r.from = pl, s.set.ByID(pl.Storage)
	if r.from == nil || r.to == nil { // another instance made it a moment ago
		return nil, &held{store.MoveForStorage, true}
	}
	if r.from == r.to {
		return nil, &over{"the title lies there"}
	}
	if r.to.PassesOn() { // since it was ordered
		return nil, &over{storage.RefusePassesOn(r.to.Name, r.to.FinishedTo).Message}
	}
	if m.By == store.ByField && s.goesTo(r.from) != r.to {
		return nil, &over{"the finished titles of " + r.from.Name + " don't go there"}
	}
	if err := errors.Join(r.from.Ask(ctx), r.to.Ask(ctx)); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &held{store.MoveForStorage, true}
	}
	if some, err := s.st.StepsNotMounted(ctx, r.to.Name); err != nil {
		return nil, err
	} else if some {
		return nil, &held{store.MoveForNotMounted, true}
	}
	covered, err := library.CoversOf(ctx, s.st.Pool(), pl.ID)
	if err != nil {
		return nil, err
	}
	if r.ids = []string{pl.ID}; len(covered) > 0 {
		r.ids = covered
	}
	if pl.Type == "series" {
		r.but = "episodes"
	}
	folders := s.foldersOf(pl, r.ids[1:])
	r.m.From, r.m.FromName, r.m.Folders = r.from.ID, r.from.Name, folders
	to := s.files.On(r.to)
	for _, f := range folders {
		r.src = append(r.src, filepath.Join(s.files.On(r.from).Root, f))
		r.dst = append(r.dst, filepath.Join(to.Root, f))
		r.at = append(r.at, filepath.Join(to.MovingTop(), filepath.Base(f)))
		r.have, r.dirs = append(r.have, map[string]file{}), append(r.dirs, map[string]bool{})
	}
	if err := r.finished(ctx); err != nil {
		return nil, err
	}
	if some, err := s.st.StepsWait(ctx, r.to.ID, r.to.IsFirst(), store.MoveForRoom); err != nil {
		return nil, err
	} else if some || !s.takes(r.to.ID, r.m.Bytes) {
		return nil, &held{reason: store.MoveForRoom}
	}
	if err := r.hasRoom(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// hasRoom asks for the room of a move that waited for it, with the size that is known
// of its title since (ready), before anything of it is listed. One whose files changed in
// the catalog since is looked at again, and so is one whose size another instance found:
// it may have become smaller meanwhile.
func (r *run) hasRoom(ctx context.Context) error {
	was, there := r.s.small[r.m.ID]
	if !there || r.m.State != store.MoveWaiting || r.m.Reason != store.MoveForRoom {
		return nil
	}
	print, err := r.print(ctx, r.s.st.Pool())
	if err != nil || was != print {
		return err
	}
	fits, err := r.s.st.MoveFits(ctx, r.pl.ID, r.to.ID, r.m.Bytes, r.fits(r.m.Bytes))
	if err == nil && !fits {
		err = &held{reason: store.MoveForRoom}
	}
	return err
}

// fits is whether needs bytes have room on the new storage, as it was asked last,
// beside what is promised there.
func (r *run) fits(needs int64) func(promised int64) bool {
	is := r.to.State()
	return func(promised int64) bool {
		return is.Free-promised-needs >= storage.LeftFree(r.to.LeaveFree, is.Size)
	}
}

// finished is nil while the title is finished and lies where it lay.
func (r *run) finished(ctx context.Context) error {
	r.asked = time.Now()
	pl, err := library.PlaceOf(ctx, r.s.st.Pool(), r.m.ItemID)
	if errors.Is(err, library.ErrNoItem) {
		return &over{"the title was removed"}
	} else if err != nil {
		return err
	}
	if pl != r.pl {
		return &held{reason: store.MoveForTurn} // it begins anew with what is so now
	}
	waits, err := library.Finished(ctx, r.s.st.Pool(), r.set, r.pl, r.ids, r.s.now())
	if err != nil {
		return err
	}
	if waits == "" {
		in, err := library.OriginalInTrash(ctx, r.s.st.Pool(), r.pl.ID)
		if err != nil {
			return err
		}
		if in {
			waits = store.MoveForOriginal
		}
	}
	return unfinished(waits)
}

// unfinished is what library.Finished answered, as a move ends for it.
func unfinished(waits string) error {
	switch waits {
	case "":
		return nil
	case store.StaysFileGone:
		return &stays{reason: waits, why: "the catalog has no whole version of it"}
	}
	return &held{reason: waits}
}

// rate is how many bytes a second are read, or written, 0 for no limit.
func (r *run) rate() int64 { return int64(r.set.MoveRate) << 20 }

// goesOn is asked before each portion, and nil while the move goes on. Once in a
// while it asks whether this instance holds the lock still, whether the move is
// still ordered, what the settings say, whether the room is there and whether the
// title is finished still. Outside the hours it waits, with the file it was at.
func (r *run) goesOn(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Since(r.looked) < r.s.look {
		return nil
	}
	for paused := false; ; paused = true {
		r.looked = time.Now()
		if err := dblock.Lost(ctx); err != nil {
			return err
		}
		if there, err := r.s.st.MoveRuns(ctx, r.m); err != nil {
			return err
		} else if !there {
			return &over{"it was ended"}
		}
		if err := r.s.st.MoveRoomLeft(ctx, r.pl.ID, r.m.Bytes-r.m.Copied); err != nil {
			return err
		}
		set, err := library.ReadSettings(ctx, r.s.st.Pool())
		if err != nil {
			return err
		}
		r.set = set
		if err := errors.Join(r.from.Connected(), r.to.Connected()); err != nil {
			return err
		}
		if r.to.WordOf(r.to.State()) == storage.Full {
			return &held{reason: store.MoveForRoom}
		}
		if time.Since(r.asked) >= r.s.asks {
			if err := r.finished(ctx); err != nil {
				return err
			}
		}
		if r.s.inHours(set) {
			if paused {
				_, err = r.s.st.MoveIs(ctx, r.m.ID, store.MoveCopying, "")
			}
			return err
		}
		if err := r.s.st.MovesWait(ctx, store.MoveForHours, nil, store.MoveForRetry); err != nil {
			return err
		}
		r.s.at("paused")
		if err := r.s.tidy(ctx); err != nil {
			return err
		}
		if err := sleep(ctx, r.s.every); err != nil {
			return err
		}
	}
}

// most is how often a folder is listed again as it changed meanwhile before the
// move lets others go first.
const most = 20

// carry moves the title: it copies what is not copied yet until nothing is new, and
// switches.
func (r *run) carry(ctx context.Context) error {
	look := func() error { return r.goesOn(ctx) }
	for n := 0; n < most; n++ {
		if err := r.finished(ctx); err != nil {
			return err
		}
		print, err := r.print(ctx, r.s.st.Pool())
		if err != nil {
			return err
		}
		var now []tree
		for i, src := range r.src {
			but := ""
			if i == 0 {
				but = r.but
			}
			t, err := list(src, but, look)
			if errors.Is(err, errAgain) {
				now = nil
				break
			} else if err != nil {
				return plainly(err)
			}
			now = append(now, t)
		}
		if now == nil {
			continue
		}
		if len(now[0].dirs) == 0 && r.pl.Type != "series" {
			return &stays{reason: store.StaysFileGone, why: "its folder is not there"}
		}
		if !r.begun {
			err = r.ready(ctx, now, print)
		} else if print != r.known { // another version, another original
			r.all = false
			err = r.recorded(ctx, now)
		}
		if errors.Is(err, errAgain) {
			continue
		} else if err != nil {
			return err
		}
		if !r.begun {
			r.begun = true
			r.s.at("copying")
		}
		r.known = print
		some, err := r.bring(ctx, now)
		if errors.Is(err, errAgain) || err == nil && some {
			continue // what is switched was looked at after the last copy
		} else if err != nil {
			return err
		}
		if there, err := r.s.st.MoveIs(ctx, r.m.ID, store.MoveChecking, ""); err != nil {
			return err
		} else if !there {
			return &over{"it was ended"}
		}
		r.s.at("copied")
		if err := r.change(ctx, now, print); !errors.Is(err, errAgain) {
			return err
		}
	}
	return &held{store.MoveForTurn, true}
}

// plainly is err, and where a title's folder holds what is no file and no folder
// that it stays.
func plainly(err error) error {
	var no *notAFile
	if errors.As(err, &no) {
		return &stays{store.StaysNotAFile, no.Error(), no.path}
	}
	return err
}

// ready is what is done before the first file: the record is read, what was copied
// before is taken up, and the room is asked for. print is what the catalog had of the
// title's files before they were listed as now.
func (r *run) ready(ctx context.Context, now []tree, print string) error {
	r.since, r.done = r.s.now(), 0
	for i := range r.have {
		r.have[i], r.dirs[i] = map[string]file{}, map[string]bool{}
	}
	if err := r.recorded(ctx, now); err != nil {
		return err
	}
	var total int64
	for _, t := range now {
		total += t.bytes()
	}
	r.m.Bytes, r.m.Copied, r.m.ReadBack = total, 0, 0
	r.s.small[r.m.ID] = print
	if !r.s.takes(r.to.ID, total) {
		return &held{reason: store.MoveForRoom}
	}
	for i, t := range now {
		if err := r.takeUp(ctx, i, t); err != nil {
			return err
		}
	}
	if err := r.to.Ask(ctx); err != nil {
		return err
	}
	fits, err := r.s.st.MoveRoom(ctx, r.pl.ID, r.to.ID, total-r.done, r.fits(total-r.done))
	if err == nil && !fits {
		err = &held{reason: store.MoveForRoom}
	}
	r.looked = time.Time{} // the row says at once how much there is to do
	return err
}

// recorded reads what the record says of the title's files, their hashes among it,
// and refuses a title that has a file outside its folders, whose file is not there,
// or whose record does not hold.
func (r *run) recorded(ctx context.Context, now []tree) error {
	q := r.s.st.Pool()
	var outside string
	paths, err := r.s.st.TitlePaths(ctx, r.ids)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if !slices.ContainsFunc(r.src, func(dir string) bool { return library.Within(dir, path) }) {
			outside = path
		}
	}
	if outside != "" {
		return &stays{store.StaysFileGone, outside + " lies outside its folder", outside}
	}
	// the field reads no title a check of which failed while that check is made
	// again by itself; where nothing makes it, the move does, and moves the title
	// only once it found it whole (switchTo). An admin's order goes the ordinary
	// way, which reads every file again.
	if r.m.By == store.ByField {
		why, file, err := library.FailingRetried(ctx, q, r.pl.ID, r.set)
		if err != nil {
			return err
		}
		if why != "" {
			return &stays{store.StaysDamaged, why, file}
		}
	}
	began := time.Now()
	for i, t := range now {
		for rel := range t.files {
			if filepath.Base(rel) != library.SumsFile {
				continue
			}
			dir := filepath.Join(r.src[i], filepath.Dir(rel))
			listed, err := library.ReadChecksums(filepath.Join(dir, library.SumsFile))
			if library.NotThere(err) {
				return errAgain
			} else if library.StorageAway(err) != nil || unread(err) != nil {
				return err
			} else if err != nil {
				return &stays{store.StaysDamaged, err.Error(), filepath.Join(dir, library.SumsFile)}
			}
			for name, sum := range listed {
				r.sums[filepath.Join(dir, name)] = sum
			}
		}
	}
	for _, id := range r.ids {
		versions, err := library.VersionsOf(ctx, q, id)
		if err != nil {
			return err
		}
		for _, v := range versions {
			if v.State != library.VersionComplete || v.Dir == nil {
				continue
			}
			chain, err := library.VerifyVersionContext(ctx, *v.Dir, false)
			if err != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				if away := storage.WasAway(ctx, began, *v.Dir); away != nil {
					return away
				}
				if no := unread(err); no != nil {
					return no
				}
				stay := &stays{reason: store.StaysDamaged, why: err.Error()}
				if isGone(err) {
					stay.reason = store.StaysFileGone
				}
				var no *library.Broken
				if errors.As(err, &no) {
					stay.file = no.File
				}
				return stay
			}
			// what the move reads is not noted as this version verified where
			// its checksums are pending, or its package.json is another's
			if chain.Pending || library.AnotherPackage(chain, v.PackageID) != nil {
				r.all = false
			}
		}
		sources, err := library.SourcesOf(ctx, q, id)
		if err != nil {
			return err
		}
		for _, s := range sources {
			if err := r.original(ctx, s, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// original reads what is on record of the original s: its hash, or the one that
// was kept when it was read, or where there is neither its size and its quick
// hash, which are compared now.
func (r *run) original(ctx context.Context, s *library.Source, now []tree) error {
	if s.ArrivalPath == nil || s.State != library.SourcePresent && s.State != library.SourceSuperseded {
		return nil
	}
	path := *s.ArrivalPath
	there := false
	for i, dir := range r.src {
		if rel, err := filepath.Rel(dir, path); err == nil {
			_, in := now[i].files[rel]
			there = there || in
		}
	}
	if !there {
		return &stays{store.StaysFileGone, path + " is not there", path}
	}
	sum, err := library.RecordedSum(library.SourceDir(r.src[0], s.ID))
	if err != nil {
		return err
	}
	if sum == "" && s.KeptSHA256 != nil {
		sum = *s.KeptSHA256
	}
	if sum != "" {
		r.sums[path], r.originals[path] = sum, s
		return nil
	}
	if s.QH1 == nil {
		return nil // nothing to hold it against: nothing is noted of it
	}
	size, qh1, err := library.QH1(path)
	if library.NotThere(err) {
		return errAgain
	} else if err != nil {
		return err
	}
	if size != s.SizeBytes || qh1 != *s.QH1 {
		library.KeepOriginalFailure(ctx, r.s.st.Pool(), s, r.s.now(), "is not the file its record names")
		return &stays{store.StaysDamaged, path + " is not the file its record names", path}
	}
	r.originals[path] = s
	return nil
}

// takeUp finds what a run before this one copied of the i-th folder, which is t
// now. Name, size and date say nothing of a storage that lost what it had said to
// have written: a file that is written once and never again is read from its disk,
// and counts where its hash is the one on record. Everything else goes and is copied
// anew.
func (r *run) takeUp(ctx context.Context, i int, t tree) error {
	had, err := list(r.at[i], "", func() error { return nil })
	if err != nil {
		return plainly(err)
	}
	for _, rel := range slices.Sorted(maps.Keys(had.files)) {
		was, there := t.files[rel]
		want := r.sums[filepath.Join(r.src[i], rel)]
		if there && want != "" && fixed(rel) && !isPart(rel) && was.near(had.files[rel]) {
			is, err := r.readBack(ctx, filepath.Join(r.at[i], rel))
			var bad *fs.PathError
			if err != nil && (!errors.As(err, &bad) || library.StorageAway(err) != nil) {
				return err
			}
			if err == nil && is == want {
				r.have[i][rel] = was
				r.done += was.size
				r.m.Copied, r.m.ReadBack = r.done, r.done
				r.all = false
				r.carries(filepath.Join(r.src[i], rel), is)
				continue
			}
			r.m.ReadBack = r.done
		}
		if err := storage.Remove(filepath.Join(r.at[i], rel)); err != nil && !library.NotThere(err) {
			return err
		}
	}
	for d := range had.dirs { // those that are to be there are made, and synced, once more
		if _, there := t.dirs[d]; !there {
			r.dirs[i][d] = true
		}
	}
	return nil
}

// bring has the copies hold what the title's folders hold now; some says that
// something was to be done. Where a file of a version is another than the one that
// was copied the move begins again.
func (r *run) bring(ctx context.Context, now []tree) (some bool, err error) {
	for i, t := range now {
		for rel, was := range r.have[i] {
			if f, there := t.files[rel]; fixed(rel) && there && !f.is(was) {
				return true, r.again(ctx)
			}
		}
	}
	for i, t := range now {
		changed := false
		dirs := t.deepest()
		slices.Reverse(dirs)
		for _, d := range dirs {
			if !r.dirs[i][d] {
				if err := storage.MkdirAll(filepath.Join(r.at[i], d), library.DirMode); err != nil {
					return true, r.noRoom(err)
				}
				r.dirs[i][d], changed = true, true
			}
		}
		for rel, was := range r.have[i] {
			if _, there := t.files[rel]; there {
				continue
			}
			if err := storage.Remove(filepath.Join(r.at[i], rel)); err != nil && !library.NotThere(err) {
				return true, err
			}
			delete(r.have[i], rel)
			r.done -= was.size
			changed = true
		}
		rels := make([]string, 0, len(t.files))
		for rel, f := range t.files {
			if had, there := r.have[i][rel]; !there || !had.is(f) {
				rels = append(rels, rel)
			}
		}
		slices.Sort(rels)
		for _, rel := range rels {
			if err := r.goesOn(ctx); err != nil {
				return true, err
			}
			if had, there := r.have[i][rel]; there { // it is copied again
				delete(r.have[i], rel)
				r.done -= had.size
			}
			if err := r.copyFile(ctx, i, rel, t.files[rel]); err != nil {
				return true, err
			}
			r.have[i][rel], changed = t.files[rel], true
			r.s.at("file")
		}
		for _, d := range slices.Backward(slices.Sorted(maps.Keys(r.dirs[i]))) {
			if _, there := t.dirs[d]; !there {
				if err := storage.Remove(filepath.Join(r.at[i], d)); err != nil && !library.NotThere(err) {
					return true, err
				}
				delete(r.dirs[i], d)
				changed = true
			}
		}
		if !changed {
			continue
		}
		some = true
		for _, d := range t.deepest() {
			if err := storage.SyncDir(filepath.Join(r.at[i], d)); err != nil {
				return true, err
			}
		}
	}
	return some, nil
}

// again has the move begin anew: its copy goes.
func (r *run) again(ctx context.Context) error {
	if err := r.s.dropCopies(ctx, r.to, r.m); err != nil {
		return err
	}
	r.all, r.sums, r.begun = true, map[string]string{}, false
	return errAgain
}

// ---- the copies ----

// copies reports whether a copy lies on a storage, asked once a minute at most.
func (s *Service) copies(ctx context.Context) bool {
	if time.Since(s.swept) < time.Minute {
		return false
	}
	s.swept = time.Now()
	for _, d := range s.set.All() {
		if d.Connected() != nil || ctx.Err() != nil {
			continue
		}
		if all, err := storage.ReadDir(s.files.On(d).MovingTop()); err == nil && len(all) > 0 {
			return true
		}
	}
	return false
}

// sweep deletes the copies no move wants any more: of one that was ended, of a
// title that was removed, on a storage that was away then.
func (s *Service) sweep(ctx context.Context) error {
	for _, d := range s.set.All() {
		if d.Connected() != nil {
			continue
		}
		top := s.files.On(d).MovingTop()
		all, err := storage.ReadDir(top)
		if library.NotThere(err) || library.StorageAway(err) != nil || err == nil && len(all) == 0 {
			continue
		} else if err != nil {
			s.say("sweep "+d.ID, fmt.Sprintf("the copies on %s can't be listed: %v", d.Name, err))
			continue
		}
		// Asked after the folder was listed: a copy that is begun meanwhile is not
		// in it.
		open, err := s.st.MovesIn(ctx, store.MoveWaiting, store.MoveCopying, store.MoveChecking)
		if err != nil {
			return err
		}
		wanted := map[string]bool{}
		for _, m := range open {
			if m.To == d.ID && !(m.State == store.MoveWaiting && (m.Reason == store.MoveForWork || m.Reason == store.MoveForOriginal ||
				m.Reason == store.MoveForRoom)) {
				for _, f := range m.Folders {
					wanted[filepath.Base(f)] = true
				}
			}
		}
		for _, e := range all {
			if wanted[e.Name()] || !library.ValidID(e.Name()) {
				continue
			}
			if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
				return err
			}
			if err := storage.RemoveAll(filepath.Join(top, e.Name())); err != nil {
				s.say("sweep "+d.ID, fmt.Sprintf("a copy on %s can't be deleted yet: %v", d.Name, err))
			}
		}
	}
	return nil
}

// dropCopies deletes the copies of the move m on the storage d.
func (s *Service) dropCopies(ctx context.Context, d *storage.Disk, m store.StorageMove) error {
	if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
		return err
	}
	for _, f := range m.Folders {
		id := filepath.Base(f)
		if !library.ValidID(id) || strings.Contains(f, "..") {
			continue
		}
		if err := storage.RemoveAll(filepath.Join(s.files.On(d).MovingTop(), id)); err != nil {
			return err
		}
	}
	return nil
}
