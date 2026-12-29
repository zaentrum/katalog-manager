package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The adopt (platform-library/1, 7.2 phase 3): unit by unit, a series before
// its episodes, under the item's lock, the guards are checked (the old
// package is the one the plan saw), the plan's renames made, each journaled,
// the originals gone before the library was recorded given their
// original-deleted event, and the database changed in one transaction as
// packaging-complete leaves it (7.3 db). A failure puts the unit's renames
// back in reverse. The staged people are put in place after the items.
// Adopting again skips what is adopted. A plan moves an original into its
// version's folder (versions/<versionId>/original.<ext>), the title's first
// version; a title nothing packaged gets one too, taken in (its original and
// no package), which the catalog records taken (migration 044). A plan of
// before moves originals to the arrivals. The episodes a source's one file
// covers besides the item (db.sources[].covers, the item first) are linked
// to it in the same transaction (migration 045), and a revert puts their
// links back as they were.
//
// The revert replays an adoption backwards, the last adopted first: the
// originals the retire job deleted since come back from the trash, every
// rename is undone, the published records go back into staging, and the
// database is as the journal says it was. It is refused for an item that
// changed since (another version, another file, a new extra), whose original
// is being retired, or whose original's trash was purged.

// MigratedBy is who acts in a migration, as its events say.
const MigratedBy = "katalog-manager (migration)"

// GoneBefore is why the original of an item that was gone before the library
// recorded it is deleted, as its event says.
const GoneBefore = "gone before the library was recorded"

// ErrNoRun says there is no such migration run.
var ErrNoRun = errors.New("no such migration run")

// ErrMigrationBusy says another adopt, revert or names of the run runs.
var ErrMigrationBusy = errors.New("another adopt, revert or names of the run runs")

// ErrSeveralStorages refuses to work on a run while titles are kept on several
// storages: a run is of a library on one, and moves its files.
var ErrSeveralStorages = errors.New("the catalog has several storages, and a migration is of a library on one")

// Migration adopts and reverts a run.
type Migration struct {
	pool *pgxpool.Pool
	cfg  config.Config
	p    Paths
	Run  string
	Dir  string
	now  func() time.Time
}

// NewMigration is the run of the catalog's pool at the paths cfg configures:
// ErrNoRun when its folder is not there.
func NewMigration(pool *pgxpool.Pool, cfg config.Config, run string) (*Migration, error) {
	if !ValidRun(run) {
		return nil, fmt.Errorf("%q is no run's name: letters, digits, dots, dashes and underscores", run)
	}
	p := PathsOf(cfg)
	m := &Migration{pool: pool, cfg: cfg, p: p, Run: run, Dir: p.MigrationDir(run), now: time.Now}
	if fi, err := storage.Stat(m.Dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrNoRun, m.Dir)
	}
	return m, nil
}

// UnitResult is what became of a unit.
type UnitResult struct {
	ItemID string `json:"itemId"`
	Type   string `json:"type"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// MigrationReport is what an adopt or a revert did.
type MigrationReport struct {
	Run      string `json:"run"`
	Adopted  int    `json:"adopted"`
	Reverted int    `json:"reverted"`
	Skipped  int    `json:"skipped"`
	Stale    int    `json:"stale"`
	Busy     int    `json:"busy"`
	Refused  int    `json:"refused"`
	Failed   int    `json:"failed"`
	People   int    `json:"people"`
	// the people no title credits, deleted once every unit of the run is
	// adopted (the handler's, after an adopt of the whole run)
	PeopleDeleted int          `json:"peopleDeleted"`
	Stopped       string       `json:"stopped,omitempty"`
	Units         []UnitResult `json:"units"`
}

func (r *MigrationReport) add(u UnitResult) {
	switch u.State {
	case StateAdopted:
		r.Adopted++
	case StateReverted:
		r.Reverted++
	case "skipped":
		r.Skipped++
	case StateStale:
		r.Stale++
	case StateBusy:
		r.Busy++
	case StateRefused:
		r.Refused++
	default:
		r.Failed++
	}
	r.Units = append(r.Units, u)
}

// lock holds the run's lock, one adopt, revert or names at a time, until
// release, on a connection of its own: the work asks the pool. The work runs
// under the context answered, and stops between two units once the lock is
// lost (dblock.Lost).
func (m *Migration) lock(ctx context.Context) (under context.Context, release func(), err error) {
	if m.p.Set().Several() {
		return ctx, nil, ErrSeveralStorages
	}
	conn, err := dblock.Open(ctx, m.pool, dblock.Migration, dblock.Forever)
	if err != nil {
		return ctx, nil, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "library-migration:"+m.Run).Scan(&locked); err != nil {
		conn.Close()
		return ctx, nil, err
	}
	if !locked {
		conn.Close()
		return ctx, nil, ErrMigrationBusy
	}
	return dblock.Under(ctx, conn), conn.Close, nil
}

// open reads the run's units and opens its journal, and puts right what a
// crash stopped: an adoption whose database changed is adopted, one whose
// did not has its renames put back.
func (m *Migration) open(ctx context.Context) ([]*Unit, *Journal, error) {
	units, err := ReadUnits(m.Dir)
	if err != nil {
		return nil, nil, err
	}
	j, err := OpenJournal(filepath.Join(m.Dir, "journal.jsonl"), m.now)
	if err != nil {
		return nil, nil, err
	}
	byID := map[string]*Unit{}
	for _, u := range units {
		byID[u.ItemID] = u
	}
	for id, ij := range j.items() {
		if len(ij.open) == 0 || ij.state() == StateAdopted || byID[id] == nil {
			continue // nothing open, or an open revert: the next revert goes on with it
		}
		if err := dblock.Lost(ctx); err != nil {
			_ = j.Close()
			return nil, nil, err
		}
		var recorded *time.Time
		if err := m.pool.QueryRow(ctx, `SELECT recordedat FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&recorded); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			_ = j.Close()
			return nil, nil, err
		}
		if recorded != nil && (attempt{entries: ij.open}).db(StateDone) != nil {
			if err := j.Add(JournalEntry{ItemID: id, Op: OpUnit, State: StateAdopted,
				Reason: "a crash stopped the journal after the database changed"}); err != nil {
				_ = j.Close()
				return nil, nil, err
			}
			continue
		}
		var done []Move
		for _, e := range (attempt{entries: ij.open}).moves(StateDone) {
			done = append(done, Move{Kind: e.Kind, From: e.From, To: e.To})
		}
		if un := unprojectionOf(ij.open); un != nil {
			if _, err := storage.Stat(byID[id].ItemDir); err == nil {
				_ = unproject(byID[id].ItemDir, un)
			}
		}
		m.undo(j, id, done)
		if err := j.Add(JournalEntry{ItemID: id, Op: OpUnit, State: StateFailed,
			Reason: "a crash stopped its adoption: its renames are put back"}); err != nil {
			_ = j.Close()
			return nil, nil, err
		}
	}
	return units, j, nil
}

// Adopt adopts the run's units, those of only when it names any, and then
// its staged people.
func (m *Migration) Adopt(ctx context.Context, only []string) (MigrationReport, error) {
	rep := MigrationReport{Run: m.Run, Units: []UnitResult{}}
	ctx, release, err := m.lock(ctx)
	if err != nil {
		return rep, err
	}
	defer release()
	units, j, err := m.open(ctx)
	if err != nil {
		return rep, err
	}
	defer j.Close()
	items := j.items()
	for _, u := range units {
		if len(only) > 0 && !slices.Contains(only, u.ItemID) {
			continue
		}
		if ctx.Err() != nil {
			rep.Stopped = "the caller went away: the units left are not adopted"
			return rep, nil
		}
		if err := dblock.Lost(ctx); err != nil {
			rep.Stopped = "the run's lock is lost: the units left are not adopted"
			return rep, err
		}
		rep.add(m.adoptUnit(context.WithoutCancel(ctx), j, items[u.ItemID], u))
	}
	if len(only) == 0 {
		if err := dblock.Lost(ctx); err != nil {
			rep.Stopped = "the run's lock is lost: the people are not adopted"
			return rep, err
		}
		n, err := m.adoptPeople(context.WithoutCancel(ctx), j)
		rep.People = n
		if err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// adoptUnit adopts one unit.
func (m *Migration) adoptUnit(ctx context.Context, j *Journal, ij *itemJournal, u *Unit) UnitResult {
	res := UnitResult{ItemID: u.ItemID, Type: u.Type}
	end := func(state, reason string) UnitResult {
		res.State, res.Reason = state, reason
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpUnit, State: state, Reason: reason}); err != nil {
			res.State, res.Reason = StateFailed, reason+"; and the journal could not say so: "+err.Error()
		}
		return res
	}
	if ij.state() == StateAdopted {
		res.State, res.Reason = "skipped", "adopted already"
		return res
	}
	if statOK(filepath.Join(u.ItemDir, ItemFile)) {
		res.State, res.Reason = "skipped", "recorded already: "+u.ItemDir+" holds its item.json"
		return res
	}
	if err := m.checkPlan(ctx, u); err != nil {
		return end(StateRefused, err.Error())
	}
	if err := m.checkCovers(ctx, u); err != nil {
		return end(StateRefused, err.Error())
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return end(StateFailed, err.Error())
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := LockItem(ctx, tx, u.ItemID); err != nil {
		return end(StateFailed, err.Error())
	}
	var typ string
	var complete bool
	err = tx.QueryRow(ctx, `SELECT i.type, EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v
			WHERE v.item_id = i.id AND v.state IN ('complete', 'taken', 'building'))
		FROM com_nalet_katalog_items i WHERE i.id = $1`, u.ItemID).Scan(&typ, &complete)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return end(StateRefused, "the catalog does not hold the item any more")
	case err != nil:
		return end(StateFailed, err.Error())
	case typ != u.Type && !(u.Type == "series" && typ == "series"):
		return end(StateRefused, fmt.Sprintf("the catalog holds it as a %s, and the plan as a %s: stage it again", typ, u.Type))
	case complete:
		return end(StateRefused, "the catalog holds a version of it already: it was packaged in the library meanwhile")
	}
	if why, err := m.stale(u); err != nil {
		return end(StateStale, "stale plan, re-stage: "+err.Error())
	} else if why != "" {
		return end(StateStale, "stale plan, re-stage: "+why)
	}
	if why, err := busyItem(ctx, tx, u.ItemID); err != nil {
		return end(StateFailed, err.Error())
	} else if why != "" {
		return end(StateBusy, why)
	}
	before, err := m.snapshot(ctx, tx, u)
	if err != nil {
		return end(StateFailed, err.Error())
	}
	var done []Move
	var unproj *unprojection
	fail := func(why string) UnitResult {
		if unproj != nil {
			if err := unproject(u.ItemDir, unproj); err != nil {
				why += "; and its staged metadata.json could not be put back: " + err.Error()
			}
		}
		m.undo(j, u.ItemID, done)
		return end(StateFailed, why)
	}
	for _, mv := range u.Moves {
		if err := moveInto(mv); err != nil {
			return fail(fmt.Sprintf("the %s move of %s to %s: %v; its renames are put back", mv.Kind, mv.From, mv.To, err))
		}
		done = append(done, mv)
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpMove, Kind: mv.Kind, From: mv.From, To: mv.To, State: StateDone}); err != nil {
			return fail("the journal cannot be written: " + err.Error())
		}
	}
	gone, err := m.goneBefore(u)
	if err != nil {
		return fail(err.Error())
	}
	if err := m.apply(ctx, tx, u, gone); err != nil {
		return fail("the database: " + err.Error())
	}
	if unproj, err = m.recordItem(ctx, tx, u); err != nil {
		return fail("the item's record: " + err.Error())
	}
	if unproj != nil {
		pb, err := json.Marshal(unproj)
		if err != nil {
			return fail(err.Error())
		}
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpProjection, Before: pb, State: StateDone,
			Reason: "the item changed since its projection was staged: projected again"}); err != nil {
			return fail("the journal cannot be written: " + err.Error())
		}
	}
	b, err := json.Marshal(before)
	if err != nil {
		return fail(err.Error())
	}
	if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpDB, Before: b, State: StateDone}); err != nil {
		return fail("the journal cannot be written: " + err.Error())
	}
	if err := tx.Commit(ctx); err != nil {
		return fail("the database: " + err.Error())
	}
	m.prune(u.Moves, false)
	return end(StateAdopted, "")
}

