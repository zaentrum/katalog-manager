package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The retire job retires an original another file took the place of as its
// title's (superseded, superseded.go) once the title's master no longer needs
// it: once a version of the title made without it is complete — its master,
// the version that plays — and verified as a retirement verifies a version.
// It is the replace's word that has it go (deleteOldFile), so it does
// whatever library.originals says; the rest holds it as an original is held,
// the same path, the same checks:
//
//  1. Due: the source is superseded; the title does not hold its originals
//     (retirehold); none of its steps that read an original waits or runs;
//     its master — the title's complete version made of the file that took
//     its place, the latest one when the title was given another file more
//     than once (supersededby, followed) — is not made of it and has been
//     complete for library.superseded.delay (7d: a wrong file given in its
//     place can still be taken back). While the latest file has no
//     complete version, nothing it took the place of is retired. One whose
//     retirement failed is looked at again an hour later. Each counts against
//     library.retire.rate.
//  2. The owner's rules: what deleting it gives up against the master — the
//     deletion gate of the master's package for the original's record — must
//     lie within library.superseded.accept (maxAudioChannels, surround,
//     losslessAudio, objectAudio and stereo3d by default; maxAudioChannels
//     only while the master keeps a stereo track), or within what an admin
//     accepted of it. Anything else, as dolbyVision, a language or a track,
//     and an original whose record does not tell, holds it for an admin
//     (decideSupersededOriginal), superseded, its row saying what it gives
//     up (supersededhold, against which master); a new master looks at it
//     again, and an admin keeps it or has it go. One an admin keeps is never
//     retired by the job. Where the records can't tell what the master
//     carries of the original's subtitles (SubtitlesUnknown) nothing is
//     accepted, by the setting or an admin: its retirement fails, saying
//     why, and it is looked at again an hour later.
//  3. Claim (tx A, under the title's lock): retiring, its event's id and
//     moment and its trash noted; supersededby stays, which tells this
//     retirement from another's.
//  4. Check: the file is where the catalog says, under a root the retire job
//     deletes under or in its version's folder, outside the package store,
//     no file of a title any more, and the one recorded (its size and quick
//     hash); its record verifies, when it has one; the master verifies.
//  5. Its original-deleted event, when the source has its record in the
//     title's folder: naming the version made of it (the one whose folder
//     keeps it, else the latest), accepting what that version's gate names
//     where its folder is there still (the contract asks for all of it and no
//     more, so that gate has to let the original go too, by the same rules),
//     else what deleting it gives up against the master, its reason the
//     master that took its place, what deleting it
//     gives up against it — the gate against the master, all of it — and on
//     whose word. A source with no record — an original replaced before any
//     version was made of it, which an admin accepted — has no event: nothing
//     in the title's folder names it, and its row records its deletion. Its
//     row's lost is the gate against the master.
//  6. Move it into the trash, .work/trash/<day>/<sourceId>/ (deleteFiles),
//     alone: the subtitle files beside it stay the title's where they are. It is
//     asked again there, and put back where it may not go (retire_move.go).
//  7. tx B: the source is deleted, by the retire job; the title's retire step
//     is left alone, the new original's to come. With a trash grace of 0 its
//     file is unlinked now, else purged once library.trash.grace is over.
//
// Called off before its deletion is noted — the title holds its originals, its
// pipeline reads an original again, its master changed — it is superseded
// again, an event recorded taken back; one that fails before its event is too,
// saying why. One a stop left in the trash is asked again by the next pass, and
// finished or put back; one of no event is put back.
// Nothing in it is a replace's own: an original superseded however is retired so
// once its title's master is verified.

// SupersededRetiredBy is who deletes a superseded original, as its event and
// its row say.
const SupersededRetiredBy = "katalog-manager (a superseded original, retired once its title's master is verified)"

// supersededReason is why a superseded original is deleted, as its event
// says: the source that took its place, and the title's master.
func supersededReason(by, master string) string {
	return fmt.Sprintf("another file took its place as the title's (source %s), and version %s of the title, made without it, "+
		"is complete and verified", by, master)
}

// supersededRetry is how long a superseded original whose retirement failed,
// or was held, waits before it is looked at again.
const supersededRetry = time.Hour

