package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What the retire job cleans up besides originals (platform-library/1, 1.5
// and 4.7):
//   - a superseded version once library.superseded.grace is over: its
//     removal is noted first (removedat, the event's id), then the
//     version-removed event is recorded, its folder deleted, and it is
//     removed. A version whose folder still holds an original (one the
//     catalog has there, present, superseded or being retired, or any file beside its
//     record and its package's folders) is never removed: it waits until
//     its original is retired; nor is one that holds a file its checksums don't
//     list, until that is gone;
//   - a legacy package folder (PACKAGES_ROOT/<category>/<aa>/<itemId>) of an
//     item whose v2 version is complete for the same grace: moved to
//     .work/legacy/<day>/packages/, never in the record, so no event;
//   - the trash's days (.work/trash/<YYYYMMDD>) once library.trash.grace is
//     over after their day, and after what is in them was moved: of originals
//     noted as deleted alone, file by file, each only as the one recorded; and
//     the legacy folder's days once library.superseded.grace is.

// RemovedBy is who removes a superseded version, as its event says.
const RemovedBy = "katalog-manager (library.superseded.grace)"

// legacyBatch is how many complete versions a pass looks at for a legacy
// package folder.
const legacyBatch = 500

// errHoldsOriginal says a superseded version is kept: its folder holds an
// original.
var errHoldsOriginal = errors.New("its folder holds an original, which is retired first")

// errHoldsOthers says a superseded version is kept: its folder holds what is not its
// package's.
var errHoldsOthers = errors.New("its folder holds a file its checksums do not list")

// errHoldsTrash says a superseded version is kept: an original in the trash lies in the
// hidden folder in its own (besideName), its trash on another filesystem.
var errHoldsTrash = errors.New("its folder holds the trash of an original, which is purged first")

// hiddenTrash is the first folder in the version folder dir an original's files went
// to that holds one still, "" for none.
func hiddenTrash(dir string) (string, error) {
	entries, err := storage.ReadDir(dir)
	if NotThere(err) {
		return "", nil
	}
	for _, e := range entries {
		if e.IsDir() && IsBeside(e.Name()) {
			if in, err := (aside{beside: filepath.Join(dir, e.Name())}).files(); err != nil || len(in) > 0 {
				return e.Name(), err
			}
		}
	}
	return "", err
}

// holds is nil where all in the version folder dir is the version's: no original in
// its trash's grace (errHoldsTrash), no file that may
// be an original (errHoldsOriginal), and none its checksums don't list
// (errHoldsOthers), its record, its chain, the files of its attached subtitles and
// what operating systems drop there aside. The names are asked, not the bytes, and
// of a version with no checksums the first two alone.
func holds(dir string) error {
	if in, err := hiddenTrash(dir); err != nil {
		return fmt.Errorf("its folder %s cannot be read: %v", dir, err)
	} else if in != "" {
		return fmt.Errorf("%w (%s)", errHoldsTrash, in)
	}
	names, err := MayBeOriginals(dir)
	if err != nil {
		return fmt.Errorf("its folder %s cannot be read: %v", dir, err)
	}
	if len(names) > 0 {
		return fmt.Errorf("%w (%s)", errHoldsOriginal, strings.Join(names, ", "))
	}
	listed, err := ReadChecksums(filepath.Join(dir, SumsFile))
	if NotThere(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("what its folder %s holds cannot be told: %v", dir, err)
	}
	err = storage.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case IsArtefact(e.Name()) && e.IsDir():
			return fs.SkipDir
		case e.IsDir() || IsArtefact(e.Name()):
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if _, its := listed[rel]; !its && !versionRecords[rel] && !isAttachedFile(rel) {
			names = append(names, rel)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("its folder %s cannot be read: %v", dir, err)
	}
	if n := len(names); n > 5 {
		names = append(names[:5], fmt.Sprintf("%d more", n-5))
	}
	if len(names) > 0 {
		return fmt.Errorf("%w (%s)", errHoldsOthers, strings.Join(names, ", "))
	}
	return nil
}

// removeVersions removes the superseded versions whose grace is over, and
// goes on with those whose removal began, at most n: it answers how many
// were removed and how many failed. A version whose folder holds an
// original the catalog has there waits, unread, and so does one whose
// folder holds any other file that may be an original (MayBeOriginals),
// said in the log, while others are removed past it. A version made of an
// original that is still there (present, retiring or superseded) waits as
// well: its package's scan is what the deletion gate reads of that
// original's fields, which goes with its folder.
//
// A pass looks at no more than 4*n versions this process has not looked at yet, or not
// kept, and then at as many of those it kept, or could not remove, the longest not
// looked at first: so however many those are, the others are come to.
func (r *Retirer) removeVersions(ctx context.Context, p Paths, set Settings, now time.Time, n int) (done, failed int, err error) {
	rows, err := r.pool.Query(ctx, `SELECT `+versionCols+` FROM com_nalet_katalog_itemversions v
		WHERE state = 'superseded'
		  AND (removedat IS NOT NULL OR supersededat + make_interval(secs => $1::float8) <= $2::timestamptz)
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources s
			WHERE s.item_id = v.item_id AND s.state IN ('present', 'retiring', 'superseded') AND v.dir IS NOT NULL
			  AND left(s.arrivalpath, length(v.dir) + 1) = v.dir || '/')
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources s
			WHERE s.item_id = v.item_id AND s.id = ANY(v.sourceids) AND s.state IN ('present', 'retiring', 'superseded'))
		ORDER BY removedat NULLS LAST, supersededat, id`, set.SupersededGrace.Seconds(), now)
	if err != nil {
		return 0, 0, fmt.Errorf("the superseded versions due: %w", err)
	}
	var due []*Version
	for rows.Next() {
		var v Version
		if err := scanVersion(rows, &v); err != nil {
			rows.Close()
			return 0, 0, err
		}
		due = append(due, &v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if due, err = r.reachable(ctx, p, due); err != nil {
		return 0, 0, fmt.Errorf("where the superseded versions due lie: %w", err)
	}
	var errs []error
	for _, v := range r.inTurn(due, 4*n) {
		if ctx.Err() != nil || done+failed >= n || dblock.Lost(ctx) != nil {
			break
		}
		if r.hangs("version:" + v.ID) {
			continue // its folder goes still, or its disk hangs
		}
		began := time.Now()
		_, err := within(ctx, r, "version:"+v.ID, r.patience(), func(ctx context.Context) (any, error) {
			return nil, r.removeVersion(ctx, p, now, v)
		})
		r.stayed(v.ID, err != nil)
		if errors.Is(err, errHoldsOriginal) || errors.Is(err, errHoldsOthers) || errors.Is(err, errHoldsTrash) || errors.Is(err, errFailedCheck) {
			r.say("version:"+v.ID, fmt.Sprintf("superseded version %s of item %s is kept: %v", v.ID, v.ItemID, err))
			continue
		} else if away := r.versionAway(ctx, p, began, v); err != nil && away != nil {
			// no failure: what is left of it is gone on with once its storage is back
			r.say("version:"+v.ID, fmt.Sprintf("superseded version %s of item %s waits: %v", v.ID, v.ItemID, away))
			continue
		} else if err != nil {
			failed++
			r.say("version:"+v.ID, fmt.Sprintf("superseded version %s of item %s is not removed: %v", v.ID, v.ItemID, err))
			errs = append(errs, fmt.Errorf("version %s: %w", v.ID, err))
			continue
		}
		r.say("version:"+v.ID, "")
		done++
	}
	return done, failed, errors.Join(errs...)
}

// reachable are the versions of due whose title's storage is there. The others
// wait, and keep their dates and their turn.
func (r *Retirer) reachable(ctx context.Context, p Paths, due []*Version) ([]*Version, error) {
	if len(due) == 0 {
		return due, nil
	}
	items := make([]string, len(due))
	for i, v := range due {
		items[i] = v.ItemID
	}
	rows, err := r.pool.Query(ctx, `SELECT i.id, `+store.StorageIDSQL("i")+` FROM com_nalet_katalog_items i
		WHERE i.id = ANY($1) AND NOT (`+onFirst+`)`, items)
	if err != nil {
		return nil, err
	}
	on := map[string]string{}
	var item, id string
	if _, err := pgx.ForEachRow(rows, []any{&item, &id}, func() error { on[item] = id; return nil }); err != nil {
		return nil, err
	}
	there := map[string]error{}
	return slices.DeleteFunc(due, func(v *Version) bool {
		of := on[v.ItemID]
		if _, asked := there[of]; !asked {
			there[of] = storage.There(ctx, p.Of(Place{Storage: of}).Root)
			msg := ""
			if there[of] != nil {
				msg = fmt.Sprintf("the superseded versions there wait: %v", there[of])
			}
			r.say("versions:"+of, msg)
		}
		return there[of] != nil
	}), nil
}

// versionAway is why the storage of the superseded version v is away, or was
// since began; nil where it was there all along.
func (r *Retirer) versionAway(ctx context.Context, p Paths, began time.Time, v *Version) *Away {
	of, err := p.OfTitle(ctx, r.pool, v.ItemID)
	if err != nil {
		return nil
	}
	return storage.WasAway(ctx, began, of.Root)
}

// inTurn are the versions of due a pass looks at, in their order: at most n of those
// that did not stay when they were looked at last, then at most n of those that did
// (stayed), the longest not looked at first. What is not due any more is forgotten.
func (r *Retirer) inTurn(due []*Version, n int) []*Version {
	r.saying.Lock()
	defer r.saying.Unlock()
	var fresh, known []*Version
	stay := map[string]int{}
	for _, v := range due {
		if turn, is := r.stay[v.ID]; is {
			stay[v.ID] = turn
			known = append(known, v)
		} else {
			fresh = append(fresh, v)
		}
	}
	r.stay = stay
	slices.SortStableFunc(known, func(a, b *Version) int { return stay[a.ID] - stay[b.ID] })
	return append(fresh[:min(n, len(fresh))], known[:min(n, len(known))]...)
}

// stayed notes whether the version id stayed as it was looked at.
func (r *Retirer) stayed(id string, is bool) {
	r.saying.Lock()
	defer r.saying.Unlock()
	if !is {
		delete(r.stay, id)
		return
	}
	r.turns++
	r.stay[id] = r.turns
}

// removeVersion removes the superseded version v: its removal noted (under
// the item's lock, as it still is superseded), the version-removed event
// recorded, its folder deleted, and the version removed.
func (r *Retirer) removeVersion(ctx context.Context, p Paths, now time.Time, v *Version) error {
	pl, err := PlaceOf(ctx, r.pool, v.ItemID)
	if errors.Is(err, ErrNoItem) {
		return nil
	}
	if err != nil {
		return err
	}
	p = p.Of(pl)
	itemDir := p.ItemDir(pl)
	dir := deref(v.Dir)
	if dir == "" {
		dir = VersionDir(itemDir, v.ID)
	}
	if filepath.Base(dir) != v.ID || filepath.Base(filepath.Dir(dir)) != "versions" || !Within(p.Root, dir) || Within(p.Work, dir) {
		return fmt.Errorf("its folder %s is no version folder of the library: nothing is deleted", dir)
	}
	if err := holds(dir); err != nil {
		return err
	}
	if err := r.keptVersion(ctx, v.ItemID); err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, v.ItemID); err != nil {
		return err
	}
	var at time.Time
	var id string
	err = tx.QueryRow(ctx, `UPDATE com_nalet_katalog_itemversions SET removedat = COALESCE(removedat, $2),
			removeeventid = COALESCE(removeeventid, $3), modifiedat = now()
		WHERE id = $1 AND state = 'superseded'
		RETURNING removedat, removeeventid`, v.ID, now.Truncate(time.Second), NewID()).Scan(&at, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not superseded any more
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	reason := "superseded by version " + deref(v.SupersededBy) + ", and library.superseded.grace is over"
	if _, err := WriteEvent(itemDir, Event{ID: id, At: at, By: RemovedBy, Kind: EventVersionRemoved, VersionID: v.ID,
		PackageID: deref(v.PackageID), Reason: &reason}); err != nil {
		return err
	}
	// asked again: a file put into it since is no part of the version
	moveStep(stepRemoving, dir)
	if err := holds(dir); err != nil {
		return err
	}
	// and so is the title: a new package may be made of the old one
	if err := r.keptVersion(ctx, v.ItemID); err != nil {
		return err
	}
	if err := storage.RemoveAll(dir); err != nil {
		return fmt.Errorf("its folder %s cannot be deleted: %v", dir, err)
	}
	_ = storage.Remove(filepath.Dir(dir)) // versions/, when it was the last
	_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET state = 'removed', modifiedat = now()
		WHERE id = $1 AND state = 'superseded'`, v.ID)
	return err
}

// errFailedCheck is why a superseded version stays while a check of its title
// failed (KeptForCheck).
var errFailedCheck = errors.New("a check of its title failed")

// keptVersion is errFailedCheck, saying why, where the title item keeps what is
// its (KeptForCheck), or why that can't be asked.
func (r *Retirer) keptVersion(ctx context.Context, item string) error {
	why, err := KeptForCheck(ctx, r.pool, item)
	if err != nil {
		return err
	}
	if why != "" {
		return fmt.Errorf("%w: %s", errFailedCheck, why)
	}
	return nil
}

// LegacyPackageDir is the folder of the item's package in the package store
// before the library: PACKAGES_ROOT/<movies|shows|music|items>/<aa>/<id>, by
// the item's type, as the packager's legacy layout places it.
func LegacyPackageDir(packagesRoot, typ, id string) string {
	category := "items"
	switch strings.ToLower(typ) {
	case "movie":
		category = "movies"
	case "episode":
		category = "shows"
	case "track":
		category = "music"
	}
	shard := "00"
	if len(id) >= 2 {
		shard = id[:2]
	}
	return filepath.Join(packagesRoot, category, shard, id)
}

// legacyPackages moves aside the legacy package folders of the items whose
// v2 version has been complete for library.superseded.grace: each version is
// looked at once in a process, a batch a pass, and one whose folder stays
// (legacyPackage) in each pass after. It answers how many folders it moved.
func (r *Retirer) legacyPackages(ctx context.Context, p Paths, set Settings, now time.Time) (int, error) {
	root := filepath.Clean(r.cfg.PackagesRoot)
	if r.cfg.PackagesRoot == "" || !filepath.IsAbs(root) {
		return 0, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT v.id, v.item_id, i.type, v.completedat
		FROM com_nalet_katalog_itemversions v JOIN com_nalet_katalog_items i ON i.id = v.item_id
		WHERE v.state = 'complete' AND v.completedat + make_interval(secs => $1::float8) <= $2::timestamptz
		  AND (v.completedat, v.id) > ($3::timestamptz, $4::text)
		ORDER BY v.completedat, v.id
		LIMIT $5`, set.SupersededGrace.Seconds(), now, r.legacyAt, r.legacyID, legacyBatch)
	if err != nil {
		return 0, fmt.Errorf("the versions to look for a legacy package folder of: %w", err)
	}
	var batch []packaged
	for rows.Next() {
		var s packaged
		if err := rows.Scan(&s.id, &s.item, &s.typ, &s.at); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	moved := 0
	var errs []error
	again := r.legacyAgain
	r.legacyAgain = nil
	for n, s := range append(slices.Clone(again), batch...) {
		if dblock.Lost(ctx) != nil {
			r.legacyAgain = append(r.legacyAgain, again[min(n, len(again)):]...)
			break
		}
		did, stays, err := r.legacyPackage(ctx, p, root, now, s)
		if errors.Is(err, syscall.EXDEV) {
			r.say("legacy", fmt.Sprintf("the legacy package folders are on another filesystem than the legacy folder %s: "+
				"they are left where they are", p.LegacyDir()))
			r.legacyAgain = append(r.legacyAgain, again[min(n, len(again)):]...)
			return moved, nil
		}
		if err != nil {
			errs = append(errs, err)
		}
		if did {
			moved++
		}
		if stays || err != nil {
			r.legacyAgain = append(r.legacyAgain, s)
		}
		if n >= len(again) {
			r.legacyAt, r.legacyID = s.at, s.id
		}
	}
	return moved, errors.Join(errs...)
}

// packaged is a version of the library whose item may have a package folder in the store
// before it still.
type packaged struct {
	id, item, typ string
	at            time.Time // when it was completed
}

// legacyPackage moves the package folder in the store before the library aside that the
// version s took the place of, and says whether it did. It is asked under the title's
// lock, which an adoption and a revert hold, right before the folder moves: s is there
// as it was, and no revert put the folder back. One whose lock another holds, or that a
// revert put back, stays, to be asked of again.
func (r *Retirer) legacyPackage(ctx context.Context, p Paths, root string, now time.Time, s packaged) (moved, stays bool, err error) {
	dir := LegacyPackageDir(root, s.typ, s.item)
	moveStep(stepLegacy, dir)
	if fi, err := storage.Stat(dir); err != nil || !fi.IsDir() {
		return false, err != nil && !NotThere(err), nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, true, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if locked, err := tryLockItem(ctx, tx, s.item); err != nil || !locked {
		return false, true, err
	}
	var is bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions
		WHERE id = $1 AND item_id = $2 AND state = 'complete' AND completedat = $3)`, s.id, s.item, s.at).Scan(&is); err != nil {
		return false, true, err
	}
	if !is {
		return false, false, nil
	}
	if back, why := putBackByARevert(p, s.item); back {
		r.say("legacy:"+s.item, fmt.Sprintf("the package folder %s in the store before the library is left where it is: %s", dir, why))
		return false, true, nil
	}
	// a title whose check failed keeps the package it had before: it stays,
	// and is looked at again
	if why, err := KeptForCheck(ctx, tx, s.item); err != nil {
		return false, true, err
	} else if why != "" {
		r.say("legacy:"+s.item, fmt.Sprintf("the package folder %s in the store before the library is left where it is: %s", dir, why))
		return false, true, nil
	}
	rel, _ := filepath.Rel(root, dir)
	to := filepath.Join(p.LegacyDay(now), "packages", rel)
	if _, err := storage.Stat(to); err == nil {
		to += "-" + NewID()[:8]
	}
	if err := MkdirAll(filepath.Dir(to)); err != nil {
		return false, true, err
	}
	if err := storage.Rename(dir, to); err != nil {
		return false, true, fmt.Errorf("the legacy package folder %s cannot be moved aside: %w", dir, err)
	}
	pruneEmpty(filepath.Dir(dir), root)
	return true, false, nil
}

// putBackByARevert reports whether the package folder of the item in the store before
// the library may be one a revert put back that did not come to its end, or runs, and
// why: a run of the library's migration adopted the item, which took that folder away,
// and its journal has it adopted still, or an adoption or a revert of it begun. So where
// a folder on the way to the runs, or a journal, can't be read, or the work folder holds
// nothing, as one that is not mounted: nothing is told by that.
func putBackByARevert(p Paths, item string) (bool, string) {
	all := p.MigrationTop()
	runs, err := storage.ReadDir(all)
	if NotThere(err) {
		var some bool
		if some, err = HoldsSome(p.Work); err == nil && !some {
			err = errors.New("empty")
		}
		if err != nil {
			return true, fmt.Sprintf("the work folder %s: %v", p.Work, err)
		}
		return false, ""
	}
	if err != nil {
		return true, err.Error()
	}
	for _, run := range runs {
		dir := filepath.Join(all, run.Name())
		if there, err := lies(filepath.Join(dir, "units", item+".json")); err != nil {
			return true, err.Error()
		} else if !there {
			continue
		}
		f, err := storage.Open(filepath.Join(dir, "journal.jsonl"))
		if NotThere(err) {
			continue // nothing of the run is adopted
		}
		if err != nil {
			return true, err.Error()
		}
		j := &Journal{}
		err = j.read(f)
		_ = f.Close()
		if err != nil {
			return true, fmt.Sprintf("%s: %v", f.Name(), err)
		}
		if ij := j.items()[item]; ij != nil && (ij.state() == StateAdopted || len(ij.open) > 0) {
			return true, "run " + run.Name() + " has the title adopted, and may have put it back"
		}
	}
	return false, ""
}

// purgeAll is purge of every storage that is there. What lies in the trash of one
// that is away stays, and goes once it is back.
func (r *Retirer) purgeAll(ctx context.Context, p Paths, set Settings, now time.Time) (int, error) {
	purged := 0
	var errs []error
	for _, p := range p.Storages() {
		away, began := storage.There(ctx, p.Root), time.Now()
		var n int
		var err error
		if away == nil {
			if n, err = r.purge(ctx, p, set, now); err != nil {
				if was := storage.WasAway(ctx, began, p.Root); was != nil {
					away, err = was, nil
				}
			}
		}
		msg := ""
		if away != nil {
			msg = fmt.Sprintf("the trash there is not emptied: %v", away)
		}
		r.say("purge:"+p.StorageID(), msg)
		purged, errs = purged+n, append(errs, err)
	}
	return purged, errors.Join(errs...)
}

// purge deletes the days of the trash whose library.trash.grace is over
// after their day, and of the legacy folder whose
// library.superseded.grace is: everything in a day folder of the latter went
// there that day; what is in the trash is asked each by itself (purgeTrash). It
// answers how many days it deleted.
func (r *Retirer) purge(ctx context.Context, p Paths, set Settings, now time.Time) (int, error) {
	purged := 0
	var errs []error
	trash := p.TrashTop()
	for _, w := range []struct {
		dir   string
		grace time.Duration
	}{{trash, set.TrashGrace}, {p.LegacyDir(), set.SupersededGrace}} {
		entries, err := storage.ReadDir(w.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			day, err := time.Parse("20060102", e.Name())
			if err != nil || !e.IsDir() {
				continue
			}
			if day.Add(24 * time.Hour).Add(w.grace).After(now) {
				continue
			}
			if dblock.Lost(ctx) != nil {
				break
			}
			if w.dir == trash {
				gone, err := r.purgeTrash(ctx, p, filepath.Join(trash, e.Name()), now.Add(-w.grace))
				if gone {
					purged++
				}
				errs = append(errs, err)
				continue
			}
			gone, err := r.purgeLegacy(ctx, filepath.Join(w.dir, e.Name()))
			if gone {
				purged++
			}
			errs = append(errs, err)
		}
	}
	return purged, errors.Join(errs...)
}

// purgeLegacy deletes the day folder dir of the legacy folder, but for the
// package folders of the titles that keep what is theirs (KeptForCheck): each
// lies under packages/, in its category and shard, and each is asked right
// before it goes, so that a check that failed while others went keeps its
// title's. What else the day holds goes last. It reports whether the day is
// gone.
func (r *Retirer) purgeLegacy(ctx context.Context, dir string) (bool, error) {
	folders, err := storage.Glob(filepath.Join(dir, "packages", "*", "*", "*"))
	if err != nil {
		return false, err
	}
	var errs []error
	kept := map[string]bool{} // and those that could not be deleted
	for _, folder := range folders {
		moveStep(stepPurging, folder)
		// the folder is named by its title, a second one of a day with a tail
		name := filepath.Base(folder)
		ids := []string{name}
		if at := len(name) - 9; at > 0 && name[at] == '-' {
			ids = append(ids, name[:at])
		}
		for _, id := range ids {
			why, err := KeptForCheck(ctx, r.pool, id)
			if err != nil {
				return false, errors.Join(append(errs, err)...)
			}
			if why != "" {
				kept[folder] = true
				r.say("legacy-day:"+folder, "the legacy folder keeps "+folder+": "+why)
			}
		}
		if kept[folder] {
			continue
		}
		if err := storage.RemoveAll(folder); err != nil {
			kept[folder] = true
			errs = append(errs, fmt.Errorf("%s cannot be deleted: %w", folder, err))
		}
	}
	if len(kept) == 0 {
		if err := storage.RemoveAll(dir); err != nil {
			return false, fmt.Errorf("%s cannot be deleted: %w", dir, err)
		}
		return true, nil
	}
	return false, errors.Join(append(errs, removeAllBut(dir, kept))...)
}

// removeAllBut deletes what the folder dir holds but the folders kept, and
// those on the way to them.
func removeAllBut(dir string, kept map[string]bool) error {
	entries, err := storage.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		onTheWay := false
		for k := range kept {
			onTheWay = onTheWay || strings.HasPrefix(k, path+string(filepath.Separator))
		}
		switch {
		case kept[path]:
		case onTheWay:
			errs = append(errs, removeAllBut(path, kept))
		default:
			if err := storage.RemoveAll(path); err != nil {
				errs = append(errs, fmt.Errorf("%s cannot be deleted: %w", path, err))
			}
		}
	}
	return errors.Join(errs...)
}

// standsElsewhere is nil and "" where the title id needs no other folder than
// its own: its record is there, or the title was removed. A folder that lay at
// the place a move brought it to may go then (Paths.MovedDir); else why it stays.
func (r *Retirer) standsElsewhere(ctx context.Context, id string) (why string, err error) {
	pl, err := PlaceOf(ctx, r.pool, id)
	switch {
	case errors.Is(err, ErrNoItem):
		var removed bool
		if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_deleteditems WHERE id = $1)`, id).Scan(&removed); err != nil {
			return "", err
		}
		if !removed {
			return "the catalog does not know its title", nil
		}
		return "", nil
	case notPlaced(err):
		return "its title has no folder", nil
	case err != nil:
		return "", err
	}
	record := filepath.Join(PathsOf(r.cfg).ItemDir(pl), ItemFile)
	if _, err := storage.Lstat(record); NotThere(err) {
		return record + ", the record of its title, is not there", nil
	} else if err != nil {
		return "", err
	}
	return "", nil
}

// purgeTrash deletes, of the day folder dir of the trash, the files of the
// originals and the extras whose deletion the catalog has noted before before, and
// that were last moved into before it: a retirement gone on with later than it was
// claimed moves its original into the folder of the day of its claim. Each file is
// asked by itself (trashed.stays): one a late call took from its place, whatever was
// put there meanwhile, is not the one noted. Every other one stays, said in the log:
// its original is not deleted, or nothing says so, or the disk its files lie on
// beside its place is away. It answers whether the day is gone, empty.
func (r *Retirer) purgeTrash(ctx context.Context, p Paths, dir string, before time.Time) (bool, error) {
	entries, err := storage.ReadDir(dir)
	if err != nil {
		return false, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	noted, err := r.notedDeleted(ctx, names)
	if err != nil {
		return false, fmt.Errorf("the originals in the trash: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if dblock.Lost(ctx) != nil {
			break
		}
		folder := filepath.Join(dir, e.Name())
		if IsArtefact(e.Name()) {
			_ = storage.RemoveAll(folder)
			continue
		}
		keeps := func(why string) { r.say("trash:"+folder, "the trash keeps "+folder+": "+why) }
		if id, moved := movedAside(e.Name()); moved && e.IsDir() {
			if why, err := r.standsElsewhere(ctx, id); err != nil {
				errs = append(errs, err)
			} else if why != "" {
				keeps(why)
			} else {
				// it may be the only whole copy, while a check of the title failed
				moveStep(stepPurging, folder)
				if why, err := KeptForCheck(ctx, r.pool, id); err != nil {
					errs = append(errs, err)
				} else if why != "" {
					keeps(why)
				} else if err := storage.RemoveAll(folder); err != nil {
					errs = append(errs, fmt.Errorf("%s cannot be deleted: %w", folder, err))
				}
			}
			continue
		}
		d, deleted := noted[e.Name()]
		if !e.IsDir() || !deleted {
			if e.IsDir() { // what a move that did not come about left empty
				aside{trash: folder}.clean()
				if _, err := storage.Lstat(folder); NotThere(err) {
					continue
				}
			}
			keeps("the catalog has no deleted original of it")
			continue
		}
		beside, err := besideOf(folder)
		if err != nil {
			return false, errors.Join(append(errs, err)...)
		}
		mark := filepath.Join(folder, besideMark)
		if last, err := lastMoved(folder, beside); err != nil {
			errs = append(errs, err)
			continue
		} else if last.After(before) || d.at.After(before) { // the share's clock, and the job's
			continue
		}
		a := aside{trash: folder}
		if beside != "" {
			a.besides = []string{beside}
			if _, err := storage.Lstat(beside); err != nil {
				if NotThere(err) {
					err = surelyNot(r.besideRoot(p, beside), beside, filepath.Dir(beside))
				}
				if err != nil {
					keeps(fmt.Sprintf("its files lie in %s: %v", beside, err))
					continue
				}
				_ = storage.Remove(mark)
			}
		}
		files, err := a.files()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !strings.HasPrefix(e.Name(), extraPrefix) {
			if pl, err := PlaceOf(ctx, r.pool, d.item); err == nil {
				d.record = SourceDir(p.ItemDir(pl), e.Name())
			} else if !notPlaced(err) {
				return false, err
			}
		}
		var stay []string
		for _, path := range files {
			if why := d.stays(path); why != "" {
				stay = append(stay, path+": "+why)
				if d.mayBe(path) {
					errs = append(errs, r.turnedUp(ctx, e.Name(), path))
				}
				continue
			}
			// asked with each file: nothing of the title goes while a check of it failed
			moveStep(stepPurging, path)
			if why, err := KeptForCheck(ctx, r.pool, d.item); err != nil {
				errs = append(errs, err)
				stay = append(stay, path+": "+err.Error())
			} else if why != "" {
				stay = append(stay, path+": "+why)
			} else if err := storage.Remove(path); err != nil {
				errs = append(errs, fmt.Errorf("%s cannot be deleted: %w", path, err))
			}
		}
		if beside == "" && statOK(mark) {
			if len(files) > 0 { // which lay here, whatever it names
				_ = storage.Remove(mark)
			} else {
				stay = append(stay, mark+": names no folder of its original, which may lie beside its place")
			}
		}
		a.clean()
		if beside != "" { // the folder it lay in, once empty
			if _, err := storage.Lstat(beside); NotThere(err) {
				if root, err := r.rootOf(p, beside); err == nil {
					pruneEmpty(filepath.Dir(beside), root)
				}
			}
		}
		if _, err := storage.Lstat(folder); err == nil {
			if len(stay) == 0 {
				stay = []string{"something else than a file of its original is in it"}
			}
			keeps(strings.Join(stay, "; "))
		}
	}
	err = storage.Remove(dir) // or it went with the last of its folders
	return err == nil || NotThere(err), errors.Join(errs...)
}

// besideRoot is the root that has to be there for the folder beside an original to
// be told of: rootOf, or the library's for one in a version's folder.
func (r *Retirer) besideRoot(p Paths, beside string) string {
	if root, err := r.rootOf(p, beside); err == nil {
		return root
	}
	return p.Root
}

// trashed is what the catalog has of an original it noted as deleted: the title's or
// an extra's.
type trashed struct {
	at     time.Time // when it was noted
	lay    bool      // in the trash then
	item   string
	size   int64
	qh1    *string
	record string // the folder of its record, "" for none
}

// mayBe reports whether the file at path may be the original d that did not lie in the
// trash when its deletion was noted: by its size, and its quick hash where the row has
// one still (noteExtra).
func (d trashed) mayBe(path string) bool {
	if d.lay {
		return false
	}
	if d.qh1 != nil {
		its, err := theOriginal(d.size, d.qh1)(path)
		return err == nil && its
	}
	fi, err := storage.Lstat(path)
	return err == nil && fi.Size() == d.size
}

// stays is why the file at path, in the trash's folder of the original d, is not
// deleted, "" where it is: it is the original as it was recorded, and lay there when
// its deletion was noted, or a file that came with it, whose bytes its record has.
func (d trashed) stays(path string) string {
	its, err := theOriginal(d.size, d.qh1)(path)
	switch {
	case err != nil:
		return err.Error()
	case its && d.lay:
		return ""
	case its:
		return "the original, not there when its deletion was noted"
	}
	if d.record != "" {
		if copied, err := keptIn(d.record, path); err != nil {
			return err.Error()
		} else if copied {
			return ""
		}
	}
	return "neither the original as recorded nor a file its record has a copy of"
}

// keptIn reports whether the record of a source, its folder record, has a copy of the
// file at path: its checksums list a file of those bytes, which is there and of that
// size. No file of another size is read.
func keptIn(record, path string) (bool, error) {
	listed, err := ReadChecksums(filepath.Join(record, SumsFile))
	if NotThere(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fi, err := storage.Lstat(path)
	if err != nil {
		return false, err
	}
	digest := ""
	for name, want := range listed {
		if its, err := storage.Stat(filepath.Join(record, filepath.FromSlash(name))); err != nil || its.Size() != fi.Size() {
			continue
		}
		if digest == "" {
			if digest, _, err = SHA256File(path); err != nil {
				return false, err
			}
		}
		if digest == want {
			return true, nil
		}
	}
	return false, nil
}

// notedDeleted are those of names, folders of the trash, whose original the
// catalog has noted as deleted: a source's by its id, an extra's by its own.
func (r *Retirer) notedDeleted(ctx context.Context, names []string) (map[string]trashed, error) {
	noted := map[string]trashed{}
	for _, sql := range []string{
		`SELECT id, COALESCE(deletedat, 'epoch'), trashpath IS NOT NULL, item_id, sizebytes, qh1
			FROM com_nalet_katalog_itemsources WHERE id = ANY($1) AND state = 'deleted'`,
		`SELECT '` + extraPrefix + `' || id, sourcedeletedat, sourceqh1 IS NOT NULL, item_id, COALESCE(sourcesize, -1), sourceqh1
			FROM com_nalet_katalog_itemextras
			WHERE '` + extraPrefix + `' || id = ANY($1) AND sourcepath IS NULL AND sourcedeletedat IS NOT NULL`} {
		rows, err := r.pool.Query(ctx, sql, nonNil(names))
		if err == nil {
			var id string
			var d trashed
			_, err = pgx.ForEachRow(rows, []any{&id, &d.at, &d.lay, &d.item, &d.size, &d.qh1}, func() error {
				noted[id] = d
				return nil
			})
		}
		if err != nil && !isUndefinedTable(err) {
			return nil, err
		}
	}
	return noted, nil
}

// lastMoved is when a file was moved into one of the folders dirs last, or into a
// folder of a move in it ("" for none).
func lastMoved(dirs ...string) (time.Time, error) {
	var last time.Time
	for _, dir := range named(dirs) {
		fi, err := storage.Stat(dir)
		if NotThere(err) {
			continue
		}
		if err != nil {
			return last, err
		}
		entries, err := storage.ReadDir(dir)
		if err != nil {
			return last, err
		}
		for _, e := range entries {
			if in, err := e.Info(); e.IsDir() && err == nil && in.ModTime().After(fi.ModTime()) {
				fi = in
			}
		}
		if fi.ModTime().After(last) {
			last = fi.ModTime()
		}
	}
	return last, nil
}
