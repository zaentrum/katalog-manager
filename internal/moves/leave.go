package moves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// leave deletes the folders the titles left whose time is over. A folder that
// can't be told to be needless stays, and so does its row, which says so.
func (s *Service) leave(ctx context.Context) error {
	owed, err := s.st.MovesIn(ctx, store.MoveMoved)
	if err != nil || len(owed) == 0 {
		return err
	}
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return err
	}
	tight := map[string]bool{} // the storages a step waits for room on
	for _, m := range owed {
		if _, asked := tight[m.From]; !asked {
			d := s.set.ByID(m.From)
			if tight[m.From], err = s.st.StepsWait(ctx, m.From, d != nil && d.IsFirst(), store.MoveForRoom); err != nil {
				return err
			}
		}
	}
	for _, m := range owed {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return err
		}
		if err := s.leaveOne(ctx, m, set, tight[m.From]); err != nil {
			if stop := errors.Join(ctx.Err(), dblock.Lost(ctx)); stop != nil {
				return stop
			}
			if library.StorageAway(err) == nil { // that one is owed until it is back
				s.say("old "+m.ID, fmt.Sprintf("the old folder of title %s on %s stays: %v", m.ItemID, m.FromName, err))
			}
			continue
		}
		s.say("old "+m.ID, "")
	}
	return nil
}

// leaveOne deletes the folder that the title of m left, where it may go now.
func (s *Service) leaveOne(ctx context.Context, m store.StorageMove, set library.Settings, tight bool) error {
	if m.SwitchedAt == nil {
		return nil
	}
	if m.FromName == "" { // the storage was taken out: what lies there is its volume's
		return s.st.DropMove(ctx, m.ID)
	}
	age := s.now().Sub(*m.SwitchedAt)
	young := age < KeptLeast || age < Kept && !tight || !tight && !s.inHours(set)
	if young && m.Title != nil {
		return nil
	}
	o := &old{s: s, m: m, from: s.set.ByID(m.From)}
	if err := o.find(ctx); err != nil {
		return err
	}
	if o.over { // the title lies there again: it is no old folder
		return s.st.DropMove(ctx, m.ID)
	}
	if young && !o.removed {
		return nil
	}
	if o.from == nil || o.to == nil && !o.removed {
		return nil // another instance made that storage a moment ago
	}
	if some, err := s.st.Exported(ctx, o.ids); err != nil || some {
		return err
	}
	if err := o.from.Ask(ctx); err != nil {
		return err
	}
	if o.to != nil {
		if err := o.to.Ask(ctx); err != nil {
			return err
		}
	}
	s.at("leaving")
	for i := range m.Folders {
		t, err := o.compare(ctx, i)
		if err != nil {
			return err
		}
		o.trees = append(o.trees, t)
		if some, err := s.st.FilesIn(ctx, o.at(i), o.but(i)); err != nil {
			return err
		} else if some {
			return errors.New("the catalog has a file in it on record")
		}
	}
	// All of it was seen at its new place before the first file goes.
	for i, t := range o.trees {
		if err := o.delete(ctx, i, t); err != nil {
			return err
		}
	}
	if err := o.prune(ctx); err != nil {
		return err
	}
	if err := s.st.DropMove(ctx, m.ID); err != nil {
		return err
	}
	s.at("left")
	log.Printf("moves: the move of title %s from %s to %s is over", m.ItemID, m.FromName, m.ToName)
	return nil
}

// old is a folder a title left.
type old struct {
	s        *Service
	m        store.StorageMove
	from, to *storage.Disk // to is where the title lies now, nil for one that was removed
	pl       library.Place
	ids      []string
	trees    []tree
	removed  bool // the title was removed
	over     bool // the title lies on from again
	// gone says of a version, a source or an extra by its id that the catalog
	// removed it, or packaged the extra anew; made are the originals a version was
	// made of, and subs the names of the attached subtitles there are.
	gone, subs map[string]bool
	made       map[string][]string
	looked     time.Time
}

