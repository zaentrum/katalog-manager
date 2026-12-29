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
// storage a title was on then, and it may have moved since. So once a day, at the
// start, and when a storage is there that wasn't, each title is looked for on its
// storage, and one that is not there on the others: where its folder is whole on
// one, that is its storage from then on. No file is touched, and a title that is
// nowhere whole stays as it is.

// How often the titles are looked for: searchLeast apart at least, also where a
// storage came back.
const (
	searchEvery = 24 * time.Hour
	searchLeast = time.Hour
)

// lying is a title as the catalog has it: the storage it is kept on, and a file it
// has there as long as it is there at all, "" for a series, whose record it is.
type lying struct{ id, storage, file string }

// searchDue reports whether the titles are to be looked for now.
func (s *Service) searchDue() bool {
	since := s.now().Sub(s.searched)
	if since >= searchEvery || since < searchLeast {
		return since >= searchEvery
	}
	return slices.ContainsFunc(s.connected(), func(id string) bool { return !slices.Contains(s.searchedOn, id) })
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
	on := s.connected()
	all, err := s.lying(ctx)
	if err != nil {
		return err
	}
	var nowhere, held int
	for _, t := range all {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return err
		}
		d := s.set.ByID(t.storage)
		if d == nil || d.Connected() != nil || !library.ValidID(t.id) {
			continue
		}
		if there, err := s.isThere(ctx, t, d); err != nil || there {
			if err != nil && library.StorageAway(err) == nil {
				s.say("find "+t.id, "title "+t.id+" can't be looked for on "+d.Name+": "+err.Error())
			}
			continue
		}
		to, err := s.find(ctx, t, d)
		switch {
		case store.HeldUp(err):
			held++
		case err != nil && errors.Join(ctx.Err(), dblock.Lost(ctx)) != nil:
			return err
		case err != nil:
			s.say("find "+t.id, "title "+t.id+" is not on "+d.Name+", and can't be looked for elsewhere: "+err.Error())
		case to == nil:
			nowhere++
		default:
			log.Printf("moves: title %s is not on %s, and was found on %s", t.id, d.Name, to.Name)
		}
	}
	if nowhere > 0 {
		log.Printf("moves: %d titles are not on their storage, and not whole on another that is connected", nowhere)
	}
	s.searched, s.searchedOn = s.now(), on
	if held > 0 { // again in an hour
		s.searched = s.searched.Add(searchLeast - searchEvery)
	}
	return nil
}

// lying are the titles that have files of their own: a whole version, or the record
// of a series. The file is of those that go first when a folder a title left is
// deleted (old.delete): where it is there, so is the rest.
func (s *Service) lying(ctx context.Context) ([]lying, error) {
	rows, err := s.st.Pool().Query(ctx, `SELECT i.id, COALESCE(`+store.StorageIDSQL("i")+`, ''),
			CASE v.state WHEN 'complete' THEN v.dir || '/`+library.CompleteFile+`' WHEN 'taken' THEN COALESCE(
				(SELECT s.arrivalpath FROM `+store.SourcesTable+` s WHERE s.id = ANY(v.sourceids) AND s.state = 'present'
					AND starts_with(s.arrivalpath, v.dir || '/') ORDER BY s.id LIMIT 1), v.dir) ELSE '' END
		FROM com_nalet_katalog_items i LEFT JOIN LATERAL (SELECT dir, state, sourceids FROM com_nalet_katalog_itemversions
			WHERE item_id = i.id AND state IN ('complete', 'taken') AND dir IS NOT NULL ORDER BY createdat DESC, id LIMIT 1) v ON true
		WHERE v.dir IS NOT NULL OR lower(btrim(i.type)) = 'series' AND i.recordedat IS NOT NULL
		ORDER BY i.id`)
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

// isThere reports whether the title t is on its storage d. false is proven: the
// storage's mark was read after its file was not there.
func (s *Service) isThere(ctx context.Context, t lying, d *storage.Disk) (bool, error) {
	file := t.file
	if file == "" {
		dir := s.files.On(d).SeriesDir(t.id)
		file = filepath.Join(dir, library.ItemFile)
	}
	_, err := storage.Lstat(file)
	if library.NotThere(err) {
		return false, nil
	}
	return err == nil, err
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
	if there, err := r.s.isThere(ctx, t, r.from); err != nil || there {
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

// State is where what Order was given with the title id and the storage of the name
// stands: the state of the move there that has the furthest to go, store.MoveStays
// where none goes on and one stays, store.MoveMoved once the title lies there, a
// series with all its episodes. "" is a title that lies elsewhere and has no move
// there.
func (s *Service) State(ctx context.Context, id, name string) (string, error) {
	if !s.set.Several() {
		if name == storage.First {
			return store.MoveMoved, nil
		}
		return "", nil
	}
	d := s.set.Named(name)
	if d == nil {
		return "", unknown("storage", name)
	}
	all, err := s.titles(ctx, id)
	var no *storage.Refused
	if errors.As(err, &no) { // it was removed
		return "", nil
	} else if err != nil {
		return "", err
	}
	var ids []string
	lies := true
	for _, t := range all {
		ids = append(ids, t.pl.ID)
		lies = lies && s.set.ByID(t.pl.Storage) == d
	}
	is, err := s.st.MovesStand(ctx, ids, d.ID)
	if err == nil && is == "" && lies {
		is = store.MoveMoved
	}
	return is, err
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
// “large: not mounted”, “file gone”.
func WaitsFor(m store.StorageMove) string {
	switch m.Reason {
	case store.MoveForRoom:
		return "room"
	case store.MoveForStorage:
		return "storage"
	case store.MoveForNotMounted:
		return m.ToName + ": not mounted"
	}
	return strings.ReplaceAll(m.Reason, "-", " ")
}
