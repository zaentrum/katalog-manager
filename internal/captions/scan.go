package captions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The scan of every packet of an original's picture. The windows are samples:
// the deletion check takes "no closed captions" of an original only where they
// show none and a scan of every packet finds none. The backfill asks for that
// scan (Job.Scan) of an original whose windows show none and that has no
// complete scan of its file and its record, where a deletion of it may be
// considered (its title has a complete version); one whose scan is of an older
// form than the plan's is scanned again only once a deletion of it was looked
// at (deletionAsked). It reads the
// whole file, so it is asked for only where an installation switches it on
// (captions.scan), of one original at a time in the whole installation, at
// most captions.scan.perday in 24 hours, inside the backfill's window, only
// where no original waits for its windows to be read, and only of a worker
// that says it can (Asker.Scan).
//
// What a scan found is kept in its read's report as it was sent, where the
// deletion check reads it. The backfill's own note of it (migration 075) says
// whether another one is wanted, and decides nothing of a deletion.

// The settings of the scans, read on every claim.
const (
	// SettingScan is on or off (the default): whether scans of every packet
	// are asked for at all.
	SettingScan = "captions.scan"
	// SettingScansPerDay is how many scans are handed out in 24 hours at most
	// (24); 0 hands out none.
	SettingScansPerDay = "captions.scan.perday"
	// DefaultScansPerDay is SettingScansPerDay's default.
	DefaultScansPerDay = 24
)

const (
	// MaxScanFailures is how many scans of a file may fail in a row, and how
	// many the end of the window may cut, before no more are asked for: until
	// its file is another, or an admin asks again (RetryScans).
	MaxScanFailures = 3
	// ScanLeaseLeast is the shortest lease of a claim with a scan, whatever
	// captions.backfill.lease says: its worker says every minute that it goes
	// on (Hold), which begins it again.
	ScanLeaseLeast = 5 * time.Minute
	// scannerSeen is how long after its last claim a worker that can make a
	// scan counts as there: one with nothing to do asks every hour at least.
	scannerSeen = 2 * time.Hour
	// scanDay is what the daily pace counts by.
	scanDay = 24 * time.Hour
	// a scan is started with 10 minutes of its window left at least, and with
	// what three reads of its file take at 50 MB/s (the analyzer gives one
	// back that has less)
	scanLeastSQL = `GREATEST(600::float8, 3 * s.sizebytes / 50e6::float8)`
)

// ErrScanOff ends a scan that goes on where the scans were switched off.
var ErrScanOff = errors.New("no scan is wanted any more: " + SettingScan + " or " + SettingBackfill + " is off")

// ErrLate is the answer for a scan reported after its claim's lease ended: it
// is no word of "none". The original is handed out again, and its worker, which
// keeps the report, sends it for that claim.
var ErrLate = errors.New("the claim's lease ended before its scan was reported: report it for the original's next claim")

// scanOfFile is the SQL condition that what the row c says of its scans is of
// the file the source s is now.
func scanOfFile(c, s string) string {
	return `(` + c + `.scansize IS NOT DISTINCT FROM ` + s + `.sizebytes
		AND (` + c + `.scanqh1 IS NULL OR ` + s + `.qh1 IS NULL OR ` + c + `.scanqh1 = ` + s + `.qh1))`
}

// Why an original whose scan is asked for waits, for no fault of its own.
const (
	waitsPlace   = "original: not at its place"
	waitsRecord  = "record: not readable"
	waitsStorage = "storage: away during the scan"
)

// scanSetBack is the SQL condition that the original of the row c was looked
// at for a scan and waits for no fault of its own: the others go before it.
func scanSetBack(c string) string {
	return `COALESCE(` + c + `.scanreason IN ('` + waitsPlace + `', '` + waitsRecord + `', '` + waitsStorage + `'), false)`
}

// scanWaited is the SQL condition that the original of the source s, whose
// read the row c keeps, waits for a scan of every packet: its deletion needs
// one (scanNeeded), and could be let go by one (scanHeld).
func scanWaited(c, s string) string {
	return `(` + scanNeeded(c, s) + ` AND NOT ` + scanHeld(c, s) + `)`
}

