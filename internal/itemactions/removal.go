package itemactions

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The GraphQL codes of a removal refused (an item of it is in work; an item
// that is no episode or season stands under it; another number of episodes
// goes than the caller was told; a folder its files lie in is not there), and
// of one stopped on its way.
const (
	codeItemBusy          = "ITEM_BUSY"
	codeItemHasOthers     = "ITEM_HAS_OTHERS"
	codeEpisodesChanged   = "EPISODES_CHANGED"
	codeFolderNotThere    = "FOLDER_NOT_THERE"
	codeRemovalUnfinished = "REMOVAL_UNFINISHED"
)

// checkedAtOnce is how many items a removal checks in one transaction, which
// holds their locks.
const checkedAtOnce = 100

// namedAtMost is how many items a refusal or a stop names.
const namedAtMost = 5

// RunningTeller tells, in a transaction, which of a title's steps that write
// its folders or move its original runs now, "" when none does, with lock those
// steps locked until the transaction ends (retry.Service).
type RunningTeller interface {
	RunningIn(ctx context.Context, tx pgx.Tx, itemID string, lock bool) (string, error)
}

// removedItem is an item a removal takes, as the removal found it.
type removedItem struct{ id, typ, parent string }

// removal is one removal on its way.
type removal struct {
	s                               *Service
	conn                            *pgxpool.Conn
	v2, deleteFiles, deletePackages bool
	alone                           bool // it holds the removal's lock (aloneIn)
	deletion                        store.Deletion
	// ask is what the caller says of the match of the item asked.
	ask store.MatchAsk
	// caller is done when whoever asked for the removal waits no more (left).
	caller context.Context
	// items are what it takes, in the order they go: a series' or a season's
	// episodes, those another's file covers before their holders, then a
	// series' seasons, then the item asked.
	items      []removedItem
	asked      removedItem
	titles     map[string]string
	fileTables []fileColumn
	// taken are the ids of items.
	taken map[string]bool
	// on are the storages of those kept on another than the first, now the item
	// it is at, since began, and apart the storages leftovers are not looked for
	// on (removal_storage.go).
	on    map[string]string
	now   removedItem
	began time.Time
	apart map[string]bool
	// look is what it saw of the catalog's files, and again the files it kept
	// as something of the catalog reaches them, asked for once more at its end.
	look  *library.Look
	again []spot
	// stay are the files it kept, each while it is there, whose folder stays
	// with them, and later the package folders it kept for an item that goes
	// after theirs, asked for once more at its end.
	stay  []spot
	later []laterPackage
	// staying are the package folders that stay, each said already.
	staying []spot
	// parts are the versions, the extras and the originals of its items
	// (owned).
	parts map[string]bool
	// added are the libraries' added folders, which it never prunes, and
	// folders those the catalog's files lie in.
	added      []string
	unmounted  []library.Folder // the libraries' folders on volumes that are not mounted
	folders    []*library.Mount
	identities map[string]store.Identity
	res        graph.RemoveResult
	// notes are what it kept on disk, each said while it is there.
	notes []note
	// back are the folders it put back in their place, which an earlier removal
	// had left aside (findAsides).
	back map[string]bool
	// keeps are the items' own files a removal without the files keeps, by where
	// each is, with the path the catalog has (keepOwn).
	keeps map[string]string
	// judged, where set, says of a folder about to go whether it still may
	// (clearJudged): a removal of leftovers sets it.
	judged func(now spot) (why string, err error)
}

// leftBehind is what the service's removals left that a later one has to know,
// as long as the service runs: what the disk and the catalog do not tell it.
// After a restart the log has each title whose only copy went, written before it
// did (removeFiles).
type leftBehind struct {
	mu sync.Mutex
	// emptied are the folders (mount) they left empty, by path. onlyCopies
	// are the items whose package, the only copy, they deleted while their
	// rows stayed.
	emptied    map[string]os.FileInfo
	onlyCopies map[string]bool
}

// emptiedAt is the folder at path a removal left empty, nil for none.
func (l *leftBehind) emptiedAt(path string) os.FileInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.emptied[path]
}

// folder notes how the removal left the folder m, when it found it.
func (l *leftBehind) folder(m *library.Mount) {
	now, err := storage.Stat(m.Path)
	if m.Was == nil || err != nil || !os.SameFile(m.Was, now) {
		return
	}
	some, err := library.HoldsSome(m.Path)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if some {
		delete(l.emptied, m.Path)
		return
	}
	if l.emptied == nil {
		l.emptied = map[string]os.FileInfo{}
	}
	l.emptied[m.Path] = now
}

// onlyCopy notes that the only copy of the item id went and its row stays, or
// with gone that the row went too.
func (l *leftBehind) onlyCopy(id string, gone bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if gone {
		delete(l.onlyCopies, id)
		return
	}
	if l.onlyCopies == nil {
		l.onlyCopies = map[string]bool{}
	}
	l.onlyCopies[id] = true
}

// hadOnlyCopy reports whether a removal deleted the only copy of the item id.
func (l *leftBehind) hadOnlyCopy(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.onlyCopies[id]
}

// mountsOf are the folders the catalog's files lie in, with added those of the
// libraries.
func (s *Service) mountsOf(v2 bool, added []string) []*library.Mount {
	paths := []string{s.cfg.NFSRoot, s.cfg.PackagesRoot, s.cfg.Roots(false).Extras}
	if v2 {
		for _, p := range library.PathsOf(s.cfg).Storages() {
			paths = append(paths, p.Root, p.Arrivals, p.Extras)
		}
	}
	var out []*library.Mount
	seen := map[string]bool{}
	for _, path := range append(paths, added...) {
		if path != "" && !seen[path] {
			seen[path] = true
			out = append(out, &library.Mount{Path: path, Emptied: s.removed.emptiedAt(path)})
		}
	}
	return out
}