// supersededOriginals retires the superseded originals that are due, at most
// budget: it answers how many were deleted, how many were held for an admin
// and how many failed.
func (r *Retirer) supersededOriginals(ctx context.Context, p Paths, set Settings, now time.Time, budget int) (done, held, failed int,
	err error) {
	ids, err := r.supersededDue(ctx, set, now, budget)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("the superseded originals due: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil || dblock.Lost(ctx) != nil {
			break
		}
		s, err := SourceByID(ctx, r.pool, id)
		if err != nil {
			return done, held, failed, err
		}
		if s == nil || s.State != SourceSuperseded {
			continue
		}
		by, err := SupersededBy(ctx, r.pool, s.ID)
		if err != nil {
			return done, held, failed, err
		}
		rt := &retirement{src: s, superseded: by}
		deleted, err := r.retireOf(ctx, p, set, now, rt)
		switch {
		case errors.Is(err, errHeld):
			held++
			// named each time it is held, saying why
			kind := KeptSuperseded
			if rt.noRecord {
				kind = KeptNoRecord
			}
			r.keep(Kept{SourceID: s.ID, ItemID: s.ItemID, Why: rt.why, For: kind})
		case err != nil:
			failed++
			errs = append(errs, err)
			if rt.unknown {
				r.keep(Kept{SourceID: s.ID, ItemID: s.ItemID, Why: rt.why, For: KeptSuperseded})
			}
		case deleted:
			done++
		}
	}
	return done, held, failed, errors.Join(errs...)
}