// prune removes the folders a unit's renames left empty, up to the root
// each lies in: the store before the library's after an adoption, the
// arrivals' and the record's after a revert (back).
func (m *Migration) prune(moves []Move, back bool) {
	roots := []string{m.cfg.NFSRoot, m.cfg.Roots(false).Extras, m.cfg.PackagesRoot}
	if back {
		roots = []string{m.p.Arrivals, m.p.Extras, m.p.MoviesTop(), m.p.SeriesTop(),
			filepath.Join(m.Dir, "legacy")}
	}
	for _, mv := range moves {
		dir := filepath.Dir(mv.From)
		if back {
			dir = filepath.Dir(mv.To)
		}
		for _, root := range roots {
			if Within(root, dir) {
				pruneEmpty(dir, root)
				break
			}
		}
	}
}

// renameInto renames from to to, the folder to goes in made first, over nothing: a file
// that comes there after the look stays. On a filesystem whose rename can't be told to
// overwrite nothing, as a network share's, a file gets to as its second name and loses
// the first after; one that gets none is left, with the reason. A folder is renamed
// plainly there: that replaces no file, nor a folder that holds something. Where a stop
// left the file under both names it loses the first.
func renameInto(from, to string) error {
	already := fmt.Errorf("%s is there already", to)
	if _, err := storage.Lstat(to); err == nil {
		if twoNames(from, to) {
			return storage.Remove(from)
		}
		return already
	}
	fi, err := storage.Lstat(from)
	if err != nil {
		return err
	}
	if err := MkdirAll(filepath.Dir(to)); err != nil {
		return err
	}
	err = renameNew(from, to)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrExist):
		return already
	case !noSuchRename(err):
		return err
	case fi.IsDir():
		return storage.Rename(from, to)
	}
	switch err := linkFile(from, to); {
	case err == nil, errors.Is(err, os.ErrExist) && twoNames(from, to): // a share may answer twice
		return storage.Remove(from)
	case errors.Is(err, os.ErrExist):
		return already
	default:
		return fmt.Errorf("to be moved by hand; %s", whyByHand(from, err))
	}
}

// twoNames reports whether a and b are two names of one file, so that it is there still
// once one of them goes: not two ways to its one name.
func twoNames(a, b string) bool {
	x, err := storage.Lstat(a)
	if err != nil || !x.Mode().IsRegular() || !oneFile(a, b) {
		return false
	}
	st, ok := x.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink < 2 {
		return false
	}
	inA, errA := storage.EvalSymlinks(filepath.Dir(a))
	inB, errB := storage.EvalSymlinks(filepath.Dir(b))
	return errA == nil && errB == nil && filepath.Join(inA, filepath.Base(a)) != filepath.Join(inB, filepath.Base(b))
}

// linkInto gives the file from a second name, to, the folder to goes in
// made first: a hard link, so both names are the one file and nothing is
// copied. It needs both on one filesystem, and says so when they are not.
func linkInto(from, to string) error {
	if _, err := storage.Lstat(to); err == nil {
		return fmt.Errorf("%s is there already", to)
	}
	fi, err := storage.Lstat(from)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is no file: only a file is linked", from)
	}
	if err := MkdirAll(filepath.Dir(to)); err != nil {
		return err
	}
	if err := storage.Link(from, to); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("%w: a link needs both on one filesystem, as one mount of the share", err)
		}
		return err
	}
	return nil
}

// moveInto makes one move of a plan: a hard link for a link, a rename for
// every other.
func moveInto(mv Move) error {
	if mv.Kind == MoveLink {
		return linkInto(mv.From, mv.To)
	}
	return renameInto(mv.From, mv.To)
}

// unlinked takes a link's second name away again when both names are there
// and are the one file, and says whether it did: the name it was linked
// from is never touched, and a name that is another file's is left.
func unlinked(mv Move) (bool, error) {
	if mv.Kind != MoveLink {
		return false, nil
	}
	to, err := storage.Lstat(mv.To)
	if err != nil {
		return false, nil
	}
	from, err := storage.Lstat(mv.From)
	if err != nil {
		return false, nil // its first name is gone: the rename back puts the file there again
	}
	if !os.SameFile(from, to) {
		return false, fmt.Errorf("%s and %s are not one file any more", mv.From, mv.To)
	}
	return true, storage.Remove(mv.To)
}

// undo puts the renames done back, the last first, journaled: each whose
// target is there and whose origin is not; a link's second name is taken
// away.
func (m *Migration) undo(j *Journal, itemID string, done []Move) {
	for i := len(done) - 1; i >= 0; i-- {
		mv := done[i]
		if ok, err := unlinked(mv); err != nil {
			_ = j.Add(JournalEntry{ItemID: itemID, Op: OpMove, Kind: mv.Kind, From: mv.To, To: mv.From, State: StateFailed,
				Reason: err.Error()})
			continue
		} else if ok {
			_ = j.Add(JournalEntry{ItemID: itemID, Op: OpMove, Kind: mv.Kind, From: mv.To, To: mv.From, State: StateUndone})
			continue
		}
		if _, err := storage.Lstat(mv.To); err != nil {
			continue
		}
		if _, err := storage.Lstat(mv.From); err == nil {
			continue
		}
		if err := renameInto(mv.To, mv.From); err != nil {
			_ = j.Add(JournalEntry{ItemID: itemID, Op: OpMove, Kind: mv.Kind, From: mv.To, To: mv.From, State: StateFailed,
				Reason: err.Error()})
			continue
		}
		_ = j.Add(JournalEntry{ItemID: itemID, Op: OpMove, Kind: mv.Kind, From: mv.To, To: mv.From, State: StateUndone})
	}
}

