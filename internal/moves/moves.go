// Package moves takes titles to another storage while they may be playing
// (change L.C27 of the specification, “Moving a title”).
//
// An order is a row of the catalog (store.StorageMove), and one instance at a
// time carries the orders out (Run), one title after the other: its folder is
// copied into the work folder of the storage it goes to, each file is read again
// from there, the copy is given the folder's name and the title its new storage in
// one step (switch.go), and the folder it left goes a day later (leave.go).
//
// The films are the only copy there is. So a title's folder is whole at one place
// at any moment, whatever stops the work and wherever: nothing of the old folder is
// touched before the catalog names the new one, and of the old one a file goes only
// once it was seen at its new place. What can't be told is left as it is.
//
// Nothing here holds up what else is done with a title. The move asks whether the
// title is finished (library.Finished), again and again, and gives way.
package moves

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// How long the folder a title left stays, so that whoever is watching goes on:
// Kept, and KeptLeast where a step waits for room on its storage.
const (
	Kept      = 24 * time.Hour
	KeptLeast = 4 * time.Hour
)

// Service orders moves and carries them out.
type Service struct {
	st    *store.Store
	cfg   config.Config
	set   *storage.Set
	files library.Paths

	// every is how often the orders are looked at, and look how often a copy
	// under way asks whether it may go on; asks is how often it asks whether its
	// title is finished still. retry is how long a move that waits is left alone, and
	// commits how long a COMMIT nobody knows the end of is waited for; rest is how
	// long an old folder that has to stay is. slice is how long the titles are looked
	// for at a time.
	every, look, asks, retry, commits, rest, slice time.Duration
	tries                                          []time.Duration // how long one that failed is, each time
	now                                            func() time.Time
	// at is called at each step of a move with its name, in tests, to have it
	// end there.
	at func(step string)

	mu    sync.Mutex
	said  map[string]string // what was logged last, by what it is of
	swept time.Time
	// What is known of a move by its id: when it was looked at last, how often it
	// failed, what the catalog had of its title's files when their size was found, and
	// until when its old folder, or the copy it left, which has to stay, is not looked at.
	tried  map[string]time.Time
	failed map[string]failure
	small  map[string]string
	stayed map[string]time.Time
	// refused are the storages that refused a write, by their ids.
	refused map[string]*refusal
	// looks is the search for the titles that is under way (search), nil for none.
	// searched is when the last one ended, and searchedOn the storages that were
	// there all the while; searchAgain says that others held a title then, or that it
	// changed.
	looks       *search
	searched    time.Time
	searchedOn  []string
	searchAgain bool
	// Of the titles a storage passes on (passOn): passing are the storages that may have
	// one, resting those that had none, notYet the titles that can't go, each by its id;
	// began is when the pass did.
	passing []string
	resting map[string]*rest
	notYet  map[string]later
	began   time.Time
}

// New is the moves of the titles of cfg.
func New(st *store.Store, cfg config.Config) *Service {
	return &Service{st: st, cfg: cfg, set: cfg.Storages, files: library.PathsOf(cfg), every: 20 * time.Second, look: time.Second,
		asks: 10 * time.Second, retry: time.Minute, commits: 30 * time.Second, rest: time.Hour, slice: time.Minute, tries: tries, now: time.Now,
		at: func(string) {}, said: map[string]string{}, tried: map[string]time.Time{}, failed: map[string]failure{},
		small: map[string]string{}, stayed: map[string]time.Time{}, refused: map[string]*refusal{},
		resting: map[string]*rest{}, notYet: map[string]later{}}
}

// say logs msg of what key names once, until it is another; "" is nothing more to
// say of it.
func (s *Service) say(key, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.said[key] == msg {
		return
	}
	if s.said[key] = msg; msg == "" {
		delete(s.said, key)
		return
	}
	log.Printf("moves: %s", msg)
}

// Plan is what moving a title would do: from where to where, how much, and of how
// many episodes. From is "" where what would move lies on more than one storage.
type Plan struct {
	ItemID, Title, From, To string
	Bytes                   int64
	Episodes                int32
}

func unknown(what, name string) error {
	return &storage.Refused{Status: 404, Code: storage.RefusedNotFound, Message: "unknown " + what + ": " + name}
}