// away is the first folder that is not there of those in which the catalog
// has a file that f deletes, "" when they all are: its disk is not mounted, it
// seems, and a file not found in it is not gone. One of a library on a volume
// that is not mounted here is named as the catalog names it (archive:/films).
func (r *removal) away(f *footprint) string {
	for _, m := range r.folders {
		if slices.ContainsFunc(f.named, func(path string) bool { return underRoot(m.Path, path) }) && !m.There() {
			return m.Path
		}
	}
	return f.unmounted
}

// laterPackage is a package folder dir of the item of f, and why it was kept.
type laterPackage struct {
	f   *footprint
	dir spot
	why string
}

// note says why what lies at path was kept.
type note struct {
	path, text string
	// stranger says that it is not of the titles the removal takes, as far as
	// the catalog knows: a preview names every such.
	stranger bool
}

// RemoveItem implements graph.Remover: delete an item from the catalog (a
// series with its seasons and every episode, under it or under a season of it;
// a season with its episodes) and optionally clean its files off disk. reason,
// which may be empty, is kept in the deletion log.
//
//  1. Everything that can refuse is asked before the first file is deleted
//     (check): an item under the series or the season that is neither an
//     episode nor a season of it refuses the whole removal (ITEM_HAS_OTHERS),
//     and so does an item whose transcode, package or take-in runs, or an
//     extra's of it, or whose original is being retired (ITEM_BUSY), each
//     named. So does a folder that is missing or empty while the catalog has
//     files in it that would be deleted (FOLDER_NOT_THERE): its disk is not
//     mounted, it seems, and they are not gone; not so one that a removal
//     left empty since the service started. A held original (holdOriginal)
//     refuses nothing: the hold stops the catalog's own deletions alone. So
//     does a file of another title of which it cannot be told where it is or
//     leads (FOLDER_NOT_THERE too): it may be the one that would be deleted.
//     The log then names the item, what was asked and how much goes.
//  2. The items go one at a time (take), the episodes first, then the seasons,
//     then the series, each in a transaction of its own that holds the item's
//     lock (library.LockItem) and its row, and asks again what can refuse: its
//     row is deleted and recorded in the deletion log, attributed to the
//     caller, then its files go (removeFiles), then the row is committed. A
//     catalog that cannot delete the row deletes no file. A worker's report
//     of the item meanwhile waits for the row, and is refused once it is gone
//     (processing.ErrNoItem). With deleteFiles an item waits its turn, bounded
//     (takeTurn): the first refuses the removal then (ITEM_BUSY), a later one
//     ends it. A removal whose caller has gone before anything of it was
//     deleted deletes nothing; after that it runs to its end. One the
//     catalog gives up as a deadlock before a file of it went is taken again,
//     three times in all: the first item given up so refuses the removal
//     (store.ErrBusy), nothing changed. Whatever ends a removal on its way,
//     what is left is a smaller series, whole, and
//     removing it again finishes it.
//  3. One removal event is sent for the whole cascade, naming the identities
//     the item had, read before its row went.
//
// Between two items no transaction is open and no item's lock is held: a
// worker asking for an episode that waits its turn is answered, one asking for
// the episode that goes waits until it is gone and is told there is none. What
// is held from the first check to the last row, by the removal's connection
// and in no transaction, is the removal's own lock (aloneIn), which keeps a
// second removal out.
//
// A removal stopped on its way (REMOVAL_UNFINISHED) says what is gone and what
// remains, as the catalog holds it then: by a file that could not be deleted,
// by an item that was put to work, moved or added meanwhile.
//
// One file of several episodes is its holder's (migration 045): an episode
// it covers has no file of its own, so removing one touches no file, its
// holder's file and package staying as they are (the holder's file covers
// one episode fewer); removing the holder keeps the episodes its file
// covered besides it, unlinked, with no file now, and the result says which
// (Unlinked).
func (s *Service) RemoveItem(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string) (graph.RemoveResult, error) {
	return s.remove(ctx, id, deleteFiles, deletePackages, reason, nil, store.MatchAsk{})
}

// RemoveExpecting implements graph.Remover: RemoveItem, refused
// (EPISODES_CHANGED) unless as many episodes go as expected, the number the
// caller was told before: nothing goes that they were not told of.
func (s *Service) RemoveExpecting(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string,
	episodes int32) (graph.RemoveResult, error) {
	return s.remove(ctx, id, deleteFiles, deletePackages, reason, &episodes, store.MatchAsk{})
}

// RemoveAsked implements graph.Remover: RemoveExpecting, or with nil episodes
// RemoveItem, with what the caller says of the item's match (removal_match.go):
// refused with a store.MatchRefused, nothing goes.
func (s *Service) RemoveAsked(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string,
	episodes *int32, ask store.MatchAsk) (graph.RemoveResult, error) {
	return s.remove(ctx, id, deleteFiles, deletePackages, reason, episodes, ask)
}