// supersededDue are the superseded originals whose retirement is due, those
// superseded first first, one that failed or was held an hour later: of a
// title that does not hold its originals, its steps that read an original
// over, whose master is not made of it and complete for
// library.superseded.delay.
// One held by an older deletion check is due again: what that one said is no
// verdict of this one. None on a catalog without migration 056 or 074.
func (r *Retirer) supersededDue(ctx context.Context, set Settings, now time.Time, n int) ([]string, error) {
	rows, err := r.pool.Query(ctx, `WITH RECURSIVE chain(start, id, depth) AS (
			SELECT s.id, s.supersededby, 1 FROM com_nalet_katalog_itemsources s
			WHERE s.state = 'superseded' AND s.supersededby IS NOT NULL
			UNION ALL
			SELECT c.start, n.supersededby, c.depth + 1 FROM chain c
			JOIN com_nalet_katalog_itemsources n ON n.id = c.id
			WHERE n.supersededby IS NOT NULL AND c.depth < `+chainDepthSQL+`),
		latest AS (SELECT DISTINCT ON (start) start, id FROM chain ORDER BY start, depth DESC)
		SELECT s.id FROM com_nalet_katalog_itemsources s
		JOIN latest l ON l.start = s.id
		JOIN com_nalet_katalog_items i ON i.id = s.item_id
		JOIN com_nalet_katalog_itemversions v ON v.item_id = s.item_id AND v.state = 'complete' AND NOT (s.id = ANY(v.sourceids))
		  AND l.id = ANY(v.sourceids)
		WHERE s.state = 'superseded' AND s.supersededby IS NOT NULL AND NOT i.retirehold AND `+onFirst+`
		  AND s.supersededdecision IS DISTINCT FROM 'keep'
		  AND (s.supersededhold IS NULL OR s.supersededdecision = 'accept' OR s.supersededholdfor IS DISTINCT FROM v.id
			OR s.supersededholdcheck IS DISTINCT FROM `+strconv.Itoa(RecordLogic)+`)
		  AND v.completedat + make_interval(secs => $1::float8) <= $2::timestamptz
		  AND (s.error IS NULL OR s.modifiedat + make_interval(secs => $5::float8) <= $2::timestamptz)
		  AND `+originalStepsOver("s.item_id", "$3")+`
		  AND NOT (s.id = ANY($6))
		ORDER BY s.error IS NOT NULL, s.supersededat, s.id
		LIMIT $4`, set.SupersededDelay.Seconds(), now, processing.OriginalSteps, n, supersededRetry.Seconds(), r.waits())
	if isUndefinedColumn(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// chainDepth is how many files a title may have been given one after the
// other that the chain of a superseded original is followed through: more is
// no chain the library makes.
const (
	chainDepth    = 64
	chainDepthSQL = "64"
)

// LatestOf is the source at the end of the chain of the source id: the one
// that took its place, the one that took that one's, and so on, as their
// rows name them (supersededby); id itself when nothing took its place. An
// error when the chain is longer than chainDepth, or comes back to itself.
func LatestOf(ctx context.Context, q Querier, id string) (string, error) {
	seen := map[string]bool{id: true}
	cur := id
	for range chainDepth {
		next, err := SupersededBy(ctx, q, cur)
		if err != nil || next == "" {
			return cur, err
		}
		if seen[next] {
			return "", fmt.Errorf("the sources that took the place of source %s come back to %s", id, next)
		}
		seen[next], cur = true, next
	}
	return "", fmt.Errorf("the sources that took the place of source %s are more than %d", id, chainDepth)
}

// masterOf is the master of the title of the superseded original s that no
// longer needs it: its complete version, when that is made of the latest of
// the files that took the place of s (LatestOf) and not of s; nil when there
// is none, as while the latest file has no complete version.
func (r *Retirer) masterOf(ctx context.Context, s *Source) (*Version, error) {
	return masterNow(ctx, r.pool, s)
}

// masterNow is masterOf as q reads the catalog.
func masterNow(ctx context.Context, q Querier, s *Source) (*Version, error) {
	latest, err := LatestOf(ctx, q, s.ID)
	if err != nil {
		return nil, err
	}
	v, err := Current(ctx, q, s.ItemID)
	if err != nil || v == nil || latest == s.ID || slices.Contains(v.SourceIDs, s.ID) || !slices.Contains(v.SourceIDs, latest) {
		return nil, err
	}
	return v, nil
}

// retireSuperseded takes the retirement of the superseded original of rt
// through what is left of it (see the top of this file). It answers whether
// the original is deleted now (and rt.why why not, when that is no failure);
// an error when it is not and should be: its row says why.
func (r *Retirer) retireSuperseded(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) (bool, error) {
	s := rt.src
	rt.auth = Authority{By: SupersededRetiredBy}
	pl, err := PlaceOf(ctx, r.pool, s.ItemID)
	if errors.Is(err, ErrNoItem) {
		rt.why = "the title was deleted meanwhile"
		return false, nil
	}
	if err != nil {
		return false, r.fail(ctx, rt, fmt.Sprintf("the title has no folder in the library: %v; nothing is deleted", err))
	}
	rt.itemDir = p.ItemDir(pl)
	recorded, _, err := r.eventOf(rt)
	if err != nil {
		return false, r.failed(ctx, rt, err)
	}
	if err := r.resumed(ctx, rt, recorded); err != nil {
		return false, r.failed(ctx, rt, err)
	}
	hasRecord, err := Recorded(rt.itemDir, s)
	if err != nil {
		return false, r.failed(ctx, rt, err)
	}
	switch {
	case recorded != "":
		if err := r.fromSupersededEvent(rt, recorded); err != nil {
			return false, r.notGone(ctx, rt, err)
		}
		master, err := r.masterOf(ctx, s)
		if err != nil {
			return false, err
		}
		if err := r.readFailed(ctx, set, now, rt, master); err != nil {
			return false, r.notGone(ctx, rt, err)
		}
	case s.State == SourceRetiring && !hasRecord && gone(s.ArrivalPath):
		// No record, so no event: where its file left its place in this
		// retirement (left, which deleteFiles asks), it goes on with tx B.
		rt.by = rt.auth.By
	default:
		if s.State == SourceRetiring {
			if why, err := r.supersededCalledOff(ctx, r.pool, rt); err != nil {
				return false, err
			} else if why != "" {
				return false, r.callOff(ctx, rt, why)
			}
		}
		if err := r.prepareSuperseded(ctx, p, set, now, rt); err != nil || rt.src == nil {
			return false, err // errHeld: kept for its surround
		}
	}
	if deleted, err := r.goes(ctx, p, set, now, rt); err != nil || !deleted {
		return false, err
	}
	where := "unlinked (library.trash.grace is 0)"
	if set.TrashGrace > 0 {
		where = "moved into the trash " + trashOf(p, rt)
	}
	master := "verified before"
	if rt.ver != nil {
		master = "version " + rt.ver.ID
	}
	log.Printf("library: superseded original %s of item %s (%s) is retired, %s; its title's master: %s", s.ID, s.ItemID,
		s.Filename, where, master)
	return true, nil
}

// gone reports whether nothing is at path any more (nil: no path).
func gone(path *string) bool {
	if path == nil {
		return true
	}
	_, err := storage.Lstat(*path)
	return errors.Is(err, os.ErrNotExist)
}

// fromSupersededEvent reads what the recorded event of a superseded
// original's retirement says: what the deletion accepted, and by whom. Its
// sidecars stay where they are, and nothing else of it is needed.
func (r *Retirer) fromSupersededEvent(rt *retirement, dir string) error {
	ev, err := readEvent(dir)
	if err != nil {
		return err
	}
	acc, _ := ev.Get("accepted")
	rt.accepted = stringsOf(acc)
	by, _ := ev.Get("by")
	rt.by, _ = by.(string)
	return nil
}

// supersededCalledOff says why the retirement of the superseded original of
// rt is called off, as q reads the catalog now, whether its event is recorded or
// not: the title holds its originals, its pipeline reads an original again, or
// its master needs it or is another than the one asked about; "" when it goes
// on.
func (r *Retirer) supersededCalledOff(ctx context.Context, q Querier, rt *retirement) (string, error) {
	var held, busy bool
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT retirehold FROM com_nalet_katalog_items WHERE id = $1), false),
		NOT `+originalStepsOver("$1", "$2"), rt.src.ItemID, processing.OriginalSteps).Scan(&held, &busy)
	switch {
	case err != nil:
		return "", err
	case held:
		return "the title holds its originals (retirehold): the superseded original is kept", nil
	case busy:
		return "the title's pipeline reads an original again: the retirement waits for it", nil
	}
	if rt.checked {
		if failed, err := originalFailed(ctx, q, rt.src.ID); err != nil {
			return "", err
		} else if failed {
			return "the last check of the superseded original failed: it is kept", nil
		}
	}
	master, err := masterNow(ctx, q, rt.src)
	asked := rt.stands // whose package was read for it, else the one checked
	if asked == nil {
		asked = rt.ver
	}
	switch {
	case err != nil:
		return "", err
	case master == nil:
		return "no complete version of the title made of the file that took its place holds: the superseded original is kept", nil
	case asked != nil && master.ID != asked.ID:
		return "the title's master changed meanwhile, to version " + master.ID + ": it is looked at again", nil
	case rt.checked && master.FailedAt != nil:
		return "the last check of the title's master, version " + master.ID + ", failed: the superseded original is kept", nil
	}
	return "", nil
}

// prepareSuperseded is steps 2 to 5 of the retirement of a superseded
// original (see the top of this file): held, claimed, checked, its event
// recorded. rt.src is nil when it was not claimed after all, or its
// retirement was called off.
func (r *Retirer) prepareSuperseded(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) error {
	s := rt.src
	master, err := r.masterOf(ctx, s)
	if err != nil {
		return err
	}
	if master == nil {
		why := "no complete version of the title made of the file that took its place holds: the superseded original is kept"
		if s.State == SourceRetiring {
			err := r.callOff(ctx, rt, why)
			rt.src = nil
			return err
		}
		rt.why, rt.src = why, nil
		return nil
	}
	rt.ver = master
	rt.mark, _ = packagesMark(rt.itemDir)
	recorded, err := Recorded(rt.itemDir, s)
	if err != nil {
		return err
	}
	held, final, err := r.heldForAnAdmin(ctx, set, rt, master, recorded)
	if err != nil {
		return err
	}
	if held != "" {
		if s.State == SourceRetiring {
			// claimed when the rules let it go, and they do not now: it is
			// superseded again, and held at its next turn
			err := r.callOff(ctx, rt, held)
			rt.src = nil
			return err
		}
		if err := r.holdSuperseded(ctx, rt, held, final); err != nil {
			return err
		}
		rt.noRecord = !recorded
		rt.src = nil
		return errHeld
	}
	letGo(ctx, r.pool, "com_nalet_katalog_itemsources", s.ID)
	if s.State == SourceSuperseded {
		claimed, err := r.claimSuperseded(ctx, p, now, rt)
		if err == nil && !claimed {
			rt.why = "its retirement could not be claimed: it is no superseded original of a title whose master is complete " +
				"and made without it, not held, its pipeline idle, any more"
		}
		if err != nil || !claimed {
			rt.src = nil
			return err
		}
	} else if s.RetireEventID == nil || s.RetireEventAt == nil {
		return r.fail(ctx, rt, "its retirement was claimed without its event's id and moment; nothing is deleted")
	}
	s = rt.src
	if s.ArrivalPath == nil {
		return r.fail(ctx, rt, "the catalog does not say where the original lies; nothing is deleted")
	}
	path := *s.ArrivalPath
	if r.cfg.PackagesRoot != "" && Within(r.cfg.PackagesRoot, path) {
		return r.fail(ctx, rt, path+" is under the package store, where the retire job deletes nothing; nothing is deleted")
	}
	if _, err := r.originalRootOf(p, rt, path); err != nil {
		return r.fail(ctx, rt, err.Error()+"; nothing is deleted")
	}
	if why, err := r.fileOfATitle(ctx, path); err != nil {
		return err
	} else if why != "" {
		return r.fail(ctx, rt, path+" is "+why+"; nothing is deleted")
	}
	if err := isRecordedOriginal(path, s.SizeBytes, s.QH1); err != nil {
		return r.fail(ctx, rt, err.Error())
	}
	if why, err := r.heldElsewhere(ctx, rt, path); err != nil {
		return err
	} else if why != "" {
		return r.fail(ctx, rt, "the original "+path+" stays: "+why)
	}
	if recorded {
		if rt.record, err = VerifySource(SourceDir(rt.itemDir, s.ID)); err != nil {
			return r.fail(ctx, rt, fmt.Sprintf("the source's record does not verify: %v; the original is kept", err))
		}
	}
	level, err := r.verify(ctx, set, now, master, rt.clock)
	if err != nil {
		return r.fail(ctx, rt, fmt.Sprintf("the title's master, version %s, does not verify (%s): %v; the original is kept",
			master.ID, level, err))
	}
	if err := r.readOriginal(ctx, rt, path); err != nil {
		return r.originalKept(ctx, rt, err)
	}
	rt.checked = true
	if why, err := r.supersededCalledOff(ctx, r.pool, rt); err != nil {
		return err
	} else if why != "" {
		err := r.callOff(ctx, rt, why)
		rt.src = nil
		return err
	}
	// the gate asked again, after the master's verification and right before
	// the event is written and the file goes: what a read or a record changed
	// since it was asked first keeps it
	if beforeSupersededGateAgain != nil {
		beforeSupersededGateAgain()
	}
	if held, _, err := r.heldForAnAdmin(ctx, set, rt, master, recorded); err != nil {
		return err
	} else if held != "" {
		err := r.callOff(ctx, rt, held)
		rt.src = nil
		return err
	}
	if recorded {
		vid, err := r.versionMadeOf(ctx, rt)
		if err != nil {
			return err
		}
		if vid != "" {
			if err := r.claimedStill(ctx, rt); err != nil {
				return err
			}
			reason := supersededReason(rt.superseded, master.ID) + "; " + rt.word
			recording()
			if _, err := WriteEvent(rt.itemDir, Event{ID: *s.RetireEventID, At: *s.RetireEventAt, By: rt.auth.By,
				Kind: EventOriginalDeleted, VersionID: vid, SourceID: s.ID, Reason: &reason, Accepted: rt.accepted,
				CaptionsRead: CaptionsReadOf(rt.read)}); err != nil {
				return r.unrecorded(ctx, rt, err)
			}
		}
	}
	rt.by = rt.auth.By
	return nil
}

// beforeSupersededGateAgain is a test's seam: called right before a
// superseded original's retirement asks the gate again; nil in the service.
var beforeSupersededGateAgain func()

// versionMadeOf is the version of the title made of the superseded original
// of rt, which its event names: the one whose folder keeps it, else the
// latest made of it, one removed last; "" when none was.
func (r *Retirer) versionMadeOf(ctx context.Context, rt *retirement) (string, error) {
	s := rt.src
	if vid, ok := VersionFolderOf(rt.itemDir, deref(s.ArrivalPath)); ok && IsOriginalName(filepath.Base(deref(s.ArrivalPath))) {
		return vid, nil
	}
	var vid string
	err := r.pool.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND $2 = ANY(sourceids)
		ORDER BY state = 'removed', createdat DESC, id DESC LIMIT 1`, s.ItemID, s.ID).Scan(&vid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return vid, err
}

