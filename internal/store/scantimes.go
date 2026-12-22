package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/model"
)

// What the catalog knows of the scans it starts by itself (change L.C7 of the
// specification), and the lock of the one instance that starts them.

// The scan modes of a library.
const (
	ScanModeWatch    = "watch"
	ScanModeSchedule = "schedule"
	ScanModeManual   = "manual"
)

// ScanTime is what says when a library is scanned next: its scan mode and
// interval in minutes, since when these are so at the latest (Changed), whether
// it has a folder, whether a scan of it runs, and when its last full scan ended,
// also one that failed; nil before one did.
//
// Watch is whether its folders are watched, nil while that is not known, Began
// when the last full scan that read them all began, and Failed says that the one
// that ended last did not.
type ScanTime struct {
	Library, Mode string
	Interval      int32
	Changed       time.Time
	Folders, Runs bool
	Ended         *time.Time
	Watch         *LibraryWatch
	Began         *time.Time
	Failed        bool
}

// ScanTimes are when each library was scanned, by the database's clock.
type ScanTimes struct {
	// Now is the database's time, which every scan's times are of.
	Now time.Time
	// Of are the libraries' times. An install without a library has one, of no
	// library (""), of the default folder. A new install's has the mode watch: the
	// catalog looks after it until a file there makes the first library. New is
	// one without a title of any kind and without a scan from before migration
	// 066, or that was scanned as such before; any other was there before the
	// libraries, and is scanned when asked alone (manual). Once every library is
	// deleted the mode is manual when each of them had that, else watch.
	Of []ScanTime
	// Busy says that a full scan the catalog started by itself runs, whichever
	// instance runs it.
	Busy bool
}

// ScanTimes reads the times of the libraries' scans through q. A time that is
// ahead of the clock, from before the clock was set back, counts for nothing;
// one less than a minute ahead counts, as a scan that ends while this is asked
// ends after the now() of the question.
// The watches are those of the instance that has the lock of the scans; with
// nobody there it is not known what is watched. It needs the migrations 061 and
// 066.
func (s *Store) ScanTimes(ctx context.Context, q Querier) (t ScanTimes, err error) {
	if q == nil {
		q = s.pool
	}
	watches := `SELECT NULL::text AS library_id, NULL::text AS state, NULL::text AS note, NULL::timestamptz AS since WHERE false`
	ready := s.watches.Load()
	if !ready {
		if ready, err = libraryWatchesReady(ctx, q); err != nil {
			return t, err
		}
		s.watches.Store(ready)
	}
	if ready {
		watches = `SELECT library_id, state, COALESCE(note, ''), since FROM com_nalet_katalog_librarywatches
			WHERE EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
				AND ((classid::bigint << 32) | objid::bigint) = ` + scansLock + `::bigint)`
	}
	rows, err := q.Query(ctx, `WITH scans AS (
			SELECT COALESCE(library_id, '') AS library, bool_or(status = 'running') AS runs,
				max(finishedat) FILTER (WHERE scope = 'full' AND status <> 'running' AND finishedat <= now() + interval '1 minute') AS ended,
				max(finishedat) FILTER (WHERE scope = 'full' AND status = 'done' AND finishedat <= now() + interval '1 minute') AS done,
				max(startedat) FILTER (WHERE scope = 'full' AND status = 'done' AND startedat <= now() + interval '1 minute') AS began,
				bool_or(status = 'running' AND scope = 'full' AND trigger = ANY($1)) AS busy
			FROM com_nalet_katalog_scanjobs WHERE scope IS NOT NULL GROUP BY 1),
		watches (library, state, note, since) AS (`+watches+`),
		known AS (
			SELECT id, scanmode, scaninterval, LEAST(modifiedat, now()) AS changed,
				EXISTS (SELECT 1 FROM com_nalet_katalog_libraryfolders f WHERE f.library_id = l.id) AS folders
			FROM com_nalet_katalog_libraries l WHERE deletedat IS NULL
			UNION ALL
			SELECT '', CASE WHEN count(*) > 0 THEN CASE WHEN bool_and(scanmode = 'manual') THEN 'manual' ELSE 'watch' END
				WHEN EXISTS (SELECT 1 FROM com_nalet_katalog_scanjobs WHERE library_id IS NULL AND scope IS NOT NULL AND trigger = ANY($1))
					OR NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items)
						AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_scanjobs WHERE scope IS NULL)
				THEN 'watch' ELSE 'manual' END, 0, LEAST(COALESCE(max(deletedat), '-infinity'), now()), true
			FROM com_nalet_katalog_libraries HAVING count(*) FILTER (WHERE deletedat IS NULL) = 0)
		SELECT now(), (SELECT COALESCE(bool_or(busy), false) FROM scans), k.id, k.scanmode, k.scaninterval,
			NULLIF(k.changed, '-infinity'), k.folders, COALESCE(s.runs, false), s.ended, s.began,
			s.ended IS NOT NULL AND s.done IS DISTINCT FROM s.ended, w.state, w.note, w.since
		FROM known k LEFT JOIN scans s ON s.library = k.id LEFT JOIN watches w ON w.library = k.id AND k.scanmode = 'watch'
		ORDER BY k.id`, startedByItself)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var x ScanTime
		var changed, since *time.Time
		var state, note *string
		if err := rows.Scan(&t.Now, &t.Busy, &x.Library, &x.Mode, &x.Interval, &changed, &x.Folders, &x.Runs, &x.Ended,
			&x.Began, &x.Failed, &state, &note, &since); err != nil {
			return t, err
		}
		if changed != nil {
			x.Changed = *changed
		}
		if state != nil {
			x.Watch = &LibraryWatch{State: *state, Note: *note, Since: *since}
		}
		t.Of = append(t.Of, x)
	}
	return t, rows.Err()
}