func (s *Service) remove(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string,
	expected *int32, ask store.MatchAsk) (graph.RemoveResult, error) {
	// What the removal's event names of the item's identities is read while
	// its rows are there.
	var identity events.Identity
	if s.events.Enabled() {
		identity = s.st.EventIdentity(ctx, id)
	}
	if deleteFiles {
		leave, err := s.takePlace(ctx)
		if err != nil {
			return graph.RemoveResult{}, err
		}
		defer leave()
	}
	r, release, err := s.newRemoval(ctx, id, deleteFiles, deletePackages, true)
	if err != nil {
		return graph.RemoveResult{}, err
	}
	defer release()
	r.caller, r.ask = ctx, ask
	if err := r.refusesNow(ctx, id); err != nil {
		return graph.RemoveResult{}, err
	}
	defer func() {
		for _, m := range r.folders {
			s.removed.folder(m)
		}
	}()
	r.deletion = store.Deletion{By: auth.Actor(ctx, "katalog-manager"), Reason: reason, Packages: deletePackages}
	plan, refused, err := r.check(ctx)
	if err != nil {
		return graph.RemoveResult{}, err
	}
	if refused != nil {
		return graph.RemoveResult{}, refused
	}
	if expected != nil && *expected != plan.Episodes {
		return graph.RemoveResult{}, graph.Refused(http.StatusConflict, codeEpisodesChanged,
			"nothing was removed: %s has %d episodes now, not the %d expected", r.titles[id], plan.Episodes, *expected)
	}
	log.Printf("remove: %s (%q, %s) begins, by %s, deleteFiles %v, deletePackages %v: items=%d files=%d packages=%d onlyCopies=%d",
		id, r.titles[id], r.asked.typ, r.deletion.By, deleteFiles, deletePackages, plan.Items, plan.Files, plan.Packages,
		len(plan.OnlyCopies))

	// Once something of it is gone, a removal runs to its end, also when the
	// caller stops waiting. Until then it ends with its caller, nothing removed.
	ctx = context.WithoutCancel(ctx)
	for i, it := range r.items {
		waits := ctx
		if r.res.ItemsRemoved == 0 {
			waits = r.caller
		}
		begun, err := r.take(waits, it)
		if err == nil {
			continue
		}
		var busy *heldUp
		var matched *store.MatchRefused
		if errors.As(err, &matched) { // before the first item went (askedMatch)
			return graph.RemoveResult{}, matched
		}
		if i == 0 && !begun {
			if errors.As(err, &busy) && busy.code == storage.RefusedAway {
				return graph.RemoveResult{}, graph.Refused(http.StatusServiceUnavailable, busy.code, "%s", busy.why)
			}
			if errors.As(err, &busy) {
				return graph.RemoveResult{}, graph.Refused(http.StatusConflict, busy.code, "nothing was removed: %s (%s): %v",
					r.titles[it.id], it.id, err)
			}
			return graph.RemoveResult{}, err
		}
		release()
		return graph.RemoveResult{}, r.stopped(ctx, it, begun, err)
	}
	// Its connection is let go first: as many removals as the pool has
	// connections would each wait for another's else.
	release()
	r.settle(ctx)
	r.res.Deleted = r.res.ItemsRemoved > 0
	if len(r.res.Unlinked) > 0 {
		log.Printf("removed item %s: the episodes its file covered besides it stay, unlinked, with no file now: %s", id,
			strings.Join(r.res.Unlinked, ", "))
	}
	if r.res.Deleted {
		s.announceRemoved(ctx, r.asked, identity)
		log.Printf("removed item %s (%q, %s): items=%d files=%d packages=%d onlyCopies=%d errors=%d", id, r.titles[id], r.asked.typ,
			r.res.ItemsRemoved, r.res.FilesRemoved, r.res.PackagesRemoved, len(r.res.OnlyCopies), len(r.res.Errors))
	}
	return r.res, nil
}

// PreviewRemoval implements graph.Remover: what removing the item would take
// now, files and packages both asked for, and why it would be refused. It
// changes nothing.
func (s *Service) PreviewRemoval(ctx context.Context, id string) (graph.RemovalPreview, error) {
	r, release, err := s.newRemoval(ctx, id, true, true, false)
	if err != nil {
		return graph.RemovalPreview{}, err
	}
	defer release()
	plan, refused, err := r.check(ctx)
	if refused != nil {
		plan.Refused = &refused.Message
	}
	return plan, err
}

// newRemoval reads the library's layout and takes the connection a removal of
// the item id works on, with alone holding the removal's lock, until release.
func (s *Service) newRemoval(ctx context.Context, id string, deleteFiles, deletePackages, alone bool) (*removal, func(), error) {
	r, release, err := s.removalOn(ctx, deleteFiles, deletePackages, alone)
	if err != nil {
		return nil, nil, err
	}
	if err := r.aloneIn(ctx, id); err != nil {
		release()
		return nil, nil, err
	}
	return r, release, nil
}

// removalOn is a removal that knows no item yet: the library's layout read and
// its connection taken, until release.
func (s *Service) removalOn(ctx context.Context, deleteFiles, deletePackages, alone bool) (*removal, func(), error) {
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return nil, nil, fmt.Errorf("the library's settings could not be read, and nothing is removed: %w", err)
	}
	folders, err := s.librariesFolders(ctx, s.st.Pool())
	if err != nil {
		return nil, nil, fmt.Errorf("%w; nothing is removed", err)
	}
	added := library.FolderDirs(folders)
	conn, err := s.st.Pool().Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if _, err := conn.Exec(bg, `SELECT pg_advisory_unlock_all()`); err != nil {
				_ = conn.Conn().Close(bg) // its locks end with it
			}
			conn.Release()
		})
	}
	r := &removal{s: s, conn: conn, v2: set.V2(), deleteFiles: deleteFiles, deletePackages: deletePackages,
		alone: alone, identities: map[string]store.Identity{}, taken: map[string]bool{}, added: added, back: map[string]bool{},
		parts: map[string]bool{},
		keeps: map[string]string{}, folders: s.mountsOf(set.V2(), added),
		unmounted: slices.DeleteFunc(folders, func(f library.Folder) bool { return f.Dir != "" })}
	r.look = s.lookAt(r.folders)
	r.look.Tries = fileTries
	if r.fileTables, err = fileTablesOf(ctx, conn); err != nil {
		release()
		return nil, nil, err
	}
	return r, release, nil
}