// checkPlan refuses a plan the path rules or the share's roots do not
// allow: the item's folder is not where the rules put it, a version's
// folder not where they put it in the item's, a series' episode comes
// before its series, a move leaves the share's roots, or the plan puts an
// original in the record where no move of it goes: an original goes into
// the record only directly into the folder of a version of the plan (the
// staged one, or the item's), named as the library names an original.
func (m *Migration) checkPlan(ctx context.Context, u *Unit) error {
	if u.Run != m.Run {
		return fmt.Errorf("the plan is of run %s", u.Run)
	}
	if !ValidID(u.ItemID) {
		return fmt.Errorf("the item's id %q names no folder", u.ItemID)
	}
	if _, ok := unitOrder[u.Type]; !ok {
		return fmt.Errorf("an item of type %s has no folder in the library", u.Type)
	}
	pl, err := PlaceOf(ctx, m.pool, u.ItemID)
	if err != nil {
		return err
	}
	if want := m.p.ItemDir(pl); filepath.Clean(u.ItemDir) != want {
		return fmt.Errorf("the plan puts the item at %s, and the path rules at %s", u.ItemDir, want)
	}
	staged := filepath.Join(m.Dir, "staged", u.ItemID, "item")
	if filepath.Clean(u.StagedDir) != staged {
		return fmt.Errorf("the plan stages the item at %s, and the run at %s", u.StagedDir, staged)
	}
	if u.Type == "episode" && !statOK(filepath.Join(filepath.Dir(filepath.Dir(u.ItemDir)), ItemFile)) {
		return errors.New("its series is not in the library: adopt the series first")
	}
	inShare := func(path string, roots ...string) bool {
		for _, r := range roots {
			if Within(r, path) {
				return true
			}
		}
		return false
	}
	old := []string{m.cfg.PackagesRoot}
	media := []string{m.cfg.NFSRoot, m.cfg.Roots(false).Extras, m.p.Arrivals, m.p.Extras}
	publish := 0
	for _, mv := range u.Moves {
		if !filepath.IsAbs(mv.From) || !filepath.IsAbs(mv.To) || filepath.Clean(mv.From) != mv.From || filepath.Clean(mv.To) != mv.To {
			return fmt.Errorf("the %s move of %q to %q names no clean absolute paths", mv.Kind, mv.From, mv.To)
		}
		ok := false
		switch mv.Kind {
		case MovePackage:
			ok = inShare(mv.From, old...) && Within(staged, mv.To)
		case MovePublish:
			ok = mv.From == staged && mv.To == filepath.Clean(u.ItemDir)
			publish++
		case MoveOriginal:
			ok = inShare(mv.From, media...) && (inShare(mv.To, m.p.Arrivals, m.p.Extras) || intoVersion(u, staged, mv.To))
		case MoveSidecar:
			ok = inShare(mv.From, media...) && inShare(mv.To, m.p.Arrivals, m.p.Extras)
		case MoveLink:
			// in place of an original's move or of a sidecar's: to where
			// either may go, from the store before the library alone
			ok = inShare(mv.From, m.cfg.NFSRoot, m.cfg.Roots(false).Extras) &&
				(inShare(mv.To, m.p.Arrivals, m.p.Extras) || intoVersion(u, staged, mv.To))
		case MoveLegacy:
			ok = inShare(mv.From, old...) && Within(filepath.Join(m.Dir, "legacy"), mv.To)
		}
		if !ok {
			return fmt.Errorf("the %s move of %s to %s leaves what such a move may touch", mv.Kind, mv.From, mv.To)
		}
	}
	if publish != 1 {
		return fmt.Errorf("the plan publishes the item %d times", publish)
	}
	for _, v := range u.DB.Versions {
		if !ValidID(v.VersionID) || filepath.Clean(v.Dir) != VersionDir(u.ItemDir, v.VersionID) {
			return fmt.Errorf("the plan puts version %s at %s, and the path rules at %s", v.VersionID, v.Dir,
				VersionDir(u.ItemDir, v.VersionID))
		}
	}
	// An original the database is to find in the record is one a move puts
	// there.
	moved := map[string]bool{}
	for _, mv := range u.Moves {
		if (mv.Kind == MoveOriginal || mv.Kind == MoveLink) && intoVersion(u, staged, mv.To) {
			moved[published(u, staged, mv.To)] = true
		}
	}
	for _, s := range u.DB.Sources {
		if s.ArrivalPath != nil && m.p.InRecord(*s.ArrivalPath) && !moved[filepath.Clean(*s.ArrivalPath)] {
			return fmt.Errorf("the plan has source %s's original at %s, where no move of it goes", s.SourceID, *s.ArrivalPath)
		}
	}
	for _, a := range u.DB.Assets {
		if a.SourceID != nil && m.p.InRecord(a.Path) && !Within(filepath.Join(u.ItemDir, "sources"), a.Path) &&
			!moved[filepath.Clean(a.Path)] {
			return fmt.Errorf("the plan has playback row %s at %s, where no move of an original goes", a.ID, a.Path)
		}
	}
	return nil
}