// startedByItself are the triggers of the full scans the catalog starts by
// itself.
var startedByItself = []string{model.ScanBySchedule.Trigger, model.ScanByNightly.Trigger, model.ScanByStartup.Trigger, model.ScanByWatch.Trigger}

// scansLock is the advisory lock of the instance that starts the scans by
// itself, the catalog's (its schema's).
const scansLock = `hashtext('katalog-scans-by-itself/' || current_schema())`

// ScansLock is a connection of its own, none of the pool's, whose session holds
// the lock of the one instance that starts scans by itself, or waits for it.
// Everything that instance asks and starts goes over it: with the connection the
// lock is lost, and nothing can be started any more.
type ScansLock struct {
	conn *pgx.Conn
	held bool
}

// lockIdle is how long the database keeps the session of an instance that says
// nothing, as one whose host is gone or that hangs: then another has the lock.
const lockIdle = "2min"

// setIfKnown sets the session's setting $1, if this version of PostgreSQL has it:
// idle_session_timeout came with 14.
const setIfKnown = `SELECT set_config(name, $2, false) FROM pg_settings WHERE name = $1`

// OpenScansLock opens the connection. It holds nothing yet.
func (s *Store) OpenScansLock(ctx context.Context) (*ScansLock, error) {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, setIfKnown, "idle_session_timeout", lockIdle); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return &ScansLock{conn: conn}, nil
}

// lockHeld are the sessions that hold the lock: a condition on pg_locks.
const lockHeld = `locktype = 'advisory' AND granted AND objsubid = 1
	AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
	AND ((classid::bigint << 32) | objid::bigint) = ` + scansLock + `::bigint`

// errLockGone: the connection lives, and its session holds the lock no more.
var errLockGone = errors.New("the session holds the lock no more")

// Take takes the lock unless another instance has it, and says whether this one
// has it now. One that took it asks the database whether it has it still.
func (l *ScansLock) Take(ctx context.Context) (bool, error) {
	if l.held {
		err := l.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid = pg_backend_pid() AND `+lockHeld+`)`).Scan(&l.held)
		if err == nil && !l.held {
			err = errLockGone
		}
		return l.held, err
	}
	err := l.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+scansLock+`)`).Scan(&l.held)
	return l.held, err
}

// Q asks through the connection.
func (l *ScansLock) Q() Querier { return l.conn }

// Close gives the lock back, so that another instance can have it at once, and
// ends the connection: the database takes a moment to see that one has ended.
func (l *ScansLock) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if l.held {
		_, _ = l.conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`)
	}
	_ = l.conn.Close(ctx)
}

// ScansReady reports whether the catalog can start scans by itself: it keeps
// libraries and the times of their scans, and every title has its library. One
// whose titles have none yet is an existing catalog whose first libraries are
// still to be made, with the scan mode manual.
func ScansReady(ctx context.Context, q Querier) (bool, error) {
	for _, ready := range []func(context.Context, querier) (bool, error){librariesReady, libraryScansReady, titlesPlaced} {
		if ok, err := ready(ctx, q); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// StartScanOn is StartLibraryScan over q, the connection that holds the lock: a
// scan, of all or of the changes alone (scope), is started only as long as the
// lock is held. It answers the scan's id, or "" and false while one of the
// library runs.
func (s *Store) StartScanOn(ctx context.Context, q Querier, library, scope string, by model.ScanBy, runner string) (id string, started bool, err error) {
	err = insertScan(ctx, q, library, scope, by, runner).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}