// title is a title of an order: where it lies, and how much is on record of it.
type title struct {
	pl      library.Place
	covered []string // the episodes its file covers besides
	bytes   int64
}

// titles are the title id and what goes with it: of a series its episodes, each
// with those its file covers, in their order; of an episode another's file covers
// that one.
func (s *Service) titles(ctx context.Context, id string) ([]title, error) {
	q := s.st.Pool()
	id, err := library.HolderOrSelf(ctx, q, id)
	if err != nil {
		return nil, err
	}
	var unplaced *library.Unplaced
	pl, err := library.PlaceOf(ctx, q, id)
	if errors.Is(err, library.ErrNoItem) || errors.As(err, &unplaced) {
		return nil, unknown("item", id)
	} else if err != nil {
		return nil, err
	}
	all := []title{{pl: pl}}
	if pl.Type == "series" {
		rows, err := q.Query(ctx, `SELECT e.id, COALESCE(`+store.StorageIDSQL("e")+`, '') FROM com_nalet_katalog_items e
			LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id
			WHERE lower(btrim(e.type)) = 'episode' AND (e.parent_id = $1 OR p.parent_id = $1) AND to_jsonb(e)->>'coveredby' IS NULL
			ORDER BY e.seasonnumber NULLS LAST, e.episodenumber NULLS LAST, e.id`, id)
		if err != nil {
			return nil, err
		}
		episodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t title, err error) {
			t.pl = library.Place{Type: "episode", SeriesID: id}
			err = row.Scan(&t.pl.ID, &t.pl.Storage)
			return t, err
		})
		if err != nil {
			return nil, err
		}
		for _, e := range episodes {
			if library.ValidID(e.pl.ID) { // else it has no folder
				all = append(all, e)
			}
		}
	}
	return all, s.sized(ctx, all)
}

// alone is the title id without what goes with it.
func (s *Service) alone(ctx context.Context, id string) (title, error) {
	pl, err := library.PlaceOf(ctx, s.st.Pool(), id)
	if err != nil {
		return title{}, err
	}
	one := []title{{pl: pl}}
	err = s.sized(ctx, one)
	return one[0], err
}

// sized notes of each of the titles all the episodes its file covers, and how much is on
// record of it.
func (s *Service) sized(ctx context.Context, all []title) error {
	ids := make([]string, 0, len(all))
	for i, t := range all {
		ids = append(ids, t.pl.ID)
		if t.pl.Type == "episode" {
			covers, err := library.CoversOf(ctx, s.st.Pool(), t.pl.ID)
			if err != nil {
				return err
			}
			if len(covers) > 0 {
				all[i].covered = covers[1:]
			}
		}
	}
	bytes, err := s.bytesOf(ctx, ids)
	for i, t := range all {
		all[i].bytes = bytes[t.pl.ID]
	}
	return err
}

