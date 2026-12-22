package itemactions

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The GraphQL codes of a removal refused, and of one stopped on its way.
const (
	codeItemBusy          = "ITEM_BUSY"
	codeRemovalUnfinished = "REMOVAL_UNFINISHED"
)

// RunningTeller tells, in a transaction, which of a title's steps that write
// its folders or move its original runs now, "" when none does, those steps
// locked until the transaction ends (retry.Service).
type RunningTeller interface {
	RunningIn(ctx context.Context, tx pgx.Tx, itemID string) (string, error)
}

// removedItem is an item a removal takes.
type removedItem struct{ id, typ string }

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
}

// RemoveItem implements graph.Remover: delete an item from the catalog (a
// series with its seasons and every episode, under it or under a season of it;
// a season with its episodes) and optionally clean its files off disk. reason,
// which may be empty, is kept in the deletion log.
//
// It is one transaction, which holds the items' locks (library.LockItem), and
// each item goes with the checks and the files it has when removed by itself:
//
//  1. Everything is checked before anything is deleted. An item whose
//     transcode, package or take-in runs, or whose original is being retired,
//     refuses the whole removal, named (ITEM_BUSY). A held original
//     (holdOriginal) refuses nothing: the hold stops the catalog's own
//     deletions alone.
//  2. What each item has on disk is read, and the rows are deleted, recorded
//     in the deletion log and attributed to the caller, not yet committed: a
//     catalog that cannot do it deletes no file.
//  3. The items' files go, one item after the other, the episodes first, then
//     the seasons, then the series: media files (only with deleteFiles) and
//     packages (only with deletePackages), every path validated to live UNDER
//     its configured root — a corrupted path row must never turn into an rm
//     outside the library. The items' extras go with them: their files under
//     the media root or EXTRAS_ROOT (never a library record's, which is
//     written once), their packages in packages/extras/ and the transcoder's
//     handoffs left in the inbox. With the library's v2 layout the files are
//     the originals the items still have, where they arrived
//     (presentArrivals) or in their versions' folders (recordedOriginals),
//     and the packages are the items' folders in the record and their entries
//     in the work folder (libraryFolders), and the package store's folders of
//     before. An original in its version's folder is a file of its title,
//     never a package's: without deleteFiles it is put back where it arrived
//     before its folder goes, and a folder whose original cannot be put back
//     stays (so does one whose original's source keeps no place it arrived
//     at, as a source keeps none once its record is written), said in Errors.
//     A series' folder goes last, and only while no item that keeps its row
//     has a file in it (removeSeriesDir).
//  4. The rows are committed. A file that cannot be deleted, or an episode
//     added to the series meanwhile, stops the removal (REMOVAL_UNFINISHED):
//     the items whose files went are gone, the others keep their rows, the
//     series among them, so that removing it again finishes it. A service
//     stopped on the way leaves every row, for the same.
//  5. Emit stube.catalog.item.removed so live-refresh surfaces drop the item,
//     naming its identities, read before its rows went.
//
// One file of several episodes is its holder's (migration 045): an episode
// it covers has no file of its own, so removing one touches no file, its
// holder's file and package staying as they are (the holder's file covers
// one episode fewer); removing the holder keeps the episodes its file
// covered besides it, unlinked, with no file now, and the result says which
// (Unlinked).
func (s *Service) RemoveItem(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string) (graph.RemoveResult, error) {
	var res graph.RemoveResult
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return res, fmt.Errorf("the library's settings could not be read, and nothing is removed: %w", err)
	}
	// What the removal's event names of the item's identities is read while
	// its rows are there.
	var identity events.Identity
	if s.events.Enabled() {
		identity = s.st.EventIdentity(ctx, id)
	}
	tx, err := s.st.Pool().Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// 1. The items, the one asked last, and whether each may go.
	items, title, err := lockRemoval(ctx, tx, id)
	if err != nil {
		return res, err
	}
	asked := items[len(items)-1]
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.id
	}
	if err := s.mayRemove(ctx, tx, ids); err != nil {
		return res, err
	}

	// 2. The on-disk footprint, before the rows disappear, then the rows.
	prints, err := s.footprints(ctx, tx, items, set.V2(), deleteFiles, deletePackages)
	if err != nil {
		return res, err
	}
	deletion := store.Deletion{By: auth.Actor(ctx, "katalog-manager"), Reason: reason}
	rows, err := tx.Begin(ctx) // a savepoint
	if err != nil {
		return res, err
	}
	n, unlinked, err := store.DeleteItemsIn(ctx, rows, ids, deletion)
	if err != nil {
		return res, err
	}

	// 3. Files. Once begun, a removal runs to its end, also when the caller
	// stops waiting.
	ctx = context.WithoutCancel(ctx)
	for i, f := range prints {
		err := s.addedMeanwhile(ctx, rows, f, asked, ids)
		if err == nil {
			err = s.removeFiles(ctx, rows, f, deleteFiles, &res)
		}
		if err != nil {
			return res, s.unfinished(ctx, tx, rows, ids[:i], ids, f.id, deletion, err, res.Errors)
		}
	}

	// 4. The rows.
	if err = rows.Commit(ctx); err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return res, fmt.Errorf("the files of item %s are removed as asked, and the catalog could not delete its rows: "+
			"remove it again: %w", id, err)
	}
	res.Deleted = n > 0
	res.ItemsRemoved = int32(n)
	res.Unlinked = unlinked
	if len(unlinked) > 0 {
		log.Printf("removed item %s: the episodes its file covered besides it stay, unlinked, with no file now: %s", id,
			strings.Join(unlinked, ", "))
	}
	if hasEpisodes(asked.typ) {
		// One added while the rows were committed keeps its row and its file.
		if left, err := childrenOf(ctx, s.st.Pool(), ids); err != nil {
			log.Printf("removed item %s: whether an item was added under it meanwhile could not be read: %v", id, err)
		} else if len(left) > 0 {
			res.Errors = append(res.Errors, "catalog: added while the "+strings.ToLower(asked.typ)+" was removed, and kept: item "+
				strings.Join(left, ", item "))
		}
	}

	// 5. Announce the removal (one event for the whole cascade), naming the
	// item's identities as they were.
	if res.Deleted {
		s.announceRemoved(ctx, asked, identity)
		log.Printf("removed item %s (%q, %s): items=%d files=%d packages=%d errors=%d",
			id, title, asked.typ, res.ItemsRemoved, res.FilesRemoved, res.PackagesRemoved, len(res.Errors))
	}
	return res, nil
}