// fileOfATitle says what of the catalog the file at path is still, "" when
// nothing is: a playback asset's file, of any title, or a live extra's.
func (r *Retirer) fileOfATitle(ctx context.Context, path string) (string, error) {
	var item string
	err := r.pool.QueryRow(ctx, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1 ORDER BY item_id LIMIT 1`,
		path).Scan(&item)
	if err == nil {
		return "a file of item " + item + " still", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	var extra bool
	err = r.pool.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_itemextras') IS NOT NULL
		AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras WHERE sourcepath = $1 AND removedat IS NULL)`, path).Scan(&extra)
	if err != nil || !extra {
		return "", err
	}
	return "an extra's file still", nil
}

// claimSuperseded is tx A of a superseded original's retirement: under the
// title's lock, the source is retiring if it still qualifies — superseded,
// the title not holding its originals, its master rt.ver complete, made of
// the latest of the files that took its place as the chain reads under the
// lock, and not made of it, its steps that read an original over —, its
// event's id and moment and its trash noted. It stays superseded by the
// source that took its place.
func (r *Retirer) claimSuperseded(ctx context.Context, p Paths, now time.Time, rt *retirement) (bool, error) {
	s := rt.src
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, s.ItemID); err != nil {
		return false, err
	}
	latest, err := LatestOf(ctx, tx, s.ID)
	if err != nil {
		return false, err
	}
	at := now.Truncate(time.Second)
	claimed, err := sourceRow(ctx, tx, `UPDATE com_nalet_katalog_itemsources s SET state = 'retiring', retireeventid = $2,
			retireeventat = $3, trashpath = $4, error = NULL, modifiedat = now()
		WHERE s.id = $1 AND s.state = 'superseded' AND s.supersededby IS NOT NULL AND $7::text <> s.id
		  AND NOT COALESCE((SELECT retirehold FROM com_nalet_katalog_items i WHERE i.id = s.item_id), true)
		  AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v
			WHERE v.id = $5 AND v.item_id = s.item_id AND v.state = 'complete' AND NOT (s.id = ANY(v.sourceids))
			  AND $7::text = ANY(v.sourceids))
		  AND `+originalStepsOver("s.item_id", "$6")+`
		RETURNING `+sourceCols, s.ID, NewID(), at, p.TrashDir(at, s.ID), rt.ver.ID, processing.OriginalSteps, latest)
	if err != nil || claimed == nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	rt.src = claimed
	return true, nil
}

