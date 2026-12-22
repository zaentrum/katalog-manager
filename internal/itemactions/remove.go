package itemactions

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
// it: their files under the media root or EXTRAS_ROOT (never a library
// record's, which is written once), their packages in packages/extras/ and
// the transcoder's handoffs left in the inbox. With the library's v2 layout
// the files are the originals the item still has, where they arrived
// (presentArrivals) or in its versions' folders (recordedOriginals), and the
// packages are its folder in the record and its entries in the work folder
// (libraryFolders), and the package store's folders of before. An original in
// its version's folder is a file of its title, never a package's: without
// deleteFiles it is put back where it arrived before its folder goes, and a
// folder whose original cannot be put back stays (so does one whose
// original's source keeps no place it arrived at, as a source keeps none once
// its record is written), said in Errors. A series' folder goes last, once
// its episodes are gone (removeSeriesDir).
//
// A file the catalog has for another title too, and a folder that holds a
// file of another, stay while that title stands, said in Errors.

// footprint is what a removal deletes from disk of one item.
type footprint struct {
	removedItem
	// media are its files, and stops where the folders each leaves empty
	// stop being pruned: the root it lies in.
	media []string
	stops map[string]string
	// recorded are its originals in its versions' folders.
	recorded []recordedOriginal
	// packages are its package folders, and pkgStops where pruning stops:
	// the package store, or the library's.
	packages []string
	pkgStops map[string]string
	// seriesDir is a series' folder in the record, which holds its episodes'.
	seriesDir string
	// onlyCopy is where its package lies when no original of it is there,
	// "" otherwise.
	onlyCopy string
	// notes are what is not deleted though a row names it, each said while
	// it is there.
	notes []note
}