// lockRemoval takes the removal's lock on the item id, alone or, with shared,
// with others under it; false when another has it. It ends with the removal's
// connection (release).
func (r *removal) lockRemoval(ctx context.Context, id string, shared bool) (ok bool, err error) {
	take := "pg_try_advisory_lock"
	if shared {
		take += "_shared"
	}
	const key = `hashtext('com_nalet_katalog_removal/' || current_schema() || ':' || $1)` // the catalog's
	err = r.conn.QueryRow(ctx, `SELECT `+take+`(`+key+`)`, id).Scan(&ok)
	return ok, err
}

// aloneIn finds the item id and, unless this is a preview, has the removal of
// it be the only one: its connection holds a lock on the item, and, shared with the
// removals of others under them, one on each of the two items above it. So
// two episodes of a series are removed at once, and neither an episode nor a
// season while its series is. ITEM_BUSY when another removal is in the way:
// none waits for one, which may take long.
func (r *removal) aloneIn(ctx context.Context, id string) error {
	var parent, grandparent *string
	err := r.conn.QueryRow(ctx, `SELECT p.id, g.id FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id WHERE i.id = $1`, id).Scan(&parent, &grandparent)
	if isNoRows(err) {
		return fmt.Errorf("%w: %s", ErrUnknownItem, id)
	}
	if err != nil {
		return err
	}
	r.asked.id = id
	if !r.alone {
		return nil
	}
	ok, err := r.lockRemoval(ctx, id, false)
	for _, above := range []*string{parent, grandparent} {
		if err == nil && ok && above != nil && *above != id {
			ok, err = r.lockRemoval(ctx, *above, true)
		}
	}
	if err == nil && !ok {
		err = graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: item %s, or one above or under it, is being "+
			"removed already", id)
	}
	return err
}

// hasEpisodes reports whether an item of the type typ is removed with what
// stands under it.
func hasEpisodes(typ string) bool {
	return strings.EqualFold(typ, "series") || strings.EqualFold(typ, "season")
}

// list reads the items the removal takes and their titles, and refuses one
// that would leave an item without its parent: under a series only its
// seasons and episodes may stand, under a season its episodes.
func (r *removal) list(ctx context.Context) error {
	id := r.asked.id
	err := r.conn.QueryRow(ctx, `SELECT type, COALESCE(parent_id, '') FROM com_nalet_katalog_items WHERE id = $1`, id).
		Scan(&r.asked.typ, &r.asked.parent)
	if isNoRows(err) {
		return fmt.Errorf("%w: %s", ErrUnknownItem, id)
	}
	if err != nil {
		return err
	}
	read := func(sql string) ([]removedItem, error) {
		rows, err := r.conn.Query(ctx, sql, id)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (it removedItem, err error) {
			return it, row.Scan(&it.id, &it.typ, &it.parent)
		})
	}
	if hasEpisodes(r.asked.typ) {
		// The column of migration 045 is read by name, so that a catalog
		// without it reads none.
		if r.items, err = read(`SELECT id, type, COALESCE(parent_id, '') FROM com_nalet_katalog_items i
			WHERE id IN (` + store.RemovedWithSQL("$1") + `) AND id <> $1
			ORDER BY lower(type) = 'season', to_jsonb(i)->>'coveredby' IS NULL, seasonnumber, episodenumber, id`); err != nil {
			return err
		}
		under, err := read(`SELECT id, type, COALESCE(parent_id, '') FROM com_nalet_katalog_items
			WHERE id IN (` + store.UnderSQL("$1") + `) ORDER BY id`)
		if err != nil {
			return err
		}
		if err := r.onlyEpisodes(ctx, under); err != nil {
			return err
		}
	}
	r.items = append(r.items, r.asked)
	for _, it := range r.items {
		r.taken[it.id] = true
	}
	if err := r.readStorages(ctx); err != nil {
		return err
	}
	r.titles, err = library.TitlesOf(ctx, r.conn, r.ids())
	return err
}

// onlyEpisodes refuses the removal when an item of under, all that stands
// under the item asked, is neither an episode nor a season it takes.
func (r *removal) onlyEpisodes(ctx context.Context, under []removedItem) error {
	taken := map[string]bool{}
	for _, it := range r.items {
		taken[it.id] = true
	}
	var others []removedItem
	var ids []string
	for _, it := range under {
		if taken[it.id] && (it.typ == "episode" || it.typ == "season" && strings.EqualFold(r.asked.typ, "series")) {
			continue
		}
		others, ids = append(others, it), append(ids, it.id)
	}
	if len(others) == 0 {
		return nil
	}
	titles, err := library.TitlesOf(ctx, r.conn, ids)
	if err != nil {
		return err
	}
	said := make([]string, len(others))
	for i, it := range others {
		said[i] = fmt.Sprintf("%s (%s), of the type %q, stands under item %s", titles[it.id], it.id, it.typ, it.parent)
	}
	return graph.Refused(http.StatusConflict, codeItemHasOthers, "nothing was removed: not every item under %s is an episode or a "+
		"season of it: %s", r.asked.id, atMost(said, "; "))
}