// supersededVerdict is what the gate and the owner's rules say of a superseded
// original (judgeSuperseded).
type supersededVerdict struct {
	why     string   // why it is kept, "" where it may go
	final   bool     // no admin's word lets it go
	unknown bool     // what it gives up isn't known: looked at again, no hold for an admin
	accepts []string // what its event accepts
	numbers bool     // it is kept for missing numbers alone (heldForNumbers)
	codes   []string // why it is kept, as a fact tells it; nil where a gate can't be read
}

// heldForAnAdmin says why the superseded original of rt is kept against its
// master, "" when the owner's rules let it go (step 2, judgeSuperseded); final
// says no admin's word lets it go. Where what it gives up isn't known its
// retirement fails, saying why.
func (r *Retirer) heldForAnAdmin(ctx context.Context, set Settings, rt *retirement, master *Version, recorded bool) (why string,
	final bool, err error) {
	j, err := r.judgeSuperseded(ctx, set, rt, master, recorded)
	if err != nil {
		return "", false, err
	}
	rt.codes = j.codes
	if j.unknown {
		rt.unknown = true
		return "", false, r.fail(ctx, rt, j.why+"; nothing is deleted")
	}
	rt.accepted, rt.numbers = j.accepts, j.numbers
	return j.why, j.final, nil
}