// bytesOf is how much is on record of each of the titles ids.
func (s *Service) bytesOf(ctx context.Context, ids []string) (map[string]int64, error) {
	sizes, err := s.st.SizesOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	out, err := s.st.ExtrasBytes(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, of := range sizes {
		for _, n := range []*int64{of.OriginalBytes, of.PackageBytes} {
			if n != nil {
				out[id] += *n
			}
		}
	}
	return out, nil
}

// orderOf is the order of the title t, which lies on the storage from.
func (s *Service) orderOf(t title, from string) store.MoveOrder {
	return store.MoveOrder{ItemID: t.pl.ID, From: from, Bytes: t.bytes, Folders: s.foldersOf(t.pl, t.covered)}
}

// order is what moving the title id to the storage of the name takes: the titles
// that lie elsewhere, and those that lie there. d is nil with one storage.
func (s *Service) order(ctx context.Context, id, name string) (d *storage.Disk, plan Plan, go_, stay []title, err error) {
	all, err := s.titles(ctx, id)
	if err != nil {
		return nil, plan, nil, nil, err
	}
	plan = Plan{ItemID: all[0].pl.ID, From: storage.First, To: name}
	if err := s.st.Pool().QueryRow(ctx, `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, plan.ItemID).Scan(&plan.Title); err != nil {
		return nil, plan, nil, nil, err
	}
	if !s.set.Several() {
		if name != storage.First {
			return nil, plan, nil, nil, unknown("storage", name)
		}
		return nil, plan, nil, all, nil
	}
	if d = s.set.Named(name); d == nil {
		return nil, plan, nil, nil, unknown("storage", name)
	}
	if d.PassesOn() {
		return nil, plan, nil, nil, storage.RefusePassesOn(d.Name, d.FinishedTo)
	}
	if ok, err := s.st.StorageMovesReady(ctx); err != nil {
		return nil, plan, nil, nil, err
	} else if !ok {
		return nil, plan, nil, nil, storage.Refuse(storage.RefusedUnavailable)
	}
	for _, t := range all {
		if s.set.ByID(t.pl.Storage) == d {
			stay = append(stay, t)
			continue
		}
		from, err := s.nameOf(ctx, t.pl.Storage)
		if err != nil {
			return nil, plan, nil, nil, err
		}
		if len(go_) == 0 {
			plan.From = from
		} else if plan.From != from {
			plan.From = ""
		}
		go_ = append(go_, t)
		plan.Bytes += t.bytes
		if t.pl.Type == "episode" {
			plan.Episodes += 1 + int32(len(t.covered))
		}
	}
	if len(go_) == 0 {
		plan.From = name
		return d, plan, nil, stay, nil
	}
	if err := d.Ask(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, plan, nil, nil, ctx.Err()
		}
		return nil, plan, nil, nil, storage.RefuseAway(d.Name)
	}
	if is := d.State(); plan.Bytes > is.Size-storage.LeftFree(d.LeaveFree, is.Size) {
		return nil, plan, nil, nil, storage.RefuseFull(d.Name)
	}
	return d, plan, go_, stay, nil
}

// nameOf is the name of the storage id, "" for one that is none any more.
func (s *Service) nameOf(ctx context.Context, id string) (string, error) {
	if d := s.set.ByID(id); d != nil {
		return d.Name, nil
	}
	return store.StorageName(ctx, s.st.Pool(), id)
}

// Plan is what Order would do, and refuses what that refuses.
func (s *Service) Plan(ctx context.Context, id, name string) (*Plan, error) {
	_, plan, _, _, err := s.order(ctx, id, name)
	if err != nil {
		return nil, err
	}
	return &plan, nil
}

// Order has the title id go to the storage of the name, a series with its
// episodes, and answers the moves: none where nothing is to be moved. Given again
// it is the same order; one to another storage ends the one there was, and so does
// one to where the title lies.
func (s *Service) Order(ctx context.Context, id, name, by string) ([]store.StorageMove, error) {
	d, _, go_, stay, err := s.order(ctx, id, name)
	if err != nil || d == nil {
		return nil, err
	}
	if len(stay) > 0 {
		var ids []string
		for _, t := range stay {
			ids = append(ids, t.pl.ID)
		}
		if _, err := s.st.EndMoves(ctx, ids); err != nil {
			return nil, err
		}
	}
	orders := make([]store.MoveOrder, 0, len(go_))
	for _, t := range go_ {
		from := s.set.ByID("")
		if t.pl.Storage != "" {
			from = &storage.Disk{Storage: storage.Storage{ID: t.pl.Storage}}
		}
		orders = append(orders, s.orderOf(t, from.ID))
	}
	origin := store.ByAdmin
	if p, _ := auth.PrincipalFrom(ctx); p != nil && p.Automation != nil {
		origin = store.ByFlow
	}
	out, err := s.st.OrderMovesAs(ctx, origin, d.ID, orders, by)
	if errors.Is(err, store.ErrNoStorage) { // it was taken out a moment ago
		err = unknown("storage", name)
	}
	return out, err
}

// foldersOf are the folders of the title pl and of the episodes its file covers,
// below the top of any storage.
func (s *Service) foldersOf(pl library.Place, covered []string) []string {
	var out []string
	for _, id := range append([]string{pl.ID}, covered...) {
		of := pl
		of.ID, of.Storage = id, ""
		first := s.files.Of(of)
		rel, err := filepath.Rel(first.Root, first.ItemDir(of))
		if err == nil {
			out = append(out, rel)
		}
	}
	return out
}

// End ends the moves of the title id that were not switched yet, of a series those
// of its episodes with it: NOT_FOUND where there is none. Their copies go.
func (s *Service) End(ctx context.Context, id string) error {
	ids, err := s.with(ctx, id)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		n, err := s.st.EndMoves(ctx, ids)
		if errors.Is(err, store.ErrNoStorages) {
			return storage.Refuse(storage.RefusedUnavailable)
		} else if err != nil || n > 0 {
			return err
		}
	}
	return &storage.Refused{Status: 404, Code: storage.RefusedNotFound, Message: "No move of this title waits or runs."}
}

// with are the titles whose moves are those of the title id: itself, removed or
// not, and the episodes of a series.
func (s *Service) with(ctx context.Context, id string) ([]string, error) {
	if !s.set.Several() {
		return nil, nil
	}
	all, err := s.ordered(ctx, id, "")
	if err != nil {
		return nil, err
	}
	ids := []string{id}
	for _, t := range all {
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// ordered are the titles an order of the title id is of, as titles has them, with
// where each lies and its move to the storage to, by its id: in one statement, for
// those who ask again and again.
func (s *Service) ordered(ctx context.Context, id, to string) ([]store.OrderedTitle, error) {
	all, err := s.st.OrderedTitles(ctx, id, to)
	return slices.DeleteFunc(all, func(t store.OrderedTitle) bool { return !library.ValidID(t.ID) }), err // that one has no folder
}

// List is a page of the moves: those of the title item, of a series with its
// episodes', from or to the storage of the name, and in the state; "" is any.
func (s *Service) List(ctx context.Context, item, name string, f store.MoveFilter) ([]store.StorageMove, int32, *string, error) {
	if !s.set.Several() {
		return nil, 0, nil, nil
	}
	if name != "" {
		d := s.set.Named(name)
		if d == nil {
			return nil, 0, nil, unknown("storage", name)
		}
		f.Storage = d.ID
	}
	if item != "" {
		ids, err := s.with(ctx, item)
		if err != nil {
			return nil, 0, nil, err
		}
		f.Items = ids
	}
	if f.State == store.ToGo {
		return s.toGoOf(ctx, f)
	}
	return s.st.StorageMoves(ctx, f)
}

// toGoOf is a page of the titles still to go from the storages that pass theirs on, of
// f.Storage those from or to it, with what is on record of their size.
func (s *Service) toGoOf(ctx context.Context, f store.MoveFilter) ([]store.StorageMove, int32, *string, error) {
	var keys []string
	for _, d := range s.set.All() {
		if to := s.goesTo(d); to != nil && (f.Storage == "" || f.Storage == d.ID || f.Storage == to.ID) {
			keys = append(keys, d.Key())
		}
	}
	if len(keys) == 0 {
		return nil, 0, nil, nil
	}
	all, total, next, err := s.st.TitlesToGo(ctx, keys, f)
	if err != nil {
		return nil, 0, nil, err
	}
	ids := make([]string, 0, len(all))
	for _, m := range all {
		ids = append(ids, m.ItemID)
	}
	bytes, err := s.bytesOf(ctx, ids)
	if err != nil {
		return nil, 0, nil, err
	}
	for i, m := range all {
		if from := s.set.ByID(m.From); from != nil {
			all[i].From, all[i].FromName, all[i].ToName = from.ID, from.Name, from.FinishedTo
		}
		all[i].Bytes = bytes[m.ItemID]
	}
	return all, total, next, nil
}

// Until is until when the folder the title of m left stays, nil for one that did not
// move yet. It goes then, in the hours titles move in; sooner where a step waits for
// room on its storage, and later while that is away.
func Until(m store.StorageMove) *time.Time {
	if m.State != store.MoveMoved || m.SwitchedAt == nil {
		return nil
	}
	until := m.SwitchedAt.Add(Kept)
	return &until
}

// waitReasons are what a move that stands behind another may wait for besides,
// which says more than that.
var waitReasons = []string{store.MoveForWork, store.MoveForOriginal, store.MoveForRoom, store.MoveForStorage, store.MoveForNotMounted,
	store.MoveForRetry}
