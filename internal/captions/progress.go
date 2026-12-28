package captions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Progress is how far the closed captions are: of the originals on disk
// (present or superseded), how many have theirs read and how many of them
// carry closed captions, how many wait, and how the backfill stands.
type Progress struct {
	// Originals is how many originals are on disk; Read those whose
	// captions are read in full, every window of the read decoded, or that
	// a read found off the closed lists or with a stream of captions of
	// their own (WithCaptions of them carry closed captions);
	// LengthMismatch those a read found of another length than their
	// record's, kept for good until their file or their record is another
	// (LengthMismatches their source ids), a finding of its own and none of
	// Read; AwaitingRecord those a read found its record leaves not known
	// (it says no length, or its records give no plan of its picture), kept
	// until the record is written again, which hands them out again, none of
	// Read nor of ToRead; ToRead the rest. Read counts those too whose
	// windows were read and can't tell the captions of their picture (HEVC).
	Originals, Read, WithCaptions, LengthMismatch, AwaitingRecord, ToRead int
	LengthMismatches                                                      []string
	// Failed are those whose last read failed or had a window that
	// decoded no frame (each waits its backoff), InFlight those handed out
	// now.
	Failed, InFlight int
	// HandedOutLastHour is how many hand-outs the backfill made in the last
	// hour (an original handed out again counts again).
	HandedOutLastHour int
	LastReadAt        *time.Time
	// Settings are the backfill's settings, and Idle why it hands out
	// nothing now ("" when it may).
	Settings Settings
	Idle     string
	// AwaitingScan is how many originals of titles with a complete version
	// wait for a scan of every packet, which their deletion needs: their
	// windows show no captions, and no scan of them came. Scanned is how many
	// have one that tells, ScansInconclusive how many one that tells nothing,
	// and ScansFailed how many no more are asked for (MaxScanFailures), none
	// of AwaitingScan. ScansHeld is how many are not asked for, as the
	// deletion check keeps the original whatever a scan finds (none, while
	// library.ScanTellsUnscanned), none of AwaitingScan. ScanProblems are the
	// reasons, of those that wait too.
	AwaitingScan, Scanned, ScansInconclusive, ScansFailed, ScansHeld int
	ScanProblems                                                     []ScanProblem
	// Scanning is how many scans run now, ScansLastDay how many were handed
	// out in the last 24 hours, ScannerSeenAt when a worker that can make one
	// asked for work last, and ScanIdle why none is handed out now ("" when
	// one may).
	Scanning, ScansLastDay int
	ScannerSeenAt          *time.Time
	ScanIdle               string
}

// ScanProblem is a reason scans are missing for: the state of the originals it
// holds (waiting: they are handed out again; failed: they are not;
// inconclusive: their scan is complete and tells nothing; held: none is made,
// the deletion check keeps them whatever it finds), and how many.
type ScanProblem struct {
	State, Reason string
	Originals     int
}

// maxScanProblems is how many reasons Progress names, the commonest.
const maxScanProblems = 20

// Progress reads how far the closed captions are.
func (s *Service) Progress(ctx context.Context) (Progress, error) {
	var p Progress
	if err := s.ready(ctx); err != nil {
		return p, err
	}
	pool := s.st.Pool()
	now := s.now().UTC()
	full := readUsable("c", "s")
	mismatch := full + ` AND c.finding IS NOT DISTINCT FROM '` + library.FindingLengthMismatch + `'`
	awaiting := full + ` AND c.finding IN ('` + library.FindingNoLength + `', '` + library.FindingNoPlan + `')`
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE `+full+`
				AND (c.finding IS NULL OR c.finding = '`+library.FindingUnscanned+`')),
			count(*) FILTER (WHERE `+full+` AND c.finding IS NULL AND (c.captions OR COALESCE(c.captionstreams, 0) > 0)),
			count(*) FILTER (WHERE `+mismatch+`),
			COALESCE(array_agg(s.id ORDER BY s.id) FILTER (WHERE `+mismatch+`), '{}'),
			count(*) FILTER (WHERE `+awaiting+`),
			count(*) FILTER (WHERE c.source_id IS NOT NULL AND c.state <> 'pending' AND NOT `+full+` AND c.claimedat IS NULL)
		FROM com_nalet_katalog_itemsources s LEFT JOIN `+store.SourceCaptionsTable+` c ON c.source_id = s.id
		WHERE s.state IN ('present', 'superseded') AND COALESCE(s.arrivalpath, '') <> ''`).
		Scan(&p.Originals, &p.Read, &p.WithCaptions, &p.LengthMismatch, &p.LengthMismatches, &p.AwaitingRecord,
			&p.Failed); err != nil {
		return p, err
	}
	p.ToRead = p.Originals - p.Read - p.LengthMismatch - p.AwaitingRecord
	var err error
	if p.Settings, err = ReadSettings(ctx, pool); err != nil {
		return p, err
	}
	// a scan whose worker said nothing within its lease runs no more, though
	// no claim took it for lost yet (none does while the backfill is off)
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE claimedat IS NOT NULL AND (NOT claimscan OR claimedat > $2)),
			(SELECT count(*) FROM `+store.CaptionHandoutsTable+` WHERE handedoutat > $1), max(readat)
		FROM `+store.SourceCaptionsTable, now.Add(-time.Hour), now.Add(-p.Settings.scanLease())).
		Scan(&p.InFlight, &p.HandedOutLastHour, &p.LastReadAt); err != nil {
		return p, err
	}
	if err := s.scanProgress(ctx, &p, now); err != nil {
		return p, err
	}
	switch set := p.Settings; {
	case set.closed(now) != "":
		p.Idle = set.closed(now)
	case p.InFlight-p.Scanning >= set.reads(p.Scanning):
		p.Idle = "originals enough are being read (" + SettingInflight + ")"
	case p.HandedOutLastHour >= set.Rate:
		p.Idle = "the hour's hand-outs were made (" + SettingRate + ")"
	case p.ToRead == 0:
		p.Idle = "every original on disk has its closed captions read"
	}
	return p, nil
}

