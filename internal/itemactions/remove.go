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
// in packages/extras/ and the transcoder's handoffs left in the inbox. With the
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
// A file the catalog has for another title too, and a folder that holds a
// file of another, stay while that title stands, said in Errors, also when
// the other title's row reaches them by another path, through a linked folder
// (sameFiles, keptIn). A title's row that is itself a link of another name to
// the file is not found so.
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
	// a file of it may lie in, "" for none (unmountedOf).
	unmounted string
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
	packages := &footprint{removedItem: it}
	if r.v2 || r.deletePackages {
		if err := r.s.packagesOf(ctx, tx, packages, extras, r.v2); err != nil {
			var disk *fs.PathError
			if r.deletePackages || !errors.As(err, &disk) {
				return nil, err
			}
			log.Printf("remove: %s: whether a removal left a folder of it aside could not be read: %v", it.id, err)
		}
	}
	if r.v2 {
		if err := r.findAsides(f, packages, back); err != nil {
			return nil, err
		}
		if f.recorded, err = r.s.recordedOriginals(ctx, tx, it.id, back); err != nil {
			return nil, err
		}
		kept := r.s.keptFolders()
		for i, o := range f.recorded {
			// asked before anything moves: a link may lead to what goes
			f.recorded[i].into = leadsInto(o.arrival, kept)
			if o.left && !r.deleteFiles && !r.deletePackages {
				f.notes = append(f.notes, note{o.path, fmt.Sprintf("media: the original %s, which a removal that was cut off had begun to "+
					"put back where it arrived, stays", o.path)})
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
		f.notes, f.named = append(f.notes, packages.notes...), append(f.named, packages.named...)
		if err := onlyCopyOf(ctx, tx, f, r.v2); err != nil {
			return nil, err
		}
		if err := f.lookAside(r.deleteFiles); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// keptFolders are the folders in which the library, the packager and the
// package store keep what is theirs: what lies in one may go with a title.
func (s *Service) keptFolders() []os.FileInfo {
	p := library.PathsOf(s.cfg)
	var out []os.FileInfo
	add := func(root string, names ...string) {
		for _, name := range names {
			if fi, err := os.Stat(filepath.Join(root, name)); err == nil && root != "" {
				out = append(out, fi)
			}
		}
	}
	add(p.Root, library.MoviesDir, library.SeriesDir, library.PeopleDir)
	add(p.Work, library.WorkInbox, library.WorkStaging)
	add(s.cfg.PackagesRoot, "movies", "shows", "music", "items", "extras", "_inbox")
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
	real, err := filepath.EvalSymlinks(dir)
	for notThere(err) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		real, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return "" // nor can a file be put there
	}
	for at := real; ; at = filepath.Dir(at) {
		if fi, err := os.Stat(at); err == nil && slices.ContainsFunc(kept, func(k os.FileInfo) bool { return os.SameFile(k, fi) }) {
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
		if real, err := filepath.EvalSymlinks(path); err == nil && isFile(real) {
			r.keeps[real] = path
		}
	}
	return nil
}

// findAsides finds those of the package folders of, the item's, that a removal
// that was cut off left aside, and in a series' folder those of episodes that
// are in the catalog no more. With back each goes back to its place. What stays
// is noted: one whose place another folder has taken, and one of a removal that
// was not asked for the packages.
func (r *removal) findAsides(f, of *footprint, back bool) error {
	places := slices.Clone(of.packages)
	if of.seriesDir != nil && of.seriesDir.real != "" {
		episodes := filepath.Join(of.seriesDir.real, "episodes")
		if fi, err := os.Lstat(episodes); err == nil && fi.IsDir() {
			inside, err := os.ReadDir(episodes)
			if err != nil && r.deletePackages {
				return fmt.Errorf("package: %w", err)
			}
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
			f.notes = append(f.notes, note{asideOf(at.path), fmt.Sprintf("package: %s, which a removal that was cut off left, stays: "+
				"another folder is in its place, %s", asideOf(at.path), at.path)})
			continue
		case back:
			if err := os.Rename(waits, at.real); err != nil {
				if r.deletePackages {
					return fmt.Errorf("package: %s, which a removal that was cut off left, could not go back to its place: %w", waits, err)
				}
				f.notes = append(f.notes, note{asideOf(at.path), fmt.Sprintf("package: %s, which a removal that was cut off left, stays: %v",
					asideOf(at.path), err)})
				continue
			}
			log.Printf("remove: %s: %s, which a removal that was cut off had begun to delete, is back in its place", f.id, at.path)
			r.back[at.real], waits = true, at.real
		}
		f.asides = append(f.asides, leftAside{at, waits})
		if !r.deletePackages {
			f.notes = append(f.notes, note{at.path, fmt.Sprintf("package: %s, which a removal that was cut off had begun to delete, stays",
				at.path)})
		}
	}
	return nil
}

// lookAside adds to f what its folders left aside hold: with files each file
// that may be an original, which is deleted and counted as one, whether or not
// the catalog knows it. A title with one has not lost its original; one with
// none has its only copy in what is left of the package, if the package lay
// there.
func (f *footprint) lookAside(files bool) error {
	held := false
	for _, a := range f.asides {
		originals, at, err := originalsIn(a.waits)
		if err != nil {
			return fmt.Errorf("package: %s could not be read, and may hold an original: %w", at, err)
		}
		for _, real := range originals {
			held = true
			if files && !slices.ContainsFunc(f.media, func(p spot) bool { return p.real == real }) {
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

// locate finds path, which must lie in root as it reads, where it is with the
// links of its folders followed, as whoever opens or deletes it finds it: a
// ".." after a linked folder leads out of the folder it links to. A link at
// path itself is not followed: deleting it deletes the link. out says that it
// leads out of root: nothing is deleted there.
func locate(root, path, stop string) (at spot, out bool, err error) {
	at = spot{path: path, stop: stop}
	slash := strings.LastIndexByte(path, filepath.Separator)
	dir, err := filepath.EvalSymlinks(path[:slash+1])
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
func notThere(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// locate is locate of a path the removal of f deletes, what it is said to be
// in a note: a path that leads out of root is noted, and not to be deleted.
func (f *footprint) locate(what, root, path, stop string) (at spot, ok bool, err error) {
	at, out, err := locate(root, path, stop)
	if err != nil {
		return at, false, fmt.Errorf("%s: %w", what, err)
	}
	if out {
		f.notes = append(f.notes, note{path, fmt.Sprintf("%s: %s leads out of %s, to %s: it stays", what, path, root, at.real)})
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
			if err := f.addMedia(library.PathsOf(s.cfg).Root, o.path, filepath.Dir(o.path)); err != nil {
				return err
			}
			switch root := s.arrivalRoot(o.arrival); {
			case root == "" || roots[o.arrival] != "":
			case o.same:
				if err := f.addMedia(root, o.arrival, root); err != nil {
					return err
				}
			case o.back:
				f.notes = append(f.notes, note{o.arrival, fmt.Sprintf("media: the original %s is gone, and %s, where it arrived, is not "+
					"known to be it: it stays", o.path, o.arrival)})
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
		if name := unmountedOf(unmounted, p.path); name != "" {
			f.unmounted = name
		} else if p.own {
			f.notes = append(f.notes, note{p.path, fmt.Sprintf("media: %s lies in no library's folder: it stays", p.path)})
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
			if name := unmountedOf(unmounted, *x.SourcePath); name != "" {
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
	add := func(root, name string) error {
		if root == "" || !underRoot(s.cfg.PackagesRoot, root) || seen[root] {
			return nil
		}
		if filepath.Base(root) != name {
			if !v2 || !inRecord(library.PathsOf(s.cfg), root) { // the record's go with the item's folder
				f.notes = append(f.notes, note{root, fmt.Sprintf("package: the catalog has a package of %s in %s, which is no folder "+
					"of its own: %s stays", name, root, root)})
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
		record := library.PathsOf(s.cfg).Root
		folders, seriesDir, err := s.libraryFolders(ctx, tx, f.id, extras)
		if err != nil {
			return err
		}
		if seriesDir != "" {
			at, ok, err := f.locate("package", record, seriesDir, filepath.Join(record, library.SeriesDir))
			if err != nil {
				return err
			}
			if ok {
				f.seriesDir = &at
			}
		}
		for dir, stop := range folders {
			seen[dir] = true
			at, ok, err := f.locate("package", record, dir, stop)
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
	folders = append(folders, folder{packageRoot(s.cfg.PackagesRoot, f.typ, f.id), f.id})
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
	fi, err := os.Stat(path)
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

// others are those of files the catalog has, as q reads it, for an item that
// is not one of except, each by where it is (spot.real) with that item: one
// whose row names the file as f does, or by another path (sameFiles).
func (r *removal) others(ctx context.Context, q library.Querier, files []spot, except []string) (map[string]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	except = append([]string{}, except...)
	if err := r.sameFiles(ctx, q, files); err != nil {
		return nil, err
	}
	paths := make([]string, len(files))
	var ids []string
	for i, f := range files {
		paths[i] = f.path
		ids = append(ids, r.same[f.real]...)
	}
	var each []string
	for _, c := range r.fileTables {
		each = append(each, `SELECT t.`+c.column+` AS path, t.item_id FROM `+c.table+` t WHERE t.`+c.column+` = ANY($1)`+c.where)
	}
	rows, err := q.Query(ctx, `SELECT f.path, min(i.id) FROM (`+strings.Join(each, " UNION ALL ")+`) f
		JOIN com_nalet_katalog_items i ON i.id = f.item_id WHERE NOT (i.id = ANY($2)) GROUP BY f.path`, paths, except)
	if err != nil {
		return nil, err
	}
	named := map[string]string{}
	var path, id string
	if _, err = pgx.ForEachRow(rows, []any{&path, &id}, func() error { named[path] = id; return nil }); err != nil {
		return nil, err
	}
	stand := map[string]bool{}
	if len(ids) > 0 {
		rows, err := q.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE id = ANY($1) AND NOT (id = ANY($2))`, ids, except)
		if err != nil {
			return nil, err
		}
		if _, err = pgx.ForEachRow(rows, []any{&id}, func() error { stand[id] = true; return nil }); err != nil {
			return nil, err
		}
	}
	out := map[string]string{}
	for _, f := range files {
		other := named[f.path]
		for _, id := range r.same[f.real] {
			if stand[id] && (other == "" || id < other) {
				other = id
			}
		}
		if other != "" {
			out[f.real] = other
		}
	}
	return out, nil
}

// fileID is a file, whatever path leads to it.
type fileID struct{ dev, ino uint64 }

// fileIDOf is the file at path, its links followed. there is false when there
// is none, and an error says that it cannot be told.
func fileIDOf(path string) (id fileID, there bool, err error) {
	fi, err := os.Stat(path)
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

// sameFiles notes in r.same, for each of files it has not looked at yet, the
// items whose rows lead to the file by a path that ends in its name: also one
// through a linked folder, or another mount of the same disk. A path of which
// it cannot be told counts as one. The catalog's rows are read whole for it,
// so a removal asks once, for all it takes, as it is checked; a file that
// appears later is asked for by itself.
func (r *removal) sameFiles(ctx context.Context, q library.Querier, files []spot) error {
	byFile := map[fileID][]string{}
	byName, unread := map[string][]string{}, map[string][]string{}
	var names []string
	for _, f := range files {
		if _, asked := r.same[f.real]; asked || f.real == "" {
			continue
		}
		id, there, err := fileIDOf(f.real)
		if err == nil && !there {
			continue // nothing to lose
		}
		r.same[f.real] = nil
		name := filepath.Base(f.real)
		names = append(names, name)
		byName[name] = append(byName[name], f.real)
		if err != nil {
			unread[name] = append(unread[name], f.real)
		} else {
			byFile[id] = append(byFile[id], f.real)
		}
	}
	if len(names) == 0 {
		return nil
	}
	var each []string
	for _, c := range r.fileTables {
		each = append(each, `SELECT t.`+c.column+` AS path, t.item_id FROM `+c.table+` t
			WHERE regexp_replace(t.`+c.column+`, '^.*/', '') = ANY($1)`+c.where)
	}
	rows, err := q.Query(ctx, strings.Join(each, " UNION "), names)
	if err != nil {
		return err
	}
	var path, item string
	_, err = pgx.ForEachRow(rows, []any{&path, &item}, func() error {
		var led []string
		switch id, there, err := fileIDOf(path); {
		case err != nil:
			led = byName[filepath.Base(path)]
		case there:
			led = append(append(led, byFile[id]...), unread[filepath.Base(path)]...)
		}
		for _, real := range led {
			r.same[real] = append(r.same[real], item)
		}
		return nil
	})
	return err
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
	shared, err := r.others(ctx, tx, f.media, nil)
	if err != nil {
		return err
	}
	for _, p := range f.media {
		if p.real == "" {
			continue // already gone — fine
		}
		if other := shared[p.real]; other != "" {
			r.notes = append(r.notes, sharedNote(p, other))
			continue
		}
		f.begun = true
		if err := os.Remove(p.real); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("media: %w", err)
		}
		r.res.FilesRemoved++
		pruneAbove(p, r.added)
	}
	for _, dir := range f.packages {
		if dir.real == "" {
			continue // never packaged / already gone
		}
		if _, err := os.Stat(dir.real); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		why, err := r.staysFor(ctx, tx, dir, nil)
		if err == nil && why == "" {
			f.begun = true
			why, err = putBack(dir.path, f.recorded, r.deleteFiles)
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
			if why, err = r.clear(dir); err != nil {
				return fmt.Errorf("package: %w", err)
			}
			if why != "" {
				f.went = went
				if only {
					log.Printf("remove: %s (%s): its package, the only copy, stays: %s", f.id, r.titles[f.id], why)
				}
			}
		}
		if why != "" {
			r.notes = append(r.notes, note{dir.path, "package: " + why})
			continue
		}
		r.res.PackagesRemoved++
		pruneAbove(dir, r.added)
	}
	if f.seriesDir == nil || f.seriesDir.real == "" {
		return nil
	}
	why, err := r.removeSeriesDir(ctx, tx, f)
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	if why != "" {
		r.notes = append(r.notes, note{f.seriesDir.path, "package: " + why})
	}
	return nil
}

// sharedNote says why the file at p stays: it is one of the item other too.
func sharedNote(p spot, other string) note {
	return note{p.path, fmt.Sprintf("media: %s is a file of item %s too, which is kept: it stays", p.path, other)}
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

// clear deletes the folder at. One in which a worker may put an original
// (the v2 layout's, of a removal that keeps the files) is taken out of its
// place first, where no worker finds it any more, and looked at once more: with
// a file in it that may be an original it goes back, and why says so. What is
// left of one that could not be deleted whole goes back too, for the removal
// asked again; one whose place was taken meanwhile stays beside it, said.
func (r *removal) clear(at spot) (why string, err error) {
	if r.deleteFiles || !r.v2 {
		return "", os.RemoveAll(at.real)
	}
	aside := asideOf(at.real)
	if exists(aside) {
		return fmt.Sprintf("%s, which a removal left, is in the way: %s stays", aside, at.path), nil
	}
	if err := os.Rename(at.real, aside); err != nil {
		return "", err
	}
	if why = strays(aside, at.path); why == "" {
		if err = os.RemoveAll(aside); err == nil {
			return "", nil
		}
	}
	if back := os.Rename(aside, at.real); back != nil {
		return "", errors.Join(err, fmt.Errorf("%s is in %s now, and could not go back: %w", at.path, aside, back))
	}
	return why, err
}

// staysFor says why the folder dir stays, "" when it may go: it holds a file
// the removal keeps (keepOwn), or one of an item that keeps its row (keptIn).
func (r *removal) staysFor(ctx context.Context, tx pgx.Tx, dir spot, names []string) (string, error) {
	own := ""
	for real, path := range r.keeps {
		if underRoot(dir.real, real) && exists(real) && (own == "" || path < own) {
			own = path
		}
	}
	if own != "" {
		return fmt.Sprintf("the file %s, which is kept, lies in it: %s stays", own, dir.path), nil
	}
	kept, err := r.keptIn(ctx, tx, dir, names)
	if err != nil || kept == "" {
		return "", err
	}
	return fmt.Sprintf("%s holds files of item %s, which is kept: %s stays", dir.path, kept, dir.path), nil
}

// removeSeriesDir deletes the folder of f, a series, in the record once its
// episodes' folders are gone from it, and says why it stays, "" when it went:
// it holds a file of an item that keeps its row (keptIn), or an original
// (putBack, clear). The folder of an episode is deleted only when it was looked
// at here, never one that appears meanwhile, and none through a link. tx is
// the series' transaction, its rows deleted in it.
func (r *removal) removeSeriesDir(ctx context.Context, tx pgx.Tx, f *footprint) (string, error) {
	at := *f.seriesDir
	dir := at.real
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	episodes := filepath.Join(dir, "episodes")
	if fi, err := os.Lstat(episodes); err == nil && !fi.IsDir() {
		return fmt.Sprintf("%s is no folder of its own: %s stays", episodes, at.path), nil
	}
	inside, err := os.ReadDir(episodes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	names := make([]string, len(inside))
	for i, e := range inside {
		names[i] = e.Name()
	}
	if why, err := r.staysFor(ctx, tx, at, names); err != nil || why != "" {
		return why, err
	}
	if why, err := putBack(at.path, nil, r.deleteFiles); err != nil || why != "" {
		return why, err
	}
	f.begun = true
	for _, name := range names {
		if why, err := r.clear(spot{path: filepath.Join(at.path, "episodes", name), real: filepath.Join(episodes, name)}); err != nil || why != "" {
			return why, err
		}
	}
	for _, e := range entries {
		if e.Name() == "episodes" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return "", err
		}
	}
	for _, d := range []string{episodes, dir} {
		if err := os.Remove(d); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	r.res.PackagesRemoved++
	pruneAbove(at, r.added)
	return "", nil
}

// arrivalRoot is the root a file that arrived lies in with the v2 layout: the
// arrivals', the extras' (ARRIVALS_ROOT, EXTRAS_ROOT), or the media root of
// before the library (NFS_ROOT); "" for one in none, or in the record.
func (s *Service) arrivalRoot(path string) string {
	p := library.PathsOf(s.cfg)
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
					} else if err := os.Rename(by, o.path); err != nil {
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
		if _, err := os.Lstat(*src.ArrivalPath); err == nil {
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
// go: a file in a version's folder in it, one of the record or the one the
// packager builds in its staging folder, may be an original
// (library.MayBeOriginals), or such a folder cannot be read.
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
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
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
		if (filepath.Base(above) != "versions" || !library.ValidID(name)) && path != filepath.Join(dir, library.StagedVersion) {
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
var hardLink = os.Link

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
	at, err := os.Lstat(a)
	if err != nil {
		return false
	}
	to, err := os.Lstat(b)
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
		if _, err := os.Lstat(o.path); err != nil {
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
			if err := os.Rename(o.path, by); err != nil {
				return "", fmt.Errorf("the original %s could not be taken out of its folder: %w", o.path, err)
			}
			if !oneFile(by, o.arrival) {
				if err := os.Rename(by, o.path); err != nil {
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
		if err := os.Remove(o.path); err != nil {
			return "", fmt.Errorf("the original %s is back where it arrived, %s, and could not be taken out of its folder: %w", o.path, o.arrival, err)
		}
		log.Printf("removed: the original %s is kept, put back where it arrived, %s", o.path, o.arrival)
	}
	return "", nil
}

// inRecord reports whether path lies in the library's record.
func inRecord(p library.Paths, path string) bool {
	for _, d := range []string{library.MoviesDir, library.SeriesDir, library.PeopleDir} {
		if underRoot(filepath.Join(p.Root, d), path) {
			return true
		}
	}
	return false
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
		dir, stop := p.ItemDir(pl), filepath.Join(p.Root, library.MoviesDir)
		if pl.Type != "movie" {
			stop = filepath.Join(p.Root, library.SeriesDir)
		}
		if underRoot(stop, dir) {
			if pl.Type == "series" {
				seriesDir = dir
			} else {
				out[dir] = stop
			}
		}
		out[p.InboxDir(id)] = filepath.Dir(p.InboxDir(id))
	}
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

// unmountedOf is the name of the folder of a library, of those on a volume that
// is not mounted here, that a file at path may lie in, "" for none. Where the
// volume was mounted nothing says; the folder's own path on it is in the
// file's.
func unmountedOf(added []library.Folder, path string) string {
	for _, f := range added {
		if inside := strings.TrimSuffix(filepath.Join("/", f.Path), "/") + "/"; f.Dir == "" && strings.Contains(path, inside) {
			return f.Name()
		}
	}
	return ""
}

// pruneAbove removes the folders the deletion of at left empty, up to its
// stop and never one of keep (pruneEmptyDirs). A path that does not read as
// it leads, by a linked folder and "..", prunes none.
func pruneAbove(at spot, keep []string) {
	dir := filepath.Dir(at.path)
	if real, err := filepath.EvalSymlinks(dir); err == nil && real == filepath.Dir(at.real) {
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
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return
		}
		real := resolvedRoot(dir)
		for _, kept := range keep {
			if holds(dir, filepath.Clean(kept)) || holds(real, resolvedRoot(kept)) {
				return
			}
		}
		if err := os.Remove(dir); err != nil {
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