func (r *removal) ids() []string {
	ids := make([]string, len(r.items))
	for i, it := range r.items {
		ids[i] = it.id
	}
	return ids
}

// atMost joins the first of said, and says how many more there are.
func atMost(said []string, sep string) string {
	if len(said) <= namedAtMost {
		return strings.Join(said, sep)
	}
	return strings.Join(said[:namedAtMost], sep) + fmt.Sprintf("%sand %d more", sep, len(said)-namedAtMost)
}

// check asks everything that can refuse the removal, and counts what it takes
// as the catalog and the disk are now. It changes nothing. Each item is asked
// with its lock held, so that whoever has the item is waited for and what it
// left is seen; the locks go again with the check's transactions, a few items
// each.
func (r *removal) check(ctx context.Context) (graph.RemovalPreview, *graph.ExtraRefused, error) {
	var plan graph.RemovalPreview
	if err := r.list(ctx); err != nil {
		var refused *graph.ExtraRefused
		if errors.As(err, &refused) {
			return plan, refused, nil
		}
		return plan, nil, err
	}
	plan.Items = int32(len(r.items))
	began := time.Now()
	if away := r.storageAway(ctx, began, r.items...); away != nil {
		return plan, asRefused(away), nil
	}
	found := findings{why: map[string]string{}, away: map[string]string{}}
	for _, it := range r.items {
		switch strings.ToLower(it.typ) {
		case "episode":
			plan.Episodes++
		case "season":
			plan.Seasons++
		}
	}
	for from := 0; from < len(r.items); from += checkedAtOnce {
		some := r.items[from:min(from+checkedAtOnce, len(r.items))]
		plans, media, packages, kept, only := plan, len(found.media), len(found.packages), len(found.kept), len(found.only)
		if err := store.Again(func() error {
			plan, found.media, found.packages, found.kept = plans, found.media[:media], found.packages[:packages], found.kept[:kept]
			found.only = found.only[:only]
			return r.checkSome(ctx, some, &found, &plan)
		}); err != nil {
			if away := r.storageAway(ctx, began, r.items...); away != nil {
				return plan, asRefused(away), nil
			}
			return plan, nil, err
		}
	}
	if away := r.storageAway(ctx, began, r.items...); away != nil { // what was not found may be there
		return plan, asRefused(away), nil
	}
	files := map[string]bool{}
	var untold []library.Going
	var because []library.Untold
	var held []spot
	if len(found.media) > 0 {
		going := make([]library.Going, len(found.media))
		for i, f := range found.media {
			going[i] = library.Going{Path: f.path, Real: f.real, Own: func(h library.Holder) bool { return r.taken[h.Item] }}
		}
		for i, hold := range r.look.Ask(ctx, r.conn, going...) {
			switch {
			case hold.Unread != nil:
				return plan, nil, hold.Unread
			case hold.Why != "":
				held = append(held, found.media[i])
				found.kept = append(found.kept, heldNote(found.media[i], hold))
				if hold.Untold != nil {
					untold, because = append(untold, going[i]), append(because, *hold.Untold)
				}
			default:
				files[found.media[i].real] = true
			}
		}
	}
	plan.Files = int32(len(files))
	// what is asked for by itself: the files, and the episodes' folders in a series'
	asked := maps.Clone(files)
	for _, p := range held {
		asked[p.real] = true
	}
	var staying []spot
	var places []string // of those staying
	for _, dir := range found.packages {
		why := staysWith(dir.spot, held)
		if why == "" {
			why = staysAround(dir.spot, staying)
		}
		var others []note
		if !r.alone { // a removal looks as each goes
			var err error
			if others, err = dir.owned.strangersIn(dir.lies.real, asked).notes(ctx, r.conn, dir.path, dir.lies.path, ""); err != nil {
				return plan, nil, err
			}
		}
		if why == "" && len(others) == 0 && dir.lies.real == dir.real {
			why = inTheWay(dir.spot)
		}
		if why != "" {
			found.kept = append(found.kept, note{path: dir.path, text: "package: " + why})
		}
		found.kept = append(found.kept, others...)
		if why == "" && len(others) == 0 {
			plan.Packages++
		} else {
			staying, places = append(staying, dir.lies), append(places, dir.path)
		}
		asked[dir.lies.real] = true
	}
	for _, c := range found.only {
		if !slices.Contains(places, c.dir) {
			plan.OnlyCopies = append(plan.OnlyCopies, c.title)
		}
	}
	plan.Kept = named(found.kept)
	unlinked, err := r.uncovered(ctx)
	if err != nil {
		return plan, nil, err
	}
	plan.Unlinked = unlinked
	var said, away []string
	for _, it := range r.items {
		if why := found.why[it.id]; why != "" {
			said = append(said, fmt.Sprintf("%s (%s): %s", r.titles[it.id], it.id, why))
		}
		if dir := found.away[it.id]; dir != "" {
			away = append(away, fmt.Sprintf("%s (%s) in %s", r.titles[it.id], it.id, dir))
		}
	}
	switch {
	case len(said) > 0:
		return plan, graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s", atMost(said, "; ")), nil
	case len(away) > 0:
		return plan, graph.Refused(http.StatusConflict, codeFolderNotThere, "nothing was removed: a folder is missing or empty, its disk "+
			"not mounted, it seems, and the catalog has files in it that would be deleted: %s; if its files are gone for good, remove "+
			"without deleteFiles, or without deletePackages for a folder of packages: the rows go, and no file is looked for there",
			atMost(away, "; ")), nil
	case len(untold) > 0:
		places, err := r.placesInTheWay(ctx, untold[0], because)
		if err != nil {
			return plan, nil, err
		}
		file := untold[0].Path
		if more := len(untold) - 1; more > 0 {
			file += fmt.Sprintf(" (and %d more)", more)
		}
		return plan, graph.Refused(http.StatusConflict, codeFolderNotThere, "nothing was removed: %s may be another title's file too, "+
			"while it cannot be told what is at the path of %s; put that right, or remove without deleteFiles: the rows go, and the files stay",
			file, places), nil
	}
	return plan, nil, nil
}