// scanHeld is the SQL condition that the deletion check keeps the original of
// the source s whatever a scan of it finds, so that none is asked for: its read
// says its windows can't tell its captions (library.FindingUnscanned: HEVC), or
// its records said so when it was looked at (library.ScanHeldBy). Of none, once
// the check takes the scan (library.ScanTellsUnscanned).
func scanHeld(c, s string) string {
	if library.ScanTellsUnscanned {
		return `false`
	}
	return `COALESCE(` + c + `.finding = '` + library.FindingUnscanned + `' OR (` + c + `.scanstate = '` + library.ScanHeld + `'
		AND ` + scanOfFile(c, s) + ` AND ` + c + `.scanrecordedat IS NOT DISTINCT FROM ` + s + `.recordedat), false)`
}

// scanNeeded is the SQL condition that the deletion of the original of the
// source s, whose read the row c keeps, needs a scan of every packet: its
// windows were read and show neither captions nor fields, its title has a
// complete version, and it has no complete scan of the file and the record of
// now that settles it (scanSettled).
func scanNeeded(c, s string) string {
	return `(` + readUsable(c, s) + `
		AND ((` + c + `.state = 'read' AND ` + c + `.captions IS NOT TRUE AND COALESCE(` + c + `.captionstreams, 0) = 0
				AND COALESCE(jsonb_array_length(` + c + `.offlist), 0) = 0 AND NOT ` + fieldsCounted(c+".captionwindows") + `)
			OR COALESCE(` + c + `.finding = '` + library.FindingUnscanned + `', false))
		AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v WHERE v.item_id = ` + s + `.item_id AND v.state = 'complete')
		AND NOT ` + scanSettled(c, s) + `)`
}

// scanSettled is the SQL condition that the row c keeps a complete scan of the
// source s as it is now, and no other is wanted: one in the form the deletion
// check reads, one that found captions, or one of an older form, which the
// check takes for none, while nothing asks for the deletion of the original
// (deletionAsked). A new form has no title read whole again for itself alone.
func scanSettled(c, s string) string {
	form := fmt.Sprint(library.ScanForm)
	return `COALESCE(` + c + `.scanstate IN ('` + library.ScanNone + `', '` + library.ScanCaptions + `', '` + library.ScanUntold + `')
		AND ` + scanOfFile(c, s) + ` AND ` + c + `.scanrecordedat IS NOT DISTINCT FROM ` + s + `.recordedat
		AND (` + c + `.scanform = ` + form + ` OR ` + c + `.scanstate = '` + library.ScanCaptions + `'
			OR (` + c + `.scanform < ` + form + ` AND NOT ` + deletionAsked(c, s) + `)), false)`
}

// deletionAsked is the SQL condition that a deletion of the original of the
// source s was looked at and waits for its closed captions: the retire job
// holds it for them (its error, or the hold of a superseded one), notes that
// its retirement waits on them alone, or left it out of a list of a person's.
func deletionAsked(c, s string) string {
	untold := func(col string) string {
		return `(COALESCE(` + col + `, '') LIKE '%` + quoted(library.ClosedCaptionsUntold) + `%'
			OR COALESCE(` + col + `, '') LIKE '%` + quoted(library.CaptionsUnscanned) + `%')`
	}
	return `(` + c + `.retirewaitingsince IS NOT NULL OR ` + untold(s+".error") + ` OR ` + untold(s+".supersededhold") + `
		OR ` + s + `.id IN (SELECT i.source_id FROM com_nalet_katalog_retirerunitems i WHERE i.source_id IS NOT NULL
			AND i.result = 'skipped' AND ` + untold("i.reason") + `))`
}

// quoted is text within an SQL literal.
func quoted(text string) string { return strings.ReplaceAll(text, "'", "''") }

// scanGivenUp is the SQL condition that as many scans of the file the source s
// is now failed, or were cut by their window, as may.
func scanGivenUp(c, s string) string {
	n := fmt.Sprint(MaxScanFailures)
	return `COALESCE(` + scanOfFile(c, s) + ` AND (` + c + `.scanfailures >= ` + n + ` OR ` + c + `.scanoverruns >= ` + n + `), false)`
}