// footprint reads, in tx, what the removal deletes from disk of it.
func (r *removal) footprint(ctx context.Context, tx pgx.Tx, it removedItem) (*footprint, error) {
	f := &footprint{removedItem: it, stops: map[string]string{}, pkgStops: map[string]string{}}
	extras, err := store.ExtrasOfItemsIn(ctx, tx, []string{it.id})
	if err != nil {
		return nil, err
	}
	if r.v2 {
		if f.recorded, err = r.s.recordedOriginals(ctx, tx, it.id); err != nil {
			return nil, err
		}
	}
	if r.deleteFiles {
		if err := r.s.mediaOf(ctx, tx, f, extras, r.v2); err != nil {
			return nil, err
		}
	}
	if r.deletePackages {
		if err := r.s.packagesOf(ctx, tx, f, extras, r.v2); err != nil {
			return nil, err
		}
		if err := onlyCopyOf(ctx, tx, f, r.v2); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// mediaOf reads the files of the item of f a removal with deleteFiles
// deletes.
func (s *Service) mediaOf(ctx context.Context, tx pgx.Tx, f *footprint, extras []*model.Extra, v2 bool) error {
	var err error
	if v2 {
		if f.media, err = s.presentArrivals(ctx, tx, f.id, extras, f.stops); err != nil {
			return err
		}
		for _, o := range f.recorded {
			f.media = append(f.media, o.path)
			f.stops[o.path] = filepath.Dir(o.path) // nothing is pruned in the record
			switch root := s.arrivalRoot(o.arrival); {
			case !o.back || root == "" || f.stops[o.arrival] != "":
			case o.same:
				f.media = append(f.media, o.arrival)
				f.stops[o.arrival] = root
			default:
				f.notes = append(f.notes, note{o.arrival, fmt.Sprintf("media: the original %s is gone, and %s, where it arrived, is not "+
					"known to be it: it stays", o.path, o.arrival)})
			}
		}
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND path IS NOT NULL`, f.id)
	if err != nil {
		return err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, p := range paths {
		// Only paths inside the media root — packaged manifests live under
		// the packages root and are covered by the package-dir removal.
		if underRoot(s.cfg.NFSRoot, p) {
			f.media = append(f.media, p)
			f.stops[p] = s.cfg.NFSRoot
		}
	}
	for _, x := range extras {
		if x.SourcePath == nil {
			continue
		}
		for _, root := range []string{s.cfg.NFSRoot, s.cfg.Roots(false).Extras} {
			if p := *x.SourcePath; underRoot(root, p) && f.stops[p] == "" {
				f.media = append(f.media, p)
				f.stops[p] = root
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
	add := func(root, name string) {
		if root == "" || !underRoot(s.cfg.PackagesRoot, root) || f.pkgStops[root] != "" {
			return
		}
		if filepath.Base(root) != name {
			if !v2 || !inRecord(library.PathsOf(s.cfg), root) { // the record's go with the item's folder
				f.notes = append(f.notes, note{root, fmt.Sprintf("package: the catalog has a package of %s in %s, which is no folder "+
					"of its own: %s stays", name, root, root)})
			}
			return
		}
		f.packages = append(f.packages, root)
		f.pkgStops[root] = s.cfg.PackagesRoot
	}
	if v2 {
		folders, seriesDir, err := s.libraryFolders(ctx, tx, f.id, extras)
		if err != nil {
			return err
		}
		f.seriesDir = seriesDir
		for dir, stop := range folders {
			f.packages = append(f.packages, dir)
			f.pkgStops[dir] = stop
		}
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
	for _, p := range manifests {
		add(filepath.Dir(p), f.id) // …/<itemID>/manifest.json -> the package root
	}
	// Type-derived fallback covers partially-packaged leftovers with no
	// packaged row yet.
	add(packageRoot(s.cfg.PackagesRoot, f.typ, f.id), f.id)
	// The extras' packages, wherever their rows say they are and where
	// the packager puts them, and their handoffs in the inbox.
	for _, x := range extras {
		if x.PackagePath != nil {
			add(filepath.Clean(*x.PackagePath), x.ID)
		}
		add(extraPackageRoot(s.cfg.PackagesRoot, x.ID), x.ID)
		add(filepath.Join(s.cfg.PackagesRoot, "_inbox", "extra-"+x.ID), "extra-"+x.ID)
	}
	sort.Strings(f.packages)
	return nil
}

// onlyCopyOf notes in f where the item's package lies when it is the only
// copy of the title: the package goes with the folders of f, and no original
// of the item is there.
func onlyCopyOf(ctx context.Context, tx pgx.Tx, f *footprint, v2 bool) error {
	packages := `SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND kind = 'packaged' AND path IS NOT NULL`
	originals := `SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND COALESCE(kind, 'primary') <> 'packaged'
		AND path IS NOT NULL`
	if v2 {
		packages += ` UNION SELECT dir FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND state IN ('complete', 'superseded')
			AND dir IS NOT NULL`
		originals += ` UNION SELECT arrivalpath FROM com_nalet_katalog_itemsources WHERE item_id = $1
			AND state IN ('present', 'superseded', 'retiring') AND arrivalpath IS NOT NULL`
	}
	there := func(sql string, counts func(path string) bool) (string, error) {
		rows, err := tx.Query(ctx, sql, f.id)
		if err != nil {
			return "", err
		}
		paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		for _, p := range paths {
			if counts(p) && exists(p) {
				return p, nil
			}
		}
		return "", nil
	}
	for _, o := range f.recorded {
		if o.back || exists(o.path) {
			return nil
		}
	}
	if original, err := there(originals, func(string) bool { return true }); err != nil || original != "" {
		return err
	}
	var err error
	f.onlyCopy, err = there(packages, func(path string) bool {
		for _, root := range f.packages {
			if underRoot(root, path) {
				return true
			}
		}
		return false
	})
	return err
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

// others are those of paths the catalog has, as q reads it, for an item that
// is not one of except, each with that item.
func (r *removal) others(ctx context.Context, q library.Querier, paths, except []string) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var each []string
	for _, c := range r.fileTables {
		each = append(each, `SELECT t.`+c.column+` AS path, t.item_id FROM `+c.table+` t WHERE t.`+c.column+` = ANY($1)`+c.where)
	}
	rows, err := q.Query(ctx, `SELECT f.path, min(i.id) FROM (`+strings.Join(each, " UNION ALL ")+`) f
		JOIN com_nalet_katalog_items i ON i.id = f.item_id WHERE NOT (i.id = ANY($2)) GROUP BY f.path`, paths, append([]string{}, except...))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var path, id string
	_, err = pgx.ForEachRow(rows, []any{&path, &id}, func() error { out[path] = id; return nil })
	return out, err
}

// keptIn is an item of the catalog, as q reads it, that has a file in the
// folder dir, "" when none has: one a folder in it (names) is named after, or
// one whose asset, original, version, subtitle or extra lies there.
func (r *removal) keptIn(ctx context.Context, q library.Querier, dir string, names []string) (string, error) {
	var each []string
	for _, c := range r.fileTables {
		each = append(each, `SELECT t.item_id FROM `+c.table+` t WHERE starts_with(t.`+c.column+`, $1)`+c.where)
	}
	var id string
	err := q.QueryRow(ctx, `SELECT i.id FROM com_nalet_katalog_items i WHERE i.id = ANY($2) OR i.id IN (`+
		strings.Join(each, " UNION ALL ")+`) ORDER BY i.id LIMIT 1`, dir+string(filepath.Separator), append([]string{}, names...)).Scan(&id)
	if isNoRows(err) {
		return "", nil
	}
	return id, err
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
		if other := shared[p]; other != "" {
			r.notes = append(r.notes, note{p, fmt.Sprintf("media: %s is a file of item %s too, which is kept: it stays", p, other)})
			continue
		}
		if err := os.Remove(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // already gone — fine
			}
			return fmt.Errorf("media: %w", err)
		}
		r.res.FilesRemoved++
		pruneEmptyDirs(filepath.Dir(p), f.stops[p])
	}
	for _, root := range f.packages {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue // never packaged / already gone
		} else if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		why, err := r.staysFor(ctx, tx, root, nil)
		if err == nil && why == "" {
			why, err = putBack(root, f.recorded, r.deleteFiles)
		}
		if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		if why != "" {
			r.notes = append(r.notes, note{root, "package: " + why})
			continue
		}
		if err := os.RemoveAll(root); err != nil {
			return fmt.Errorf("package: %w", err)
		}
		r.res.PackagesRemoved++
		pruneEmptyDirs(filepath.Dir(root), f.pkgStops[root])
	}
	if f.seriesDir == "" {
		return nil
	}
	why, err := r.removeSeriesDir(ctx, tx, f.seriesDir)
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	if why != "" {
		r.notes = append(r.notes, note{f.seriesDir, "package: " + why})
	}
	return nil
}

// staysFor says why the folder dir stays, "" when it may go: it holds a file
// of an item that keeps its row (keptIn).
func (r *removal) staysFor(ctx context.Context, tx pgx.Tx, dir string, names []string) (string, error) {
	kept, err := r.keptIn(ctx, tx, dir, names)
	if err != nil || kept == "" {
		return "", err
	}
	return fmt.Sprintf("%s holds files of item %s, which is kept: %s stays", dir, kept, dir), nil
}

// removeSeriesDir deletes a series' folder in the record, dir, once its
// episodes' folders are gone from it, and says why it stays, "" when it went:
// it holds a file of an item that keeps its row (keptIn), or an original
// (putBack). The folder of an episode is deleted only when it was looked at
// here, never one that appears meanwhile. tx is the series' transaction, its
// rows deleted in it.
func (r *removal) removeSeriesDir(ctx context.Context, tx pgx.Tx, dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	episodes := filepath.Join(dir, "episodes")
	inside, err := os.ReadDir(episodes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	names := make([]string, len(inside))
	for i, e := range inside {
		names[i] = e.Name()
	}
	if why, err := r.staysFor(ctx, tx, dir, names); err != nil || why != "" {
		return why, err
	}
	if why, err := putBack(dir, nil, r.deleteFiles); err != nil || why != "" {
		return why, err
	}
	for _, name := range names {
		if err := os.RemoveAll(filepath.Join(episodes, name)); err != nil {
			return "", err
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
	pruneEmptyDirs(filepath.Dir(dir), filepath.Join(library.PathsOf(r.s.cfg).Root, library.SeriesDir))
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
	// arrived, and same that this file is it, by its size and quick hash: a
	// removal that kept the files put it back there, and stopped before the
	// catalog took it.
	back, same bool
}

// recordedOriginals are the originals the item id still has in its versions'
// folders (present sources and superseded ones; a removal refuses an item
// with one being retired), each with where it arrived ("" when the catalog
// does not say): those the catalog has there, and those a run renamed into a
// version's folder whose handover was not taken (library.UnrecordedOriginal),
// which go back where the catalog has them.
func (s *Service) recordedOriginals(ctx context.Context, tx pgx.Tx, id string) ([]recordedOriginal, error) {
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
				if o.arrival != "" && !exists(o.path) && exists(o.arrival) {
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
// does any other file in a version's folder under root that may be an original
// (library.MayBeOriginals). It fails when an original cannot be moved.
func putBack(root string, recorded []recordedOriginal, deleteFiles bool) (string, error) {
	if deleteFiles {
		return "", nil
	}
	if why, err := putBackRecorded(root, recorded); err != nil || why != "" {
		return why, err
	}
	var kept string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || kept != "" {
			return nil
		}
		switch d.Name() {
		case "hls", "subs", "trickplay", "trailers", "metadata":
			return fs.SkipDir
		}
		if filepath.Base(filepath.Dir(path)) != "versions" || !library.ValidID(d.Name()) {
			return nil
		}
		if names, err := library.MayBeOriginals(path); err != nil || len(names) > 0 {
			kept = fmt.Sprintf("%s holds %s, which may be an original the catalog does not know: %s stays", path,
				strings.Join(names, ", "), root)
		}
		return fs.SkipDir
	})
	return kept, nil
}

// putBackRecorded puts each original of recorded under root back where it
// arrived (see putBack).
func putBackRecorded(root string, recorded []recordedOriginal) (string, error) {
	for _, o := range recorded {
		if !underRoot(root, o.path) {
			continue
		}
		if _, err := os.Lstat(o.path); err != nil {
			continue // deleted with the files, or gone
		}
		switch _, err := os.Lstat(o.arrival); {
		case o.arrival == "":
			return fmt.Sprintf("the original %s is kept, the catalog naming no place it arrived at: %s stays", o.path, root), nil
		case err == nil:
			return fmt.Sprintf("the original %s is kept, a file lying where it arrived (%s): %s stays", o.path, o.arrival, root), nil
		}
		if err := library.MkdirAll(filepath.Dir(o.arrival)); err != nil {
			return "", fmt.Errorf("the original %s could not be put back where it arrived: %w", o.path, err)
		}
		if err := os.Rename(o.path, o.arrival); err != nil {
			return "", fmt.Errorf("the original %s could not be put back where it arrived: %w", o.path, err)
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
		out[p.InboxDir(id)] = p.Work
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
		own[vid], out[p.StagingDir(vid)] = true, p.Work
	}
	for _, x := range extras {
		own["extra-"+x.ID] = true
		out[p.ExtraInboxDir(x.ID)] = p.Work
		out[p.ExtraStagingDir(x.ID)] = p.Work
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

// pruneEmptyDirs removes now-empty parent directories up to (excluding) stop —
// e.g. a series folder after its last episode file is gone. os.Remove fails on
// non-empty dirs, which ends the walk naturally.
func pruneEmptyDirs(dir, stop string) {
	stop = filepath.Clean(stop)
	for {
		dir = filepath.Clean(dir)
		if dir == stop || !underRoot(stop, dir) {
			return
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