// coveredOf are the episodes the sources of the plan of u cover besides the
// item, each once, in the order the plan lists them.
func coveredOf(u *Unit) []string {
	var out []string
	for _, s := range u.DB.Sources {
		for i, id := range s.Covers {
			if i > 0 && id != u.ItemID && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

// checkCovers refuses a plan whose sources cover episodes besides the item
// (db.sources[].covers) that the catalog cannot link to it: it lacks
// migration 045; a source's covers do not begin with the item; the item is
// no episode; an episode it names twice; one that is no episode of the item's
// series, in the catalog; one with a file of its own, which wins; one another
// episode's file covers already.
func (m *Migration) checkCovers(ctx context.Context, u *Unit) error {
	for _, s := range u.DB.Sources {
		if len(s.Covers) > 0 && s.Covers[0] != u.ItemID {
			return fmt.Errorf("source %s covers %v, which do not begin with the item", s.SourceID, s.Covers)
		}
		seen := map[string]bool{}
		for _, id := range s.Covers {
			if seen[id] {
				return fmt.Errorf("source %s covers episode %s twice", s.SourceID, id)
			}
			seen[id] = true
		}
	}
	covered := coveredOf(u)
	if len(covered) == 0 {
		return nil
	}
	if ok, err := CoversReady(ctx, m.pool); err != nil {
		return err
	} else if !ok {
		return errors.New("its file covers other episodes, and migration 045 (db/migrations/045_multi_episode_files.sql) " +
			"is not applied: adopt it once it is")
	}
	holder, err := PlaceOf(ctx, m.pool, u.ItemID)
	if err != nil {
		return err
	}
	if holder.Type != "episode" {
		return fmt.Errorf("a %s covers no episodes", holder.Type)
	}
	for _, id := range covered {
		pl, err := PlaceOf(ctx, m.pool, id)
		switch {
		case errors.Is(err, ErrNoItem):
			return fmt.Errorf("its file covers episode %s, which the catalog does not hold", id)
		case err != nil:
			return fmt.Errorf("its file covers episode %s: %w", id, err)
		case pl.Type != "episode" || pl.SeriesID != holder.SeriesID:
			return fmt.Errorf("its file covers %s, which is no episode of its series", id)
		}
		var file bool
		if err := m.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets WHERE item_id = $1
			AND COALESCE(kind, 'primary') <> 'trailer')`, id).Scan(&file); err != nil {
			return err
		}
		if file {
			return fmt.Errorf("its file covers episode %s, which has a file of its own, which wins: stage it again", id)
		}
		if by, err := HolderOf(ctx, m.pool, id); err != nil {
			return err
		} else if by != "" && by != u.ItemID {
			return fmt.Errorf("its file covers episode %s, which the file of episode %s covers already", id, by)
		}
	}
	return nil
}

// intoVersion reports whether a plan of u may move an original to to: into
// the folder of one of its versions, the staged one (under staged) or the
// item's, directly, named as the library names an original.
func intoVersion(u *Unit, staged, to string) bool {
	if !IsOriginalName(filepath.Base(to)) {
		return false
	}
	for _, base := range []string{u.ItemDir, staged} {
		vid, ok := VersionFolderOf(base, to)
		if !ok {
			continue
		}
		for _, v := range u.DB.Versions {
			if v.VersionID == vid {
				return true
			}
		}
	}
	return false
}

// published is where a file a plan of u moves to to lies once the item is
// published: in the item's folder for one moved into its staged records,
// to itself otherwise.
func published(u *Unit, staged, to string) string {
	to = filepath.Clean(to)
	if rel, err := filepath.Rel(staged, to); err == nil && Within(staged, to) {
		return filepath.Join(filepath.Clean(u.ItemDir), rel)
	}
	return to
}

// stale says which guard of the plan does not hold any more; "" when they
// all do.
func (m *Migration) stale(u *Unit) (string, error) {
	var packages []string
	var old string
	for _, mv := range u.Moves {
		switch {
		case mv.Kind == MovePackage:
			packages = append(packages, mv.From)
		case mv.Kind == MoveLegacy && old == "" && filepath.Base(mv.From) == u.ItemID:
			old = mv.From
		}
	}
	if len(packages) > 0 || u.Guards.ListingSha256 != nil {
		got, err := ListingSHA256(packages)
		if err != nil {
			return "", err
		}
		if u.Guards.ListingSha256 == nil || got != *u.Guards.ListingSha256 {
			return fmt.Sprintf("the package files are not the ones staged (their listing is %s, the plan's %s)", got,
				deref(u.Guards.ListingSha256)), nil
		}
	}
	if u.Guards.ManifestSha256 != nil {
		if old == "" {
			return "the plan names a manifest, and no old package folder", nil
		}
		got, _, err := SHA256File(filepath.Join(old, "manifest.json"))
		if err != nil {
			return "", err
		}
		if "sha256:"+got != *u.Guards.ManifestSha256 {
			return "the old package's manifest.json changed since it was staged", nil
		}
	}
	if u.Guards.CompleteMtime != nil {
		if old == "" {
			return "the plan names a .complete, and no old package folder", nil
		}
		got, err := MtimeOf(filepath.Join(old, ".complete"))
		if err != nil {
			return "", err
		}
		if !sameMtime(got, *u.Guards.CompleteMtime) {
			return fmt.Sprintf("the old package's .complete is of %s, and the plan's of %s", got, *u.Guards.CompleteMtime), nil
		}
	}
	return "", nil
}

// busyItem says why the pipeline works on the item, which an adopt must not
// move under it: its transcode runs, or one finished and its package waits
// for the packager, which the moves would take its handoff from; its take-in
// waits or runs, which moves its original; or an extra of it is in its
// packaging. "" when nothing works on it.
func busyItem(ctx context.Context, q Querier, itemID string) (string, error) {
	var title, extra bool
	err := q.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps t WHERE t.item_id = $1 AND t.step = 'transcode'
			AND (t.status = 'in_progress' OR (t.status IN ('done', 'not_applicable', 'skipped')
			  AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p WHERE p.item_id = t.item_id AND p.step = 'package'
			              AND (p.status IN ('pending', 'in_progress') OR (p.status = 'failed' AND p.nextretryat IS NOT NULL))
			              AND NOT `+store.OnlySaysAWaitSQL("p")+`))))
		OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps k WHERE k.item_id = $1 AND k.step = 'takein'
			AND (k.status IN ('pending', 'in_progress') OR (k.status = 'failed' AND k.nextretryat IS NOT NULL))),
		EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras x WHERE x.item_id = $1 AND x.removedat IS NULL
			AND x.state IN ('transcoding', 'transcoded', 'packaging'))`, itemID).Scan(&title, &extra)
	switch {
	case err != nil:
		return "", err
	case title:
		return "the pipeline works on it: its transcode runs, or its package or its take-in waits for the packager; " +
			"pause the transcoder and let the packager finish", nil
	case extra:
		return "the pipeline works on one of its extras: pause the transcoder and let the packager finish", nil
	}
	return "", nil
}

// unitBefore is what an adoption changes in the database, as it was: what a
// revert puts back.
type unitBefore struct {
	Item      json.RawMessage   `json:"item"`              // recordedat, libraryprojectedat, modifiedat
	Assets    []json.RawMessage `json:"assets"`            // every playback row of the item
	Subtitles []json.RawMessage `json:"subtitles"`         // the subtitle rows the plan points elsewhere
	Extras    []json.RawMessage `json:"extras"`            // the extras the plan records
	Sources   []json.RawMessage `json:"sources"`           // the plan's sources the catalog held already
	Versions  []string          `json:"versions"`          // the versions the adoption makes
	NewIDs    []string          `json:"sourceIds"`         // every source the adoption writes
	Covered   []json.RawMessage `json:"covered,omitempty"` // the episodes its file covers: id, coveredby
	// the item's font rows (migration 053), which the adoption writes again
	// from the package it plays (SyncStyled); null of a catalog without them
	Fonts []json.RawMessage `json:"fonts,omitempty"`
}

// snapshot reads what the adoption of u changes, as it is.
func (m *Migration) snapshot(ctx context.Context, tx pgx.Tx, u *Unit) (*unitBefore, error) {
	b := &unitBefore{}
	if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('recordedat', recordedat, 'libraryprojectedat', libraryprojectedat,
			'modifiedat', modifiedat) FROM com_nalet_katalog_items WHERE id = $1`, u.ItemID).Scan(&b.Item); err != nil {
		return nil, err
	}
	rows := func(dst *[]json.RawMessage, sql string, args ...any) error {
		r, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var row json.RawMessage
			if err := r.Scan(&row); err != nil {
				return err
			}
			*dst = append(*dst, row)
		}
		return r.Err()
	}
	var subtitles, extras, sources []string
	for _, s := range u.DB.Subtitles {
		subtitles = append(subtitles, s.ID)
	}
	for _, x := range u.DB.Extras {
		extras = append(extras, x.ID)
	}
	for _, s := range u.DB.Sources {
		sources = append(sources, s.SourceID)
	}
	for _, v := range u.DB.Versions {
		b.Versions = append(b.Versions, v.VersionID)
	}
	b.NewIDs = sources
	if err := rows(&b.Assets, `SELECT to_jsonb(a) FROM com_nalet_katalog_playbackassets a WHERE a.item_id = $1 ORDER BY a.id`,
		u.ItemID); err != nil {
		return nil, err
	}
	if err := rows(&b.Subtitles, `SELECT to_jsonb(s) FROM com_nalet_katalog_subtitleassets s WHERE s.id = ANY($1) ORDER BY s.id`,
		subtitles); err != nil {
		return nil, err
	}
	if err := rows(&b.Extras, `SELECT to_jsonb(x) FROM com_nalet_katalog_itemextras x WHERE x.id = ANY($1) ORDER BY x.id`,
		extras); err != nil {
		return nil, err
	}
	if err := rows(&b.Sources, `SELECT to_jsonb(s) FROM com_nalet_katalog_itemsources s WHERE s.id = ANY($1) ORDER BY s.id`,
		sources); err != nil {
		return nil, err
	}
	if covered := coveredOf(u); len(covered) > 0 {
		if err := rows(&b.Covered, `SELECT jsonb_build_object('id', i.id, 'coveredby', to_jsonb(i)->'coveredby')
			FROM com_nalet_katalog_items i WHERE i.id = ANY($1) ORDER BY i.id`, covered); err != nil {
			return nil, err
		}
	}
	if ready, err := StyledReady(ctx, tx); err != nil {
		return nil, err
	} else if ready {
		if err := rows(&b.Fonts, `SELECT to_jsonb(f) FROM com_nalet_katalog_fontassets f WHERE f.item_id = $1 ORDER BY f.id`,
			u.ItemID); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// goneEvent is the original-deleted event of a source gone before the
// library recorded it: its moment the plan's, so that an adoption done
// again names it the same.
type goneEvent struct {
	source string
	ev     Event
}

// goneBefore records, in the published item folder, the original-deleted
// event of each source whose original was gone before the library was
// recorded (no arrival, a record): nothing was measured of it, so nothing
// is accepted.
func (m *Migration) goneBefore(u *Unit) ([]goneEvent, error) {
	at, err := time.Parse(time.RFC3339, u.DB.RecordedAt)
	if err != nil {
		return nil, fmt.Errorf("the plan's recordedAt %q: %w", u.DB.RecordedAt, err)
	}
	var out []goneEvent
	for _, s := range u.DB.Sources {
		if s.ArrivalPath != nil || s.RecordDir == nil {
			continue
		}
		vid := ""
		for _, v := range u.DB.Versions {
			if slices.Contains(v.SourceIDs, s.SourceID) {
				vid = v.VersionID
			}
		}
		if vid == "" {
			return nil, fmt.Errorf("source %s was gone before the library, and no version of the plan holds it", s.SourceID)
		}
		reason := GoneBefore
		ev := Event{ID: IDOf("original-deleted:" + s.SourceID), At: at.Truncate(time.Second), By: MigratedBy,
			Kind: EventOriginalDeleted, VersionID: vid, SourceID: s.SourceID, Reason: &reason, Accepted: []string{}}
		if _, err := WriteEvent(u.ItemDir, ev); err != nil {
			return nil, err
		}
		out = append(out, goneEvent{source: s.SourceID, ev: ev})
	}
	return out, nil
}

// placesOf are where the original of the source s of the unit u arrived, as far
// as its plan says: its place outside the record, its place among the arrivals,
// and where the move that puts it into the record takes it from.
func (m *Migration) placesOf(u *Unit, s UnitSource) []string {
	out := m.p.placesOf(&Source{ArrivalPath: s.ArrivalPath, LibraryPath: s.LibraryPath})
	if s.ArrivalPath == nil {
		return out
	}
	staged := filepath.Join(m.Dir, "staged", u.ItemID, "item")
	for _, mv := range u.Moves {
		if (mv.Kind == MoveOriginal || mv.Kind == MoveLink) && published(u, staged, mv.To) == filepath.Clean(*s.ArrivalPath) {
			out = append(out, mv.From)
		}
	}
	return out
}

// apply is the adoption's database change, in tx: the sources, the
// versions, the playback rows (the packaged one as packaging-complete writes
// it from package.json, the others of the item gone), the subtitle rows'
// paths (their defaults kept), the extras recorded, and the episodes the
// item's file covers besides it linked to it (Link: their steps of a file do
// not apply, and they and the item are marked changed, so that the item is
// projected again, numbered up to the last of them). recordItem records the
// item after.
func (m *Migration) apply(ctx context.Context, tx pgx.Tx, u *Unit, gone []goneEvent) error {
	// the title's row before its package step, which its versions lock
	if err := LockTitleRow(ctx, tx, u.ItemID); err != nil {
		return err
	}
	goneOf := map[string]Event{}
	for _, g := range gone {
		goneOf[g.source] = g.ev
	}
	now := m.now().UTC()
	for _, s := range u.DB.Sources {
		sidecars, err := json.Marshal(nonNilSidecars(s.Sidecars))
		if err != nil {
			return err
		}
		state, retireID, retireAt, deletedAt, deletedBy, lost := SourcePresent, (*string)(nil), (*time.Time)(nil),
			(*time.Time)(nil), (*string)(nil), (*string)(nil)
		if ev, ok := goneOf[s.SourceID]; ok {
			by, none := MigratedBy, "[]"
			state, retireID, retireAt, deletedAt, deletedBy, lost = SourceDeleted, &ev.ID, &ev.At, &now, &by, &none
		}
		// A source with a version keeps no name it arrived under: its name is
		// the library's, and the place it had among the arrivals goes.
		var recorded *time.Time
		filename, libraryPath := s.Filename, s.LibraryPath
		if s.RecordDir != nil {
			recorded = &now
			if !IsOriginalName(filename) {
				filename = OriginalName(filename, 0)
			}
			libraryPath = nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, librarypath,
				sizebytes, qh1, state, recordedat, recorddir, sidecars, retireeventid, retireeventat, deletedat, deletedby, lost)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb)
			ON CONFLICT (id) DO UPDATE SET item_id = EXCLUDED.item_id, filename = EXCLUDED.filename,
				arrivalpath = EXCLUDED.arrivalpath, librarypath = EXCLUDED.librarypath, sizebytes = EXCLUDED.sizebytes,
				qh1 = EXCLUDED.qh1, state = EXCLUDED.state, recordedat = EXCLUDED.recordedat, recorddir = EXCLUDED.recorddir,
				sidecars = EXCLUDED.sidecars, retireeventid = EXCLUDED.retireeventid, retireeventat = EXCLUDED.retireeventat,
				deletedat = EXCLUDED.deletedat, deletedby = EXCLUDED.deletedby, lost = EXCLUDED.lost, error = NULL,
				modifiedat = now()`,
			s.SourceID, u.ItemID, filename, s.ArrivalPath, libraryPath, s.SizeBytes, s.QH1, state, recorded, s.RecordDir,
			sidecars, retireID, retireAt, deletedAt, deletedBy, lost); err != nil {
			return fmt.Errorf("source %s: %w", s.SourceID, err)
		}
		if err := m.p.KeepFolder(ctx, tx, s.SourceID, false, m.placesOf(u, s)...); err != nil {
			return fmt.Errorf("source %s: its folder: %w", s.SourceID, err)
		}
		// a read of the closed captions of another file than the one it is
		// now is no read of it
		size := s.SizeBytes
		if err := forgetCaptions(ctx, tx, s.SourceID, &size, s.QH1); err != nil {
			return fmt.Errorf("source %s: %w", s.SourceID, err)
		}
	}
	for _, v := range u.DB.Versions {
		if v.PackageID == "" {
			// Nothing packaged it: taken in, its original in its folder.
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, dir,
					verifiedat, verifiedlevel)
				VALUES ($1, $2, $3, 'taken', $4, $5::timestamptz, $6)`,
				v.VersionID, u.ItemID, v.SourceIDs, v.Dir, v.VerifiedAt, v.VerifiedLevel); err != nil {
				if IsTakenRefused(err) {
					return fmt.Errorf("version %s is taken in, its original and no package, and migration 044 "+
						"(db/migrations/044_library_takein.sql) is not applied: adopt it once it is", v.VersionID)
				}
				return fmt.Errorf("version %s: %w", v.VersionID, err)
			}
			continue
		}
		completed, err := time.Parse(time.RFC3339, v.CompletedAt)
		if err != nil {
			return fmt.Errorf("version %s's completedAt %q: %w", v.VersionID, v.CompletedAt, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir,
				completedat, verifiedat, verifiedlevel)
			VALUES ($1, $2, $3, 'complete', $4, $5, $6, $7::timestamptz, $8)`,
			v.VersionID, u.ItemID, v.SourceIDs, v.PackageID, v.Dir, completed, v.VerifiedAt, v.VerifiedLevel); err != nil {
			return fmt.Errorf("version %s: %w", v.VersionID, err)
		}
	}
	keep := []string{}
	// the package the title plays once adopted, as its record says: its
	// styled originals and fonts are registered once its subtitles' rows name
	// their files there (SyncStyled)
	type played struct {
		root, versionID string
		pkg             map[string]any
	}
	var plays []played
	for _, a := range u.DB.Assets {
		keep = append(keep, a.ID)
		var tag interface{ RowsAffected() int64 }
		var err error
		switch {
		case a.VersionID != nil:
			b, rerr := storage.ReadFile(a.Path)
			if rerr != nil {
				return fmt.Errorf("the packaged row %s: %w", a.ID, rerr)
			}
			var pkg map[string]any
			dec := json.NewDecoder(strings.NewReader(string(b)))
			dec.UseNumber()
			if err := dec.Decode(&pkg); err != nil {
				return fmt.Errorf("%s: %w", a.Path, err)
			}
			r := PackagedRowOf(pkg)
			plays = append(plays, played{root: filepath.Dir(a.Path), versionID: *a.VersionID, pkg: pkg})
			tag, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET path = $3, versionid = $4, kind = 'packaged',
					isprimary = false, codec = $5, resolution = $6, bitratekbps = $7, sizebytes = $8, audiocodec = $9,
					audiolanguage = $10, audiochannels = $11, audiobitratekbps = $12, audiotrackcount = $13,
					subtitletrackcount = $14, durationms = $15
				WHERE id = $1 AND item_id = $2`, a.ID, u.ItemID, a.Path, *a.VersionID, r.Codec, r.Resolution, r.BitrateKbps,
				r.SizeBytes, r.AudioCodec, r.AudioLanguage, r.AudioChannels, r.AudioBitrateKbps, r.AudioTracks, r.SubtitleTracks,
				r.DurationMs)
		case Within(filepath.Join(u.ItemDir, "sources"), a.Path):
			// the original gone before: its row is a retired one
			tag, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET path = $3, sourceid = $4, kind = 'original',
					isprimary = false WHERE id = $1 AND item_id = $2`, a.ID, u.ItemID, a.Path, a.SourceID)
		case a.Probed != nil:
			// the original in its version's folder, and what its source's
			// record probed of it — and its size, the source's: the row says
			// what a rebuild would
			tag, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets a SET path = $3, sourceid = $4::varchar, codec = $5,
					resolution = $6, bitratekbps = $7, durationms = $8,
					sizebytes = COALESCE((SELECT s.sizebytes FROM com_nalet_katalog_itemsources s WHERE s.id = $4::varchar), a.sizebytes)
				WHERE a.id = $1 AND a.item_id = $2`, a.ID, u.ItemID, a.Path, a.SourceID, a.Probed.Codec, a.Probed.Resolution,
				a.Probed.BitrateKbps, a.Probed.DurationMs)
		default:
			// the original in its version's folder, the size its source
			// records
			tag, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets a SET path = $3, sourceid = $4::varchar,
					sizebytes = COALESCE((SELECT s.sizebytes FROM com_nalet_katalog_itemsources s WHERE s.id = $4::varchar), a.sizebytes)
				WHERE a.id = $1 AND a.item_id = $2`, a.ID, u.ItemID, a.Path, a.SourceID)
		}
		if err != nil {
			return fmt.Errorf("playback row %s: %w", a.ID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("playback row %s is no row of the item", a.ID)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND kind = 'packaged'
		AND id <> ALL($2)`, u.ItemID, keep); err != nil {
		return err
	}
	for _, s := range u.DB.Subtitles {
		tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_subtitleassets SET path = $3 WHERE id = $1 AND item_id = $2`,
			s.ID, u.ItemID, s.Path)
		if err != nil {
			return fmt.Errorf("subtitle row %s: %w", s.ID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("subtitle row %s is no row of the item", s.ID)
		}
	}
	// never a reason for the title not to be adopted: what of them the
	// catalog cannot keep is left out and logged
	for _, p := range plays {
		KeepStyled(ctx, tx, u.ItemID, p.root, p.versionID, p.pkg)
	}
	for _, x := range u.DB.Extras {
		var err error
		if x.Dir != nil {
			_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_itemextras SET packagepath = $3, recordpath = $3, packageid = $4,
					recordedat = now(), sourcepath = $5, modifiedat = now()
				WHERE id = $1 AND item_id = $2`, x.ID, u.ItemID, *x.Dir, x.PackageID, x.SourcePath)
		} else {
			_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_itemextras SET sourcepath = $3, modifiedat = now()
				WHERE id = $1 AND item_id = $2`, x.ID, u.ItemID, x.SourcePath)
		}
		if err != nil {
			return fmt.Errorf("extra %s: %w", x.ID, err)
		}
	}
	for _, id := range coveredOf(u) {
		if _, err := Link(ctx, tx, u.ItemID, id); err != nil {
			return fmt.Errorf("episode %s, which its file covers: %w", id, err)
		}
	}
	return nil
}