// scanCandidatesSQL are the originals to scan, $4 of them at most: those that
// wait for a scan (scanWaited), are not claimed, not given up and not waiting
// out a backoff ($1 is now), and whose scan the rest of the window has room
// for: $2 seconds of it (null: any time), more than a scan of the file that
// the window cut had run, and of a window that opened ($3) after that cut.
// Those a window cut go first, as they need the whole of one; then those the
// retire job holds for their captions; of each, the oldest first. Those set
// back (scanSetBack) go after all of them, the one looked at longest ago first.
// there is candidatesSQL's.
func scanCandidatesSQL(there string) string {
	return `
	SELECT s.id, s.item_id, s.arrivalpath, s.sizebytes, s.qh1, s.recorddir, s.recordedat
	FROM com_nalet_katalog_itemsources s JOIN ` + store.SourceCaptionsTable + ` c ON c.source_id = s.id
	WHERE s.state IN ('present', 'superseded') AND COALESCE(s.arrivalpath, '') <> '' AND s.recordedat IS NOT NULL
	  AND ` + scanWaited("c", "s") + ` AND NOT ` + scanGivenUp("c", "s") + `
	  AND c.claimedat IS NULL AND (c.scannextat IS NULL OR c.scannextat <= $1 OR ` + scanFormedBefore("c") + `)
	  AND ($2::float8 IS NULL OR (` + scanLeastSQL + ` <= $2 AND COALESCE(c.scanseconds, 0) < $2
		AND (c.scancutat IS NULL OR c.scancutat < $3))) AND ` + there + `
	ORDER BY ` + scanSetBack("c") + `, CASE WHEN ` + scanSetBack("c") + ` THEN c.scannextat END,
		c.scancutat IS NOT NULL DESC, COALESCE(s.error LIKE $5 || '%' OR s.error LIKE $6 || '%', false) DESC, s.createdat, s.id
	LIMIT $4`
}

// scanFormed is the SQL condition that the last scan of the original of the
// row c came in a form the deletion check of now doesn't read: what keepScan
// notes of one, with the record logic of the check that said so.
func scanFormed(c string) string {
	return `COALESCE(` + c + `.scanstate = '` + library.ScanFormed + `' AND ` + c + `.scanlogic = ` + fmt.Sprint(library.RecordLogic) + `, false)`
}

// scanFormedBefore is the SQL condition that a check before this one couldn't
// read the form of the last scan of the original of the row c. This one may:
// its day is not waited out, unless the original waits for something else
// since (scanSetBack).
func scanFormedBefore(c string) string {
	return `(COALESCE(` + c + `.scanstate = '` + library.ScanFormed + `', false) AND NOT ` + scanFormed(c) + ` AND NOT ` + scanSetBack(c) + `)`
}

// scansNow is how the scans stand: those that run, those handed out in the
// last 24 hours, and whether one of the last 24 hours came in another form
// than the deletion check of now reads (scanFormed).
type scansNow struct {
	running, lastDay int
	otherForm        bool
}