// placesInTheWay names the files of the catalog for which the file going, the
// first of those that cannot go, may be another title's: the title, the path, why
// that cannot be told and how it is put right, of namedAtMost, and how many more
// there are. because has the first for each of the files that cannot go.
func (r *removal) placesInTheWay(ctx context.Context, going library.Going, because []library.Untold) (string, error) {
	rows, all, err := r.look.Untold(ctx, r.conn, going)
	if err != nil {
		log.Printf("remove: %s: not every file in the way could be read: %v", r.asked.id, err)
		all = false
	}
	for _, u := range because {
		if !slices.ContainsFunc(rows, func(o library.Untold) bool { return o.Item == u.Item && o.Path == u.Path }) {
			rows = append(rows, u)
		}
	}
	named := rows[:min(namedAtMost, len(rows))]
	ids := make([]string, len(named))
	for i, u := range named {
		ids[i] = u.Item
	}
	titles, err := library.TitlesOf(ctx, r.conn, ids)
	if err != nil {
		return "", err
	}
	said := make([]string, len(named))
	for i, u := range named {
		said[i] = fmt.Sprintf("%s (%s), %s: %v (%s)", titles[u.Item], u.Item, u.Path, u.Why, library.Remedy(u.Why))
	}
	switch more := len(rows) - len(named); {
	case !all && more > 0:
		said = append(said, fmt.Sprintf("and at least %d more", more))
	case !all:
		said = append(said, "and maybe more")
	case more > 0:
		said = append(said, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(said, "; "), nil
}

// uncovered are the titles of the episodes that stay and have no file any
// more once the removal's items are gone, whose file covers them.
func (r *removal) uncovered(ctx context.Context) ([]string, error) {
	// The column of migration 045 is read by name, so that a catalog without
	// it reads none.
	rows, err := r.conn.Query(ctx, `SELECT id FROM com_nalet_katalog_items i
		WHERE to_jsonb(i)->>'coveredby' = ANY($1) AND NOT (id = ANY($1)) ORDER BY id`, r.ids())
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	titles, err := library.TitlesOf(ctx, r.conn, ids)
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = titles[id]
	}
	return out, err
}

// named are the texts of kept: every stranger's, first, then the first few of the
// others', and how many more there are.
func named(kept []note) []string {
	var out, others []string
	said := map[string]bool{}
	for _, n := range kept {
		if said[n.text] {
			continue
		}
		said[n.text] = true
		if n.stranger {
			out = append(out, n.text)
		} else {
			others = append(others, n.text)
		}
	}
	if more := len(others) - namedAtMost; more > 0 {
		others = append(others[:namedAtMost], fmt.Sprintf("and %d more", more))
	}
	return append(out, others...)
}

// foundPackage is a package folder a check found: what in it is the title's,
// and where it lies now, which is beside its place for one left aside.
type foundPackage struct {
	spot
	owned owned
	lies  spot
}

// findings are what a check finds of its items: why one is in work, the files
// and the package folders that are there, the folder with files of one that is
// not (away), and what stays on disk though it was asked to go.
type findings struct {
	why, away map[string]string
	media     []spot
	packages  []foundPackage
	kept      []note
	only      []onlyCopy
}

// onlyCopy is a title whose package in the folder dir is its only copy.
type onlyCopy struct{ title, dir string }

// checkSome is check of the items some, in one transaction.
func (r *removal) checkSome(ctx context.Context, some []removedItem, found *findings, plan *graph.RemovalPreview) error {
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ids := make([]string, len(some))
	for i, it := range some {
		ids[i] = it.id
	}
	inOrder := append([]string{}, ids...)
	sort.Strings(inOrder) // whoever takes several takes them in one order
	for _, id := range inOrder {
		if !r.alone {
			break // a preview waits for no one
		}
		if err := library.LockItem(ctx, tx, id); err != nil {
			return err
		}
	}
	busy, err := r.inWork(ctx, tx, ids)
	if err != nil {
		return err
	}
	for id, w := range busy {
		found.why[id] = w
	}
	for _, it := range some {
		f, err := r.footprint(ctx, tx, it, false)
		if err != nil {
			return err
		}
		found.away[it.id] = r.away(f)
		for _, n := range f.notes {
			if exists(n.path) {
				found.kept = append(found.kept, n)
			}
		}
		for _, p := range f.media {
			if p.there() {
				found.media = append(found.media, p)
			}
		}
		if f.seriesDir != nil {
			f.packages = append(f.packages, *f.seriesDir)
		}
		for _, dir := range f.packages {
			p := foundPackage{spot: dir, owned: r.ownedIn(f, dir), lies: dir}
			if !dir.there() {
				i := slices.IndexFunc(f.asides, func(a leftAside) bool { return a.at.real == dir.real })
				if i < 0 {
					continue
				}
				p.lies = spot{path: asideOf(dir.path), real: f.asides[i].waits}
			}
			found.packages = append(found.packages, p)
		}
		if f.onlyCopy != "" {
			// in one of them: the deepest, as a series' folder holds its episodes'
			dir := ""
			for _, p := range f.packages {
				if underRoot(p.path, f.onlyCopy) && len(p.path) > len(dir) {
					dir = p.path
				}
			}
			found.only = append(found.only, onlyCopy{r.titles[it.id], dir})
		}
	}
	return nil
}

// inWork says, in tx, of each of the items ids that is in work why: the
// transcode, the package or the take-in of it or of an extra of it runs,
// which writes its folders or moves its original, or an original of it is
// being retired, which the retire job has. What it reads of them stays as it
// is until tx ends, but for a preview, which locks nothing and waits for no
// one.
func (r *removal) inWork(ctx context.Context, tx pgx.Tx, ids []string) (map[string]string, error) {
	why := map[string]string{}
	extras, err := store.ExtrasInWorkIn(ctx, tx, ids, r.alone)
	if err != nil {
		return nil, err
	}
	for _, x := range extras {
		step := "transcode"
		if x.State == model.ExtraPackaging {
			step = "package"
		}
		why[x.ItemID] = fmt.Sprintf("the %s of its extra %s (%s) is running", step, x.Title, x.ID)
	}
	for _, id := range ids {
		running, err := r.running(ctx, tx, id)
		if err != nil {
			return nil, fmt.Errorf("whether item %s is being processed could not be read: %w", id, err)
		}
		if running != "" {
			why[id] = running
		}
	}
	var sources bool // a catalog older than migration 040 retires nothing
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, store.SourcesTable).Scan(&sources); err != nil || !sources {
		return why, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT item_id FROM `+store.SourcesTable+`
		WHERE item_id = ANY($1) AND state = 'retiring'`, ids)
	if err != nil {
		return nil, err
	}
	retiring, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range retiring {
		why[id] = "its original is being retired"
	}
	return why, err
}

// running says, in tx, which step of the title writes its folders or moves
// its original now. A service whose re-encoder cannot tell a run whose worker
// went silent from one that goes on takes every run for one that goes on.
func (r *removal) running(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	if rt, ok := r.s.reencoder.(RunningTeller); ok {
		return rt.RunningIn(ctx, tx, id, r.alone)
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

// heldUp says what changed about an item since the removal was checked, for
// which it does not go, and the code of a removal it refuses.
type heldUp struct{ code, why string }

func (e *heldUp) Error() string { return e.why }

// take is takeOnce, and once more while the catalog gives it up as a deadlock
// with nothing of the item changed, three times in all (store.Again).
func (r *removal) take(ctx context.Context, it removedItem) (begun bool, err error) {
	notes, only, stay, later, again := len(r.notes), len(r.res.OnlyCopies), len(r.stay), len(r.later), slices.Clone(r.again)
	staying := len(r.staying)
	back := func() {
		r.stay, r.later, r.staying, r.again = r.stay[:stay], r.later[:later], r.staying[:staying], slices.Clone(again)
	}
	defer func() {
		if err != nil {
			back() // its row stands, and its file with it
		}
	}()
	gaveUp := store.Again(func() error {
		back()
		r.notes, r.res.OnlyCopies = r.notes[:notes], r.res.OnlyCopies[:only]
		if begun, err = r.takeOnce(ctx, it); begun {
			return nil
		}
		return err
	})
	if begun {
		return true, err
	}
	return false, gaveUp
}

// takeOnce removes it: its row, then its files, then the row is committed, in
// one transaction that holds its lock and its row. An item no longer there is
// passed over. begun says whether files of it may have gone, or its row. Its
// title is named (OnlyCopies) once its package, the only copy, began to go,
// whether or not the row went with it, and when a removal that stopped had
// deleted it; not when it was gone before.
func (r *removal) takeOnce(ctx context.Context, it removedItem) (begun bool, err error) {
	if err := r.at(ctx, it); err != nil {
		return false, err
	}
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if r.deleteFiles {
		if err := r.takeTurn(ctx, tx); err != nil {
			return false, err
		}
	}
	if err := library.LockItem(ctx, tx, it.id); err != nil {
		return false, err
	}
	if err := r.holdSeries(ctx, tx, it); err != nil {
		return false, err
	}
	now := removedItem{id: it.id}
	err = tx.QueryRow(ctx, `SELECT type, COALESCE(parent_id, '') FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, it.id).
		Scan(&now.typ, &now.parent)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now != it {
		return false, &heldUp{codeItemBusy, fmt.Sprintf("changed meanwhile: it is of the type %q under item %q now", now.typ, now.parent)}
	}
	busy, err := r.inWork(ctx, tx, []string{it.id})
	if err != nil {
		return false, err
	}
	if why := busy[it.id]; why != "" {
		return false, &heldUp{codeItemBusy, why}
	}
	if hasEpisodes(it.typ) {
		if added, err := childrenOf(ctx, tx, it.id); err != nil {
			return false, err
		} else if len(added) > 0 {
			return false, &heldUp{codeItemBusy, "added meanwhile: item " + atMost(added, ", item ")}
		}
	}
	f, err := r.footprint(ctx, tx, it, true)
	if away := r.steady(ctx); away != nil {
		return false, away // also where it says what else could not be read
	}
	if err != nil {
		return false, err
	}
	if dir := r.away(f); dir != "" {
		return false, &heldUp{codeFolderNotThere, fmt.Sprintf("%s, which it has files in, is not the folder it was: its disk is not mounted "+
			"any more, it seems", dir)}
	}
	identities, err := store.IdentitiesOf(ctx, tx, []string{it.id})
	if err != nil {
		return false, err
	}
	// What is asked and deleted from here on ends as it does, whoever waits for
	// it: begin and left say whether it still may.
	ctx = context.WithoutCancel(ctx)
	if err := r.askedMatch(ctx, tx, it); err != nil {
		return false, err
	}
	n, unlinked, err := store.DeleteItemsIn(ctx, tx, []string{it.id}, r.deletion)
	if err != nil {
		return false, err
	}
	r.identities[it.id] = identities[it.id]
	err = r.removeFiles(ctx, tx, f)
	if f.went {
		r.s.removed.onlyCopy(it.id, false)
	}
	if f.went || f.lost != "" && r.s.removed.hadOnlyCopy(it.id) {
		r.res.OnlyCopies = append(r.res.OnlyCopies, r.titles[it.id])
	}
	if err != nil {
		var busy *heldUp
		return f.begun || !store.GaveUp(err) && !errors.As(err, &busy), err
	}
	if !f.begun {
		if err := r.left(); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		// one the catalog gave up wrote nothing; of any other it cannot be told
		return f.begun || !store.GaveUp(err), fmt.Errorf("its files are removed as asked, and the catalog could not delete its row: %w", err)
	}
	r.s.removed.onlyCopy(it.id, true)
	r.res.ItemsRemoved += int32(n)
	r.res.Unlinked = append(r.res.Unlinked, unlinked...)
	if hasEpisodes(it.typ) {
		// One added while the row was committed keeps its row and its file.
		if left, err := childrenOf(ctx, r.conn, it.id); err != nil {
			log.Printf("removed item %s: whether an item was added under it meanwhile could not be read: %v", it.id, err)
		} else if len(left) > 0 {
			r.res.Errors = append(r.res.Errors, "catalog: added while the "+strings.ToLower(it.typ)+" was removed, and kept: item "+
				atMost(left, ", item "))
		}
	}
	return true, nil
}

