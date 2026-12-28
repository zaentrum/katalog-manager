package itemactions

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a removal (removal.go) deletes from disk of an item.
//
// With deleteFiles its media files go, with deletePackages its packages,
// every path validated to live UNDER its configured root — a corrupted path
// row must never turn into an rm outside the library — and a package only in
// a folder named by its item's or its extra's id. The item's extras go with
// it: their files under the media root, in a library's folder or under
// EXTRAS_ROOT (never a library record's, which is written once), their packages
// in packages/extras/ and the transcoder's handoffs left in the inbox, as the
// title's own with its packages. With the
// library's v2 layout the files are the originals the item still has, where they arrived
// (presentArrivals) or in its versions' folders (recordedOriginals), and the
// packages are its folder in the record and its entries in the work folder
// (libraryFolders), and the package store's folders of before. An original in
// its version's folder is a file of its title, never a package's: without
// deleteFiles it is put back where it arrived before its folder goes, and a
// folder whose original cannot be put back stays (so does one whose
// original's source keeps no place it arrived at, as a source keeps none once
// its record is written), said in Errors. So is one the packager had just moved
// into the folder it builds a version in, by the packager's note of where it
// came from. A series' folder goes last, once its episodes are gone
// (removeSeriesDir).
//
// A file the catalog has for another title too, by whatever path (library.Look),
// and a folder that holds a file of another, also through a linked folder
// (keptIn), stay while that title stands, said in Errors, and so does a file of
// which that cannot be told. A title's file that is a link of another name into
// a folder that goes is not found so.
//
// What is deleted is what was checked: a path is looked at, and deleted, where
// it leads with the links of its folders followed (locate). One that leads out
// of its root stays, said in Errors.

// spot is a file or a folder a removal deletes.
type spot struct {
	// path is where the catalog says it is, and real where that is with the
	// links of its folders followed, which is what is deleted: "" when the
	// folder it lies in is not there.
	path, real string
	// stop is the folder at which pruning those it leaves empty stops.
	stop string
	// link is the link in its place, of a series' folder that is one: real is
	// what it leads to then (behindLink). "" for any other.
	link string
}

// behindLink is the series' folder at of the item id, looked up at where its
// link leads when it is one, into a folder of the record root that is no other
// id's nor in one. Any other link is left as it is, and stays (strangersIn).
func behindLink(at spot, root, id string) spot {
	fi, err := storage.Lstat(at.real)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return at
	}
	real, err := storage.EvalSymlinks(at.real)
	if err != nil || !underRoot(resolvedRoot(root), real) {
		return at
	}
	in := strings.TrimPrefix(real, resolvedRoot(root))
	if slices.ContainsFunc(strings.Split(in, string(filepath.Separator)), func(name string) bool { return name != id && library.ValidID(name) }) {
		return at
	}
	at.link, at.real = at.real, real
	return at
}

// asideBehind is the folder a removal that was cut off left beside the place the
// link at leads to, which is not there (behindLink, asideOf); "" for none.
func asideBehind(at string) string {
	to, err := storage.Readlink(at)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(filepath.Dir(at), to)
	}
	if exists(to) || !exists(asideOf(to)) {
		return ""
	}
	return asideOf(to)
}

// there reports whether something lies at s.
func (s spot) there() bool { return s.real != "" && exists(s.real) }

// footprint is what a removal deletes from disk of one item.
type footprint struct {
	removedItem
	// media are its files.
	media []spot
	// recorded are its originals in its versions' folders.
	recorded []recordedOriginal
	// packages are its package folders.
	packages []spot
	// seriesDir is a series' folder in the record, which holds its episodes'.
	seriesDir *spot
	// onlyCopy is where its package lies when no original of it is there,
	// "" otherwise.
	onlyCopy string
	// lost is where the catalog has a package of it which is not there, while
	// no original of it is there either, "" otherwise.
	lost string
	// begun says that the removal began to change what lies on disk of it, and
	// went that it began to delete the only copy.
	begun, went bool
	// named are the paths the catalog has of what is deleted.
	named []string
	// unmounted is a folder of a library, on a volume that is not mounted, that
	// a file of it may lie in, "" for none (library.UnmountedOf).
	unmounted string
	// episodes are the ids whose folders in a series' folder go with it: the
	// removal's items. nil for an item that is no series.
	episodes map[string]bool
	// known are the files the catalog has of it that go with its packages, by
	// their paths (knownFiles).
	known map[string]bool
	// notes are what is not deleted though a row names it, each said while
	// it is there.
	notes []note
	// asides are its folders a removal that was cut off had taken out of their
	// place (asideOf).
	asides []leftAside
}

// leftAside is a folder a removal that was cut off left beside its place, at:
// it waits in waits, or is back in its place, which waits is then.
type leftAside struct {
	at    spot
	waits string
}