// readScansNow reads how the scans stand at now; of those that run, the ones
// whose worker said so since heard (the zero time: every one claimed).
func readScansNow(ctx context.Context, q library.Querier, now, heard time.Time) (s scansNow, err error) {
	err = q.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM `+store.SourceCaptionsTable+` WHERE claimscan AND claimedat > $2),
			(SELECT count(*) FROM `+store.CaptionHandoutsTable+` WHERE scan AND handedoutat > $1),
			EXISTS (SELECT 1 FROM `+store.SourceCaptionsTable+` c WHERE `+scanFormed("c")+` AND scanat > $1)`,
		now.Add(-scanDay), heard).Scan(&s.running, &s.lastDay, &s.otherForm)
	return s, err
}

// scanLease is how long a claim with a scan is its worker's without a word.
func (s Settings) scanLease() time.Duration { return max(s.Lease, ScanLeaseLeast) }

// held is why no scan is handed out by the settings and by how the scans
// stand, "" when one may be.
func (s scansNow) held(set Settings) string {
	switch {
	case !set.Scan:
		return SettingScan + " is off"
	case set.ScansPerDay == 0:
		return SettingScansPerDay + " is 0"
	case s.otherForm:
		return "the analyzer's scans are of another form than the deletion check reads"
	case s.running > 0:
		return "a scan is running"
	case s.lastDay >= set.ScansPerDay:
		return fmt.Sprintf("%d scans were handed out in the last 24 hours (%s %d)", s.lastDay, SettingScansPerDay,
			set.ScansPerDay)
	}
	return ""
}

// scannerAsked notes that worker, which can make a scan, asked for work at now.
func scannerAsked(ctx context.Context, q library.Querier, worker string, now time.Time) error {
	if _, err := q.Exec(ctx, `INSERT INTO `+store.CaptionScannersTable+` (worker, seenat) VALUES ($1, $2)
		ON CONFLICT (worker) DO UPDATE SET seenat = EXCLUDED.seenat`, clip(worker, 255), now); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `DELETE FROM `+store.CaptionScannersTable+` WHERE seenat < $1`, now.Add(-scanDay))
	return err
}

// claimScan hands out one original to be scanned, in the claim's transaction
// tx, or none, why, and when to ask again: in an hour, or in a minute where
// originals were looked at and none can be scanned, as others may wait behind
// them. there is scanCandidatesSQL's; away says that the storage of an original
// looked at went since, and nothing of what was seen is to be kept.
func claimScan(ctx context.Context, tx pgx.Tx, there string, since time.Time, set Settings, worker string,
	now time.Time) (claim Claim, away *library.Away, err error) {
	stand, err := readScansNow(ctx, tx, now, time.Time{})
	if err != nil {
		return Claim{}, nil, err
	}
	if why := stand.held(set); why != "" {
		return idle(why, time.Hour), nil, nil
	}
	// the window's end alone is the scan's deadline: its lease moves (Hold)
	left, opened, closes := set.Window.room(now)
	cs := turns(candidates, func(limit int) ([]candidate, error) {
		return readCandidates(ctx, tx, scanCandidatesSQL(there), now, left, opened, limit, library.ClosedCaptionsUntold,
			library.CaptionsUnscanned)
	})
	for c := range cs.All() {
		if cs.Lacks(ctx, c, c.path) {
			continue
		}
		// nothing of the file is read for a reason its disk or its records
		// give already
		wait, none := scanFor(c)
		if wait != "" || none != nil {
			if away := wentAway(ctx, since, c); away != nil {
				return Claim{}, away, nil
			}
		}
		switch {
		case wait != "":
			err = scanWaits(ctx, tx, c.id, wait, now)
		case none != nil:
			err = keepVerdict(ctx, tx, c.id, *none, &c.size, c.qh1, c.recorded, now)
		default:
			// a scan reads the whole file, and lets nothing go while the
			// package it would be asked with lacks its numbers: it waits
			var lacks bool
			if lacks, err = lacksNumbers(ctx, tx, c); err != nil {
				return Claim{}, nil, err
			} else if lacks {
				if away := wentAway(ctx, since, c); away != nil {
					return Claim{}, away, nil
				}
				err = scanDeferred(ctx, tx, c.id, now)
				break
			}
			job, err := handOut(ctx, tx, c, worker, true, now)
			if err != nil {
				return Claim{}, nil, err
			}
			return Claim{Items: []Job{job}, Deadline: closes}, wentAway(ctx, since, c), nil
		}
		if err != nil {
			return Claim{}, nil, err
		}
	}
	if cs.Err != nil {
		return Claim{}, nil, cs.Err
	}
	if cs.Seen > 0 {
		return idle("none of the originals looked at can be scanned", time.Minute), nil, nil
	}
	return idle("no original waits for a scan now", time.Hour), nil, nil
}

// scanFor is why the original c waits for its scan (its disk is away, or its
// records can't be read now), or the verdict by which none is made of it: the
// deletion check keeps it whatever one finds, or its records say that none
// could tell anything. Neither: it can be scanned.
func scanFor(c candidate) (wait string, none *library.ScanVerdict) {
	if fi, err := storage.Stat(c.path); err != nil || !fi.Mode().IsRegular() {
		return waitsPlace, nil
	}
	if recordReadable(c.dir) != "" {
		return waitsRecord, nil
	}
	held, err := library.ScanHeldBy(textOf(c.dir))
	if err != nil {
		return waitsRecord, nil
	}
	if held {
		return "", &library.ScanVerdict{State: library.ScanHeld, Why: library.ScanHeldWhy}
	}
	never, err := library.ScanCantTell(textOf(c.dir), c.id)
	if err != nil {
		return waitsRecord, nil
	}
	if never != "" {
		return "", &library.ScanVerdict{State: library.ScanUntold, Why: never, Form: library.ScanForm}
	}
	return "", nil
}

// lacksNumbers reports whether the deletion gate the original c would be asked
// by needs a number its package doesn't say (library.NumbersMissing): the gate
// of its title's complete version, or, of a superseded original, of a version
// made of it too.
func lacksNumbers(ctx context.Context, tx pgx.Tx, c candidate) (bool, error) {
	src, err := library.SourceByID(ctx, tx, c.id)
	if err != nil || src == nil || c.dir == nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT v.dir, v.state = 'complete' AND s.state = 'superseded'
		FROM com_nalet_katalog_itemversions v JOIN com_nalet_katalog_itemsources s ON s.id = $1 AND v.item_id = s.item_id
		WHERE v.dir IS NOT NULL
			AND (v.state = 'complete' OR v.state = 'superseded' AND s.state = 'superseded' AND s.id = ANY(v.sourceids))`, c.id)
	if err != nil {
		return false, err
	}
	type asked struct {
		dir    string
		master bool
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (a asked, err error) {
		return a, row.Scan(&a.dir, &a.master)
	})
	if err != nil {
		return false, err
	}
	itemDir := filepath.Dir(filepath.Dir(*c.dir)) // of sources/<id>
	for _, v := range versions {
		if lacks, err := library.NumbersMissing(ctx, tx, itemDir, filepath.Base(v.dir), src, v.master); err != nil || lacks {
			return lacks, err
		}
	}
	return false, nil
}

