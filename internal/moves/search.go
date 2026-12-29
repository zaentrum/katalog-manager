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

// The titles that lie on another storage than the catalog says. An older backup of the
// catalog that was restored names the storage a title was on then, and it may have moved
// since. So at the start, when a storage is there that wasn't, and once a day in the hours
// titles move in, the folders titles lie in are listed on each storage, and of what lies
// there the catalog is asked where it is to lie. Only a title it has on another storage is
// looked at closely: is it there, and if not, is it whole here (find). No file is touched.
//
// It takes as many accesses as there are such folders, 256 of movies and 256 of series on
// a storage and one of each series' episodes, however many titles there are.

// How often the titles are looked for: searchLeast apart at least, also where a
// storage came back.
const (
	searchEvery = 24 * time.Hour
	searchLeast = time.Hour
)

// search is one under way: what is still to be listed and to be looked at, so that it
// goes on where it stopped (Service.search).
type search struct {
	began time.Time
	on    []string // the storages that were there at the beginning
	dirs  []shelf
	todo  []lying            // the titles of the last folder that are to lie elsewhere
	odd   map[string]*unseen // by the storage's id; "" is elsewhere
	again bool               // a title was held, or changed, or the catalog did not answer
}

// shelf is a folder titles lie in, on the storage on: movies or series itself, one of the
// folders below it, by the first two characters of the ids, or a series' episodes.
type shelf struct {
	on, path string
	series   bool
	depth    int
}

const (
	shelfTop = iota
	shelfIDs
	shelfEpisodes
)

// lying is a title as the catalog has it: the storage it is kept on, and a file it
// has there as long as it is there at all, "" for a series, whose record it is.
type lying struct{ id, storage, file string }

// searchDue reports whether the titles are to be looked for now: while a search is under
// way, at the start, and an hour after the last one where a title was held or changed
// then, or a storage is there that was not all the while; else after a day, within the
// hours.
func (s *Service) searchDue(ctx context.Context) (bool, error) {
	since := s.now().Sub(s.searched)
	switch {
	case s.looks != nil, s.searched.IsZero():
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

// search begins to look for the titles, or goes on where it stopped, for as long as
// Service.slice: then what else there is to do has its turn (Pass). s.looks is nil once it
// is over.
func (s *Service) search(ctx context.Context) error {
	if s.looks == nil {
		for _, d := range s.set.All() {
			_ = d.Ask(ctx) // one that is away is passed over
		}
		l := &search{began: time.Now(), on: s.connected(), odd: map[string]*unseen{}}
		for _, id := range l.on {
			root := s.files.On(s.set.ByID(id)).Root
			l.dirs = append(l.dirs, shelf{on: id, path: filepath.Join(root, library.MoviesDir)},
				shelf{on: id, path: filepath.Join(root, library.SeriesDir), series: true})
		}
		s.looks = l
	}
	l := s.looks
	for began := time.Now(); len(l.todo)+len(l.dirs) > 0; {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return err
		}
		var err error
		if len(l.todo) > 0 {
			t := l.todo[0]
			l.todo = l.todo[1:]
			err = s.lookAt(ctx, l, t)
		} else {
			at := l.dirs[0]
			l.dirs = l.dirs[1:]
			err = s.shelved(ctx, l, at)
		}
		if err != nil { // it goes on behind it, and comes back to it with the next search
			l.again = true
			return err
		}
		if time.Since(began) >= s.slice && len(l.todo)+len(l.dirs) > 0 {
			s.at("searching")
			return nil
		}
	}
	for _, d := range s.set.All() {
		s.say("find "+d.ID, l.odd[d.ID].on(d.Name))
	}
	s.say("find", l.odd[""].on("another storage than the one they are not on"))
	// One that was away at any moment counts as not searched.
	s.searchedOn = slices.DeleteFunc(l.on, func(id string) bool {
		d := s.set.ByID(id)
		return d == nil || storage.WasAway(ctx, l.began, s.files.On(d).Root) != nil
	})
	s.searched, s.searchAgain, s.looks = s.now(), l.again, nil
	return nil
}

// unseen is what can't be looked at: how much, and one of it, and why that is.
type unseen struct {
	n   int
	why string
}

// and is u with one more, of which what says what it is, but for one whose storage went
// away.
func (u *unseen) and(what string, err error) *unseen {
	if library.StorageAway(err) != nil {
		return u
	}
	if u == nil {
		u = &unseen{why: what + err.Error()}
	}
	u.n++
	return u
}

// on says it in one line of the storage of the name, "" of nothing.
func (u *unseen) on(name string) string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf("titles can't be looked for on %s: %d, one of them: %s", name, u.n, u.why)
}

