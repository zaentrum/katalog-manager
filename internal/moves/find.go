package moves

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title found again (search): where its folder is whole on another storage than its own,
// where it is not, that is its storage from then on. No file is touched, and a title that
// is nowhere whole stays as it is.

// onRecord is what the catalog has of the files of one of a title's ids.
type onRecord struct {
	id          string
	own, beside []string // store.RecordedPaths
	versions    []*library.Version
	sources     []*library.Source
}

// found is a title whole on a storage: its folders there, when its record was written,
// and what the catalog names of it that is not there, by its path in the folder.
type found struct {
	on      *storage.Disk
	at      []string
	written time.Time
	lacks   []string
}

// find looks for the title t, which is not on its storage from, on the others, and
// gives it the one where its folder is whole: the one whose record was written last
// where there are several. nil is none; lacks is what the catalog names of it that is not
// there either. errAgain says that the title changed meanwhile.
func (s *Service) find(ctx context.Context, t lying, from *storage.Disk) (on *storage.Disk, lacks []string, err error) {
	q := s.st.Pool()
	r := &run{s: s, m: store.StorageMove{ItemID: t.id}, from: from}
	pl, err := library.PlaceOf(ctx, q, t.id)
	var unplaced *library.Unplaced
	if errors.Is(err, library.ErrNoItem) || errors.As(err, &unplaced) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	covered, err := library.CoversOf(ctx, q, pl.ID)
	if err != nil {
		return nil, nil, err
	}
	if r.pl, r.ids = pl, []string{pl.ID}; len(covered) > 0 {
		r.ids = covered
	}
	if pl.Type == "series" {
		r.but = "episodes"
	}
	print, err := r.print(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	var has []onRecord
	for _, id := range r.ids {
		o := onRecord{id: id}
		if o.own, o.beside, err = store.RecordedPaths(ctx, q, id); err != nil {
			return nil, nil, err
		}
		if o.versions, err = library.VersionsOf(ctx, q, id); err != nil {
			return nil, nil, err
		}
		if o.sources, err = library.SourcesOf(ctx, q, id); err != nil {
			return nil, nil, err
		}
		has = append(has, o)
	}
	folders := s.foldersOf(pl, r.ids[1:])
	for _, f := range folders {
		r.src = append(r.src, filepath.Join(s.files.On(from).Root, f))
	}
	var best *found
	for _, d := range s.set.All() {
		if d.ID == from.ID || d.Connected() != nil {
			continue
		}
		f := &found{on: d}
		for _, dir := range folders {
			f.at = append(f.at, filepath.Join(s.files.On(d).Root, dir))
		}
		if whole, err := r.wholeAt(ctx, f, has); err != nil {
			return nil, nil, err
		} else if whole && (best == nil || f.written.After(best.written)) {
			best = f
		}
	}
	if best == nil {
		return nil, nil, nil
	}
	r.to, r.dst = best.on, best.at
	s.at("found")
	if err := r.found(ctx, t, print); err != nil {
		return nil, nil, err
	}
	return r.to, best.lacks, nil
}

// wholeAt reports whether the title, of which the catalog has has on record, is whole in
// the folders of f, and notes there what it lacks. An error says nothing of the title: a
// file that can't be read, a folder that changed meanwhile, a storage that went away.
func (r *run) wholeAt(ctx context.Context, f *found, has []onRecord) (bool, error) {
	began := time.Now()
	err := r.holds(ctx, f, has)
	if err == nil {
		return true, nil
	}
	if away := storage.WasAway(ctx, began, f.at[0]); away != nil {
		return false, away
	}
	if errors.Is(err, errAgain) {
		return false, err
	}
	if no := unread(err); no != nil {
		return false, no
	}
	return false, errors.Join(ctx.Err(), dblock.Lost(ctx))
}

// holds is nil where the folders of f hold the title: what lies there are files and
// folders, the record of each of its ids is that one's, and what it plays is there and as
// the catalog has it. That is of a version with a package its chain, and of one that is
// its original that file. An original that was retired since, a subtitle, a trailer that is
// not there is only noted, for the catalog names it still; one that is there has to be the
// one on record.
func (r *run) holds(ctx context.Context, f *found, has []onRecord) error {
	var trees []tree
	for i, dir := range f.at {
		if err := names(filepath.Join(dir, library.ItemFile), "itemId", has[i].id); err != nil {
			return err
		}
		but := ""
		if i == 0 {
			but = r.but
		}
		t, err := list(dir, but, func() error { return errors.Join(ctx.Err(), dblock.Lost(ctx)) })
		if err != nil {
			return err
		}
		trees = append(trees, t)
	}
	for _, name := range []string{library.ItemFile, "metadata.json"} {
		if at := trees[0].files[name].changed; at.After(f.written) {
			f.written = at
		}
	}
	// here is where path, in the title's folders on its own storage, is to be on this one,
	// and whether it is.
	here := func(path string) (at string, is bool, err error) {
		for i, dir := range r.src {
			if rel, err := filepath.Rel(dir, path); err == nil && filepath.IsLocal(rel) {
				_, file := trees[i].files[rel]
				_, folder := trees[i].dirs[rel]
				return filepath.Join(f.at[i], rel), file || folder, nil
			}
		}
		return "", false, &lacking{path, "lies outside its folder"}
	}
	lacks := func(at string) {
		for i, dir := range f.at {
			if rel, err := filepath.Rel(dir, at); err == nil && filepath.IsLocal(rel) {
				if i > 0 {
					rel = filepath.Join(r.ids[i], rel)
				}
				if !slices.Contains(f.lacks, rel) {
					f.lacks = append(f.lacks, rel)
				}
			}
		}
	}
	for _, o := range has {
		plays := map[string]bool{} // the originals that are there
		for _, s := range o.sources {
			if s.ArrivalPath == nil || s.State != library.SourcePresent && s.State != library.SourceSuperseded {
				continue
			}
			at, is, err := here(*s.ArrivalPath)
			if err != nil {
				return err
			} else if !is {
				lacks(at)
				continue
			}
			if err := isOriginal(at, s); err != nil {
				return err
			}
			plays[s.ID] = true
		}
		for _, v := range o.versions {
			if v.Dir == nil || v.State != library.VersionComplete && v.State != library.VersionTaken {
				continue
			}
			dir, _, err := here(*v.Dir)
			if err != nil {
				return err
			}
			if v.State == library.VersionComplete {
				if err := isWhole(ctx, dir, v.ID); err != nil {
					return err
				}
				continue
			}
			if _, is, _ := here(filepath.Join(*v.Dir, library.VersionFile)); is {
				if err := names(filepath.Join(dir, library.VersionFile), "versionId", v.ID); err != nil {
					return err
				}
			}
			if len(v.SourceIDs) == 0 || slices.ContainsFunc(v.SourceIDs, func(id string) bool { return !plays[id] }) {
				return &lacking{dir, "lacks its original"}
			}
		}
		for i, path := range slices.Concat(o.own, o.beside) {
			at, is, err := here(path)
			if err != nil && i < len(o.own) {
				return err
			} else if err == nil && !is {
				lacks(at)
			}
		}
	}
	return nil
}

// found gives the title the storage it was found on, under its lock: errAgain where the
// title, or its folder, changed since it was looked for.
func (r *run) found(ctx context.Context, t lying, print string) error {
	tx, err := r.s.st.Pool().Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := hold(ctx, tx, r.ids); err != nil {
		return err
	}
	pl, err := library.PlaceOf(ctx, tx, t.id)
	if errors.Is(err, library.ErrNoItem) || err == nil && pl != r.pl {
		return errAgain
	} else if err != nil {
		return err
	}
	covered, err := library.CoversOf(ctx, tx, pl.ID)
	if err != nil {
		return err
	}
	if len(covered) > 0 && !slices.Equal(covered, r.ids) || len(covered) == 0 && len(r.ids) > 1 {
		return errAgain
	}
	if is, err := r.print(ctx, tx); err != nil {
		return err
	} else if is != print {
		return errAgain
	}
	if d, there, err := r.s.isThere(ctx, t); err != nil {
		return err
	} else if there || d != r.from {
		return errAgain
	}
	if err := r.rewrite(ctx, tx); err != nil {
		return err
	}
	if err := store.TitlesFound(ctx, tx, r.ids, r.to.ID); err != nil {
		return err
	}
	if err := errors.Join(dblock.Lost(ctx), storage.There(ctx, r.dst[0])); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// goes are the states of a move that is not over, the one with the furthest to go
// first.
var goes = []string{store.MoveWaiting, store.MoveCopying, store.MoveChecking}

// Why no move of a title goes to a storage where it does not lie, and none stays: it was
// ended, or there never was one, or the title is not in the catalog.
const (
	StandsEnded   = "ended"
	StandsRemoved = "removed"
)

// State is where what Order was given with the title id and the storage of the name
// stands: store.MoveMoved once the title lies there, a series with all its episodes,
// whatever moves it had; else the state of the move there that has the furthest to go;
// and store.MoveStays where none goes on: one stays, or none is there, and over is why.
func (s *Service) State(ctx context.Context, id, name string) (state, over string, err error) {
	if !s.set.Several() {
		if name == storage.First {
			return store.MoveMoved, "", nil
		}
		return "", "", unknown("storage", name)
	}
	d := s.set.Named(name)
	if d == nil {
		return "", "", unknown("storage", name)
	}
	all, err := s.ordered(ctx, id, d.ID)
	if err != nil {
		return "", "", err
	}
	if len(all) == 0 {
		return store.MoveStays, StandsRemoved, nil
	}
	lies, is, over := true, store.MoveStays, StandsEnded
	for _, t := range all {
		lies = lies && s.set.ByID(t.Storage) == d
		if t.Move != "" {
			over = ""
		}
		if n := slices.Index(goes, t.Move); n >= 0 && (is == store.MoveStays || n < slices.Index(goes, is)) {
			is = t.Move
		}
	}
	if lies {
		return store.MoveMoved, "", nil
	}
	return is, over, nil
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