// judgeSuperseded judges the superseded original of rt: what deleting it gives
// up against the master is nothing but what the master spec drops by design
// (ADR-0015: SpecDrops), and of that, lies within library.superseded.accept
// and what an admin accepted of it; else it is kept, final where it gives up
// more than the spec drops, or no record tells what it carries (a master that
// carries it lets it go). Where the folder of the version its event names is
// there still, that version's gate has to let it go by the same rules: the
// contract holds the event to it. It notes, on rt, what it gives up (lost) and
// on whose word (word).
func (r *Retirer) judgeSuperseded(ctx context.Context, set Settings, rt *retirement, master *Version, recorded bool) (
	supersededVerdict, error) {
	s := rt.src
	var decision, decidedBy *string
	var accepted []byte
	err := r.pool.QueryRow(ctx, `SELECT supersededdecision, supersededaccepted, supersededdecidedby
		FROM com_nalet_katalog_itemsources WHERE id = $1`, s.ID).Scan(&decision, &accepted, &decidedBy)
	if err != nil {
		return supersededVerdict{}, err
	}
	admin := deref(decision) == DecisionAccept
	if !recorded {
		return supersededVerdict{final: true, codes: []string{keptNoRecord}, why: "no record of it tells what it carries, so what deleting it gives up against version " +
			master.ID + " can't be told"}, nil
	}
	facts, err := FactsOf(ctx, r.pool, s)
	if err != nil {
		return supersededVerdict{}, err
	}
	// the master is made of the file that took its place: its package's
	// picture, scan and record are that file's
	of := facts
	of.Master = true
	g, err := ReadGateWith(rt.itemDir, master.ID, of, s.ID)
	asked := map[string]Gate{}
	if err == nil {
		asked[master.ID] = g
	}
	defer func() { r.sayReasons(s, asked) }()
	// whether its retirement waits on its captions alone, that the captions
	// backfill reads them first
	if err := MarkCaptionsWaiting(ctx, r.pool, s, err == nil && g.OnlyCaptionsUnknown()); err != nil {
		return supersededVerdict{}, err
	}
	switch {
	case err != nil:
		return supersededVerdict{unknown: true, why: fmt.Sprintf("the essences of the source and of version %s cannot be read: %v",
			master.ID, err)}, nil
	case g.Unknown != "":
		// no loss an admin or the setting accepts: kept until a master whose
		// records tell
		return supersededVerdict{unknown: true, codes: g.keepsFor(), why: fmt.Sprintf("what deleting it gives up against version %s is not known: %s",
			master.ID, g.Unknown)}, nil
	}
	losses := g.Lost
	rt.lost = losses
	rt.read = g.read
	gives := orNothing(losses)
	if beyond := g.Beyond(); len(beyond) > 0 {
		// how many tracks of a language each has, that whoever asked for it to
		// go sees what keeps it
		detail := ""
		if notes := append(slices.Clone(g.Labels), g.Scan, g.Captions); len(notes) > 2 || g.Scan != "" || g.Captions != "" {
			detail = " (" + strings.Join(slices.DeleteFunc(notes, func(n string) bool { return n == "" }), "; ") + ")"
		}
		return supersededVerdict{final: true, codes: g.keepsFor(), why: fmt.Sprintf("deleting it gives up, against version %s: %s%s; %s is more than the "+
			"master spec drops by design%s", master.ID, gives, detail, LossesWords(beyond), specNote(beyond))}, nil
	}
	// the setting narrows what the spec drops, and an admin's word what the
	// setting leaves out of it; neither widens it
	var byAdmin []string
	if admin {
		byAdmin = namesOf(accepted)
	}
	over := func(names []string, dropped map[string]bool) (out []string) {
		for _, l := range names {
			word := l
			if strings.HasPrefix(l, "audioChannels:") {
				word = "maxAudioChannels" // the channels of one track go by the word for them all
			}
			if !dropped[l] || !slices.Contains(set.SupersededAccept, word) && !slices.Contains(byAdmin, word) {
				out = append(out, l)
			}
		}
		return out
	}
	if not := over(losses, g.Dropped()); len(not) > 0 {
		return supersededVerdict{codes: keptCodesOf(not...), why: fmt.Sprintf("deleting it gives up, against version %s: %s; %s is not within "+
			"library.superseded.accept (%s)", master.ID, gives, LossesWords(not), orNone(set.SupersededAccept))}, nil
	}
	accepts := slices.Clone(losses)
	vid, err := r.versionMadeOf(ctx, rt)
	if err != nil {
		return supersededVerdict{}, err
	}
	if _, err := storage.Stat(VersionDir(rt.itemDir, vid)); vid != "" && err == nil {
		old, err := ReadGateWith(rt.itemDir, vid, facts, s.ID)
		if err == nil {
			asked[vid] = old
		}
		why, codes := old.Keeps(), old.keepsFor()
		if err != nil {
			why = fmt.Sprintf("the deletion gate cannot be read: %v", err)
		} else if not := over(old.Accepts(), old.Dropped()); why == "" && len(not) > 0 {
			why, codes = "deleting it gives up "+LossesWords(not)+", not within library.superseded.accept", keptCodesOf(not...)
		}
		if why != "" {
			why = fmt.Sprintf("against version %s, made of it and there still: %s", vid, why)
			// numbers its package doesn't say keep it until they are filled
			// in: an admin is told, by a hold, and it is looked at again once
			// a package changes (refilled). Not one an admin accepted, whose
			// word the hold would take back, nor one anything else keeps: those
			// are looked at again as before
			if err == nil && !admin && heldForNumbers(old) && !slices.ContainsFunc(over(old.Accepts(), old.Dropped()),
				func(n string) bool { return !lacking(n, old.Contract()[n]) }) {
				return supersededVerdict{final: true, numbers: true, why: why, codes: codes}, nil
			}
			return supersededVerdict{unknown: true, why: why, codes: codes}, nil
		}
		accepts = old.Accepts()
	}
	rt.word = "what it gives up, " + gives + ", within library.superseded.accept"
	if admin && slices.ContainsFunc(byAdmin, func(n string) bool { return g.Dropped()[n] }) {
		rt.word = "what it gives up, " + gives + ", accepted by library.superseded.accept and by " + deref(decidedBy)
	}
	return supersededVerdict{accepts: accepts}, nil
}