// unprojection is what a projection the adoption wrote replaced, which an
// undo or a revert puts back: the staged metadata.json, and the images the
// projection added beside the staged ones.
type unprojection struct {
	Metadata []byte   `json:"metadata"`
	Images   []string `json:"images"`
}

// recordItem records the item in tx (recordedat), and its projection: the
// staged metadata.json reflects the item as the export had it, to the
// second. When the item's modifiedat says otherwise (the adoption's own
// extras marked it changed, or it changed since the stage), its projection
// is written again, as the projector writes it, from the catalog as tx
// leaves it; it answers what that replaced. libraryprojectedat is the
// modifiedat the projection on storage reflects.
func (m *Migration) recordItem(ctx context.Context, tx pgx.Tx, u *Unit) (*unprojection, error) {
	recorded, err := time.Parse(time.RFC3339, u.DB.RecordedAt)
	if err != nil {
		return nil, fmt.Errorf("the plan's recordedAt %q: %w", u.DB.RecordedAt, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET recordedat = $2 WHERE id = $1`, u.ItemID, recorded); err != nil {
		return nil, err
	}
	var modified *time.Time
	var stale bool
	if err := tx.QueryRow(ctx, `SELECT modifiedat, $2::text IS NULL OR modifiedat IS NULL
			OR date_trunc('second', modifiedat) <> ($2::timestamptz AT TIME ZONE 'UTC')
		FROM com_nalet_katalog_items WHERE id = $1`, u.ItemID, u.DB.ProjectedDatabaseUpdatedAt).Scan(&modified, &stale); err != nil {
		return nil, err
	}
	var undo *unprojection
	if stale {
		staged, err := storage.ReadFile(filepath.Join(u.ItemDir, "metadata.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		pj := NewProjector(m.pool, m.cfg)
		pj.now = m.now
		pr, err := pj.projectItem(ctx, tx, u.ItemID)
		if err != nil {
			return nil, fmt.Errorf("its projection: %w", err)
		}
		if pr == nil {
			return nil, fmt.Errorf("its projection: %s holds no item.json", u.ItemDir)
		}
		undo = &unprojection{Metadata: staged, Images: pr.images}
		modified = pr.modified
	}
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET libraryprojectedat = COALESCE($2::timestamp, '-infinity')
		WHERE id = $1`, u.ItemID, modified)
	return undo, err
}

// unproject puts back in the item folder dir what a projection of the
// adoption replaced.
func unproject(dir string, un *unprojection) error {
	md := filepath.Join(dir, "metadata.json")
	if un.Metadata == nil {
		if err := storage.Remove(md); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if err := WriteFile(md, un.Metadata); err != nil {
		return err
	}
	for _, name := range un.Images {
		if err := storage.Remove(filepath.Join(dir, "metadata", name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// unprojectionOf is what the projection entry of entries says it replaced;
// nil when they hold none.
func unprojectionOf(entries []JournalEntry) *unprojection {
	for _, e := range entries {
		if e.Op == OpProjection && e.State == StateDone {
			var un unprojection
			if json.Unmarshal(e.Before, &un) == nil {
				return &un
			}
		}
	}
	return nil
}

func nonNilSidecars(s []mappedSidecar) []mappedSidecar {
	if s == nil {
		return []mappedSidecar{}
	}
	return s
}

// adoptPeople puts the staged people in place, after the items: those whose
// folder the library does not hold already (the projector's, else). A
// person's projection reflects them as the export had them, to the second
// (its databaseUpdatedAt): unchanged since, the person is projected as they
// are, and the projector leaves them; else it writes them again. It answers
// how many it put.
func (m *Migration) adoptPeople(ctx context.Context, j *Journal) (int, error) {
	entries, err := storage.ReadDir(filepath.Join(m.Dir, "staged-people"))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		pid := e.Name()
		if !e.IsDir() || !ValidID(pid) {
			continue
		}
		from, to := filepath.Join(m.Dir, "staged-people", pid), m.p.PersonDir(pid)
		if _, err := storage.Lstat(to); err == nil {
			continue
		}
		var updated *string
		if b, err := storage.ReadFile(filepath.Join(from, "person.json")); err == nil {
			if d, err := DecodeDoc(b); err == nil {
				if v, ok := d.Get("databaseUpdatedAt"); ok {
					if s, ok := v.(string); ok {
						updated = &s
					}
				}
			}
		}
		var before json.RawMessage
		err := m.pool.QueryRow(ctx, `SELECT jsonb_build_object('libraryprojectedat', libraryprojectedat)
			FROM com_nalet_katalog_people WHERE id = $1`, pid).Scan(&before)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return n, err
		}
		if err := renameInto(from, to); err != nil {
			return n, fmt.Errorf("person %s: %w", pid, err)
		}
		if err := j.Add(JournalEntry{ItemID: pid, Op: OpMove, Kind: "person", From: from, To: to, Before: before,
			State: StateDone}); err != nil {
			return n, err
		}
		if updated != nil {
			if _, err := m.pool.Exec(ctx, `UPDATE com_nalet_katalog_people SET libraryprojectedat =
					CASE WHEN date_trunc('second', modifiedat) = $2::timestamptz THEN modifiedat ELSE $2::timestamptz END
				WHERE id = $1`, pid, *updated); err != nil {
				return n, fmt.Errorf("person %s: %w", pid, err)
			}
		}
		if err := j.Add(JournalEntry{ItemID: pid, Op: OpUnit, Kind: "person", State: StateAdopted}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Revert reverts the run's adopted units, those of only when it names any,
// the last adopted first; and the people it put in place, once none of its
// units is adopted any more.
func (m *Migration) Revert(ctx context.Context, only []string) (MigrationReport, error) {
	rep := MigrationReport{Run: m.Run, Units: []UnitResult{}}
	ctx, release, err := m.lock(ctx)
	if err != nil {
		return rep, err
	}
	defer release()
	units, j, err := m.open(ctx)
	if err != nil {
		return rep, err
	}
	defer j.Close()
	byID := map[string]*Unit{}
	for _, u := range units {
		byID[u.ItemID] = u
	}
	items := j.items()
	type adopted struct {
		id  string
		seq int64
	}
	var order []adopted
	for id, ij := range items {
		if a := ij.adoption(); a != nil && byID[id] != nil {
			order = append(order, adopted{id, a.unit.Seq})
		}
	}
	sort.Slice(order, func(i, k int) bool { return order[i].seq > order[k].seq })
	left := 0
	for _, a := range order {
		if len(only) > 0 && !slices.Contains(only, a.id) {
			left++
			continue
		}
		if ctx.Err() != nil {
			rep.Stopped = "the caller went away: the units left are not reverted"
			return rep, nil
		}
		if err := dblock.Lost(ctx); err != nil {
			rep.Stopped = "the run's lock is lost: the units left are not reverted"
			return rep, err
		}
		res := m.revertUnit(context.WithoutCancel(ctx), j, items[a.id], byID[a.id])
		if res.State != StateReverted {
			left++
		}
		rep.add(res)
	}
	if left == 0 && len(only) == 0 {
		if err := dblock.Lost(ctx); err != nil {
			rep.Stopped = "the run's lock is lost: the people are not reverted"
			return rep, err
		}
		n, err := m.revertPeople(context.WithoutCancel(ctx), j, items)
		rep.People = n
		if err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// revertUnit reverts the adoption of one unit.
func (m *Migration) revertUnit(ctx context.Context, j *Journal, ij *itemJournal, u *Unit) UnitResult {
	res := UnitResult{ItemID: u.ItemID, Type: u.Type}
	end := func(state, reason string) UnitResult {
		res.State, res.Reason = state, reason
		if state != StateReverted {
			// A refused revert leaves the unit adopted, and a failed one
			// what it reverted journaled: the next revert goes on with it.
			return res
		}
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpUnit, State: state, Reason: reason}); err != nil {
			res.State, res.Reason = StateFailed, "reverted; and the journal could not say so: "+err.Error()
		}
		return res
	}
	a := ij.adoption()
	dbEntry := a.db(StateDone)
	if dbEntry == nil {
		return end(StateRefused, "the journal does not hold the database as it was before the adoption")
	}
	var before unitBefore
	if err := json.Unmarshal(dbEntry.Before, &before); err != nil {
		return end(StateRefused, "the journal's database before the adoption cannot be read: "+err.Error())
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return end(StateRefused, err.Error())
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := LockItem(ctx, tx, u.ItemID); err != nil {
		return end(StateRefused, err.Error())
	}
	g, err := m.canRevert(ctx, tx, u, a, &before, ij.open)
	if err != nil {
		return end(StateRefused, err.Error())
	}
	if g.why != "" {
		return end(StateRefused, g.why)
	}
	// what the answer names, of the tries before this one too
	var notes []string
	journaled := map[string]bool{} // the moves undone, by their To, the journal says so of
	for _, e := range ij.open {
		if e.Op == OpNote {
			notes = append(notes, e.Reason)
		}
		if e.Op == OpMove && e.State == StateReverted {
			journaled[e.From] = true
		}
	}
	moves := a.moves(StateDone)
	var back []Move
	for _, e := range moves {
		back = append(back, Move{Kind: e.Kind, From: e.From, To: e.To})
	}
	for _, note := range g.notes {
		if slices.Contains(notes, note) {
			continue
		}
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpNote, State: StateReverted, Reason: note}); err != nil {
			return end(StateFailed, err.Error())
		}
		notes = append(notes, note)
	}
	if g.since != "" {
		if err := renameInto(u.ItemDir, g.since); err != nil {
			return end(StateFailed, fmt.Sprintf("what was written into %s since cannot be kept aside: %v", u.ItemDir, err))
		}
	} else if g.again {
		removeEmpty(u.ItemDir)
	}
	if g.over {
		m.prune(back, true)
		return end(StateReverted, strings.Join(notes, "; "))
	}
	// The events of what the revert undoes, which the records going back
	// to staging must not say: the adoption's of the originals gone before,
	// the retire job's of the originals it puts back.
	for _, dir := range g.events {
		if err := storage.RemoveAll(dir); err != nil {
			return end(StateFailed, fmt.Sprintf("the event %s cannot be deleted: %v", dir, err))
		}
		_ = storage.Remove(filepath.Dir(dir)) // events/, when it was the last
	}
	revertStep(backEvents, g.folder)
	if un := unprojectionOf(a.entries); un != nil {
		if err := unproject(g.folder, un); err != nil {
			return end(StateFailed, "its staged metadata.json cannot be put back: "+err.Error())
		}
	}
	for _, r := range g.restore {
		if err := renameInto(r.From, r.To); err != nil {
			return end(StateFailed, fmt.Sprintf("not put back: in the trash: %s; its place: %s; %v", r.From, r.To, err))
		}
		revertStep(backRestored, r.To)
		if err := j.Add(JournalEntry{ItemID: u.ItemID, Op: OpMove, Kind: r.Kind, From: r.From, To: r.To, State: StateRestored}); err != nil {
			return end(StateFailed, err.Error())
		}
	}
	for _, a := range g.asides { // the folders they lay in, once empty
		a.clean()
	}
	revertStep(backCleaned, g.folder)
	for i := len(moves) - 1; i >= 0; i-- {
		mv := moves[i]
		if _, err := storage.Lstat(mv.To); NotThere(err) {
			// undone by a try that stopped, or nothing of it is left (goingBack.nowhere)
			_, err := storage.Lstat(mv.From)
			if err == nil || g.nowhere[mv.To] {
				if !journaled[mv.To] {
					if err := j.Add(undoneMove(u, mv)); err != nil {
						return end(StateFailed, err.Error())
					}
				}
				continue
			}
		}
		// a link's second name goes; its first, were it removed since, gets
		// the file back by the rename
		ok, err := unlinked(Move{Kind: mv.Kind, From: mv.From, To: mv.To})
		if err == nil && !ok {
			err = renameInto(mv.To, mv.From)
		}
		if err != nil {
			return end(StateFailed, fmt.Sprintf("the %s move of %s back to %s: %v; revert again once it is put right",
				mv.Kind, mv.To, mv.From, err))
		}
		revertStep(backMoved, mv.From)
		if err := j.Add(undoneMove(u, mv)); err != nil {
			return end(StateFailed, err.Error())
		}
		revertStep(backJournaled, mv.From)
	}
	if err := m.restore(ctx, tx, u, &before, g.gone); err != nil {
		return end(StateFailed, "the database: "+err.Error()+"; revert again")
	}
	revertStep(backDatabase, g.folder)
	if err := tx.Commit(ctx); err != nil {
		return end(StateFailed, "the database: "+err.Error()+"; revert again")
	}
	revertStep(backCommitted, g.folder)
	_ = j.Add(JournalEntry{ItemID: u.ItemID, Op: OpDB, State: StateReverted})
	m.prune(back, true)
	revertStep(backPruned, g.folder)
	return end(StateReverted, strings.Join(notes, "; "))
}

// undoneMove is the journal's entry of the move mv of an adoption, reverted.
func undoneMove(u *Unit, mv JournalEntry) JournalEntry {
	return JournalEntry{ItemID: u.ItemID, Op: OpMove, Kind: mv.Kind, From: mv.To, To: mv.From, State: StateReverted}
}

// trashEmpty is what noTrash says of a trash that holds nothing, as one not mounted.
const trashEmpty = ", which is empty:"

// trashGrace is from when on the purge may have deleted an original from the trash that
// went into the folder of the day of moved, its deletion noted at noted: once grace is
// over after both (purge, purgeTrash). With a grace of 0 it was unlinked as it was noted.
func trashGrace(moved, noted time.Time, grace time.Duration) time.Time {
	if grace == 0 {
		return noted
	}
	day := moved.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if noted.After(day) {
		day = noted
	}
	return day.Add(grace)
}

// noTrash says why what, the original o or a file that came with it, whose deletion is
// noted and which is not found wherever its files may lie, does not come back. It was
// deleted for good only where all of that was looked at, and the trash's grace is over;
// looked is false where a disk did not let it be.
func (m *Migration) noTrash(what string, o wasOriginal) (why string, looked bool) {
	trash := m.p.TrashTop()
	some, err := HoldsSome(trash)
	if err != nil {
		return fmt.Sprintf("whether %s is in the trash cannot be told: %v", what, err), false
	}
	for _, dir := range o.aside.trashes() {
		beside, err := besideOf(dir)
		if err == nil && beside != "" {
			_, err = storage.Lstat(beside)
		}
		if err != nil {
			return fmt.Sprintf("whether %s is in the trash cannot be told: it went to %s: %v", what, beside, err), false
		}
	}
	switch {
	case !o.lay:
		return fmt.Sprintf("%s is in no trash: it was not there any more when its deletion was noted", what), true
	case !some && (o.over || o.extra == ""):
		return fmt.Sprintf("%s is not in the trash%s it was deleted for good, or the disk of %s is away", what, trashEmpty, trash), true
	case !o.over:
		noted, until := "not recorded", "not known"
		if o.at != nil {
			noted, until = o.at.UTC().Format(time.RFC3339), o.until.UTC().Format(time.RFC3339)
		}
		why = fmt.Sprintf("%s: expected in the trash: %s; found: no; deleted: %s; the trash's grace ends: %s", what,
			orElse(o.aside.trash, trash), noted, until)
		if !some {
			why += "; the trash: empty"
		}
		return why, true
	}
	return fmt.Sprintf("%s was deleted for good: the trash's grace is over", what), true
}

// canRevert says why the adoption a of u cannot be reverted, or what a revert of it does
// beside undoing its moves: the originals the retire job deleted since come back from
// the trash first (goingBack). open are the journal's entries of a revert that stopped,
// which it goes on with, and before is the database as it was before the adoption.
func (m *Migration) canRevert(ctx context.Context, tx pgx.Tx, u *Unit, a *attempt, before *unitBefore, open []JournalEntry) (*goingBack, error) {
	g := &goingBack{}
	fails := func(err error) (*goingBack, error) { return nil, err }
	refused := func(why string) (*goingBack, error) { return &goingBack{why: why}, nil }
	var recorded *time.Time
	if err := tx.QueryRow(ctx, `SELECT recordedat FROM com_nalet_katalog_items WHERE id = $1`, u.ItemID).Scan(&recorded); errors.Is(err, pgx.ErrNoRows) {
		return refused("the catalog does not hold the item any more")
	} else if err != nil {
		return fails(err)
	}
	var versions []string
	rows, err := tx.Query(ctx, `SELECT id || ':' || state FROM com_nalet_katalog_itemversions WHERE item_id = $1 ORDER BY id`,
		u.ItemID)
	if err != nil {
		return fails(err)
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return fails(err)
		}
		versions = append(versions, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fails(err)
	}
	var want []string
	for _, v := range u.DB.Versions {
		state := VersionComplete
		if v.PackageID == "" {
			state = VersionTaken
		}
		want = append(want, v.VersionID+":"+state)
	}
	sort.Strings(want)
	moves := a.moves(StateDone)
	folder, again, err := folderNow(u)
	if err != nil {
		return fails(err)
	}
	if again {
		if other, some, err := writtenSince(u.ItemDir); err != nil {
			return fails(err)
		} else if other != "" {
			return refused(fmt.Sprintf("its folder %s went back to staging, and holds a file since: %s; take that one away, then revert again",
				u.ItemDir, other))
		} else if some {
			if g.since, err = m.sinceDir(u.ItemID); err != nil {
				return fails(err)
			}
			g.note("written into its folder %s since it went back to staging: kept in %s", u.ItemDir, g.since)
		}
		g.again = true
	}
	if len(open) > 0 && recorded == nil && len(versions) == 0 && allBack(moves, u.ItemDir, again) {
		g.over = true // the database is as it was, which is the last a revert does
		return g, nil
	}
	if !slices.Equal(versions, want) {
		return refused(fmt.Sprintf("the item changed since it was adopted: its versions are %v, and the adoption made %v",
			versions, want))
	}
	if folder == "" {
		return refused(fmt.Sprintf("its folder %s is not there", u.ItemDir))
	}
	g.folder = folder
	set, err := ReadSettings(ctx, tx)
	if err != nil {
		return fails(err)
	}
	for _, e := range open { // what a try before this one put back, by both its places
		if e.Op == OpMove && (e.State == StateReverted || e.State == StateRestored) {
			g.isBack(e.From, e.To)
		}
	}
	// what the adoption moved to to lies under the item's folder, wherever that is by now
	staged := filepath.Join(m.Dir, "staged", u.ItemID, "item")
	now := func(to string) string {
		if to = filepath.Clean(to); folder == filepath.Clean(u.ItemDir) {
			return published(u, staged, to)
		}
		return to
	}
	sources, err := querySources(ctx, tx, `SELECT `+sourceCols+` FROM com_nalet_katalog_itemsources WHERE item_id = $1 ORDER BY id`,
		u.ItemID)
	if err != nil {
		return fails(err)
	}
	planned := map[string]UnitSource{}
	for _, s := range u.DB.Sources {
		planned[s.SourceID] = s
	}
	// The event of a deletion, one a stop left half deleted by its name.
	event := func(id string, at *time.Time) error {
		dir, err := FindEvent(folder, id, EventOriginalDeleted)
		if err == nil && dir == "" && at != nil {
			dir = EventDir(folder, *at, id, EventOriginalDeleted)
			var there bool
			if there, err = lies(dir); !there {
				dir = ""
			}
		}
		if err == nil && dir != "" {
			g.events = append(g.events, dir)
		}
		return err
	}
	// The originals, by where the adoption put them: the title's (its version's folder,
	// or the arrivals), and its extras'.
	originals := map[string]wasOriginal{}
	var titles []wasOriginal
	var places []string
	for _, s := range sources {
		p, ok := planned[s.ID]
		switch {
		case !ok:
			return refused("the item was given another file since it was adopted")
		case s.State == SourceRetiring:
			return refused("its original is being retired: revert once the retire job is done with it")
		case p.ArrivalPath == nil:
			if s.State == SourceDeleted { // gone before the library: the adoption's own event goes
				var at *time.Time
				if when, err := time.Parse(time.RFC3339, u.DB.RecordedAt); err == nil {
					at = &when
				}
				if err := event(IDOf("original-deleted:"+s.ID), at); err != nil {
					return fails(err)
				}
			}
			continue
		case s.State == SourceDeleted && s.RetireEventID != nil: // of a deletion undone
			if err := event(*s.RetireEventID, s.RetireEventAt); err != nil {
				return fails(err)
			}
		}
		arrival := filepath.Clean(*p.ArrivalPath)
		o := wasOriginal{what: "its original " + arrival, size: s.SizeBytes, qh1: s.QH1, deleted: s.State == SourceDeleted,
			lay: s.TrashPath != nil, aside: asideOf(m.p, s.ID, trashNamed(s.TrashPath), arrival)}
		if s.DeletedAt != nil {
			moved := s.DeletedAt
			if s.RetireEventAt != nil {
				moved = s.RetireEventAt
			}
			o.graceOf(*moved, *s.DeletedAt, set.TrashGrace, m.now())
		}
		if o.qh1 == nil && p.SizeBytes == s.SizeBytes {
			o.qh1 = p.QH1
		}
		if p.RecordDir != nil {
			o.record = SourceDir(folder, s.ID)
		}
		originals[arrival], titles, places = o, append(titles, o), append(places, arrival)
	}
	var newer bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras WHERE item_id = $1
		AND recordedat IS NOT NULL AND NOT (id = ANY($2)))`, u.ItemID, unitExtras(u)).Scan(&newer); err != nil {
		return fails(err)
	}
	if newer {
		return refused("an extra was recorded in its folder since it was adopted")
	}
	removed := map[string]bool{} // the extras an admin removed: their folders may be deleted
	for _, x := range u.DB.Extras {
		var path, qh1 *string
		var deleted *time.Time
		var size *int64
		var gone bool
		if err := tx.QueryRow(ctx, `SELECT sourcepath, sourcedeletedat, sourcesize, sourceqh1, removedat IS NOT NULL
			FROM com_nalet_katalog_itemextras WHERE id = $1`, x.ID).Scan(&path, &deleted, &size, &qh1, &gone); err != nil {
			return fails(err)
		}
		removed[x.ID] = gone
		if x.SourcePath == nil {
			continue
		}
		// a deletion of one that was nowhere took the hash from its row (noteExtra)
		wasSize, wasQH1 := before.extraBefore(x.ID)
		place, trash := filepath.Clean(*x.SourcePath), ""
		if deleted != nil {
			trash = m.p.ExtraTrashDir(*deleted, x.ID)
		}
		o := wasOriginal{what: "the original of extra " + x.ID, extra: x.ID, removed: gone, size: -1, qh1: qh1, deleted: deleted != nil,
			lay: qh1 != nil, aside: asideOf(m.p, extraPrefix+x.ID, trash, place)}
		if deleted != nil {
			o.graceOf(*deleted, *deleted, set.TrashGrace, m.now())
		}
		if size == nil {
			size = wasSize
		}
		if size != nil {
			o.size = *size
		}
		if qh1 == nil && wasSize != nil && o.size == *wasSize {
			o.qh1 = wasQH1
		}
		originals[place], places = o, append(places, place)
	}
	if u.Type == "series" {
		if eps, _ := storage.ReadDir(filepath.Join(folder, "episodes")); len(eps) > 0 {
			return refused("its episodes are in the library: revert them first")
		}
	}
	// Every file and folder the adoption moved, asked for before the first moves back.
	moved := map[string]bool{}
	for _, mv := range moves {
		place := now(mv.To)
		o, its := originals[published(u, staged, mv.To)]
		n := len(g.restore)
		var err error
		switch {
		case its && (mv.Kind == MoveOriginal || mv.Kind == MoveLink):
			moved[published(u, staged, mv.To)] = true
			err = m.original(g, o, place, mv.From)
			if _, gone := g.gone[o.extra]; gone {
				g.lost(mv)
			}
		case mv.Kind == MoveOriginal || mv.Kind == MoveSidecar || mv.Kind == MoveLink:
			err = m.beside(g, titles, mv, place)
		default:
			err = folderBack(g, mv, place, removed)
		}
		if err != nil || g.why != "" {
			return g, err
		}
		for i := n; i < len(g.restore); i++ {
			g.restore[i].Kind = mv.Kind
			if folder != filepath.Clean(u.ItemDir) && Within(u.ItemDir, place) {
				g.restore[i].To = mv.From // the library has no folder of it any more
			}
		}
	}
	for _, place := range places {
		o := originals[place]
		if moved[place] {
			continue
		}
		if !o.deleted {
			// never moved, and no business of a revert, unless it lies in the trash, where
			// nothing would tell whose it is once its row is gone
			if there, err := lies(place); err != nil {
				return fails(err)
			} else if there {
				continue
			}
			is, _ := o.is()
			if in, err := o.aside.find(filepath.Base(place), is); err != nil {
				return fails(err)
			} else if in == "" {
				continue
			}
		}
		if err := m.original(g, o, place, ""); err != nil || g.why != "" {
			return g, err
		}
	}
	if err := registeredSince(ctx, tx, g, before); err != nil || g.why != "" {
		return g, err
	}
	for _, place := range places {
		m.leaves(g, originals[place])
	}
	return g, nil
}

// registeredSince refuses a revert that would have an extra's original at a place another
// extra was registered at since: the catalog has a file for one extra alone.
func registeredSince(ctx context.Context, tx pgx.Tx, g *goingBack, before *unitBefore) error {
	for _, b := range before.Extras {
		var was struct {
			ID   string  `json:"id"`
			Path *string `json:"sourcepath"`
		}
		if err := json.Unmarshal(b, &was); err != nil {
			return err
		}
		if was.Path == nil || g.gone[was.ID] {
			continue
		}
		var other string
		err := tx.QueryRow(ctx, `SELECT y.id FROM com_nalet_katalog_itemextras y JOIN com_nalet_katalog_itemextras x ON x.id = $1
			WHERE y.sourcepath = $2 AND y.id <> x.id AND y.removedat IS NULL AND x.removedat IS NULL`, was.ID, *was.Path).Scan(&other)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		g.refuse("the original of extra %s can't go back: at its old place: registered since as extra %s: %s; remove that one, then revert again",
			was.ID, other, *was.Path)
		return nil
	}
	return nil
}

// trashNamed is the folder of the trash a source's trashpath names, "" for none: that
// of the original, whichever move of it the row has noted (noteMove).
func trashNamed(trash *string) string {
	if to := deref(trash); isMove(to) {
		return filepath.Dir(to)
	}
	return deref(trash)
}

func unitExtras(u *Unit) []string {
	out := []string{}
	for _, x := range u.DB.Extras {
		out = append(out, x.ID)
	}
	return out
}

// restore puts the database back as before says it was, in tx. The original of an extra
// of gone does not come back: one whose deletion is noted its row has deleted still.
func (m *Migration) restore(ctx context.Context, tx pgx.Tx, u *Unit, before *unitBefore, gone map[string]bool) error {
	goneIDs := []string{}
	for id, deleted := range gone {
		if deleted {
			goneIDs = append(goneIDs, id)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemversions WHERE id = ANY($1)`, before.Versions); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemsources WHERE id = ANY($1)`, before.NewIDs); err != nil {
		return err
	}
	for _, s := range before.Sources {
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemsources
			SELECT * FROM jsonb_populate_record(NULL::com_nalet_katalog_itemsources, $1::jsonb)`, string(s)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, u.ItemID); err != nil {
		return err
	}
	for _, a := range before.Assets {
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets
			SELECT * FROM jsonb_populate_record(NULL::com_nalet_katalog_playbackassets, $1::jsonb)`, string(a)); err != nil {
			return err
		}
	}
	for _, s := range before.Subtitles {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_subtitleassets WHERE id = ($1::jsonb)->>'id'`, string(s)); err != nil {
			return err
		}
		// A row recorded before migration 048 has no issdh, which may not be
		// NULL: it is not SDH, as the migration says of every row before it.
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_subtitleassets
			SELECT * FROM jsonb_populate_record(NULL::com_nalet_katalog_subtitleassets, '{"issdh": false}'::jsonb || $1::jsonb)`,
			string(s)); err != nil {
			return err
		}
	}
	// the fonts as they were: those the adoption registered go, and the
	// snapshot's come back (migration 053)
	if ready, err := StyledReady(ctx, tx); err != nil {
		return err
	} else if ready {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_fontassets WHERE item_id = $1`, u.ItemID); err != nil {
			return err
		}
		for _, f := range before.Fonts {
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_fontassets
				SELECT * FROM jsonb_populate_record(NULL::com_nalet_katalog_fontassets, $1::jsonb)`, string(f)); err != nil {
				return err
			}
		}
	}
	for _, x := range before.Extras {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemextras x SET packagepath = s.packagepath, recordpath = s.recordpath,
				packageid = s.packageid, recordedat = s.recordedat, modifiedat = s.modifiedat,
				sourcepath = CASE WHEN x.id = ANY($2) THEN NULL ELSE s.sourcepath END,
				sourcedeletedat = CASE WHEN x.id = ANY($2) THEN x.sourcedeletedat ELSE s.sourcedeletedat END,
				sourceqh1 = CASE WHEN x.id = ANY($2) THEN x.sourceqh1 ELSE COALESCE(s.sourceqh1, x.sourceqh1) END,
				error = CASE WHEN x.id = ANY($2) THEN x.error ELSE s.error END
			FROM jsonb_populate_record(NULL::com_nalet_katalog_itemextras, $1::jsonb) s WHERE x.id = s.id`, string(x), goneIDs); err != nil {
			return err
		}
	}
	// The episodes its file covers, linked as they were: one the adoption
	// linked is unlinked, saying so, and one linked otherwise since is left.
	for _, c := range before.Covered {
		var was struct {
			ID        string  `json:"id"`
			CoveredBy *string `json:"coveredby"`
		}
		if err := json.Unmarshal(c, &was); err != nil {
			return err
		}
		now, err := HolderOf(ctx, tx, was.ID)
		switch {
		case err != nil:
			return err
		case now != u.ItemID:
		case was.CoveredBy == nil:
			if _, err := Unlink(ctx, tx, []string{was.ID}, "covers it no more: its adoption was reverted"); err != nil {
				return err
			}
		case *was.CoveredBy != u.ItemID:
			if _, err := Link(ctx, tx, *was.CoveredBy, was.ID); err != nil {
				return err
			}
		}
	}
	// Last, after the extras and the episodes it covers (whose change marks
	// the item changed): the item as it was, its modifiedat too.
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items i SET recordedat = s.recordedat, libraryprojectedat = s.libraryprojectedat,
			modifiedat = s.modifiedat
		FROM jsonb_populate_record(NULL::com_nalet_katalog_items, $2::jsonb) s WHERE i.id = $1`, u.ItemID, string(before.Item))
	return err
}

// revertPeople puts the people an adopt put in place back into staging, and
// what their projection reflected as it was.
func (m *Migration) revertPeople(ctx context.Context, j *Journal, items map[string]*itemJournal) (int, error) {
	n := 0
	ids := make([]string, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := items[id].adoption()
		if a == nil || a.unit.Kind != "person" {
			continue
		}
		for _, mv := range a.moves(StateDone) {
			if _, err := storage.Lstat(mv.To); err != nil {
				continue
			}
			if err := renameInto(mv.To, mv.From); err != nil {
				return n, fmt.Errorf("person %s: %w", id, err)
			}
			if err := j.Add(JournalEntry{ItemID: id, Op: OpMove, Kind: "person", From: mv.To, To: mv.From, State: StateReverted}); err != nil {
				return n, err
			}
			if len(mv.Before) > 0 {
				if _, err := m.pool.Exec(ctx, `UPDATE com_nalet_katalog_people SET libraryprojectedat = ($2::jsonb->>'libraryprojectedat')::timestamptz
					WHERE id = $1`, id, string(mv.Before)); err != nil {
					return n, fmt.Errorf("person %s: %w", id, err)
				}
			}
		}
		if err := j.Add(JournalEntry{ItemID: id, Op: OpUnit, Kind: "person", State: StateReverted}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