// find finds where the title lies now, and what of it the catalog removed since.
func (o *old) find(ctx context.Context) error {
	q := o.s.st.Pool()
	for _, f := range o.m.Folders {
		id := filepath.Base(f)
		if !library.ValidID(id) || strings.Contains(f, "..") || filepath.IsAbs(f) {
			return fmt.Errorf("%q is no title's folder", f)
		}
		o.ids = append(o.ids, id)
	}
	if len(o.ids) == 0 {
		return errors.New("its folder is not known")
	}
	pl, err := library.PlaceOf(ctx, q, o.m.ItemID)
	if errors.Is(err, library.ErrNoItem) {
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_deleteditems WHERE id = $1)`, o.m.ItemID).
			Scan(&o.removed); err != nil {
			return err
		}
		if !o.removed {
			return errors.New("the catalog does not know its title")
		}
		// The episodes its file covered go only with it.
		for _, id := range o.ids[1:] {
			var there bool
			if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = $1)`, id).Scan(&there); err != nil {
				return err
			}
			if there {
				return fmt.Errorf("episode %s, which its file covered, is in the catalog", id)
			}
		}
		return nil
	} else if err != nil {
		return err
	}
	o.pl, o.to = pl, o.s.set.ByID(pl.Storage)
	o.over = o.to != nil && o.to.ID == o.m.From
	rows, err := q.Query(ctx, `SELECT id, state = 'removed', sourceids FROM com_nalet_katalog_itemversions WHERE item_id = ANY($1)
		UNION ALL SELECT id, state IN ('deleted', 'removed'), NULL FROM `+store.SourcesTable+` WHERE item_id = ANY($1)
		UNION ALL SELECT id, removedat IS NOT NULL OR COALESCE(packagedat > $2, false), NULL
			FROM com_nalet_katalog_itemextras WHERE item_id = ANY($1)`, o.ids, o.m.SwitchedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	o.gone, o.subs, o.made = map[string]bool{}, map[string]bool{}, map[string][]string{}
	for rows.Next() {
		var id string
		var gone bool
		var made []string
		if err := rows.Scan(&id, &gone, &made); err != nil {
			return err
		}
		o.gone[id], o.made[id] = gone, made
	}
	if err := rows.Err(); err != nil {
		return err
	}
	attached, err := q.Query(ctx, `SELECT path FROM com_nalet_katalog_subtitleassets WHERE item_id = ANY($1) AND path IS NOT NULL`, o.ids)
	if err != nil {
		return err
	}
	defer attached.Close()
	for attached.Next() {
		var path string
		if err := attached.Scan(&path); err != nil {
			return err
		}
		o.subs[filepath.Base(path)] = true
	}
	return attached.Err()
}