// scanDeferred has the original id, whose scan can't let it go yet, looked at
// again in a day, counting nothing and saying nothing.
func scanDeferred(ctx context.Context, tx pgx.Tx, id string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` c SET scannextat = $2,
		scanreason = CASE WHEN NOT `+scanSetBack("c")+` THEN scanreason END, modifiedat = $3 WHERE source_id = $1`,
		id, now.Add(scanDay), now)
	return err
}

// scanWaits has the original id wait for its scan, why, counting nothing.
func scanWaits(ctx context.Context, tx pgx.Tx, id, why string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanreason = $2, scannextat = $3, modifiedat = $4
		WHERE source_id = $1`, id, why, now.Add(FirstBackoff), now)
	return err
}

// keepVerdict notes the verdict v on the original id, of its file of size and
// qh1 and its record of recorded: a scan another of which would say no more.
func keepVerdict(ctx context.Context, tx pgx.Tx, id string, v library.ScanVerdict, size *int64, qh1 *string,
	recorded *time.Time, now time.Time) error {
	if v.Logic != nil && *v.Logic > math.MaxInt32 {
		v.Logic = nil
	}
	_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanstate = $2, scanreason = NULLIF($3, ''),
			scanform = LEAST($4::bigint, 2147483647), scanlogic = $5, scansize = $6, scanqh1 = $7,
			scanrecordedat = $8, scanat = $9, scanfailures = 0, scanoverruns = 0, scanseconds = NULL, scancutat = NULL,
			scannextat = NULL, modifiedat = $9
		WHERE source_id = $1`, id, v.State, clip(v.Why, 500), v.Form, v.Logic, size, qh1, recorded, now)
	return err
}

