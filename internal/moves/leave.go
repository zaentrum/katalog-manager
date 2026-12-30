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

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// leave deletes the folders the titles left whose time is over. A folder that
// can't be told to be needless stays, and so does its row; it is looked at again an
// hour later (Service.rest), or once the service was started again.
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
		if _, stays := s.stayed[m.ID]; stays {
			continue
		}
		if err := s.leaveOne(ctx, m, set, tight[m.From]); err != nil {
			if stop := errors.Join(ctx.Err(), dblock.Lost(ctx)); stop != nil {
				return stop
			}
			if library.StorageAway(err) == nil { // that one is owed until it is back
				s.say("old "+m.ID, fmt.Sprintf("the old folder of title %s on %s stays: %v", m.ItemID, m.FromName, err))
				if !unanswered(err) { // both folders were listed for it: not again at once
					s.stayed[m.ID] = s.now().Add(s.rest)
				}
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
	some := false
	for i := range m.Folders {
		t, err := list(o.at(i), butOf(m.Folders, i), func() error { return o.goesOn(ctx) })
		if err != nil {
			return err
		}
		only, err := o.compare(ctx, i, o.at(i), t)
		if err != nil {
			return err
		} else if len(only) > 0 {
			return fmt.Errorf("%s is not at its new place on %s as it is there", filepath.Join(m.Folders[i], only[0]), o.to.Name)
		}
		some = some || len(t.dirs) > 0
	}
	// All of it was seen at its new place. It leaves its own in one step, and is
	// deleted where no catalog, an older one that is restored neither, looks for it.
	if some {
		if err := o.takeAway(ctx); store.HeldUp(err) {
			return nil // with the next pass
		} else if err != nil {
			return err
		}
		s.at("taken away")
	}
	for i := range m.Folders {
		if err := o.delete(ctx, i); err != nil {
			return err
		}
	}
	s.at("deleted")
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
	ids, err := idsOf(o.m.Folders)
	if err != nil {
		return err
	}
	o.ids = ids
	pl, err := library.PlaceOf(ctx, q, o.m.ItemID)
	if errors.Is(err, library.ErrNoItem) {
		err := removed(ctx, q, []string{o.m.ItemID}, o.ids[1:])
		o.removed = err == nil
		return err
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

// idsOf are the titles whose folders, below the top of a storage, are folders.
func idsOf(folders []string) (ids []string, err error) {
	for _, f := range folders {
		id := filepath.Base(f)
		if !library.ValidID(id) || strings.Contains(f, "..") || filepath.IsAbs(f) {
			return nil, fmt.Errorf("%q is no title's folder", f)
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("its folder is not known")
	}
	return ids, nil
}

// goesOn is asked before each folder and each file, and nil while the old folder may
// go: this instance holds the lock, the title's new storage is there, the row is, and
// the title lies elsewhere still.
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
	return o.still(ctx, o.s.st.Pool())
}

// still is nil while the folder is owed, as q has it: the row is there, and the title
// lies where it was moved to, or was removed.
func (o *old) still(ctx context.Context, q store.Querier) error {
	var still bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_storagemoves WHERE id = $1 AND state = 'moved')
		AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = ANY($2)
			AND ($3 OR COALESCE(`+store.StorageIDSQL("i")+`, $4) <> $5))`,
		o.m.ID, o.ids, o.removed, o.s.set.ByID("").ID, o.toID()).Scan(&still); err != nil {
		return err
	}
	if !still {
		return errors.New("its title changed its place meanwhile")
	}
	return o.kept(ctx, q)
}

// kept is why the old folder stays though its title lies elsewhere: a check of
// the title's files failed since, and this folder may be the only whole copy
// (library.KeptForCheck). Nil where nothing keeps it.
func (o *old) kept(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) error {
	for _, id := range o.ids {
		why, err := library.KeptForCheck(ctx, q, id)
		if err != nil {
			return err
		}
		if why != "" {
			return errors.New(why)
		}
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

// butOf is what lies in the i-th of the folders of a title and is no part of it: a
// series' episodes.
func butOf(folders []string, i int) string {
	if i == 0 && strings.HasPrefix(folders[0], library.SeriesDir+"/") && !strings.Contains(folders[0], "/episodes/") {
		return "episodes"
	}
	return ""
}

// compare answers which files of the i-th old folder, whose files lie in dir now and
// are was, are there only: all but those that are at their new place with their size
// and no older, that were written anew there, or that the catalog removed since.
func (o *old) compare(ctx context.Context, i int, dir string, was tree) (only []string, err error) {
	if o.removed || len(was.files) == 0 {
		return nil, nil
	}
	at := filepath.Join(o.s.files.On(o.to).Root, o.m.Folders[i])
	is, err := list(at, butOf(o.m.Folders, i), func() error { return o.goesOn(ctx) })
	if err != nil {
		return nil, err
	}
	if len(is.dirs) == 0 {
		return nil, fmt.Errorf("the title has no folder on %s", o.to.Name)
	}
	for rel, f := range was.files {
		g, there := is.files[rel]
		switch {
		case there && g.size == f.size && (f.near(g) || f.changed.Before(g.changed)):
		case there && g.size > 0 && !fixed(rel) && !g.changed.Before(f.changed): // written anew there
		case projected(rel) && is.files["metadata.json"].size > 0: // it is written from the catalog
		case (!there || g.size > 0 && strings.HasPrefix(rel, "extras/")) && o.wasRemoved(rel): // or packaged anew
		case !there && strings.HasPrefix(filepath.Base(rel), ".nfs"):
		default:
			only = append(only, rel)
		}
	}
	slices.Sort(only)
	// The same disk mounted twice would have both folders be one.
	for rel := range was.files {
		if _, there := is.files[rel]; !there {
			continue
		}
		a, err := storage.Lstat(filepath.Join(dir, rel))
		if err != nil {
			return nil, err
		}
		b, err := storage.Lstat(filepath.Join(at, rel))
		if err != nil {
			return nil, err
		}
		if os.SameFile(a, b) {
			return nil, fmt.Errorf("%s and %s are one disk", o.from.Name, o.to.Name)
		}
		break
	}
	return only, nil
}

// takeAway takes the old folders from their places, with the titles held as a switch
// holds them: into the trash of their storage, where they are deleted (delete), or
// go with their day where that does not come about.
func (o *old) takeAway(ctx context.Context) error {
	tx, err := o.s.st.Pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }() // it writes nothing
	if err := hold(ctx, tx, o.ids); err != nil {
		return err
	}
	if err := o.still(ctx, tx); err != nil {
		return err
	}
	for i, f := range o.m.Folders {
		if some, err := store.FilesIn(ctx, tx, o.at(i), butOf(o.m.Folders, i)); err != nil {
			return err
		} else if some {
			return fmt.Errorf("the catalog has a file in %s on record", f)
		}
	}
	asks := []string{o.at(0)}
	if o.to != nil {
		asks = append(asks, o.s.files.On(o.to).Root)
	}
	if err := errors.Join(ctx.Err(), dblock.Lost(ctx), storage.There(ctx, asks...)); err != nil {
		return err
	}
	for i, id := range o.ids {
		if err := aside(o.at(i), butOf(o.m.Folders, i), o.s.files.On(o.from).MovedDir(o.s.now(), id, o.m.ID)); err != nil {
			return err
		}
	}
	return nil
}

// aside gives the folder dir, where it is there, the name to: in one step, so that
// all of it is at its place or nothing. What but names stays in it; then each thing
// goes by itself, the title's record first, without which the folder is no title's.
func aside(dir, but, to string) error {
	all, err := storage.ReadDir(dir)
	if library.NotThere(err) {
		return nil
	} else if err != nil {
		return err
	}
	if but == "" {
		if err := storage.MkdirAll(filepath.Dir(to), library.DirMode); err != nil {
			return err
		}
		if err := storage.Rename(dir, to); err != nil {
			return err
		}
		return errors.Join(storage.SyncDir(filepath.Dir(to)), storage.SyncDir(filepath.Dir(dir)))
	}
	slices.SortStableFunc(all, func(a, b fs.DirEntry) int { return last(b.Name()) - last(a.Name()) })
	for _, e := range all {
		if e.Name() == but {
			continue
		}
		if err := storage.MkdirAll(to, library.DirMode); err != nil {
			return err
		}
		if err := storage.Rename(filepath.Join(dir, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return storage.SyncDir(dir)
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

// delete deletes what of the i-th old folder lies in the trash, also since a pass
// before this one, and is at its new place still: each file is compared once more.
// Whatever else is there stays, and goes with its day (library.Retirer).
func (o *old) delete(ctx context.Context, i int) error {
	dirs, err := o.s.files.On(o.from).MovedDirs(o.ids[i], o.m.ID)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		t, err := list(dir, "", func() error { return o.goesOn(ctx) })
		var no *notAFile
		if errors.As(err, &no) {
			log.Printf("moves: what is left of title %s in %s goes with its day: %v", o.ids[i], dir, no)
			continue
		} else if err != nil {
			return err
		}
		only, err := o.compare(ctx, i, dir, t)
		if err != nil {
			return err
		} else if len(only) > 0 {
			log.Printf("moves: %d files in %s are not at their new place as they are there, and go with their day: %s", len(only), dir, only[0])
		}
		// right before its files go, and in goesOn while they do
		o.s.at("about to delete")
		if err := o.kept(ctx, o.s.st.Pool()); err != nil {
			return err
		}
		for _, rel := range slices.Sorted(maps.Keys(t.files)) {
			if err := o.goesOn(ctx); err != nil {
				return err
			}
			// One that is read still goes once nobody reads it.
			if slices.Contains(only, rel) || strings.HasPrefix(filepath.Base(rel), ".nfs") {
				continue
			}
			if err := storage.Remove(filepath.Join(dir, rel)); err != nil && !library.NotThere(err) {
				return err
			}
			o.s.at("one old file")
		}
		for _, d := range t.deepest() {
			if err := o.goesOn(ctx); err != nil {
				return err
			}
			if err := storage.Remove(filepath.Join(dir, d)); err != nil && !library.NotThere(err) && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
	}
	return nil
}

// takeBack has what the copies of the moves that were ended may have put at their
// titles' places go into the trash there, and their rows out. Where the storage is
// away, or others hold the title, that is done later. A copy that may be all there is
// of its title, which is not whole on its own storage, stays, and so does its row: it is
// looked at again an hour later (Service.rest).
func (s *Service) takeBack(ctx context.Context) error {
	ended, err := s.st.MovesIn(ctx, store.MoveOver)
	if err != nil {
		return err
	}
	for _, m := range ended {
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx)); err != nil {
			return err
		}
		if _, stays := s.stayed[m.ID]; stays {
			continue
		}
		d := s.set.ByID(m.To)
		if d != nil {
			err = s.takeBackOne(ctx, d, m)
		} else if m.ToName != "" {
			continue // another instance made that storage a moment ago
		}
		if err == nil {
			err = s.st.DropMove(ctx, m.ID)
		}
		if stop := errors.Join(ctx.Err(), dblock.Lost(ctx)); stop != nil {
			return stop
		}
		msg := ""
		if err != nil {
			if library.StorageAway(err) != nil || store.HeldUp(err) {
				continue // with the next pass
			}
			msg = fmt.Sprintf("what the ended move of title %s left on %s stays for now: %v", m.ItemID, m.ToName, err)
			if !unanswered(err) { // the title was looked at in full for it: not again at once
				s.stayed[m.ID] = s.now().Add(s.rest)
			}
		}
		s.say("over "+m.ID, msg)
	}
	return nil
}

// takeBackOne puts what lies at the places of the titles of m on the storage d into its
// trash, all of it or nothing: with the titles held, each whole where the catalog says it
// is, or removed.
func (s *Service) takeBackOne(ctx context.Context, d *storage.Disk, m store.StorageMove) error {
	ids, err := idsOf(m.Folders)
	if err != nil {
		return err
	}
	if err := d.Ask(ctx); err != nil {
		return err
	}
	tx, err := s.st.Pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }() // it writes nothing
	goes := make([]bool, len(ids))
	if err := hold(ctx, tx, ids); err != nil {
		return err
	}
	for i, id := range ids {
		if goes[i], err = s.needless(ctx, tx, d, m, i); err != nil {
			return fmt.Errorf("title %s: %w", id, err)
		}
	}
	for i, id := range ids {
		if !goes[i] {
			continue
		}
		dir, but := filepath.Join(s.files.On(d).Root, m.Folders[i]), butOf(m.Folders, i)
		s.at("taking back")
		if err := errors.Join(ctx.Err(), dblock.Lost(ctx), storage.There(ctx, dir)); err != nil {
			return err
		}
		if err := aside(dir, but, s.files.On(d).MovedDir(s.now(), id, m.ID)); err != nil {
			return err
		}
		if but != "" { // empty where no episode lies there
			if err := storage.Remove(dir); err != nil && !library.NotThere(err) && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
	}
	s.at("taken back")
	return nil
}

// needless reports whether something lies on the storage d at the place of the i-th title
// of m, which is held in tx, and may go. It is not where the title lies there, as one that
// came since. An error is why it may be all there is of the title, as after an older
// backup of the catalog was restored: only what the catalog says to be elsewhere, and is
// there, makes it needless.
func (s *Service) needless(ctx context.Context, tx store.Querier, d *storage.Disk, m store.StorageMove, i int) (bool, error) {
	id, dir, but := filepath.Base(m.Folders[i]), filepath.Join(s.files.On(d).Root, m.Folders[i]), butOf(m.Folders, i)
	pl, err := library.PlaceOf(ctx, tx, id)
	known := !errors.Is(err, library.ErrNoItem)
	if known && err != nil {
		return false, err
	}
	var home *storage.Disk
	if known {
		if home = s.set.ByID(pl.Storage); home == nil {
			return false, errors.New("its storage is not known here")
		} else if home.ID == d.ID {
			return false, nil
		}
	}
	all, err := storage.ReadDir(dir)
	if err != nil && !library.NotThere(err) {
		return false, err
	}
	if !slices.ContainsFunc(all, func(e fs.DirEntry) bool { return e.Name() != but }) {
		return len(all) == 0 && err == nil, nil // an empty folder at the most
	}
	if some, err := store.FilesIn(ctx, tx, dir, but); err != nil {
		return false, err
	} else if some {
		return false, fmt.Errorf("the catalog has a file in %s on record", dir)
	}
	if !known {
		ids := []string{filepath.Base(m.Folders[0])}
		if i == 0 {
			for _, f := range m.Folders[1:] {
				ids = append(ids, filepath.Base(f))
			}
			return true, removed(ctx, tx, ids[:1], ids[1:])
		}
		return true, removed(ctx, tx, []string{id, ids[0]}, nil) // with the title whose file covered it, or for itself
	}
	files, err := s.atHome(ctx, tx, pl, home)
	if err != nil {
		return false, fmt.Errorf("it is not whole on %s: %w", home.Name, err)
	}
	if !files { // nothing says what is to be there
		t, err := list(dir, but, func() error { return errors.Join(ctx.Err(), dblock.Lost(ctx)) })
		if err != nil {
			return false, err
		}
		for rel := range t.files {
			if ofAVersion(rel) {
				return false, fmt.Errorf("the catalog has no file of it, and %s is there", filepath.Join(dir, rel))
			}
		}
	}
	return true, nil
}

// removed is nil where the catalog says, in q, that one of the titles ids was removed, and
// has none of the episodes covered, which its file covered: they go only with it. A title
// it merely has no row of may be one from after its backup.
func removed(ctx context.Context, q store.Querier, ids, covered []string) error {
	var is bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_deleteditems WHERE id = ANY($1))`, ids).Scan(&is); err != nil {
		return err
	} else if !is {
		return errors.New("the catalog does not know its title")
	}
	for _, id := range covered {
		var there bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = $1)`, id).Scan(&there); err != nil {
			return err
		}
		if there {
			return fmt.Errorf("episode %s, which its file covered, is in the catalog", id)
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