// goesOn is asked before each file, and nil while the folder may go: this instance
// holds the lock, the title's new storage is there, the row is, and the title lies
// elsewhere still.
func (o *old) goesOn(ctx context.Context) error {
	if err := ctx.Err(); err != nil || time.Since(o.looked) < o.s.look {
		return err
	}
	o.looked = time.Now()
	if err := dblock.Lost(ctx); err != nil {
		return err
	}
	if o.to != nil { // the title's own folder is to be there while the other goes
		if err := o.to.Connected(); err != nil {
			return err
		}
	}
	var still bool
	if err := o.s.st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_storagemoves WHERE id = $1 AND state = 'moved')
		AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = ANY($2)
			AND ($3 OR COALESCE(`+store.StorageIDSQL("i")+`, $4) <> $5))`,
		o.m.ID, o.ids, o.removed, o.s.set.ByID("").ID, o.toID()).Scan(&still); err != nil {
		return err
	}
	if !still {
		return errors.New("its title changed its place meanwhile")
	}
	return nil
}

func (o *old) toID() string {
	if o.to == nil {
		return ""
	}
	return o.to.ID
}

func (o *old) at(i int) string { return filepath.Join(o.s.files.On(o.from).Root, o.m.Folders[i]) }

// but is what lies in the i-th old folder and is no part of it: a series' episodes.
func (o *old) but(i int) string {
	if i == 0 && strings.HasPrefix(o.m.Folders[0], library.SeriesDir+"/") && !strings.Contains(o.m.Folders[0], "/episodes/") {
		return "episodes"
	}
	return ""
}

// compare lists the i-th old folder,and is an error unless each file of it is at
// its new place with its size, or the catalog removed it since.
func (o *old) compare(ctx context.Context, i int) (tree, error) {
	but := o.but(i)
	look := func() error { return o.goesOn(ctx) }
	was, err := list(o.at(i), but, look)
	if err != nil || o.removed {
		return was, err
	}
	at := filepath.Join(o.s.files.On(o.to).Root, o.m.Folders[i])
	is, err := list(at, but, look)
	if err != nil {
		return was, err
	}
	if len(was.files) > 0 && len(is.dirs) == 0 {
		return was, fmt.Errorf("the title has no folder on %s", o.to.Name)
	}
	for rel, f := range was.files {
		g, there := is.files[rel]
		switch {
		case there && g.size == f.size:
		case there && !fixed(rel) && !g.changed.Before(f.changed): // written anew there
		case projected(rel) && is.files["metadata.json"].size > 0: // it is written from the catalog
		case !there && (o.wasRemoved(rel) || strings.HasPrefix(filepath.Base(rel), ".nfs")):
		default:
			return was, fmt.Errorf("%s is not at its new place on %s", filepath.Join(o.m.Folders[i], rel), o.to.Name)
		}
	}
	// The same disk mounted twice would have both folders be one.
	for rel := range was.files {
		if _, there := is.files[rel]; !there {
			continue
		}
		a, err := storage.Lstat(filepath.Join(o.at(i), rel))
		if err != nil {
			return was, err
		}
		b, err := storage.Lstat(filepath.Join(at, rel))
		if err != nil {
			return was, err
		}
		if os.SameFile(a, b) {
			return was, fmt.Errorf("%s and %s are one disk", o.from.Name, o.to.Name)
		}
		break
	}
	return was, nil
}

// projected reports whether the file rel is one the catalog writes from what it
// has, and writes anew when it lacks.
func projected(rel string) bool {
	return rel == "metadata.json" || strings.HasPrefix(rel, "metadata/")
}

// wasRemoved reports whether the file rel, which is not at the new place, went
// because the catalog removed what it is of: a version, an extra, an attached
// subtitle, or the original in a version's folder.
func (o *old) wasRemoved(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) < 3 {
		return false
	}
	switch parts[0] {
	case "extras":
		return o.gone[parts[1]]
	case "versions":
		if o.gone[parts[1]] {
			return true
		}
		if _, attached := library.AttachedSum(parts[len(parts)-1]); attached && len(parts) == 4 && parts[2] == "subs" {
			return !o.subs[parts[3]]
		}
		return len(parts) == 3 && strings.HasPrefix(parts[2], "original.") && o.noOriginal(parts[1])
	}
	return false
}

// noOriginal reports whether the originals the version was made of are all deleted.
func (o *old) noOriginal(version string) bool {
	made := o.made[version]
	return len(made) > 0 && !slices.ContainsFunc(made, func(id string) bool { return !o.gone[id] })
}

// delete deletes the files of the i-th old folder that were compared, t, and then
// the folders that are empty. What came there meanwhile stays, and the folder with
// it.
func (o *old) delete(ctx context.Context, i int, t tree) error {
	for _, rel := range slices.Sorted(maps.Keys(t.files)) {
		if err := o.goesOn(ctx); err != nil {
			return err
		}
		if strings.HasPrefix(filepath.Base(rel), ".nfs") { // it goes once nobody reads it
			continue
		}
		path := filepath.Join(o.at(i), rel)
		fi, err := storage.Lstat(path)
		if library.NotThere(err) {
			continue
		} else if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() || !fileOf(fi).is(t.files[rel]) {
			return errAgain
		}
		if err := storage.Remove(path); err != nil && !library.NotThere(err) {
			return err
		}
		o.s.at("one old file")
	}
	for _, d := range t.deepest() {
		if err := o.goesOn(ctx); err != nil {
			return err
		}
		if d == "." && o.series() == o.m.ItemID {
			continue // prune
		}
		if err := storage.Remove(filepath.Join(o.at(i), d)); err != nil && !library.NotThere(err) {
			return err
		}
	}
	return nil
}

// series is the id of the series the folder is of, or of the series of the
// episode, "" for a movie's.
func (o *old) series() string {
	parts := strings.Split(o.m.Folders[0], "/")
	if parts[0] != library.SeriesDir || len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// prune deletes the folder of the series once nothing lies in it any more, where the
// series lies elsewhere, or was removed.
func (o *old) prune(ctx context.Context) error {
	id := o.series()
	if !library.ValidID(id) {
		return nil
	}
	on, err := library.PlaceOf(ctx, o.s.st.Pool(), id)
	if err == nil {
		if d := o.s.set.ByID(on.Storage); d == nil || d.ID == o.from.ID {
			return nil
		}
	} else if !errors.Is(err, library.ErrNoItem) {
		return err
	}
	dir := o.s.files.On(o.from).SeriesDir(id)
	for _, d := range []string{filepath.Join(dir, "episodes"), dir} {
		all, err := storage.ReadDir(d)
		if library.NotThere(err) {
			continue
		} else if err != nil {
			return err
		}
		if len(all) > 0 {
			return nil
		}
		if err := storage.Remove(d); err != nil && !library.NotThere(err) && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}
