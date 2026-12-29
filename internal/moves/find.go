package moves

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title found again. An older backup of the catalog that was restored names the
// storage a title was on then, and it may have moved since. So at the start, when a
// storage is there that wasn't, and once a day in the hours titles move in, each title
// is looked for on its storage, and one that is not there on the others: where its
// folder is whole on one, that is its storage from then on. No file is touched, and a
// title that is nowhere whole stays as it is.

// How often the titles are looked for: searchLeast apart at least, also where a
// storage came back.
const (
	searchEvery = 24 * time.Hour
	searchLeast = time.Hour
)

// lying is a title as the catalog has it: the storage it is kept on, and a file it
// has there as long as it is there at all, "" for a series, whose record it is.
type lying struct{ id, storage, file string }

// searchDue reports whether the titles are to be looked for now: at the start, and an
// hour after the last time where a title was held then, or a storage is there that was
// not all the while; else after a day, within the hours.
func (s *Service) searchDue(ctx context.Context) (bool, error) {
	since := s.now().Sub(s.searched)
	switch {
	case s.searched.IsZero():
		return true, nil
	case since < searchLeast:
		return false, nil
	case s.searchAgain, slices.ContainsFunc(s.connected(), func(id string) bool { return !slices.Contains(s.searchedOn, id) }):
		return true, nil
	case since < searchEvery:
		return false, nil
	}
	set, err := library.ReadSettings(ctx, s.st.Pool())
	return err == nil && s.inHours(set), err
}

func (s *Service) connected() (ids []string) {
	for _, d := range s.set.All() {
		if d.Connected() == nil {
			ids = append(ids, d.ID)
		}
	}
	return ids
}

// search looks for every title on its storage, and for those that are not there on
// the others.
func (s *Service) search(ctx context.Context) error {
	for _, d := range s.set.All() {
		_ = d.Ask(ctx) // one that is away is passed over
	}
	began, on := time.Now(), s.connected()
	all, err := s.lying(ctx, "")
	if err != nil {
		return err
	}
	nowhere, held := 0, 0
	odd := map[string]*unseen{} // by the storage's id; "" is elsewhere
	for _, t := range all {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return err
		}
		d, there, err := s.isThere(ctx, t)
		if err == nil && !there && d != nil {
			// The list is as old as the search is long: what is so now is asked again.
			s.at("not there")
			now, no := s.lying(ctx, t.id)
			if no != nil {
				return no
			}
			if len(now) == 0 {
				continue // it was removed, or has no whole version any more
			}
			if now[0] != t {
				t = now[0]
				d, there, err = s.isThere(ctx, t)
			}
		}
		if err != nil {
			odd[d.ID] = odd[d.ID].and(t.id, err)
			continue
		} else if d == nil || there {
			continue
		}
		to, err := s.find(ctx, t, d)
		switch {
		case store.HeldUp(err):
			held++
		case err != nil && errors.Join(ctx.Err(), dblock.Lost(ctx)) != nil:
			return err
		case err != nil:
			odd[""] = odd[""].and(t.id, err)
		case to == nil:
			nowhere++
		default:
			log.Printf("moves: title %s is not on %s, and was found on %s", t.id, d.Name, to.Name)
		}
	}
	for _, d := range s.set.All() {
		s.say("find "+d.ID, odd[d.ID].on(d.Name))
	}
	s.say("find", odd[""].on("another storage than the one they are not on"))
	if nowhere > 0 {
		log.Printf("moves: %d titles are not on their storage, and not whole on another that is connected", nowhere)
	}
	// One that was away at any moment counts as not searched.
	s.searchedOn = slices.DeleteFunc(on, func(id string) bool {
		d := s.set.ByID(id)
		return d == nil || storage.WasAway(ctx, began, s.files.On(d).Root) != nil
	})
	s.searched, s.searchAgain = s.now(), held > 0
	return nil
}

// unseen are titles that can't be looked at: how many, one of them, and why that is.
type unseen struct {
	n       int
	id, why string
}

// and is u with the title id too, but for one whose storage went away.
func (u *unseen) and(id string, err error) *unseen {
	if library.StorageAway(err) != nil {
		return u
	}
	if u == nil {
		u = &unseen{id: id, why: err.Error()}
	}
	u.n++
	return u
}

// on says it in one line of the storage of the name, "" of none.
func (u *unseen) on(name string) string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf("%d titles can't be looked for on %s, title %s among them: %s", u.n, name, u.id, u.why)
}