// shelved lists the folder at: the folders below it are to be listed next, and the titles
// in it that the catalog has on another storage that is there to be looked at.
func (s *Service) shelved(ctx context.Context, l *search, at shelf) error {
	d := s.set.ByID(at.on)
	if d == nil || d.Connected() != nil {
		return nil
	}
	all, err := storage.ReadDir(at.path)
	if library.NotThere(err) {
		return nil
	} else if err != nil {
		l.odd[d.ID] = l.odd[d.ID].and("", err)
		return ctx.Err()
	}
	var below []shelf
	var ids []string
	for _, e := range all {
		name, path := e.Name(), filepath.Join(at.path, e.Name())
		switch {
		case !e.IsDir():
		case at.depth == shelfTop:
			if len(name) == 2 {
				below = append(below, shelf{at.on, path, at.series, shelfIDs})
			}
		case library.ValidID(name) && (at.depth == shelfEpisodes || strings.HasPrefix(name, filepath.Base(at.path))):
			ids = append(ids, name)
			if at.series && at.depth == shelfIDs {
				below = append(below, shelf{at.on, filepath.Join(path, "episodes"), true, shelfEpisodes})
			}
		}
	}
	l.dirs = append(below, l.dirs...)
	if len(ids) == 0 {
		return nil
	}
	titles, err := s.lying(ctx, ids)
	for _, t := range titles {
		if own := s.set.ByID(t.storage); own != nil && own.ID != at.on && own.Connected() == nil {
			l.todo = append(l.todo, t)
		}
	}
	return err
}

// lookAt looks closely at the title t, of which something lies on another storage than its
// own: where it is not on its own it is looked for on the others.
func (s *Service) lookAt(ctx context.Context, l *search, t lying) error {
	d, there, err := s.isThere(ctx, t)
	if err == nil && !there && d != nil {
		// The folder may have been listed long ago: what is so now is asked again.
		s.at("not there")
		now, no := s.lying(ctx, []string{t.id})
		if no != nil {
			return no
		}
		if len(now) == 0 {
			return nil // it was removed, or has no whole version any more
		}
		if now[0] != t {
			t = now[0]
			d, there, err = s.isThere(ctx, t)
		}
	}
	if err != nil {
		l.odd[d.ID] = l.odd[d.ID].and("", err)
		return ctx.Err()
	} else if d == nil || there {
		return nil
	}
	to, lacks, err := s.find(ctx, t, d)
	switch {
	case store.HeldUp(err), errors.Is(err, errAgain):
		l.again = true
	case err != nil && errors.Join(ctx.Err(), dblock.Lost(ctx)) != nil:
		return err
	case err != nil:
		l.odd[""] = l.odd[""].and("title "+t.id+": ", err)
	case to != nil && len(lacks) > 0:
		log.Printf("moves: title %s is not on %s, and was found on %s, without what the catalog still names: %s", t.id, d.Name, to.Name, strings.Join(lacks, ", "))
	case to != nil:
		log.Printf("moves: title %s is not on %s, and was found on %s", t.id, d.Name, to.Name)
	}
	return nil
}

// lying are those of the titles ids that have files of their own: a whole version, or
// the record of a series. A folder a title left leaves its place in one step, or its
// record first (aside): where the file is there, so is the rest.
func (s *Service) lying(ctx context.Context, ids []string) ([]lying, error) {
	rows, err := s.st.Pool().Query(ctx, `SELECT i.id, COALESCE(`+store.StorageIDSQL("i")+`, ''),
			CASE v.state WHEN 'complete' THEN v.dir || '/`+library.CompleteFile+`' WHEN 'taken' THEN COALESCE(
				(SELECT s.arrivalpath FROM `+store.SourcesTable+` s WHERE s.id = ANY(v.sourceids) AND s.state = 'present'
					AND starts_with(s.arrivalpath, v.dir || '/') ORDER BY s.id LIMIT 1), v.dir) ELSE '' END
		FROM com_nalet_katalog_items i LEFT JOIN LATERAL (SELECT dir, state, sourceids FROM com_nalet_katalog_itemversions
			WHERE item_id = i.id AND state IN ('complete', 'taken') AND dir IS NOT NULL ORDER BY createdat DESC, id LIMIT 1) v ON true
		WHERE i.id = ANY($1) AND (v.dir IS NOT NULL OR lower(btrim(i.type)) = 'series' AND i.recordedat IS NOT NULL)
		ORDER BY i.id`, ids)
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
		file = filepath.Join(s.files.On(d).SeriesDir(t.id), library.ItemFile)
	}
	if _, err = storage.Lstat(file); library.NotThere(err) {
		return d, false, nil
	}
	return d, err == nil, err
}