// childrenOf are the items whose parent is id.
func childrenOf(ctx context.Context, q library.Querier, id string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE parent_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// settle adds what is still kept on disk to the result's errors. A file, and
// then a package folder, kept for an item that went after it is asked for once
// more first. It takes a connection from the pool, for one at a time.
func (r *removal) settle(ctx context.Context) {
	pool := r.s.st.Pool()
	for _, p := range r.again {
		if err := r.removeFile(ctx, pool, p, nil); err != nil {
			r.notes = append(r.notes, note{path: p.path, text: fmt.Sprintf("media: %s stays: %v", p.path, err)})
		}
	}
	later := r.later
	r.again, r.later = nil, nil
	for _, l := range later {
		err := r.at(ctx, l.f.removedItem)
		if err == nil {
			err = r.removePackage(ctx, pool, l.f, l.dir)
		}
		if err != nil {
			r.notes = append(r.notes, note{path: l.dir.path, text: fmt.Sprintf("%v: %s stays", err, l.dir.path)})
		}
	}
	for _, l := range r.later { // of a removal that stopped before that item
		r.notes = append(r.notes, note{path: l.dir.path, text: "package: " + l.why})
	}
	r.later = nil
	for _, n := range r.notes {
		if mayExist(n.path) && !slices.Contains(r.res.Errors, n.text) {
			r.res.Errors = append(r.res.Errors, n.text)
		}
	}
	r.notes = nil
}

// stopped ends a removal that stopped at the item at for why: it reads which
// items the catalog still holds, announces those that are gone, and answers
// the error that says both. begun says whether files of at may be gone.
func (r *removal) stopped(ctx context.Context, at removedItem, begun bool, why error) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r.settle(ctx)
	left := map[string]bool{}
	rows, err := r.s.st.Pool().Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE id = ANY($1)`, r.ids())
	if err == nil {
		var ids []string
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		for _, id := range ids {
			left[id] = true
		}
	}
	var msg string
	if err != nil {
		msg = fmt.Sprintf("at least %d of %d items were removed; stopped at %s (%s): %v; which are left could not be read: %v",
			r.res.ItemsRemoved, len(r.items), r.titles[at.id], at.id, why, err)
	} else {
		var gone, remain []string
		for _, it := range r.items {
			if left[it.id] {
				remain = append(remain, r.titles[it.id])
				continue
			}
			gone = append(gone, r.titles[it.id])
			if identity, ok := r.identities[it.id]; ok {
				r.s.announceRemoved(ctx, it, identity.Event())
			}
		}
		msg = fmt.Sprintf("%d of %d items were removed; stopped at %s (%s): %v", len(gone), len(r.items), r.titles[at.id], at.id, why)
		if len(gone) > 0 {
			msg += "; gone: " + atMost(gone, ", ")
		}
		msg += fmt.Sprintf("; %d left: %s", len(remain), atMost(remain, ", "))
	}
	if begun {
		msg += fmt.Sprintf("; the original of %s, or a part of its package, may be gone", r.titles[at.id])
	}
	if len(r.res.OnlyCopies) > 0 {
		msg += "; gone with its package, the only copy: " + atMost(r.res.OnlyCopies, ", ")
	}
	if len(r.res.Errors) > 0 {
		msg += "; " + strings.Join(r.res.Errors, "; ")
	}
	msg += "; remove it again to finish"
	log.Printf("remove: %s: %s", r.asked.id, msg)
	return graph.Refused(http.StatusInternalServerError, codeRemovalUnfinished, "%s", msg)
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

// exists reports whether something lies at path. It says no of a storage that is
// away: whoever deletes for that no asks steady first.
func exists(path string) bool {
	_, err := storage.Lstat(path)
	return err == nil
}

// mayExist is exists, and also true of a path on a storage that is away.
func mayExist(path string) bool {
	_, err := storage.Lstat(path)
	return err == nil || library.StorageAway(err) != nil
}