// lying are the titles that have files of their own, or the title id alone: a whole
// version, or the record of a series. A folder a title left leaves its place in one
// step, or its record first (aside): where the file is there, so is the rest.
func (s *Service) lying(ctx context.Context, id string) ([]lying, error) {
	one := `$1 = ''`
	if id != "" {
		one = `i.id = $1`
	}
	rows, err := s.st.Pool().Query(ctx, `SELECT i.id, COALESCE(`+store.StorageIDSQL("i")+`, ''),
			CASE v.state WHEN 'complete' THEN v.dir || '/`+library.CompleteFile+`' WHEN 'taken' THEN COALESCE(
				(SELECT s.arrivalpath FROM `+store.SourcesTable+` s WHERE s.id = ANY(v.sourceids) AND s.state = 'present'
					AND starts_with(s.arrivalpath, v.dir || '/') ORDER BY s.id LIMIT 1), v.dir) ELSE '' END
		FROM com_nalet_katalog_items i LEFT JOIN LATERAL (SELECT dir, state, sourceids FROM com_nalet_katalog_itemversions
			WHERE item_id = i.id AND state IN ('complete', 'taken') AND dir IS NOT NULL ORDER BY createdat DESC, id LIMIT 1) v ON true
		WHERE `+one+` AND (v.dir IS NOT NULL OR lower(btrim(i.type)) = 'series' AND i.recordedat IS NOT NULL)
		ORDER BY i.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []lying
	for rows.Next() {
		var t lying
		if err := rows.Scan(&t.id, &t.storage, &t.file); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// isThere reports whether the title t is on its storage d, nil for one that is not
// connected, or a title that has no folder. false is proven: the storage's mark was
// read after its file was not there.
func (s *Service) isThere(ctx context.Context, t lying) (d *storage.Disk, there bool, err error) {
	if d = s.set.ByID(t.storage); d == nil || d.Connected() != nil || !library.ValidID(t.id) {
		return nil, false, nil
	}
	file := t.file
	if file == "" {
		dir := s.files.On(d).SeriesDir(t.id)
		file = filepath.Join(dir, library.ItemFile)
	}
	if _, err = storage.Lstat(file); library.NotThere(err) {
		return d, false, nil
	}
	return d, err == nil, err
}

// find looks for the title t, which is not on its storage from, on the others, and
// gives it the one where its folder is whole: the one whose record was written last
// where there are several. nil is none.
func (s *Service) find(ctx context.Context, t lying, from *storage.Disk) (*storage.Disk, error) {
	q := s.st.Pool()
	r := &run{s: s, m: store.StorageMove{ItemID: t.id}, from: from}
	pl, err := library.PlaceOf(ctx, q, t.id)
	var unplaced *library.Unplaced
	if errors.Is(err, library.ErrNoItem) || errors.As(err, &unplaced) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	covered, err := library.CoversOf(ctx, q, pl.ID)
	if err != nil {
		return nil, err
	}
	if r.pl, r.ids = pl, []string{pl.ID}; len(covered) > 0 {
		r.ids = covered
	}
	if pl.Type == "series" {
		r.but = "episodes"
	}
	print, err := r.print(ctx, q)
	if err != nil {
		return nil, err
	}
	paths, err := s.st.TitlePaths(ctx, r.ids)
	if err != nil {
		return nil, err
	}
	folders := s.foldersOf(pl, r.ids[1:])
	for _, f := range folders {
		r.src = append(r.src, filepath.Join(s.files.On(from).Root, f))
	}
	var last time.Time
	for _, d := range s.set.All() {
		if d.ID == from.ID || d.Connected() != nil {
			continue
		}
		var at []string
		for _, f := range folders {
			at = append(at, filepath.Join(s.files.On(d).Root, f))
		}
		written, whole, err := r.wholeAt(ctx, at, paths)
		if err != nil {
			return nil, err
		}
		if whole && (r.to == nil || written.After(last)) {
			r.to, r.dst, last = d, at, written
		}
	}
	if r.to == nil {
		return nil, nil
	}
	s.at("found")
	if there, err := r.found(ctx, t, print); err != nil || !there {
		return nil, err
	}
	return r.to, nil
}

// wholeAt reports whether the title is whole in the folders at of another storage,
// and when its record there was written: every path the catalog has in its own
// folders is there, the chain of each whole version holds, and each original has
// its size.
func (r *run) wholeAt(ctx context.Context, at, paths []string) (written time.Time, whole bool, err error) {
	there := func(path string) (string, int64, bool, error) {
		for i, dir := range r.src {
			if !library.Within(dir, path) {
				continue
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return "", 0, false, err
			}
			here := filepath.Join(at[i], rel)
			fi, err := storage.Lstat(here)
			if library.NotThere(err) {
				return here, 0, false, nil
			} else if err != nil {
				return here, 0, false, err
			}
			return here, fi.Size(), fi.IsDir() || fi.Mode().IsRegular(), nil
		}
		return "", 0, false, nil // it lies outside its folders
	}
	for _, path := range paths {
		if _, _, is, err := there(path); err != nil || !is {
			return written, false, err
		}
	}
	for _, name := range []string{library.ItemFile, "metadata.json"} {
		fi, err := storage.Lstat(filepath.Join(at[0], name))
		if err != nil && !library.NotThere(err) {
			return written, false, err
		} else if err == nil && fi.ModTime().After(written) {
			written = fi.ModTime()
		} else if err != nil && name == library.ItemFile {
			return written, false, nil
		}
	}
	for _, id := range r.ids {
		versions, err := library.VersionsOf(ctx, r.s.st.Pool(), id)
		if err != nil {
			return written, false, err
		}
		for _, v := range versions {
			if v.State != library.VersionComplete || v.Dir == nil {
				continue
			}
			dir, _, is, err := there(*v.Dir)
			if err != nil || !is {
				return written, false, err
			}
			began := time.Now()
			if _, err := library.VerifyVersionContext(ctx, dir, false); err != nil {
				if away := storage.WasAway(ctx, began, dir); away != nil {
					return written, false, away
				}
				return written, false, ctx.Err()
			}
		}
		sources, err := library.SourcesOf(ctx, r.s.st.Pool(), id)
		if err != nil {
			return written, false, err
		}
		for _, s := range sources {
			if s.ArrivalPath == nil || s.State != library.SourcePresent && s.State != library.SourceSuperseded {
				continue
			}
			if _, size, is, err := there(*s.ArrivalPath); err != nil || !is || size != s.SizeBytes {
				return written, false, err
			}
		}
	}
	return written, true, nil
}

// found gives the title the storage it was found on, under its lock: false where
// the title, or its folder, changed since it was looked for.
func (r *run) found(ctx context.Context, t lying, print string) (bool, error) {
	tx, err := r.s.st.Pool().Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := hold(ctx, tx, r.ids); err != nil {
		return false, err
	}
	pl, err := library.PlaceOf(ctx, tx, t.id)
	if errors.Is(err, library.ErrNoItem) || err == nil && pl != r.pl {
		return false, nil
	} else if err != nil {
		return false, err
	}
	covered, err := library.CoversOf(ctx, tx, pl.ID)
	if err != nil {
		return false, err
	}
	if len(covered) > 0 && !slices.Equal(covered, r.ids) || len(covered) == 0 && len(r.ids) > 1 {
		return false, nil
	}
	if is, err := r.print(ctx, tx); err != nil || is != print {
		return false, err
	}
	if d, there, err := r.s.isThere(ctx, t); err != nil || there || d != r.from {
		return false, err
	}
	if err := r.rewrite(ctx, tx); err != nil {
		return false, err
	}
	if err := errors.Join(dblock.Lost(ctx), storage.There(ctx, r.dst[0])); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// goes are the states of a move that is not over, the one with the furthest to go
// first.
var goes = []string{store.MoveWaiting, store.MoveCopying, store.MoveChecking}

// State is where what Order was given with the title id and the storage of the name
// stands: store.MoveMoved once the title lies there, a series with all its episodes,
// whatever moves it had; else the state of the move there that has the furthest to go;
// and store.MoveStays where none goes on: one stays, or the title lies elsewhere and
// has no move there, as when an admin ended it, or it was removed.
func (s *Service) State(ctx context.Context, id, name string) (string, error) {
	if !s.set.Several() {
		if name == storage.First {
			return store.MoveMoved, nil
		}
		return "", unknown("storage", name)
	}
	d := s.set.Named(name)
	if d == nil {
		return "", unknown("storage", name)
	}
	all, err := s.ordered(ctx, id, d.ID)
	if err != nil {
		return "", err
	}
	lies, is := len(all) > 0, store.MoveStays
	for _, t := range all {
		lies = lies && s.set.ByID(t.Storage) == d
		if n := slices.Index(goes, t.Move); n >= 0 && (is == store.MoveStays || n < slices.Index(goes, is)) {
			is = t.Move
		}
	}
	if lies {
		is = store.MoveMoved
	}
	return is, nil
}

// Done is how much of the copying and the reading back of the move m is done, as it
// is written: “40 %”, "" while nothing is.
func Done(m store.StorageMove) string {
	switch {
	case m.State == store.MoveMoved:
		return "100 %"
	case m.Bytes <= 0 || m.Copied <= 0:
		return ""
	}
	return fmt.Sprintf("%d %%", min((m.Copied+m.ReadBack)*100/(2*m.Bytes), 100))
}

// WaitsFor is what the move m waits for, or why its title stays, in words: “room”,
// “large: not mounted”, “another try”, “file gone”, “not a file”, “failed”.
func WaitsFor(m store.StorageMove) string {
	switch m.Reason {
	case store.MoveForRoom:
		return "room"
	case store.MoveForStorage:
		return "storage"
	case store.MoveForNotMounted:
		return m.ToName + ": not mounted"
	case store.MoveForRetry:
		return "another try"
	}
	return strings.ReplaceAll(m.Reason, "-", " ")
}