// keepScan notes what a report says by its scan (the verdict v) on the
// original of kept, its row before the report: stored says the report was
// kept as its read, same that nothing of it was; owns that its claim was still
// its worker's, found that it found what keeps the original, readWhy why its
// read is none.
func keepScan(ctx context.Context, tx pgx.Tx, kept *Read, v library.ScanVerdict, stored, same, owns, found bool,
	readWhy string, now time.Time) error {
	if stored && v.Kept() {
		return keepVerdict(ctx, tx, kept.SourceID, v, kept.ClaimSize, kept.ClaimQH1, kept.ClaimRecordedAt, now)
	}
	if !same {
		// the report that held a scan is kept no more
		if _, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanstate = NULL, scanreason = NULL,
			scanform = NULL, scanlogic = NULL, scanrecordedat = NULL
			WHERE source_id = $1 AND scanstate IN ('none', 'captions', 'untold')`, kept.SourceID); err != nil {
			return err
		}
	}
	switch {
	case !kept.ClaimScan || !owns || found || v.Kept():
		// (a claim whose lease ended was counted then)
		return nil
	case v.State == library.ScanFormed:
		// no fault of the file: nothing is scanned in a form the deletion
		// check doesn't read (scansNow.otherForm); its record logic is the
		// check's here, not the scan's: another check asks again (scanFormed)
		_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanstate = $2, scanreason = $3, scannextat = $4,
			scanat = $5, scanlogic = $6 WHERE source_id = $1`, kept.SourceID, v.State, clip(v.Why, 500), now.Add(scanDay), now,
			library.RecordLogic)
		return err
	case v.State == "":
		v.Why = "scan: none in the report"
		if readWhy != "" {
			v.Why += "; " + readWhy
		}
	}
	return scanFailed(ctx, tx, kept.SourceID, v.Why, kept.ScanFailures+1, now)
}

// scanClaimed notes on the original id, just handed out, that its claim asks
// for a scan. What is said of the scans of another file is forgotten, and so is
// why it waited, or was held, and a form that couldn't be read: given back, it
// waits as any other.
func scanClaimed(ctx context.Context, tx pgx.Tx, id string) error {
	const same = `scansize IS NOT DISTINCT FROM claimsize AND scanqh1 IS NOT DISTINCT FROM claimqh1`
	const held = `COALESCE(scanstate IN ('` + library.ScanHeld + `', '` + library.ScanFormed + `'), false)`
	_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` c SET claimscan = true, scansize = claimsize,
			scanqh1 = claimqh1, scannextat = NULL,
			scanstate = CASE WHEN `+same+` AND NOT `+held+` THEN scanstate END,
			scanreason = CASE WHEN `+same+` AND NOT `+held+` AND NOT `+scanSetBack("c")+` THEN scanreason END,
			scanfailures = CASE WHEN `+same+` THEN scanfailures ELSE 0 END,
			scanoverruns = CASE WHEN `+same+` THEN scanoverruns ELSE 0 END,
			scanseconds = CASE WHEN `+same+` THEN scanseconds END, scancutat = CASE WHEN `+same+` THEN scancutat END
		WHERE source_id = $1`, id)
	return err
}