// keepsStereo reports whether a package whose essence is pkg keeps a stereo
// track: two channels or more.
func keepsStereo(pkg Doc) bool {
	v, _ := pkg.Get("maxAudioChannels")
	n, ok := toFloat(v)
	return ok && n >= 2
}

// specNote says why a name of what the spec drops is beyond it here: the
// channels while the master keeps no stereo track, Dolby Vision while it
// keeps no HDR of it.
func specNote(beyond []string) string {
	var out string
	if slices.Contains(beyond, "maxAudioChannels") {
		out += "; the audio channels are given up only while the master keeps a stereo track, and it keeps none"
	}
	if slices.Contains(beyond, "dolbyVision") {
		out += "; Dolby Vision is given up only while the master keeps the HDR (HDR10, or HLG of an HLG base), and it keeps none"
	}
	return out
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// orNothing are the names of the gate as a person reads them.
func orNothing(names []string) string {
	if len(names) == 0 {
		return "nothing"
	}
	return LossesWords(names)
}

// holdSuperseded holds the superseded original of rt for an admin, against
// its master rt.ver, saying why (why) and what deleting it gives up
// (rt.lost; none when no record tells), or, final, keeps it, no admin's word
// letting it go: it stays superseded, a decision to
// accept it that no longer covers what it gives up is undone, and a new
// master looks at it again (supersededDue).
func (r *Retirer) holdSuperseded(ctx context.Context, rt *retirement, why string, final bool) error {
	if away := r.wasAway(ctx, rt); away != "" { // a record that could not be read then is not missing
		return r.wait(ctx, rt, away)
	}
	s := rt.src
	var losses any
	if rt.lost != nil {
		losses = nonNil(rt.lost)
	}
	switch {
	case rt.numbers:
		// no word of an admin's is asked for: a KEEP would keep it past the
		// numbers being filled in
		why = "kept: " + why
	case final:
		why = "kept: " + why + "; no admin's word lets it go (decideSupersededOriginal keeps it for good)"
	default:
		why = "kept for an admin: " + why + "; decideSupersededOriginal accepts it (it is retired) or keeps it"
	}
	rt.why = why
	if _, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET supersededhold = left($2, 1000), supersededholdfor = $3,
			supersededholdcheck = $5, supersededlosses = $4, supersededdecision = CASE WHEN supersededdecision = 'accept' THEN NULL ELSE supersededdecision END,
			supersededaccepted = CASE WHEN supersededdecision = 'accept' THEN NULL ELSE supersededaccepted END,
			keptfor = COALESCE($6, keptfor), error = NULL, modifiedat = now()
		WHERE id = $1 AND state = 'superseded'`, s.ID, why, rt.ver.ID, losses, RecordLogic, rt.codes); err != nil {
		return err
	}
	if err := r.noteHeld(ctx, s.ID, rt.holdMark()); err != nil {
		return err
	}
	r.say("source:"+s.ID, fmt.Sprintf("superseded original %s of item %s is %s", s.ID, s.ItemID, why))
	return nil
}