// closed is why the settings hand out nothing at now, "" when they may.
func (s Settings) closed(now time.Time) string {
	switch {
	case !s.On:
		return SettingBackfill + " is off"
	case s.Window.Never:
		return SettingWindow + " is no window"
	case !s.Window.Contains(now):
		return "outside " + SettingWindow + " (" + s.Window.String() + ")"
	case s.Rate == 0:
		return SettingRate + " is 0"
	}
	return ""
}

// scanProgress reads how far the scans of every packet are into p.
func (s *Service) scanProgress(ctx context.Context, p *Progress, now time.Time) error {
	pool, set := s.st.Pool(), p.Settings
	waits, given, settled := scanWaited("c", "s"), scanGivenUp("c", "s"), readUsable("c", "s")+` AND `+scanSettled("c", "s")
	held := scanNeeded("c", "s") + ` AND ` + scanHeld("c", "s")
	from := ` FROM com_nalet_katalog_itemsources s JOIN ` + store.SourceCaptionsTable + ` c ON c.source_id = s.id
		WHERE s.state IN ('present', 'superseded') AND COALESCE(s.arrivalpath, '') <> ''`
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE `+waits+` AND NOT `+given+`),
			count(*) FILTER (WHERE `+settled+` AND c.scanstate <> '`+library.ScanUntold+`'),
			count(*) FILTER (WHERE `+settled+` AND c.scanstate = '`+library.ScanUntold+`'),
			count(*) FILTER (WHERE `+waits+` AND `+given+`), count(*) FILTER (WHERE `+held+`),
			(SELECT max(seenat) FROM `+store.CaptionScannersTable+`)`+from).
		Scan(&p.AwaitingScan, &p.Scanned, &p.ScansInconclusive, &p.ScansFailed, &p.ScansHeld, &p.ScannerSeenAt); err != nil {
		return err
	}
	// a file whose scan no window has room for is said so, whatever its scans
	// came to before; one set back is said though no scan of it was ever
	// claimed; and one held is said to be only while it is
	length := set.Window.Length().Seconds()
	rows, err := pool.Query(ctx, `SELECT state, reason, count(*) FROM (
			SELECT CASE WHEN `+settled+` THEN 'inconclusive' WHEN `+held+` THEN 'held' WHEN `+given+` THEN 'failed'
					ELSE 'waiting' END AS state,
				CASE WHEN `+held+` THEN '`+library.ScanHeldWhy+`'
					WHEN `+waits+` AND NOT `+given+` AND $1::float8 > 0
						AND GREATEST(`+scanLeastSQL+`, c.scanseconds) >= $1
					THEN '`+SettingWindow+`: shorter than a scan of the file'
					WHEN c.scanreason = '`+library.ScanHeldWhy+`' THEN NULL
					WHEN `+scanOfFile("c", "s")+` OR `+scanSetBack("c")+` THEN c.scanreason END AS reason`+from+`
				AND ((`+settled+` AND c.scanstate = '`+library.ScanUntold+`') OR `+scanNeeded("c", "s")+`)) p
		WHERE reason IS NOT NULL GROUP BY state, reason ORDER BY count(*) DESC, state, reason LIMIT $2`, length, maxScanProblems)
	if err != nil {
		return err
	}
	if p.ScanProblems, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ScanProblem]); err != nil {
		return err
	}
	stand, err := readScansNow(ctx, pool, now, now.Add(-set.scanLease()))
	if err != nil {
		return err
	}
	p.Scanning, p.ScansLastDay = stand.running, stand.lastDay
	closed, none := set.closed(now), stand.held(set)
	switch {
	case !set.Scan:
		p.ScanIdle = none
	case closed != "":
		p.ScanIdle = closed
	case stand.running == 0 && (p.ScannerSeenAt == nil || now.Sub(*p.ScannerSeenAt) > scannerSeen):
		// (one that scans asks for nothing meanwhile)
		p.ScanIdle = "no analyzer that can make a scan asked for work within " + library.DurationText(scannerSeen)
	case none == "" && p.AwaitingScan == 0:
		p.ScanIdle = "no original waits for a scan"
	default:
		p.ScanIdle = none
	}
	if p.ScanIdle != "" {
		return nil
	}
	// (none of them runs: held)
	left, opened, _ := set.Window.room(now)
	var reads, ready int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM (`+candidatesSQL("true")+`) c`, now, 1).Scan(&reads); err != nil {
		return err
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM (`+scanCandidatesSQL("true")+`) c`, now, left, opened, 1,
		library.ClosedCaptionsUntold, library.CaptionsUnscanned).Scan(&ready); err != nil {
		return err
	}
	switch {
	case p.InFlight >= set.reads(0):
		p.ScanIdle = "originals enough are being read (" + SettingInflight + ")"
	case p.HandedOutLastHour >= set.Rate:
		p.ScanIdle = "the hour's hand-outs were made (" + SettingRate + ")"
	case reads > 0:
		p.ScanIdle = "originals wait for their windows to be read, which goes first"
	case ready == 0:
		p.ScanIdle = "the originals that wait for a scan wait out a failure, or need more than is left of the window"
	}
	return nil
}