// scanFailed counts a scan of the original id that failed, why, the f-th in a
// row; it waits its backoff, and after MaxScanFailures none is asked for.
func scanFailed(ctx context.Context, tx pgx.Tx, id, why string, f int32, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanstate = '`+library.ScanFailed+`', scanreason = $2,
			scanfailures = $3, scannextat = $4, scanat = $5, modifiedat = $5 WHERE source_id = $1`,
		id, clip(why, 500), f, now.Add(backoff(f)), now)
	return err
}

// Why a worker gives an original back with no result.
const (
	releasedDeadline = "deadline" // the window ended; Seconds is how long it ran, 0: not started
	releasedAway     = "away"     // its disk is away
)

// scanReleased gives the original id, claimed for a scan, back: no failure of
// it. One the window's end cut is counted as that. One its disk ended counts to
// the day's pace alone, for what it read, and the others go before it. One that
// was not started counts for nothing, the day's pace included.
func scanReleased(ctx context.Context, tx pgx.Tx, id string, r Report, now time.Time) error {
	ran := int64(0)
	if r.Seconds != nil && *r.Seconds > 0 {
		ran = int64(min(*r.Seconds, 1e9))
	}
	if _, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET claimedat = NULL, claimedby = NULL, claimtoken = NULL,
		scannextat = $2, modifiedat = $3 WHERE source_id = $1`, id, now.Add(ReleaseWait), now); err != nil {
		return err
	}
	switch {
	case r.Reason == releasedDeadline && ran > 0:
		_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanstate = '`+library.ScanFailed+`',
			scanreason = 'window: ended before the scan', scanoverruns = scanoverruns + 1,
			scanseconds = GREATEST(scanseconds, $2), scancutat = $3, scanat = $3 WHERE source_id = $1`, id, ran, now)
		return err
	case r.Reason == releasedAway:
		_, err := tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET scanreason = $2 WHERE source_id = $1`, id, waitsStorage)
		return err
	case r.Reason == releasedDeadline:
		_, err := tx.Exec(ctx, `DELETE FROM `+store.CaptionHandoutsTable+` h USING `+store.SourceCaptionsTable+` c
			WHERE c.source_id = $1 AND h.source_id = $1 AND h.scan AND h.handedoutat = c.lastclaimedat`, id)
		return err
	}
	return nil
}

// Hold says that the scan of the original sourceID goes on, by the token of its
// claim, whose lease begins again. A claim whose lease ended is taken up again,
// and its failure taken back, where the original was not handed out since and
// no other scan runs. ErrNotTheClaim: the claim is no longer this worker's, and
// so its scan ends; ErrScanOff: scans were switched off, and it was given back.
func (s *Service) Hold(ctx context.Context, sourceID, token string) (*Read, error) {
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	now, pool := s.now().UTC(), s.st.Pool()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// with the claims, which count the scans that run
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+claimLock+`)`); err != nil {
		return nil, err
	}
	kept, err := scanRead(tx.QueryRow(ctx, `SELECT `+readColumns+` FROM `+store.SourceCaptionsTable+`
		WHERE source_id = $1 FOR UPDATE`, sourceID))
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	owns, lapsed := kept.claimOf(token)
	if (!owns && !lapsed) || !kept.ClaimScan {
		return nil, ErrNotTheClaim
	}
	if !owns {
		stand, err := readScansNow(ctx, tx, now, time.Time{})
		if err != nil {
			return nil, err
		}
		if kept.ClaimedAt != nil || stand.running > 0 {
			return nil, ErrNotTheClaim
		}
	}
	set, err := ReadSettings(ctx, tx)
	if err != nil {
		return nil, err
	}
	switch {
	case !set.On || !set.Scan:
		_, err = tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET claimedat = NULL, claimedby = NULL, claimtoken = NULL,
			lapsedtoken = NULL, modifiedat = $2 WHERE source_id = $1`, sourceID, now)
	case owns:
		_, err = tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET claimedat = $2, modifiedat = $2 WHERE source_id = $1`,
			sourceID, now)
	default:
		_, err = tx.Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` SET claimedat = $2, claimtoken = lapsedtoken,
			lapsedtoken = NULL, scanfailures = GREATEST(scanfailures - 1, 0), scannextat = NULL, modifiedat = $2
			WHERE source_id = $1`, sourceID, now)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if !set.On || !set.Scan {
		return nil, ErrScanOff
	}
	return Of(ctx, pool, sourceID)
}

// RetryScans has the originals whose scans were given up (MaxScanFailures)
// wait for a scan again, and answers how many they are.
func (s *Service) RetryScans(ctx context.Context) (int, error) {
	if err := s.ready(ctx); err != nil {
		return 0, err
	}
	tag, err := s.st.Pool().Exec(ctx, `UPDATE `+store.SourceCaptionsTable+` c SET scanstate = NULL, scanreason = NULL,
			scanfailures = 0, scanoverruns = 0, scanseconds = NULL, scancutat = NULL, scannextat = NULL, modifiedat = $1
		FROM com_nalet_katalog_itemsources s WHERE s.id = c.source_id AND c.claimedat IS NULL AND `+scanGivenUp("c", "s"),
		s.now().UTC())
	return int(tag.RowsAffected()), err
}