// footprint reads, in tx, what the removal deletes from disk of it. With back
// the folders an earlier removal left aside go back to their place first, for
// all that follows to find them there; without, they are looked at where they
// are, and nothing is changed.
func (r *removal) footprint(ctx context.Context, tx pgx.Tx, it removedItem, back bool) (*footprint, error) {
	f := &footprint{removedItem: it}
	extras, err := store.ExtrasOfItemsIn(ctx, tx, []string{it.id})
	if err != nil {
		return nil, err
	}
	if r.deletePackages {
		if f.known, err = r.knownFiles(ctx, tx, it.id, r.deleteFiles); err != nil {
			return nil, err
		}
		if err := r.partsOf(ctx, tx, it.id); err != nil {
			return nil, err
		}
	}
	packages := &footprint{removedItem: it}
	if err := r.s.packagesOf(ctx, tx, packages, extras, r.v2); err != nil {
		var disk *fs.PathError
		if r.deletePackages || !errors.As(err, &disk) {
			return nil, err
		}
		log.Printf("remove: %s: whether a removal left a folder of it aside could not be read: %v", it.id, err)
	}
	if err := r.findAsides(f, packages, back); err != nil {
		return nil, err
	}
	if r.v2 {
		if f.recorded, err = r.s.recordedOriginals(ctx, tx, it.id, back); err != nil {
			return nil, err
		}
		kept := r.s.keptFolders()
		for i, o := range f.recorded {
			// asked before anything moves: a link may lead to what goes
			f.recorded[i].into = leadsInto(o.arrival, kept)
			if o.left && !r.deleteFiles && !r.deletePackages {
				f.notes = append(f.notes, note{path: o.path, text: fmt.Sprintf("media: the original %s, which a removal that was cut off had "+
					"begun to put back where it arrived, stays", o.path)})
			}
		}
	}
	if r.deletePackages && !r.deleteFiles {
		if err := r.keepOwn(ctx, tx, f, extras); err != nil {
			return nil, err
		}
	}
	if r.deleteFiles {
		if err := r.s.mediaOf(ctx, tx, f, extras, r.v2, r.added, r.unmounted); err != nil {
			return nil, err
		}
	}
	if r.deletePackages {
		f.packages, f.seriesDir = packages.packages, packages.seriesDir
		if f.seriesDir != nil {
			f.episodes = r.taken
		}
		f.notes, f.named = append(f.notes, packages.notes...), append(f.named, packages.named...)
		if err := onlyCopyOf(ctx, tx, f, r.v2); err != nil {
			return nil, err
		}
		if err := r.lookAside(ctx, tx, f); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// keptFolders are the folders in which the library, the packager and the
// package store keep what is theirs: what lies in one may go with a title.
func (s *Service) keptFolders() []os.FileInfo {
	var dirs []string
	for _, p := range library.PathsOf(s.cfg).Storages() {
		dirs = append(append(dirs, p.RecordTops()...), p.InboxTop(), p.StagingTop())
	}
	if s.cfg.PackagesRoot != "" {
		for _, name := range []string{"movies", "shows", "music", "items", "extras", "_inbox"} {
			dirs = append(dirs, filepath.Join(s.cfg.PackagesRoot, name))
		}
	}
	var out []os.FileInfo
	for _, dir := range dirs {
		if fi, err := storage.Stat(dir); err == nil {
			out = append(out, fi)
		}
	}
	return out
}

// leadsInto is where the folder of path leads with its links followed, or the
// nearest above it that is there, when that is one of kept or lies in one; ""
// when it leads elsewhere.
func leadsInto(path string, kept []os.FileInfo) string {
	if path == "" {
		return ""
	}
	dir := filepath.Dir(path)
	real, err := storage.EvalSymlinks(dir)
	for notThere(err) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		real, err = storage.EvalSymlinks(dir)
	}
	if err != nil {
		return "" // nor can a file be put there
	}
	for at := real; ; at = filepath.Dir(at) {
		if fi, err := storage.Stat(at); err == nil && slices.ContainsFunc(kept, func(k os.FileInfo) bool { return os.SameFile(k, fi) }) {
			return real
		}
		if at == filepath.Dir(at) {
			return ""
		}
	}
}

// keepOwn notes in r.keeps the files of the item of f, which the removal keeps,
// where they are with their links followed: one that arrived through a linked
// folder may lie in a package that goes, of this item or of another. The
// originals that are put back first are not among them.
func (r *removal) keepOwn(ctx context.Context, tx pgx.Tx, f *footprint, extras []*model.Extra) error {
	var paths []string
	if r.v2 {
		var err error
		if paths, err = r.s.presentArrivals(ctx, tx, f.id, extras, map[string]string{}); err != nil {
			return err
		}
		for _, o := range f.recorded {
			if o.back {
				paths = append(paths, o.arrival)
			}
		}
	} else {
		rows, err := tx.Query(ctx, `SELECT DISTINCT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1
			AND COALESCE(kind, 'primary') NOT IN ('packaged', 'trailer') AND path IS NOT NULL`, f.id)
		if err != nil {
			return err
		}
		if paths, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		for _, x := range extras {
			if x.SourcePath != nil {
				paths = append(paths, *x.SourcePath)
			}
		}
		// its files are those in the roots a removal with the files deletes in
		roots := append(r.s.mediaRoots(r.added), r.s.cfg.Roots(false).Extras)
		paths = slices.DeleteFunc(paths, func(path string) bool {
			return !slices.ContainsFunc(roots, func(root string) bool { return underRoot(root, path) })
		})
	}
	for _, path := range paths {
		if real, err := storage.EvalSymlinks(path); err == nil && isFile(real) {
			r.keeps[real] = path
		}
	}
	return nil
}

// findAsides finds those of the package folders of, the item's, and a series'
// folder, that a removal that was cut off left aside, and in a series' folder
// those of episodes that are in the catalog no more. With back each goes back to
// its place. What stays is noted: one whose place another folder has taken, and
// one of a removal that was not asked for the packages. One of an episode the
// removal does not take stays, back in its place (strangersIn).
func (r *removal) findAsides(f, of *footprint, back bool) error {
	places := slices.Clone(of.packages)
	if of.seriesDir != nil {
		places = append(places, *of.seriesDir)
	}
	if of.seriesDir != nil && of.seriesDir.real != "" {
		episodes := filepath.Join(of.seriesDir.real, "episodes")
		if fi, err := storage.Lstat(episodes); err == nil && fi.IsDir() {
			inside, _ := storage.ReadDir(episodes) // one that cannot be read keeps the folder
			for _, e := range inside {
				name, aside := asideName(e.Name())
				if aside || r.back[filepath.Join(episodes, name)] {
					places = append(places, spot{path: filepath.Join(of.seriesDir.path, "episodes", name), real: filepath.Join(episodes, name)})
				}
			}
		}
	}
	for _, at := range places {
		if at.real == "" {
			continue
		}
		waits, taken := asideOf(at.real), exists(at.real)
		switch {
		case taken && r.back[at.real]: // as this removal, asking once more, put it back
			waits = at.real
		case !exists(waits):
			continue
		case taken:
			f.notes = append(f.notes, note{path: asideOf(at.path), text: fmt.Sprintf("package: %s, which a removal that was cut off left, "+
				"stays: another folder is in its place, %s", asideOf(at.path), at.path)})
			continue
		case back:
			if err := storage.Rename(waits, at.real); err != nil {
				if r.deletePackages {
					return fmt.Errorf("package: %s, which a removal that was cut off left, could not go back to its place: %w", waits, err)
				}
				f.notes = append(f.notes, note{path: asideOf(at.path), text: fmt.Sprintf("package: %s, which a removal that was cut off left, "+
					"stays: %v", asideOf(at.path), err)})
				continue
			}
			log.Printf("remove: %s: %s, which a removal that was cut off had begun to delete, is back in its place", f.id, at.path)
			r.back[at.real], waits = true, at.real
		}
		f.asides = append(f.asides, leftAside{at, waits})
		if !r.deletePackages {
			f.notes = append(f.notes, note{path: at.path, text: fmt.Sprintf("package: %s, which a removal that was cut off had begun to "+
				"delete, stays", at.path)})
		}
	}
	return nil
}

// lookAside adds to f what its folders left aside hold: of a removal that
// deletes the files each original the catalog knows, which is deleted and counted
// as one. A title with a file there that may be an original has not lost its
// original; one with none has its only copy in what is left of the package, if
// the package lay there.
func (r *removal) lookAside(ctx context.Context, tx pgx.Tx, f *footprint) error {
	held := false
	for _, a := range f.asides {
		originals, _, err := originalsIn(a.waits)
		if err != nil {
			held = true // for all that can be told; the folder stays (strangersIn)
		}
		var known map[string]bool
		if r.deleteFiles && len(originals) > 0 {
			if known, err = r.s.originalsAside(ctx, tx, f, a); err != nil {
				return err
			}
		}
		for _, real := range originals {
			held = true
			if known[real] && !slices.ContainsFunc(f.media, func(p spot) bool { return p.real == real }) {
				path := a.at.path + strings.TrimPrefix(real, a.waits)
				f.media = append(f.media, spot{path: path, real: real, stop: filepath.Dir(path)}) // nothing is pruned in the folder
			}
		}
		if f.onlyCopy == "" && underRoot(a.at.path, f.lost) {
			f.onlyCopy, f.lost = f.lost, ""
		}
	}
	if held {
		f.onlyCopy, f.lost = "", ""
	}
	return nil
}

// originalsAside are the originals of the item of f in its folder a, which was
// left aside, by where they are: those the catalog has there, and those a run of
// the packager left there (library.StagedOriginalIn, library.UnrecordedOriginal).
func (s *Service) originalsAside(ctx context.Context, tx pgx.Tx, f *footprint, a leftAside) (map[string]bool, error) {
	out := map[string]bool{}
	sources, err := library.SourcesOf(ctx, tx, f.id)
	if err != nil {
		return nil, err
	}
	for _, src := range sources {
		if (src.State != library.SourcePresent && src.State != library.SourceSuperseded) || src.ArrivalPath == nil {
			continue
		}
		at := filepath.Clean(*src.ArrivalPath)
		if in, ok := strings.CutPrefix(at, a.at.path+string(filepath.Separator)); ok {
			out[filepath.Join(a.waits, in)] = true
			continue
		}
		if exists(at) {
			continue // where the catalog has it
		}
		find := library.UnrecordedOriginal
		if s.layoutOf(a.at.path) == stagingLayout {
			find = func(ctx context.Context, _ library.Querier, dir string, src *library.Source) (string, error) {
				return library.StagedOriginalIn(dir, a.at.path, src, at)
			}
		}
		found, err := find(ctx, tx, a.waits, src)
		if err != nil {
			return nil, err
		}
		if found != "" {
			out[found] = true
		}
	}
	return out, nil
}

// locate finds path, which must lie in root as it reads, where it is with the
// links of its folders followed, as whoever opens or deletes it finds it: a
// ".." after a linked folder leads out of the folder it links to. A link at
// path itself is not followed: deleting it deletes the link. out says that it
// leads out of root: nothing is deleted there.
func locate(root, path, stop string) (at spot, out bool, err error) {
	at = spot{path: path, stop: stop}
	slash := strings.LastIndexByte(path, filepath.Separator)
	dir, err := storage.EvalSymlinks(path[:slash+1])
	if notThere(err) {
		return at, false, nil
	}
	if err != nil {
		return at, false, err
	}
	at.real = filepath.Join(dir, path[slash+1:])
	return at, !underRoot(resolvedRoot(root), at.real), nil
}

// notThere reports whether err says that there is nothing at a path.
func notThere(err error) bool { return library.NotThere(err) }

// locate is locate of a path the removal of f deletes, what it is said to be
// in a note: a path that leads out of root is noted, and not to be deleted.
func (f *footprint) locate(what, root, path, stop string) (at spot, ok bool, err error) {
	at, out, err := locate(root, path, stop)
	if err != nil {
		return at, false, fmt.Errorf("%s: %w", what, err)
	}
	if out {
		f.notes = append(f.notes, note{path: path, text: fmt.Sprintf("%s: %s leads out of %s, to %s: it stays", what, path, root, at.real)})
	}
	return at, !out, nil
}

// addMedia adds the file at path, in root, to those of f.
func (f *footprint) addMedia(root, path, stop string) error {
	at, ok, err := f.locate("media", root, path, stop)
	if ok {
		f.media = append(f.media, at)
	}
	return err
}

// mediaRoots are the folders the titles' files lie in with the legacy layout:
// the media root, then the added folders of the libraries.
func (s *Service) mediaRoots(added []string) []string {
	return append([]string{s.cfg.NFSRoot}, added...)
}

// mediaOf reads the files of the item of f a removal with deleteFiles
// deletes; added are the added folders of the libraries, and unmounted those
// on a volume that is not mounted among them. With the legacy layout a title's
// file that lies in none of them, as one of a folder taken out of its library,
// stays, and is noted; one that may lie in one of unmounted refuses the
// removal (away).
func (s *Service) mediaOf(ctx context.Context, tx pgx.Tx, f *footprint, extras []*model.Extra, v2 bool, added []string,
	unmounted []library.Folder) error {
	roots := map[string]string{} // of each file
	if v2 {
		arrivals, err := s.presentArrivals(ctx, tx, f.id, extras, roots)
		if err != nil {
			return err
		}
		moved := map[string]bool{} // found in its version's folder
		for _, o := range f.recorded {
			moved[o.arrival] = true
		}
		for _, path := range arrivals {
			if !moved[filepath.Clean(path)] {
				f.named = append(f.named, path)
			}
			if err := f.addMedia(roots[path], path, roots[path]); err != nil {
				return err
			}
		}
		for _, o := range f.recorded {
			f.named = append(f.named, o.path)
			// nothing is pruned in the record
			if err := f.addMedia(library.PathsOf(s.cfg).Holding(o.path).Root, o.path, filepath.Dir(o.path)); err != nil {
				return err
			}
			switch root := s.arrivalRoot(o.arrival); {
			case root == "" || roots[o.arrival] != "":
			case o.same:
				if err := f.addMedia(root, o.arrival, root); err != nil {
					return err
				}
			case o.back:
				f.notes = append(f.notes, note{path: o.arrival, text: fmt.Sprintf("media: the original %s is gone, and %s, where it arrived, is "+
					"not known to be it: it stays", o.path, o.arrival)})
			}
		}
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT path, COALESCE(bool_or(isprimary), false) FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND path IS NOT NULL GROUP BY path`, f.id)
	if err != nil {
		return err
	}
	type file struct {
		path string
		own  bool // the title's file, not a package's row
	}
	paths, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p file, err error) { return p, row.Scan(&p.path, &p.own) })
	if err != nil {
		return err
	}
	add := func(root, path string) error {
		if !underRoot(root, path) || roots[path] != "" {
			return nil
		}
		roots[path] = root
		f.named = append(f.named, path)
		return f.addMedia(root, path, root)
	}
	media := s.mediaRoots(added)
	for _, p := range paths {
		// Only paths inside the media root or a library's folder — packaged
		// manifests live under the packages root and are covered by the
		// package-dir removal.
		for _, root := range media {
			if err := add(root, p.path); err != nil {
				return err
			}
		}
		if roots[p.path] != "" || underRoot(s.cfg.PackagesRoot, p.path) {
			continue
		}
		if name := library.UnmountedOf(unmounted, p.path); name != "" {
			f.unmounted = name
		} else if p.own {
			f.notes = append(f.notes, note{path: p.path, text: fmt.Sprintf("media: %s lies in no library's folder: it stays", p.path)})
		}
	}
	for _, x := range extras {
		if x.SourcePath == nil {
			continue
		}
		for _, root := range append(slices.Clone(media), s.cfg.Roots(false).Extras) {
			if err := add(root, *x.SourcePath); err != nil {
				return err
			}
		}
		if from := *x.SourcePath; roots[from] == "" && !underRoot(s.cfg.PackagesRoot, from) {
			if name := library.UnmountedOf(unmounted, *x.SourcePath); name != "" {
				f.unmounted = name
			}
		}
	}
	return nil
}

// packagesOf reads the package folders of the item of f a removal with
// deletePackages deletes. One is deleted only when it is named by the id of
// the item, or of the extra, whose package it is: a row that names another
// folder, one that holds every show's package say, deletes none.
func (s *Service) packagesOf(ctx context.Context, tx pgx.Tx, f *footprint, extras []*model.Extra, v2 bool) error {
	seen := map[string]bool{}
	own, err := library.PathsOf(s.cfg).OfTitle(ctx, tx, f.id)
	if err != nil {
		return err
	}
	add := func(root, name string) error {
		// The package store of before the library lies on the first storage: a
		// title of another has none there, and does not wait for it.
		if root == "" || !underRoot(s.cfg.PackagesRoot, root) || seen[root] || own.StorageID() != "" {
			return nil
		}
		if filepath.Base(root) != name {
			if !v2 || !inRecord(library.PathsOf(s.cfg), root) { // the record's go with the item's folder
				f.notes = append(f.notes, note{path: root, text: fmt.Sprintf("package: the catalog has a package of %s in %s, which is no "+
					"folder of its own: %s stays", name, root, root)})
			}
			return nil
		}
		seen[root] = true
		at, ok, err := f.locate("package", s.cfg.PackagesRoot, root, s.cfg.PackagesRoot)
		if ok {
			f.packages = append(f.packages, at)
		}
		return err
	}
	if v2 {
		paths := library.PathsOf(s.cfg)
		folders, seriesDir, err := s.libraryFolders(ctx, tx, f.id, extras)
		if err != nil {
			return err
		}
		if seriesDir != "" {
			record := paths.Holding(seriesDir).Root
			at, ok, err := f.locate("package", record, seriesDir, paths.Holding(seriesDir).SeriesTop())
			if err != nil {
				return err
			}
			if ok {
				at = behindLink(at, record, f.id)
				f.seriesDir = &at
				if left := asideBehind(at.real); left != "" {
					f.notes = append(f.notes, note{path: left, text: fmt.Sprintf("package: %s, which a removal that was cut off left, stays: "+
						"it was the folder the link %s leads to", left, at.path)})
				}
			}
		}
		for dir, stop := range folders {
			seen[dir] = true
			at, ok, err := f.locate("package", paths.Holding(dir).Root, dir, stop)
			if err != nil {
				return err
			}
			if ok {
				f.packages = append(f.packages, at)
			}
		}
		rows, err := tx.Query(ctx, `SELECT dir FROM com_nalet_katalog_itemversions WHERE item_id = $1
			AND state IN ('complete', 'superseded') AND dir IS NOT NULL`, f.id)
		if err != nil {
			return err
		}
		versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		f.named = append(f.named, versions...)
	}
	// The packaged asset's manifest path is AUTHORITATIVE for where the
	// package lives — an item whose type changed after packaging (e.g. a
	// movie reclassified to episode) keeps its package under the OLD
	// category, which a type-derived path would miss.
	rows, err := tx.Query(ctx, `
		SELECT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND kind = 'packaged' AND path IS NOT NULL`, f.id)
	if err != nil {
		return err
	}
	manifests, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	type folder struct{ dir, name string }
	var folders []folder
	for _, p := range manifests {
		f.named = append(f.named, p)
		folders = append(folders, folder{filepath.Dir(p), f.id}) // …/<itemID>/manifest.json -> the package root
	}
	// Type-derived fallback covers partially-packaged leftovers with no
	// packaged row yet.
	folders = append(folders, folder{packageRoot(s.cfg.PackagesRoot, f.typ, f.id), f.id},
		// the handoff the transcoder left in the package store's inbox
		folder{filepath.Join(s.cfg.PackagesRoot, "_inbox", f.id), f.id})
	// The extras' packages, wherever their rows say they are and where
	// the packager puts them, and their handoffs in the inbox.
	for _, x := range extras {
		if x.PackagePath != nil {
			f.named = append(f.named, *x.PackagePath)
			folders = append(folders, folder{filepath.Clean(*x.PackagePath), x.ID})
		}
		folders = append(folders, folder{extraPackageRoot(s.cfg.PackagesRoot, x.ID), x.ID},
			folder{filepath.Join(s.cfg.PackagesRoot, "_inbox", "extra-"+x.ID), "extra-" + x.ID})
	}
	for _, d := range folders {
		if err := add(d.dir, d.name); err != nil {
			return err
		}
	}
	sort.Slice(f.packages, func(i, j int) bool { return f.packages[i].path < f.packages[j].path })
	return nil
}

// onlyCopyOf notes in f where the item's package lies when it is the only
// copy of the title: the package goes with the folders of f, and no original
// of the item is there. An original is a file that is there: not a trailer's
// row, a link that leads nowhere, or, with the v2 layout, a file that lies
// where the original arrived and is not known to be it.
func onlyCopyOf(ctx context.Context, tx pgx.Tx, f *footprint, v2 bool) error {
	packages := `SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND kind = 'packaged' AND path IS NOT NULL`
	originals := `SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1
		AND COALESCE(kind, 'primary') NOT IN ('packaged', 'trailer') AND path IS NOT NULL`
	if v2 {
		packages += ` UNION SELECT dir FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state IN ('complete', 'superseded')
			AND dir IS NOT NULL`
		originals += ` UNION SELECT arrivalpath FROM com_nalet_katalog_itemsources WHERE item_id = $1
			AND state IN ('present', 'superseded', 'retiring') AND arrivalpath IS NOT NULL`
	}
	read := func(sql string) ([]string, error) {
		rows, err := tx.Query(ctx, sql, f.id)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	paths, err := read(originals)
	if err != nil {
		return err
	}
	another := map[string]bool{} // files that lie where an original arrived, not known to be it
	for _, o := range f.recorded {
		if o.back && o.same || isFile(o.path) {
			return nil
		}
		another[o.arrival] = true
	}
	for _, p := range paths {
		if !another[filepath.Clean(p)] && isFile(p) {
			return nil
		}
	}
	if paths, err = read(packages); err != nil {
		return err
	}
	for _, p := range paths {
		if !slices.ContainsFunc(f.packages, func(dir spot) bool { return underRoot(dir.path, p) }) {
			continue
		}
		if exists(p) {
			f.onlyCopy, f.lost = p, ""
			return nil
		}
		f.lost = p
	}
	return nil
}

// isFile reports whether a file lies at path, the links there followed.
func isFile(path string) bool {
	fi, err := storage.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// fileColumn is a column of the catalog that names a file or a folder of an
// item, and which of its rows count.
type fileColumn struct{ table, column, where string }

// fileColumns are they all.
var fileColumns = []fileColumn{
	{"com_nalet_katalog_playbackassets", "path", ""},
	{"com_nalet_katalog_subtitleassets", "path", ""},
	{"com_nalet_katalog_itemsources", "arrivalpath", " AND t.state <> 'removed'"},
	{"com_nalet_katalog_itemversions", "dir", ""},
	{"com_nalet_katalog_itemextras", "sourcepath", " AND t.removedat IS NULL"},
	{"com_nalet_katalog_itemextras", "packagepath", ""},
}

// fileTablesOf are those of fileColumns the catalog has the table of.
func fileTablesOf(ctx context.Context, q library.Querier) ([]fileColumn, error) {
	var out []fileColumn
	for _, c := range fileColumns {
		var ok bool
		if err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, c.table).Scan(&ok); err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// fileID is a file, whatever path leads to it.
type fileID struct{ dev, ino uint64 }

// fileIDOf is the file at path, its links followed. there is false when there
// is none, and an error says that it cannot be told.
func fileIDOf(path string) (id fileID, there bool, err error) {
	fi, err := storage.Stat(path)
	if notThere(err) {
		return id, false, nil
	}
	if err != nil {
		return id, false, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return id, false, fmt.Errorf("%s: its file system tells no file from another", path)
	}
	return fileID{uint64(st.Dev), uint64(st.Ino)}, true, nil
}

// keptIn is an item of the catalog, as q reads it, that has a file in the
// folder dir, "" when none has: one a folder in it (names) is named after, or
// one whose asset, original, version, subtitle or extra lies there, by the
// folder's path or by another that leads to it under the folder's name.
func (r *removal) keptIn(ctx context.Context, q library.Querier, dir spot, names []string) (string, error) {
	const slash = string(filepath.Separator)
	name := slash + filepath.Base(dir.path)
	var each []string
	for _, c := range r.fileTables {
		each = append(each, `SELECT t.item_id, t.`+c.column+` AS path FROM `+c.table+` t WHERE strpos(t.`+c.column+`, $1) > 0`+c.where)
	}
	rows, err := q.Query(ctx, `SELECT i.id, '' FROM com_nalet_katalog_items i WHERE i.id = ANY($2)
		UNION SELECT i.id, f.path FROM (`+strings.Join(each, " UNION ALL ")+`) f JOIN com_nalet_katalog_items i ON i.id = f.item_id
		ORDER BY 1`, name+slash, append([]string{}, names...))
	if err != nil {
		return "", err
	}
	this, _, unread := fileIDOf(dir.real)
	var id, path, kept string
	_, err = pgx.ForEachRow(rows, []any{&id, &path}, func() error {
		if kept != "" {
			return nil
		}
		if path == "" || strings.HasPrefix(path, dir.path+slash) {
			kept = id
			return nil
		}
		at, there, err := fileIDOf(path[:strings.Index(path, name+slash)+len(name)])
		if err != nil || there && (unread != nil || at == this) {
			kept = id
		}
		return nil
	})
	return kept, err
}

// removeFiles deletes what f says of its item from disk, counted in the
// removal's result; what is kept is noted. It fails on the first file or
// folder that cannot be deleted; one already gone is fine. tx is the item's
// transaction, its rows deleted in it.
func (r *removal) removeFiles(ctx context.Context, tx pgx.Tx, f *footprint) error {
	r.notes = append(r.notes, f.notes...)
	if err := r.askFirst(ctx, tx, f); err != nil {
		return err
	}
	if f.id == r.asked.id { // the last: what was kept for another of the items
		again := r.again
		r.again = nil
		for _, p := range again {
			if err := r.removeFile(ctx, tx, p, f); err != nil {
				return err
			}
		}
	}
	for _, p := range f.media {
		if p.real == "" {
			continue // already gone — fine
		}
		if err := r.removeFile(ctx, tx, p, f); err != nil {
			return err
		}
	}
	for _, dir := range f.packages {
		if err := r.removePackage(ctx, tx, f, dir); err != nil {
			return err
		}
	}
	if f.seriesDir == nil || f.seriesDir.real == "" {
		return nil
	}
	why, err := r.removeSeriesDir(ctx, tx, f)
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	if why != "" {
		r.notes = append(r.notes, note{path: f.seriesDir.path, text: "package: " + why})
	}
	return nil
}

// askFirst refuses the item of f before anything of it goes, its row back in
// place with that, when it cannot be told of a file of it whether another title
// has it, or that could not be asked.
func (r *removal) askFirst(ctx context.Context, tx pgx.Tx, f *footprint) error {
	var going []library.Going
	for _, p := range f.media {
		if p.there() {
			going = append(going, library.Going{Path: p.path, Real: p.real})
		}
	}
	if len(going) == 0 {
		return nil
	}
	for i, hold := range r.look.Ask(ctx, tx, going...) {
		if err := r.cannotTell(going[i].Path, hold); err != nil {
			return err
		}
	}
	return nil
}

// cannotTell is why the item of the file at path does not go, nothing of it
// gone yet: hold says that the catalog could not be asked who has the file, or
// that it cannot be told of an item this removal does not take whether it does.
func (r *removal) cannotTell(path string, hold library.Hold) error {
	switch {
	case store.GaveUp(hold.Unread):
		return hold.Unread
	case hold.Unread != nil:
		return &heldUp{codeItemBusy, fmt.Sprintf("whether another title has %s could not be asked: %v", path, hold.Unread)}
	case hold.Untold != nil && !r.taken[hold.Untold.Item]:
		return &heldUp{codeFolderNotThere, fmt.Sprintf("%s may be another title's file too: %s", path, hold.Why)}
	}
	return nil
}

// removePackage deletes the package folder dir of the item of f, counted in the
// removal's result, or notes why it stays: one kept for an item this removal
// takes after it is asked for once more when that is gone (settle). q is the
// item's transaction, its rows deleted in it.
func (r *removal) removePackage(ctx context.Context, q library.Beginner, f *footprint, dir spot) error {
	if dir.real == "" {
		return nil // never packaged / already gone
	}
	if _, err := storage.Lstat(dir.real); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	o := r.ownedIn(f, dir)
	why, by, err := r.staysFor(ctx, q, dir, nil)
	if err == nil && why == "" {
		if err = r.begin(f); err == nil {
			why, err = putBack(dir.path, f.recorded, r.deleteFiles)
		}
	}
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	if why == "" {
		went, only := f.went, underRoot(dir.path, f.onlyCopy)
		if only {
			// said before it goes, for a service that ends meanwhile
			f.went = true
			log.Printf("remove: %s (%s): its package is the only copy, and is deleted: %s", f.id, r.titles[f.id], f.onlyCopy)
		}
		stays, err := r.clear(ctx, q, dir, o)
		r.notes = append(r.notes, stays...)
		if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		if len(stays) > 0 {
			f.went, r.staying = went, append(r.staying, dir)
			if only {
				log.Printf("remove: %s (%s): its package, the only copy, stays: %s", f.id, r.titles[f.id], stays[0].text)
			}
			return nil
		}
	}
	switch {
	case why != "" && r.taken[by]:
		r.later = append(r.later, laterPackage{f, dir, why})
	case why != "":
		r.notes, r.staying = append(r.notes, note{path: dir.path, text: "package: " + why}), append(r.staying, dir)
	default:
		r.res.PackagesRemoved++
		pruneAbove(dir, r.added)
	}
	return nil
}

// fileTries is how often a removal waits for who writes the catalog's files
// (library.Look) before the item stays: another removal does until its item's
// packages are deleted.
const fileTries = 6

// removeFile deletes the file at p of the item of f, in its transaction q,
// unless something of the catalog reaches it (library.Look): it stays then, and
// is asked for once more when the removal's other items are gone (settle, for
// which f is nil), which notes what still keeps it. A catalog that cannot be
// asked before anything of the item went keeps the item, and so does a file of
// which it cannot be told (cannotTell). A folder in the file's
// place is no one's file: it goes only when it is empty, and is an error else.
func (r *removal) removeFile(ctx context.Context, q library.Beginner, p spot, f *footprint) error {
	remove := func() error {
		if f != nil {
			if err := r.begin(f); err != nil {
				return err
			}
		}
		return storage.Remove(p.real)
	}
	var hold library.Hold
	fi, err := storage.Lstat(p.real)
	if err == nil && fi.IsDir() {
		err = remove()
	} else if err == nil {
		hold, err = r.look.Delete(ctx, q, library.Going{Path: p.path, Real: p.real}, remove)
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("media: %w", err)
	case hold.Why != "" && f != nil:
		if err := r.cannotTell(p.path, hold); err != nil && !f.begun {
			return err
		}
		r.again, r.stay = append(r.again, p), append(r.stay, p)
	case hold.Why != "":
		r.notes = append(r.notes, heldNote(p, hold))
	default:
		r.res.FilesRemoved++
		pruneAbove(p, r.added)
	}
	return nil
}

// heldNote says why the file at p stays: which item has it too, or what cannot
// be told.
func heldNote(p spot, hold library.Hold) note {
	if hold.By != nil {
		return note{path: p.path, text: fmt.Sprintf("media: %s is a file of item %s too: it stays (%s)", p.path, hold.By.Item, hold.Why)}
	}
	return note{path: p.path, text: fmt.Sprintf("media: %s stays: %s", p.path, hold.Why)}
}

// asideOf is where the folder dir waits, beside its place, while it is deleted
// (clear).
func asideOf(dir string) string {
	return filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".removing")
}

// asideName is the name in its place of a folder that waits under name
// (asideOf), and name itself, false, for one that does not.
func asideName(name string) (string, bool) {
	if in, ok := strings.CutPrefix(name, "."); ok {
		if in, ok := strings.CutSuffix(in, ".removing"); ok && in != "" {
			return in, true
		}
	}
	return name, false
}

// clear deletes the folder at of a title that has o in it, by clearJudged: as
// the removal judges it (judged), or else only while nothing in it is another's
// (strangersIn). stays says why it does, nothing when it went.
func (r *removal) clear(ctx context.Context, q library.Querier, at spot, o owned) (stays []note, err error) {
	var others strangers
	judge := r.judged
	if judge == nil {
		judge = func(now spot) (string, error) {
			if others = o.strangersIn(now.real, nil); others.none() {
				return "", nil
			}
			return "it holds what is not known to be the title's", nil
		}
	}
	why, err := clearJudged(at, judge)
	if others.none() {
		if why != "" {
			stays = []note{{path: at.path, text: "package: " + why}}
		}
		return stays, err
	}
	shown := at.path
	if err != nil && exists(asideOf(at.real)) {
		shown = asideOf(at.path) // it could not go back
	}
	stays, unnamed := others.notes(ctx, q, shown, shown, "")
	return stays, errors.Join(err, unnamed)
}

// movedAside is called once a folder is taken out of its place to be judged
// there. A test stands in for it.
var movedAside = func(aside string) {}

// clearJudged deletes the folder at only as judge says, which is given the
// folder where it lies and answers "" to delete it, or why it stays. It is
// asked twice: of the folder in its place, right before it goes, and once more
// when it was taken out of its place, beside it (asideOf), where no worker
// finds it any more; one already there is not moved again. One kept then goes
// back, never over what was made in its place meanwhile, and stays beside it
// else; so does what is left of one that could not be deleted whole. Nothing is
// deleted through a folder above that became a link (linkedAbove).
func clearJudged(at spot, judge func(now spot) (why string, err error)) (why string, err error) {
	if why, err = judge(at); err != nil || why != "" {
		return why, err
	}
	if why = linkedAbove(at); why != "" {
		return why, nil
	}
	aside := at
	if _, already := asideName(filepath.Base(at.real)); !already {
		aside = spot{path: asideOf(at.path), real: asideOf(at.real), stop: at.stop}
		if why = inTheWay(at); why != "" {
			return why, nil
		}
		if err := storage.Rename(at.real, aside.real); err != nil {
			return "", err
		}
		movedAside(aside.path)
	}
	if why, err = judge(aside); err == nil && why == "" {
		why = linkedAbove(aside)
	}
	if err == nil && why == "" {
		if err = storage.RemoveAll(aside.real); err == nil {
			return "", nil
		}
	}
	if aside.real == at.real {
		return why, err
	}
	// os.Rename takes the place of no folder, not even of an empty one
	if back := storage.Rename(aside.real, at.real); back != nil {
		return why, errors.Join(err, fmt.Errorf("%s is in %s now, and could not go back: %w", at.path, aside.real, back))
	}
	return why, err
}

// inTheWay says that the folder at cannot be taken out of its place (asideOf), as
// one a removal left lies there, "" when none does.
func inTheWay(at spot) string {
	if aside := asideOf(at.real); exists(aside) {
		return fmt.Sprintf("%s, which a removal left, is in the way: %s stays", aside, at.path)
	}
	return ""
}

// linkedAbove says that a folder above dir is not the one it was when dir was
// looked up, a link in its place, "" when none is: what is deleted by dir.real
// would be another's.
func linkedAbove(dir spot) string {
	in := filepath.Dir(dir.real)
	if real, err := storage.EvalSymlinks(in); notThere(err) || err == nil && real == in {
		return ""
	}
	return fmt.Sprintf("%s lies behind a link now: it stays", dir.path)
}

// staysWith says why the folder dir stays: one of files, which stay, lies in it,
// however either is spelled. "" when none does.
func staysWith(dir spot, files []spot) string {
	at, err := storage.Stat(dir.real)
	if err != nil {
		return ""
	}
	for _, f := range files {
		for in := filepath.Dir(f.real); f.there(); in = filepath.Dir(in) {
			if fi, err := storage.Stat(in); err == nil && os.SameFile(at, fi) {
				return fmt.Sprintf("the file %s, which stays, lies in it: %s stays", f.path, dir.path)
			}
			if in == filepath.Dir(in) {
				break
			}
		}
	}
	return ""
}

// staysAround says why the folder dir stays: one of folders, which stay, lies in
// it. "" when none does.
func staysAround(dir spot, folders []spot) string {
	for _, in := range folders {
		if underRoot(dir.real, in.real) {
			return fmt.Sprintf("the folder %s, which stays, lies in it: %s stays", in.path, dir.path)
		}
	}
	return ""
}

// staysFor says why the folder dir stays, "" when it may go: it holds a file
// the removal keeps (keepOwn), or one of an item that keeps its row, by, by the
// folder's name (keptIn) or by whatever path (library.Look.In), or a file that
// stays though nothing says whose it is (stay).
func (r *removal) staysFor(ctx context.Context, q library.Querier, dir spot, names []string) (why, by string, err error) {
	own := ""
	for real, path := range r.keeps {
		if underRoot(dir.real, real) && exists(real) && (own == "" || path < own) {
			own = path
		}
	}
	if own != "" {
		return fmt.Sprintf("the file %s, which is kept, lies in it: %s stays", own, dir.path), "", nil
	}
	if by, err = r.keptIn(ctx, q, dir, names); err != nil || by != "" {
		return fmt.Sprintf("%s holds files of item %s: %s stays", dir.path, by, dir.path), by, err
	}
	file, hold := r.look.In(ctx, q, library.Going{Path: dir.path, Real: dir.real})
	switch {
	case hold.Unread != nil:
		return "", "", hold.Unread
	case hold.By != nil:
		return fmt.Sprintf("the file %s in it is a file of item %s too (%s): %s stays", file, hold.By.Item, hold.Why, dir.path), hold.By.Item, nil
	}
	return staysWith(dir, r.stay), "", nil
}

// removeSeriesDir deletes the folder of f, a series, in the record once its
// episodes' folders are gone from it, and says why it stays, "" when it went, or
// when what stays is noted: it holds a file of an item that keeps its row
// (keptIn), the folder of an episode the removal does not take, or anything else
// that is not known to be the series' (strangersIn). It stays whole then, with the
// series' record, which says whose it was. An episode's folder that appears
// meanwhile stays too, and nothing goes through a link but the series' own
// (behindLink), which goes with what it leads to. tx is the series' transaction,
// its rows deleted in it.
func (r *removal) removeSeriesDir(ctx context.Context, tx pgx.Tx, f *footprint) (string, error) {
	at := *f.seriesDir
	if !mayExist(at.real) {
		return "", nil
	}
	o := r.ownedIn(f, at)
	said := map[string]bool{} // the episodes' folders that stay
	for _, dir := range r.staying {
		said[dir.real] = true
	}
	others := o.strangersIn(at.real, said)
	var names []string
	inside, _ := storage.ReadDir(filepath.Join(at.real, "episodes")) // one that cannot be read is a stranger
	for _, e := range inside {
		names = append(names, e.Name())
	}
	why, by, err := r.staysFor(ctx, tx, at, names)
	if err != nil {
		return "", err
	}
	if why == "" {
		why = staysAround(at, r.staying)
	}
	notes, err := others.notes(ctx, tx, at.path, at.path, by)
	if err != nil {
		return "", err
	}
	if r.notes = append(r.notes, notes...); why != "" || len(notes) > 0 {
		return why, nil
	}
	if why, err := putBack(at.path, nil, r.deleteFiles); err != nil || why != "" {
		return why, err
	}
	if err := r.begin(f); err != nil {
		return "", err
	}
	stays, err := r.clear(ctx, tx, at, o)
	if r.notes = append(r.notes, stays...); err != nil || len(stays) > 0 {
		return "", err
	}
	if at.link != "" { // it leads nowhere now
		if err := storage.Remove(at.link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		at.real = at.link
	}
	r.res.PackagesRemoved++
	pruneAbove(at, r.added)
	return "", nil
}

// arrivalRoot is the root a file that arrived lies in with the v2 layout: the
// arrivals', the extras' (ARRIVALS_ROOT, EXTRAS_ROOT), or the media root of
// before the library (NFS_ROOT); "" for one in none, or in the record.
func (s *Service) arrivalRoot(path string) string {
	p := library.PathsOf(s.cfg).Holding(path)
	for _, root := range []string{p.Arrivals, p.Extras, s.cfg.NFSRoot, s.cfg.Roots(false).Extras} {
		if underRoot(root, path) && !inRecord(p, path) {
			return root
		}
	}
	return ""
}

// presentArrivals are the files a removal with the v2 layout deletes: the
// originals the item still has (present sources, superseded ones another
// file took the place of, and primary assets of no source) and its extras'
// files, where they arrived (arrivalRoot). Never a file in the record, nor an
// original being retired: the retire job has it. stops gets the root each
// lies in.
func (s *Service) presentArrivals(ctx context.Context, tx pgx.Tx, id string, extras []*model.Extra, stops map[string]string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT arrivalpath FROM com_nalet_katalog_itemsources
		WHERE item_id = $1 AND state IN ('present', 'superseded') AND arrivalpath IS NOT NULL
		UNION
		SELECT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND isprimary = true AND sourceid IS NULL AND path IS NOT NULL
		ORDER BY 1`, id)
	if err != nil {
		return nil, err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, x := range extras {
		if x.SourcePath != nil {
			paths = append(paths, *x.SourcePath)
		}
	}
	var out []string
	for _, path := range paths {
		if root := s.arrivalRoot(path); root != "" && stops[path] == "" {
			out = append(out, path)
			stops[path] = root
		}
	}
	return out, nil
}

// recordedOriginal is an original a title has in its version's folder, and
// where it arrived, which the library keeps of it.
type recordedOriginal struct {
	path, arrival string
	// back says that it is not in the folder and a file lies where it
	// arrived, and same that the file there is it, by its size and quick hash,
	// or, while it is in the folder too, as another name of the one file: a
	// removal that kept the files put it back there, and stopped before the
	// catalog took it.
	back, same bool
	// left says that a removal that was cut off had changed its name in the
	// folder (takenOut).
	left bool
	// into is where the folder it arrived in leads, when that is into what the
	// library or the packager keeps (leadsInto): put back there it would go with
	// a title.
	into string
}

// takenOut is what an original's name ends in while it is taken out of its
// folder (putBackRecorded).
const takenOut = ".removing"

// recordedOriginals are the originals the item id still has in its versions'
// folders (present sources and superseded ones; a removal refuses an item
// with one being retired), each with where it arrived ("" when the catalog
// does not say): those the catalog has there, and those a run of the packager
// renamed into a version's folder whose handover was not taken
// (library.UnrecordedOriginal), or into the folder it builds one in
// (library.StagedOriginal), which go back where the catalog has them. One a
// removal that was cut off left under the name it has while it is taken out
// (takenOut) is found by that one, and with back gets its own again.
func (s *Service) recordedOriginals(ctx context.Context, tx pgx.Tx, id string, back bool) ([]recordedOriginal, error) {
	p := library.PathsOf(s.cfg)
	var out []recordedOriginal
	sources, err := library.SourcesOf(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	for _, src := range sources {
		if (src.State != library.SourcePresent && src.State != library.SourceSuperseded) || src.ArrivalPath == nil {
			continue
		}
		if inRecord(p, *src.ArrivalPath) {
			if library.IsOriginalName(filepath.Base(*src.ArrivalPath)) {
				o := recordedOriginal{path: filepath.Clean(*src.ArrivalPath), arrival: p.ArrivalOf(src)}
				if by := o.path + takenOut; !exists(o.path) && isFile(by) {
					o.left = true
					if !back {
						o.path = by
					} else if err := storage.Rename(by, o.path); err != nil {
						log.Printf("remove: %s: the original %s, which a removal that was cut off left, keeps that name: %v", id, by, err)
						o.path = by
					}
				}
				if exists(o.path) {
					o.same = oneFile(o.path, o.arrival)
				} else if o.arrival != "" && exists(o.arrival) {
					// The quick hash reads the size and the file's two ends:
					// another file that differs only between them passes for it.
					size, qh1, err := library.QH1(o.arrival)
					o.back, o.same = true, err == nil && src.QH1 != nil && size == src.SizeBytes && qh1 == *src.QH1
				}
				out = append(out, o)
			}
			continue
		}
		if _, err := storage.Lstat(*src.ArrivalPath); err == nil {
			continue // where the catalog has it
		}
		staged, err := p.StagedOriginal(ctx, tx, src, *src.ArrivalPath)
		if err != nil {
			return nil, err
		}
		if staged != "" {
			out = append(out, recordedOriginal{path: staged, arrival: filepath.Clean(*src.ArrivalPath)})
			continue
		}
		pl, err := library.PlaceOf(ctx, tx, id)
		if unplaced(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found, err := library.UnrecordedOriginal(ctx, tx, p.ItemDir(pl), src)
		if err != nil {
			return nil, err
		}
		if found != "" {
			out = append(out, recordedOriginal{path: found, arrival: filepath.Clean(*src.ArrivalPath)})
		}
	}
	return out, nil
}

// unplaced reports whether err is PlaceOf's word that an item has no folder
// in the library.
func unplaced(err error) bool {
	var u *library.Unplaced
	return errors.As(err, &u) || errors.Is(err, library.ErrNoItem)
}

// putBack puts each original of recorded that lies under root, a folder a
// removal deletes, back where it arrived, unless the removal deletes the
// files: the title is removed, its file is kept, as a removal without
// deleteFiles keeps a title's files. It says why root stays, "" when it may
// go: an original whose place is unknown or taken keeps its folder, and so
// does any other that may be one (strays). It fails when an original cannot be
// moved.
func putBack(root string, recorded []recordedOriginal, deleteFiles bool) (string, error) {
	if deleteFiles {
		return "", nil
	}
	if why, err := putBackRecorded(root, recorded); err != nil || why != "" {
		return why, err
	}
	return strays(root, root), nil
}

// strays says why the folder dir, whose place is root, stays, "" when it may
// go: a file in a version's folder in it, one of the record or one the
// packager builds in its staging folder, also put aside (library.StagedVersions),
// may be an original (library.MayBeOriginals), or such a folder cannot be read.
func strays(dir, root string) string {
	originals, unread, err := originalsIn(dir)
	if len(originals) > 0 {
		in := filepath.Dir(originals[0])
		var names []string
		for _, path := range originals {
			if filepath.Dir(path) == in {
				names = append(names, filepath.Base(path))
			}
		}
		return fmt.Sprintf("%s holds %s, which may be an original the catalog does not know: %s stays", root+strings.TrimPrefix(in, dir),
			strings.Join(names, ", "), root)
	}
	if err != nil {
		return fmt.Sprintf("%s could not be read, and may hold an original: %s stays (%v)", root+strings.TrimPrefix(unread, dir), root, err)
	}
	return ""
}

// originalsIn are the files that may be originals in the folder dir, an item's
// or a version's the packager builds (strays), up to the first folder that
// cannot be read, unread, for err.
func originalsIn(dir string) (originals []string, unread string, err error) {
	err = storage.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		cannot := func(err error) error {
			if notThere(err) {
				return nil
			}
			unread = path
			return err
		}
		if err != nil {
			return cannot(err)
		}
		if !d.IsDir() {
			return nil
		}
		switch d.Name() {
		case "hls", "subs", "trickplay", "trailers", "metadata":
			return fs.SkipDir
		}
		above, name := filepath.Split(path)
		staged := slices.ContainsFunc(library.StagedVersions, func(in string) bool { return path == filepath.Join(dir, in) })
		if (filepath.Base(above) != "versions" || !library.ValidID(name)) && !staged {
			return nil
		}
		names, err := library.MayBeOriginals(path)
		if err != nil {
			return cannot(err)
		}
		for _, name := range names {
			originals = append(originals, filepath.Join(path, name))
		}
		return fs.SkipDir
	})
	return originals, unread, err
}

// hardLink gives a file a second name, and fails on a name that is there. A
// test stands in for it.
var hardLink = storage.Link

// noLinks reports whether err, of hardLink, says that the file system gives
// this file no second name there.
func noLinks(err error) bool {
	for _, no := range []error{syscall.EPERM, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOSYS, syscall.EXDEV, syscall.EMLINK} {
		if errors.Is(err, no) {
			return true
		}
	}
	return false
}

// oneFile reports whether a and b are two names of one file: the file system
// says that they are the same, of one size, and that the file has two names at
// least. One that has a single name is reached by two paths.
func oneFile(a, b string) bool {
	at, err := storage.Lstat(a)
	if err != nil {
		return false
	}
	to, err := storage.Lstat(b)
	if err != nil || !os.SameFile(at, to) || at.Size() != to.Size() {
		return false
	}
	st, ok := to.Sys().(*syscall.Stat_t)
	return ok && st.Nlink >= 2
}

// putBackRecorded puts each original of recorded under root back where it
// arrived (see putBack): it gets its name there first, which fails on a file
// that lies there, also one that landed at that moment, then loses the one in
// root. A rename would take that file's place, and is never made: where no link
// can be, the original stays in root, and so does one whose place leads into
// what may go with a title (into). One a removal that was cut off left under
// both names loses the one in root. No name is taken away before the other is
// seen to be there (oneFile).
func putBackRecorded(root string, recorded []recordedOriginal) (string, error) {
	for _, o := range recorded {
		if !underRoot(root, o.path) {
			continue
		}
		if _, err := storage.Lstat(o.path); library.StorageAway(err) != nil {
			return "", err
		} else if err != nil {
			continue // deleted with the files, or gone
		}
		if o.arrival == "" {
			return fmt.Sprintf("the original %s is kept, the catalog naming no place it arrived at: %s stays", o.path, root), nil
		}
		if o.into != "" {
			return fmt.Sprintf("the original %s is kept, the place it arrived at (%s) leading into %s: %s stays", o.path, o.arrival, o.into, root), nil
		}
		if oneFile(o.path, o.arrival) {
			// Two names of it, or one of them by two paths, a linked folder in
			// one: that tells once the name is changed.
			by := o.path + takenOut
			if exists(by) {
				return fmt.Sprintf("the original %s is kept, %s being in the way: %s stays", o.path, by, root), nil
			}
			if err := storage.Rename(o.path, by); err != nil {
				return "", fmt.Errorf("the original %s could not be taken out of its folder: %w", o.path, err)
			}
			if !oneFile(by, o.arrival) {
				if err := storage.Rename(by, o.path); err != nil {
					return "", fmt.Errorf("the original %s is kept, and is named %s now: %w", o.path, by, err)
				}
				return fmt.Sprintf("the original %s is kept, the place it arrived at (%s) leading to it: %s stays", o.path, o.arrival, root), nil
			}
			o.path = by
		} else {
			err := fs.ErrExist
			if !exists(o.arrival) {
				if err = library.MkdirAll(filepath.Dir(o.arrival)); err == nil {
					err = hardLink(o.path, o.arrival)
				}
			}
			switch {
			case errors.Is(err, fs.ErrExist):
				return fmt.Sprintf("the original %s is kept, a file lying where it arrived (%s): %s stays", o.path, o.arrival, root), nil
			case noLinks(err):
				return fmt.Sprintf("the original %s is kept, as it cannot be linked to where it arrived (%v): %s stays", o.path, err, root), nil
			case err != nil:
				return "", fmt.Errorf("the original %s could not be put back where it arrived: %w", o.path, err)
			case !oneFile(o.path, o.arrival):
				return fmt.Sprintf("the original %s is kept, not being seen where it was linked to (%s): %s stays", o.path, o.arrival, root), nil
			}
		}
		if err := storage.Remove(o.path); err != nil {
			return "", fmt.Errorf("the original %s is back where it arrived, %s, and could not be taken out of its folder: %w", o.path, o.arrival, err)
		}
		log.Printf("removed: the original %s is kept, put back where it arrived, %s", o.path, o.arrival)
	}
	return "", nil
}

// inRecord reports whether path lies in the library's record.
func inRecord(p library.Paths, path string) bool {
	return slices.ContainsFunc(p.Holding(path).RecordTops(), func(top string) bool { return underRoot(top, path) })
}

// libraryFolders are what a removal with the v2 layout deletes of the item
// id's packages, each with where pruning the folders it leaves empty stops:
// its folder in the record (a series' is answered on its own: it holds its
// episodes'), and its and its extras' entries in the work folder (the
// transcoder's handoffs in .work/inbox, the packager's builds in
// .work/staging). The legacy package store's folders are the caller's.
func (s *Service) libraryFolders(ctx context.Context, tx pgx.Tx, id string, extras []*model.Extra) (map[string]string, string, error) {
	p := library.PathsOf(s.cfg)
	out := map[string]string{}
	var seriesDir string
	pl, err := library.PlaceOf(ctx, tx, id)
	switch {
	case unplaced(err):
	case err != nil:
		return nil, "", err
	default:
		p = p.Of(pl)
		dir, stop := p.ItemDir(pl), p.MoviesTop()
		if pl.Type != "movie" {
			stop = p.SeriesTop()
		}
		if underRoot(stop, dir) {
			if pl.Type == "series" {
				seriesDir = dir
			} else {
				out[dir] = stop
			}
		}
	}
	// its handoff in the work folder, also of a title with no folder in the
	// record
	out[p.InboxDir(id)] = filepath.Dir(p.InboxDir(id))
	rows, err := tx.Query(ctx, `SELECT id FROM com_nalet_katalog_itemversions WHERE item_id = $1`, id)
	if err != nil {
		return nil, "", err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, "", err
	}
	own := map[string]bool{id: true} // the names its folders have
	for _, vid := range versions {
		own[vid], out[p.StagingDir(vid)] = true, filepath.Dir(p.StagingDir(vid))
	}
	for _, x := range extras {
		own["extra-"+x.ID] = true
		for _, dir := range []string{p.ExtraInboxDir(x.ID), p.ExtraStagingDir(x.ID)} {
			out[dir] = filepath.Dir(dir)
		}
	}
	for dir := range out {
		if !underRoot(p.Root, dir) || !own[filepath.Base(dir)] {
			delete(out, dir)
		}
	}
	return out, seriesDir, nil
}

// underRoot reports whether path (cleaned) lies strictly inside root — the
// guard that keeps a corrupted DB path from deleting anything outside the
// library mounts.
func underRoot(root, path string) bool {
	root = filepath.Clean(strings.TrimSpace(root))
	path = filepath.Clean(strings.TrimSpace(path))
	if root == "" || root == "/" || path == "" {
		return false
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

// addedFolders are the folders the libraries have besides the default folder,
// on the volumes that are mounted, read by q: who holds a connection asks on
// it, as others may hold the pool's rest, waiting for a lock of the asker's.
func (s *Service) addedFolders(ctx context.Context, q store.Querier) ([]string, error) {
	added, err := s.librariesFolders(ctx, q)
	return library.FolderDirs(added), err
}

// librariesFolders is addedFolders with those on a volume that is not mounted
// too.
func (s *Service) librariesFolders(ctx context.Context, q store.Querier) ([]library.Folder, error) {
	added, err := library.AddedFolders(ctx, q, s.cfg)
	if err != nil {
		return nil, fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	return added, nil
}

// pruneAbove removes the folders the deletion of at left empty, up to its
// stop and never one of keep (pruneEmptyDirs). A path that does not read as
// it leads, by a linked folder and "..", prunes none.
func pruneAbove(at spot, keep []string) {
	dir := filepath.Dir(at.path)
	if real, err := storage.EvalSymlinks(dir); err == nil && real == filepath.Dir(at.real) {
		pruneEmptyDirs(dir, at.stop, keep...)
	}
}

// pruneEmptyDirs removes now-empty parent directories up to (excluding) stop —
// e.g. a series folder after its last episode file is gone. os.Remove fails on
// non-empty dirs, which ends the walk naturally. The walk ends too at a linked
// folder, which is a link to be kept, and at one of keep or above one.
func pruneEmptyDirs(dir, stop string, keep ...string) {
	stop = filepath.Clean(stop)
	holds := func(dir, kept string) bool { return dir == kept || underRoot(dir, kept) }
	for {
		dir = filepath.Clean(dir)
		if dir == stop || !underRoot(stop, dir) {
			return
		}
		if fi, err := storage.Lstat(dir); err != nil || !fi.IsDir() {
			return
		}
		real := resolvedRoot(dir)
		for _, kept := range keep {
			if holds(dir, filepath.Clean(kept)) || holds(real, resolvedRoot(kept)) {
				return
			}
		}
		if err := storage.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// packageRoot mirrors the packager's sharded layout (category by type, 2-char
// shard) — the same scheme rest.packageRootFor uses.
func packageRoot(packagesRoot, typ, itemID string) string {
	var category string
	switch strings.ToLower(typ) {
	case "movie":
		category = "movies"
	case "episode":
		category = "shows"
	case "track":
		category = "music"
	default:
		category = "items"
	}
	shard := "00"
	if len(itemID) >= 2 {
		shard = itemID[:2]
	}
	return filepath.Join(packagesRoot, category, shard, itemID)
}

// extraPackageRoot is where the packager puts the package of the extra id:
// packages/extras/<the id's first two characters>/<id>, whatever its title's
// type.
func extraPackageRoot(packagesRoot, id string) string {
	shard := "00"
	if len(id) >= 2 {
		shard = id[:2]
	}
	return filepath.Join(packagesRoot, "extras", shard, id)
}

// isNoRows is defined in service.go for pgx.ErrNoRows; keep a local alias so
// this file stands alone if that helper ever moves.
var _ = pgx.ErrNoRows