// announceRemoved emits the removal of it, naming identity.
func (s *Service) announceRemoved(ctx context.Context, it removedItem, identity events.Identity) {
	ev := events.NewItemEvent(it.id)
	ev.Type = it.typ
	ev.Status = "removed"
	ev.Source = "katalog-manager"
	ev.Identity = identity
	s.events.EmitItem(ctx, events.TopicRemoved, ev)
}

// hasEpisodes reports whether an item of the type typ is removed with what
// stands under it.
func hasEpisodes(typ string) bool {
	return strings.EqualFold(typ, "series") || strings.EqualFold(typ, "season")
}

// lockRemoval answers, in tx, the items a removal of id takes, each with its
// lock held until tx ends: a series' or a season's episodes first
// (store.RemovedWithSQL), then a series' seasons, then the item itself, whose
// title it answers too. They are read again once the locks are held, until
// every one is.
func lockRemoval(ctx context.Context, tx pgx.Tx, id string) ([]removedItem, string, error) {
	locked := map[string]bool{}
	for {
		asked := removedItem{id: id}
		var title string
		err := tx.QueryRow(ctx, `SELECT type, title FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&asked.typ, &title)
		if isNoRows(err) {
			return nil, "", fmt.Errorf("%w: %s", ErrUnknownItem, id)
		}
		if err != nil {
			return nil, "", err
		}
		var items []removedItem
		if hasEpisodes(asked.typ) {
			rows, err := tx.Query(ctx, `SELECT id, type FROM com_nalet_katalog_items WHERE id IN (`+store.RemovedWithSQL("$1")+`)
				AND id <> $1 ORDER BY lower(type) = 'season', seasonnumber, episodenumber, id`, id)
			if err != nil {
				return nil, "", err
			}
			if items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (it removedItem, err error) {
				return it, row.Scan(&it.id, &it.typ)
			}); err != nil {
				return nil, "", err
			}
		}
		items = append(items, asked)
		var missing []string
		for _, it := range items {
			if !locked[it.id] {
				missing = append(missing, it.id)
			}
		}
		if len(missing) == 0 {
			return items, title, nil
		}
		sort.Strings(missing) // two removals take them in one order
		for _, m := range missing {
			if err := library.LockItem(ctx, tx, m); err != nil {
				return nil, "", err
			}
			locked[m] = true
		}
	}
}

// mayRemove refuses, in tx, a removal of the items ids while the transcode,
// the package or the take-in of one runs, which writes its folders or moves
// its original, or while an original of one is being retired, which the retire
// job has: ITEM_BUSY, naming each. Nothing is deleted then.
func (s *Service) mayRemove(ctx context.Context, tx pgx.Tx, ids []string) error {
	why := map[string]string{}
	for _, id := range ids {
		running, err := s.running(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("whether item %s is being processed could not be read, and nothing is removed: %w", id, err)
		}
		if running != "" {
			why[id] = running
		}
	}
	var sources bool // a catalog older than migration 040 retires nothing
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, store.SourcesTable).Scan(&sources); err != nil {
		return err
	}
	if sources {
		rows, err := tx.Query(ctx, `SELECT DISTINCT item_id FROM `+store.SourcesTable+`
			WHERE item_id = ANY($1) AND state = 'retiring'`, ids)
		if err != nil {
			return err
		}
		retiring, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range retiring {
			why[id] = "its original is being retired"
		}
	}
	if len(why) == 0 {
		return nil
	}
	titles, err := library.TitlesOf(ctx, tx, ids)
	if err != nil {
		return err
	}
	const most = 5
	var said []string
	for _, id := range ids {
		if why[id] == "" {
			continue
		}
		if len(said) == most {
			said = append(said, fmt.Sprintf("and %d more", len(why)-most))
			break
		}
		said = append(said, fmt.Sprintf("%s (%s): %s", titles[id], id, why[id]))
	}
	return graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s", strings.Join(said, "; "))
}

// running says, in tx, which step of the title writes its folders or moves
// its original now. A service whose re-encoder cannot tell a run whose worker
// went silent from one that goes on takes every run for one that goes on.
func (s *Service) running(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	if rt, ok := s.reencoder.(RunningTeller); ok {
		return rt.RunningIn(ctx, tx, id)
	}
	var step string
	err := tx.QueryRow(ctx, `SELECT step FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND step IN ('takein', 'transcode', 'package') AND status = 'in_progress'
		ORDER BY step LIMIT 1`, id).Scan(&step)
	if isNoRows(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return "its " + step + " is running", nil
}

// childrenOf are the items whose parent is one of ids.
func childrenOf(ctx context.Context, q library.Querier, ids []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE parent_id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// addedMeanwhile fails when f is a season, or the series or season asked, and
// an item stands under one of the items ids, whose rows are deleted in rows:
// one added since they were read. Its parent keeps its row.
func (s *Service) addedMeanwhile(ctx context.Context, rows pgx.Tx, f *footprint, asked removedItem, ids []string) error {
	if !hasEpisodes(asked.typ) || !hasEpisodes(f.typ) {
		return nil
	}
	added, err := childrenOf(ctx, rows, ids)
	if err != nil {
		return err
	}
	if len(added) > 0 {
		return fmt.Errorf("added meanwhile: item %s", strings.Join(added, ", item "))
	}
	return nil
}

// unfinished ends a removal stopped at the item at, whose files could not be
// deleted, or before a parent something was added under: of the items ids,
// those of done, whose files went, are deleted from the catalog and announced,
// and the others keep their rows. It answers the error that says so, naming
// at and why, and what was kept of the items before it (kept).
func (s *Service) unfinished(ctx context.Context, tx, rows pgx.Tx, done, ids []string, at string, d store.Deletion, why error,
	kept []string) error {
	stopped := func(n int, title string, more error) error {
		msg := fmt.Sprintf("%d of %d items were removed; stopped at %s (%s): %v; what is left keeps its rows: remove it again",
			n, len(ids), title, at, why)
		if more != nil {
			msg += fmt.Sprintf(" (the rows of the items whose files went could not be deleted: %v)", more)
		}
		if len(kept) > 0 {
			msg += "; " + strings.Join(kept, "; ")
		}
		log.Printf("remove: %s", msg)
		return graph.Refused(http.StatusInternalServerError, codeRemovalUnfinished, "%s", msg)
	}
	if err := rows.Rollback(ctx); err != nil {
		return stopped(0, "item", err)
	}
	titles, err := library.TitlesOf(ctx, tx, []string{at})
	if err != nil {
		return stopped(0, "item", err)
	}
	identities, err := store.IdentitiesOf(ctx, tx, done)
	if err != nil {
		return stopped(0, titles[at], err)
	}
	if _, _, err := store.DeleteItemsIn(ctx, tx, done, d); err != nil {
		return stopped(0, titles[at], err)
	}
	if err := tx.Commit(ctx); err != nil {
		return stopped(0, titles[at], err)
	}
	for _, id := range done {
		identity := identities[id]
		s.announceRemoved(ctx, removedItem{id, identity.Type}, identity.Event())
	}
	return stopped(len(done), titles[at], nil)
}

// footprints read, in tx, what a removal deletes from disk of each of items.
func (s *Service) footprints(ctx context.Context, tx pgx.Tx, items []removedItem, v2, deleteFiles, deletePackages bool) ([]*footprint, error) {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.id
	}
	all, err := store.ExtrasOfItemsIn(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	extras := map[string][]*model.Extra{}
	for _, x := range all {
		extras[x.ItemID] = append(extras[x.ItemID], x)
	}
	out := make([]*footprint, len(items))
	for i, it := range items {
		f := &footprint{removedItem: it, stops: map[string]string{}, pkgStops: map[string]string{}}
		if v2 {
			if f.recorded, err = s.recordedOriginals(ctx, tx, it.id); err != nil {
				return nil, err
			}
		}
		if deleteFiles {
			if err := s.mediaOf(ctx, tx, f, extras[it.id], v2); err != nil {
				return nil, err
			}
		}
		if deletePackages {
			if err := s.packagesOf(ctx, tx, f, extras[it.id], v2); err != nil {
				return nil, err
			}
		}
		out[i] = f
	}
	return out, nil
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
// deletePackages deletes.
func (s *Service) packagesOf(ctx context.Context, tx pgx.Tx, f *footprint, extras []*model.Extra, v2 bool) error {
	add := func(root string) {
		if root != "" && underRoot(s.cfg.PackagesRoot, root) && f.pkgStops[root] == "" {
			f.packages = append(f.packages, root)
			f.pkgStops[root] = s.cfg.PackagesRoot
		}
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
		add(filepath.Dir(p)) // …/<itemID>/manifest.json -> the package root
	}
	// Type-derived fallback covers partially-packaged leftovers with no
	// packaged row yet.
	add(packageRoot(s.cfg.PackagesRoot, f.typ, f.id))
	// The extras' packages, wherever their rows say they are and where
	// the packager puts them, and their handoffs in the inbox.
	for _, x := range extras {
		if x.PackagePath != nil {
			add(filepath.Clean(*x.PackagePath))
		}
		add(extraPackageRoot(s.cfg.PackagesRoot, x.ID))
		add(filepath.Join(s.cfg.PackagesRoot, "_inbox", "extra-"+x.ID))
	}
	sort.Strings(f.packages)
	return nil
}

// removeFiles deletes what f says of its item from disk, counted in res; a
// folder kept for an original in it is said in its Errors. It fails on the
// first file or folder that cannot be deleted; one already gone is fine. rows
// is the removal's transaction, the items' rows deleted in it.
func (s *Service) removeFiles(ctx context.Context, rows pgx.Tx, f *footprint, deleteFiles bool, res *graph.RemoveResult) error {
	for _, p := range f.media {
		if err := os.Remove(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // already gone — fine
			}
			return fmt.Errorf("media: %w", err)
		}
		res.FilesRemoved++
		pruneEmptyDirs(filepath.Dir(p), f.stops[p])
	}
	for _, root := range f.packages {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue // never packaged / already gone
		} else if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		why, err := putBack(root, f.recorded, deleteFiles)
		if err != nil {
			return fmt.Errorf("package: %w", err)
		}
		if why != "" {
			res.Errors = append(res.Errors, "package: "+why)
			continue
		}
		if err := os.RemoveAll(root); err != nil {
			return fmt.Errorf("package: %w", err)
		}
		res.PackagesRemoved++
		pruneEmptyDirs(filepath.Dir(root), f.pkgStops[root])
	}
	if f.seriesDir == "" {
		return nil
	}
	why, err := s.removeSeriesDir(ctx, rows, f.seriesDir, deleteFiles, res)
	if err != nil {
		return fmt.Errorf("package: %w", err)
	}
	if why != "" {
		res.Errors = append(res.Errors, "package: "+why)
	}
	return nil
}

// removeSeriesDir deletes a series' folder in the record, dir, once its
// episodes' folders are gone from it, and says why it stays, "" when it went:
// it holds a file of an item that keeps its row (keptIn), or an original
// (putBack). The folder of an episode is deleted only when it was looked at
// here, never one that appears meanwhile. rows is the removal's transaction,
// the rows of the series and its episodes deleted in it.
func (s *Service) removeSeriesDir(ctx context.Context, rows pgx.Tx, dir string, deleteFiles bool, res *graph.RemoveResult) (string, error) {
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
	if kept, err := keptIn(ctx, rows, dir, names); err != nil {
		return "", err
	} else if kept != "" {
		return fmt.Sprintf("%s holds files of item %s, which is kept: %s stays", dir, kept, dir), nil
	}
	if why, err := putBack(dir, nil, deleteFiles); err != nil || why != "" {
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
	res.PackagesRemoved++
	pruneEmptyDirs(filepath.Dir(dir), filepath.Join(library.PathsOf(s.cfg).Root, library.SeriesDir))
	return "", nil
}

// keptIn is an item of the catalog, as rows reads it, that has a file in the
// series' folder dir, "" when none has: one an episode's folder there (names)
// is named after, or one whose asset, original, version, subtitle or extra
// lies there.
func keptIn(ctx context.Context, rows pgx.Tx, dir string, names []string) (string, error) {
	var id string
	err := rows.QueryRow(ctx, `SELECT i.id FROM com_nalet_katalog_items i WHERE i.id = ANY($2) OR i.id IN (
			SELECT item_id FROM com_nalet_katalog_playbackassets WHERE starts_with(path, $1)
			UNION ALL SELECT item_id FROM com_nalet_katalog_subtitleassets WHERE starts_with(path, $1)
			UNION ALL SELECT item_id FROM com_nalet_katalog_itemsources WHERE starts_with(arrivalpath, $1)
			UNION ALL SELECT item_id FROM com_nalet_katalog_itemversions WHERE starts_with(dir, $1)
			UNION ALL SELECT item_id FROM com_nalet_katalog_itemextras WHERE starts_with(sourcepath, $1) OR starts_with(packagepath, $1))
		ORDER BY i.id LIMIT 1`, dir+string(filepath.Separator), names).Scan(&id)
	if isNoRows(err) {
		return "", nil
	}
	return id, err
}

// presentArrivals are the files a removal with the v2 layout deletes: the
// originals the item still has (present sources, superseded ones another
// file took the place of, and primary assets of no source) and its extras'
// files, where they arrived (ARRIVALS_ROOT,
// EXTRAS_ROOT) or under the media root before the library (NFS_ROOT). Never
// a file in the record, nor an original being retired: the retire job has
// it. stops gets the root each lies in.
func (s *Service) presentArrivals(ctx context.Context, tx pgx.Tx, id string, extras []*model.Extra, stops map[string]string) ([]string, error) {
	p := library.PathsOf(s.cfg)
	roots := []string{p.Arrivals, p.Extras, s.cfg.NFSRoot, s.cfg.Roots(false).Extras}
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
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return nil, err
		}
		paths = append(paths, path)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, x := range extras {
		if x.SourcePath != nil {
			paths = append(paths, *x.SourcePath)
		}
	}
	var out []string
	for _, path := range paths {
		for _, root := range roots {
			if underRoot(root, path) && stops[path] == "" && !inRecord(p, path) {
				out = append(out, path)
				stops[path] = root
				break
			}
		}
	}
	return out, nil
}

// recordedOriginal is an original a title has in its version's folder, and
// where it arrived, which the library keeps of it.
type recordedOriginal struct{ path, arrival string }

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
				out = append(out, recordedOriginal{path: filepath.Clean(*src.ArrivalPath), arrival: p.ArrivalOf(src)})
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
	for _, vid := range versions {
		out[p.StagingDir(vid)] = p.Work
	}
	for _, x := range extras {
		out[p.ExtraInboxDir(x.ID)] = p.Work
		out[p.ExtraStagingDir(x.ID)] = p.Work
	}
	for dir := range out {
		if !underRoot(p.Root, dir) {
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
