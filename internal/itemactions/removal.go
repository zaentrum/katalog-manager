package itemactions

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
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
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The GraphQL codes of a removal refused (an item of it is in work; an item
// that is no episode or season stands under it), and of one stopped on its
// way.
const (
	codeItemBusy          = "ITEM_BUSY"
	codeItemHasOthers     = "ITEM_HAS_OTHERS"
	codeRemovalUnfinished = "REMOVAL_UNFINISHED"
)

// checkedAtOnce is how many items a removal checks in one transaction, which
// holds their locks.
const checkedAtOnce = 100

// namedAtMost is how many items a refusal or a stop names.
const namedAtMost = 5

// RunningTeller tells, in a transaction, which of a title's steps that write
// its folders or move its original runs now, "" when none does, those steps
// locked until the transaction ends (retry.Service).
type RunningTeller interface {
	RunningIn(ctx context.Context, tx pgx.Tx, itemID string) (string, error)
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
	// items are what it takes, in the order they go: a series' or a season's
	// episodes, those another's file covers before their holders, then a
	// series' seasons, then the item asked.
	items      []removedItem
	asked      removedItem
	titles     map[string]string
	fileTables []fileColumn
	identities map[string]store.Identity
	res        graph.RemoveResult
	// notes are what it kept on disk, each said while it is there.
	notes []note
}

// note says why what lies at path was kept.
type note struct{ path, text string }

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
//     named. A held original (holdOriginal) refuses nothing: the hold stops
//     the catalog's own deletions alone. The log then names the item, what was
//     asked and how much goes.
//  2. The items go one at a time (take), the episodes first, then the seasons,
//     then the series, each in a transaction of its own that holds the item's
//     lock (library.LockItem) and asks again what can refuse: its row is
//     deleted and recorded in the deletion log, attributed to the caller, then
//     its files go (removeFiles), then the row is committed. A catalog that
//     cannot delete the row deletes no file. Whatever ends a removal on its
//     way, what is left is a smaller series, whole, and removing it again
//     finishes it.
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
	// What the removal's event names of the item's identities is read while
	// its rows are there.
	var identity events.Identity
	if s.events.Enabled() {
		identity = s.st.EventIdentity(ctx, id)
	}
	r, release, err := s.newRemoval(ctx, id, deleteFiles, deletePackages, true)
	if err != nil {
		return graph.RemoveResult{}, err
	}
	defer release()
	r.deletion = store.Deletion{By: auth.Actor(ctx, "katalog-manager"), Reason: reason}
	plan, refused, err := r.check(ctx)
	if err != nil {
		return graph.RemoveResult{}, err
	}
	if refused != nil {
		return graph.RemoveResult{}, refused
	}
	log.Printf("remove: %s (%q, %s) begins, by %s, deleteFiles %v, deletePackages %v: items=%d files=%d packages=%d onlyCopies=%d",
		id, r.titles[id], r.asked.typ, r.deletion.By, deleteFiles, deletePackages, plan.Items, plan.Files, plan.Packages,
		len(plan.OnlyCopies))

	// Once begun, a removal runs to its end, also when the caller stops
	// waiting.
	ctx = context.WithoutCancel(ctx)
	for i, it := range r.items {
		begun, err := r.take(ctx, it)
		if err == nil {
			continue
		}
		var busy *heldUp
		if i == 0 && !begun {
			if errors.As(err, &busy) {
				return graph.RemoveResult{}, graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s (%s): %v",
					r.titles[it.id], it.id, err)
			}
			return graph.RemoveResult{}, err
		}
		release()
		return graph.RemoveResult{}, r.stopped(ctx, it, begun, err)
	}
	r.settle()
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
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return nil, nil, fmt.Errorf("the library's settings could not be read, and nothing is removed: %w", err)
	}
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
		alone: alone, identities: map[string]store.Identity{}}
	if err = r.aloneIn(ctx, id); err == nil {
		r.fileTables, err = fileTablesOf(ctx, conn)
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return r, release, nil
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
	const key = `hashtext('com_nalet_katalog_removal:' || $1)`
	var ok bool
	err = r.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+key+`)`, id).Scan(&ok)
	for _, above := range []*string{parent, grandparent} {
		if err == nil && ok && above != nil && *above != id {
			err = r.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock_shared(`+key+`)`, *above).Scan(&ok)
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
	why := map[string]string{}
	media := map[string]bool{}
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
		if err := r.checkSome(ctx, some, why, media, &plan); err != nil {
			return plan, nil, err
		}
	}
	paths := make([]string, 0, len(media))
	for p := range media {
		paths = append(paths, p)
	}
	shared, err := r.others(ctx, r.conn, paths, r.ids())
	if err != nil {
		return plan, nil, err
	}
	plan.Files = int32(len(paths) - len(shared))
	if len(why) == 0 {
		return plan, nil, nil
	}
	var said []string
	for _, it := range r.items {
		if why[it.id] != "" {
			said = append(said, fmt.Sprintf("%s (%s): %s", r.titles[it.id], it.id, why[it.id]))
		}
	}
	return plan, graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s", atMost(said, "; ")), nil
}

// checkSome is check of the items some, in one transaction.
func (r *removal) checkSome(ctx context.Context, some []removedItem, why map[string]string, media map[string]bool,
	plan *graph.RemovalPreview) error {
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
	busy, err := r.s.inWork(ctx, tx, ids)
	if err != nil {
		return err
	}
	for id, w := range busy {
		why[id] = w
	}
	for _, it := range some {
		f, err := r.footprint(ctx, tx, it)
		if err != nil {
			return err
		}
		for _, p := range f.media {
			if exists(p) {
				media[p] = true
			}
		}
		for _, dir := range append(f.packages, f.seriesDir) {
			if dir != "" && exists(dir) {
				plan.Packages++
			}
		}
		if f.onlyCopy != "" {
			plan.OnlyCopies = append(plan.OnlyCopies, r.titles[it.id])
		}
	}
	return nil
}

// inWork says, in tx, of each of the items ids that is in work why: the
// transcode, the package or the take-in of it or of an extra of it runs,
// which writes its folders or moves its original, or an original of it is
// being retired, which the retire job has. What it reads of them stays as it
// is until tx ends.
func (s *Service) inWork(ctx context.Context, tx pgx.Tx, ids []string) (map[string]string, error) {
	why := map[string]string{}
	extras, err := store.ExtrasInWorkIn(ctx, tx, ids)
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
		running, err := s.running(ctx, tx, id)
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

// heldUp says what changed about an item since the removal was checked, for
// which it does not go.
type heldUp struct{ why string }

func (e *heldUp) Error() string { return e.why }

// take removes it: its row, then its files, then the row is committed, in one
// transaction that holds its lock. An item no longer there is passed over.
// begun says whether files of it may have gone.
func (r *removal) take(ctx context.Context, it removedItem) (begun bool, err error) {
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := library.LockItem(ctx, tx, it.id); err != nil {
		return false, err
	}
	now := removedItem{id: it.id}
	err = tx.QueryRow(ctx, `SELECT type, COALESCE(parent_id, '') FROM com_nalet_katalog_items WHERE id = $1`, it.id).
		Scan(&now.typ, &now.parent)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now != it {
		return false, &heldUp{fmt.Sprintf("changed meanwhile: it is of the type %q under item %q now", now.typ, now.parent)}
	}
	busy, err := r.s.inWork(ctx, tx, []string{it.id})
	if err != nil {
		return false, err
	}
	if why := busy[it.id]; why != "" {
		return false, &heldUp{why}
	}
	if hasEpisodes(it.typ) {
		if added, err := childrenOf(ctx, tx, it.id); err != nil {
			return false, err
		} else if len(added) > 0 {
			return false, &heldUp{"added meanwhile: item " + atMost(added, ", item ")}
		}
	}
	f, err := r.footprint(ctx, tx, it)
	if err != nil {
		return false, err
	}
	identities, err := store.IdentitiesOf(ctx, tx, []string{it.id})
	if err != nil {
		return false, err
	}
	n, unlinked, err := store.DeleteItemsIn(ctx, tx, []string{it.id}, r.deletion)
	if err != nil {
		return false, err
	}
	r.identities[it.id] = identities[it.id]
	if err := r.removeFiles(ctx, tx, f); err != nil {
		return true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return true, fmt.Errorf("its files are removed as asked, and the catalog could not delete its row: %w", err)
	}
	r.res.ItemsRemoved += int32(n)
	r.res.Unlinked = append(r.res.Unlinked, unlinked...)
	if f.onlyCopy != "" && !exists(f.onlyCopy) {
		r.res.OnlyCopies = append(r.res.OnlyCopies, r.titles[it.id])
	}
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

// settle adds what is still kept on disk to the result's errors.
func (r *removal) settle() {
	for _, n := range r.notes {
		if exists(n.path) {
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
	r.settle()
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

// exists reports whether something lies at path.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
