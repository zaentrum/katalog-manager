// Package processing ports the CAP ProcessingStepService — the upsert/reset/
// promote logic over com_nalet_katalog_itemprocessingsteps (SPEC §3) — and
// keeps what the service needs to retry a step: its failures in a row, its
// last error and when it is retried next (migration 033).
package processing

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Step status + name vocab.
const (
	StatusPending       = "pending"
	StatusInProgress    = "in_progress"
	StatusDone          = "done"
	StatusFailed        = "failed"
	StatusSkipped       = "skipped"
	StatusNotApplicable = "not_applicable"
)

// StepOrder is every step, in the order the pipeline runs them. takein is
// the packager's when a title gets no package now (with the library's v2
// layout): it renames the title's original into a version of its own, with
// no package, which katalog-manager sends when the transcode was refused or
// the transcode or the package failed with no attempt left. The last,
// retire, is katalog-manager's own: with library.originals set to
// delete-after-package it deletes a title's original once its package is
// recorded and verified. No worker runs it and no event triggers it.
var StepOrder = []string{"scan", "tmdb", "tidb", "chapter", "chromaprint", "blackframe", "silence", "subtitle", "transcode", "package",
	"takein", "retire"}

// AnalyzerSteps are the analyzer's passes: what it reads of a title's file (its
// marks and chapters). A series' reset runs them again, and so does a title
// given another file.
var AnalyzerSteps = []string{"chapter", "chromaprint", "blackframe", "silence", "subtitle", "tidb"}

// StepRetire is the step that deletes a title's original after packaging.
const StepRetire = "retire"

// StepTakeIn is the step that takes a title in without a package.
const StepTakeIn = "takein"

// OriginalSteps are the steps whose workers read a title's original: none of
// them may wait or run when the original is deleted, and none is retried
// once it is. The take-in moves it into the library.
var OriginalSteps = []string{"chapter", "chromaprint", "blackframe", "silence", "subtitle", "transcode", "package", "takein"}

// RefusedMark ends the error of a transcode the transcoder refused for good:
// it keeps the original of a picture no package would show as it is (Dolby
// Vision whose base layer no other device plays), and says so ("...; kept
// the original"). Encoding it again cannot help: the title is taken in.
const RefusedMark = "kept the original"

var validSteps = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range StepOrder {
		m[s] = true
	}
	return m
}()

var validStatuses = map[string]bool{
	StatusPending: true, StatusInProgress: true, StatusDone: true,
	StatusFailed: true, StatusSkipped: true, StatusNotApplicable: true,
}

// ErrBadStep / ErrBadStatus map to HTTP 400 in the REST layer, ErrNoItem to
// 404: the item was removed, or never was, and no step of it is written.
var (
	ErrBadStep   = errors.New("unknown step")
	ErrBadStatus = errors.New("unknown status")
	ErrNoItem    = errors.New("no such item")
)

// Steps owns the processing-step audit table.
type Steps struct {
	pool   *pgxpool.Pool
	policy Policy
	// legacy is set once the table turned out to lack migration 033's
	// columns: then a step's status, error and details are written as
	// before the migration, and nothing of its retries is kept.
	legacy *atomic.Bool
}

// New is the step table's writer, retrying by DefaultPolicy.
func New(pool *pgxpool.Pool) *Steps {
	return &Steps{pool: pool, policy: DefaultPolicy(), legacy: &atomic.Bool{}}
}

// WithPolicy is s retrying by p.
func (s *Steps) WithPolicy(p Policy) *Steps {
	c := *s
	c.policy = p
	return &c
}

// Policy is how s retries a step.
func (s *Steps) Policy() Policy { return s.policy }

func ValidStep(s string) bool   { return validSteps[s] }
func ValidStatus(s string) bool { return validStatuses[s] }

// Upsert performs INSERT ... ON CONFLICT (item_id, step):
//   - insert: startedat=now when status=in_progress; finishedat=now when
//     terminal (done|failed|skipped).
//   - conflict: status overwritten; startedat sticky (set to now only on the
//     first transition into in_progress while null); finishedat set on a
//     terminal status (NOT not_applicable).
//
// attempts counts the step's runs, not the reports of them: a run starts when
// the step turns in_progress from any other status (+1), and a worker's first
// report of a step is its first run (1 on insert), unless the step is only
// enqueued (pending: 0, nothing has run). A worker saying in_progress again
// (the analyzer's heartbeat), a run's end, a failure reported again and a
// promotion to pending count nothing.
//
// The error is kept as CleanError makes it: credentials redacted, at most 500
// characters. With migration 033 it also keeps the step's retries:
//   - a step that turns failed counts a failure (failures+1; 1 on insert),
//     keeps the error as its last error, and is scheduled for a retry by
//     itself (nextretryat) when the policy retries that many failures in a
//     row; a failure reported again (failed while failed) counts nothing and
//     keeps its schedule, and its last error unless it gives a new one;
//   - done, skipped and not_applicable end the failures in a row (0); no
//     status but failed has a retry scheduled; skipped is terminal and never
//     retried;
//   - any report of a worker answers a trigger the service sent again
//     (dispatchedat is cleared).
//
// A step of an item there is not is refused (ErrNoItem), and a report of one
// that is being removed waits until that is known.
func (s *Steps) Upsert(ctx context.Context, itemID, step, status string, errMsg, details *string) error {
	return s.Report(ctx, itemID, step, Report{Status: status, Error: errMsg, Details: details})
}

// Report is what a step is said to be: what Upsert writes, and what the fact
// of its end reads (migration 088).
type Report struct {
	Status         string
	Error, Details *string
	// ReasonCode is the worker's code for how its run ended (ReportedReason).
	ReasonCode string
	// NoEnd says that a status which would be an end is none: a pass that does
	// not apply, not a video that was copied.
	NoEnd bool
}

// Report is Upsert with all a report may say.
func (s *Steps) Report(ctx context.Context, itemID, step string, r Report) error {
	status := r.Status
	if !validSteps[step] {
		return ErrBadStep
	}
	if !validStatuses[status] {
		return ErrBadStatus
	}
	em := cleanError(r.Error)
	if !s.legacy.Load() {
		sql, args := upsertSQL, []any{itemID, step, status, em, r.Details, s.policy.delays()}
		switch code := ReportedReason(r.ReasonCode); {
		case r.NoEnd:
			sql = upsertNoEndSQL
		case code != "":
			sql, args = upsertReasonSQL, append(args, code)
		}
		err := s.exec(ctx, sql, args...)
		if !missingRetryColumns(err) {
			return err
		}
		s.legacy.Store(true)
	}
	return s.exec(ctx, legacyUpsertSQL, itemID, step, status, em, r.Details)
}

// ReportUnrun is Report of a step nothing ran for this: one the title lacks
// is made with no run (attempts 0), one it has keeps its runs.
func (s *Steps) ReportUnrun(ctx context.Context, itemID, step string, r Report) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO `+tbl+` (id, createdat, modifiedat, item_id, step, status, attempts)
		SELECT gen_random_uuid()::varchar, now(), now(), i.id, $2::text, 'pending', 0 FROM `+ofItem+`
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, step); err != nil {
		return err
	}
	return s.Report(ctx, itemID, step, r)
}

// Execer runs a statement: a pool, a connection or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// UpsertIn is Upsert run in the transaction q, whose commit the report is
// part of: katalog-manager's own step (retire) reports what the transaction
// does. A transaction cannot try the table without migration 033 and then
// with it (the failed statement ends it), so it writes the table as Upsert
// last found it.
func (s *Steps) UpsertIn(ctx context.Context, q Execer, itemID, step, status string, errMsg, details *string) error {
	return s.ReportIn(ctx, q, itemID, step, Report{Status: status, Error: errMsg, Details: details})
}

// ReportIn is UpsertIn with what Report says beside a status.
func (s *Steps) ReportIn(ctx context.Context, q Execer, itemID, step string, r Report) error {
	if !validSteps[step] {
		return ErrBadStep
	}
	if !validStatuses[r.Status] {
		return ErrBadStatus
	}
	em := cleanError(r.Error)
	sql, args := upsertSQL, []any{itemID, step, r.Status, em, r.Details, s.policy.delays()}
	switch code := ReportedReason(r.ReasonCode); {
	case s.legacy.Load():
		sql, args = legacyUpsertSQL, args[:5]
	case r.NoEnd:
		sql = upsertNoEndSQL
	case code != "":
		sql, args = upsertReasonSQL, append(args, code)
	}
	return written(q.Exec(ctx, sql, args...))
}

// Legacy says whether the steps' table was found to lack migration 033: a
// statement of a transaction of InTx then names none of the columns a later
// migration adds.
func (s *Steps) Legacy() bool { return s.legacy.Load() }

// InTx runs fn in one transaction, which writes its steps with UpsertIn and
// is committed when fn answers no error. On a table without migration 033 not
// yet found out, the first such write fails and ends the transaction: it is
// run again, writing as before the migration, so fn starts afresh each time.
func (s *Steps) InTx(ctx context.Context, fn func(pgx.Tx) error) error {
	for {
		legacy := s.legacy.Load()
		err := pgx.BeginFunc(ctx, s.pool, fn)
		if legacy || !missingRetryColumns(err) {
			return err
		}
		s.legacy.Store(true)
	}
}

func (s *Steps) exec(ctx context.Context, sql string, args ...any) error {
	return written(s.pool.Exec(ctx, sql, args...))
}

// written is what an upsert answers: one that wrote no row found no item.
func written(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNoItem
	}
	return err
}

// missingRetryColumns reports whether err is Postgres saying a column does
// not exist (42703): the table lacks migration 033.
func missingRetryColumns(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42703"
}

const tbl = "com_nalet_katalog_itemprocessingsteps"

// $3 (status) is cast to text at every use. Under pgx's extended protocol
// Postgres deduces one type for a parameter at parse time; using bare $3 both
// as the varchar `status` value AND inside `= 'in_progress'` / `IN (...)`
// comparisons yields "inconsistent types deduced for parameter $3" (42P08).
// psql never hit this (simple protocol inlines the literal). The explicit
// ::text casts pin $3 to a single type. See analyzer step-upsert regression.
const legacyUpsertSQL = `INSERT INTO ` + tbl + `
		(id, createdat, modifiedat, item_id, step, status, startedat, finishedat, attempts, error, details)
		SELECT gen_random_uuid()::varchar, now(), now(), i.id, $2::text, $3::text,
			CASE WHEN $3::text = 'in_progress' THEN now() ELSE NULL END,
			CASE WHEN $3::text IN ('done','failed','skipped') THEN now() ELSE NULL END,
			` + insertAttempts + `, $4::text, $5::text
		FROM ` + ofItem + `
		ON CONFLICT (item_id, step) DO UPDATE SET
			modifiedat = now(),
			status     = EXCLUDED.status,
			attempts   = ` + runAttempts + `,
			startedat  = CASE WHEN EXCLUDED.status = 'in_progress' AND ` + tbl + `.startedat IS NULL
			                  THEN now() ELSE ` + tbl + `.startedat END,
			finishedat = CASE WHEN EXCLUDED.status IN ('done','failed','skipped') THEN now()
			                  ELSE ` + tbl + `.finishedat END,
			error      = EXCLUDED.error,
			details    = EXCLUDED.details`

// ofItem is the item a step is of, held until the report is written: a removal
// that has it is waited for, and once it is gone there is none.
const ofItem = `(SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE) i`

// insertAttempts is a step's attempts when a report inserts it: its worker's
// first report is its first run, a step enqueued (pending) has run none.
const insertAttempts = `CASE WHEN $3::text = 'pending' THEN 0 ELSE 1 END`

// runAttempts is a step's attempts after a report: one more when the step
// starts a run (it turns in_progress from any other status), as they were for
// any other report. A row without a count (NULL) counts from 0.
const runAttempts = `CASE WHEN EXCLUDED.status = 'in_progress' AND ` + tbl + `.status <> 'in_progress'
				THEN COALESCE(` + tbl + `.attempts, 0) + 1 ELSE ` + tbl + `.attempts END`

// upsertSQL is legacyUpsertSQL keeping the step's retries; $4 (the error) is
// cast to text at both its uses for the reason $3 is. $6 are the
// seconds to wait after a step's 1st, 2nd, ... failure in a row
// (Policy.delays): a failure beyond them schedules no retry, as the array's
// element is NULL. Every SET expression reads the row as it was.
var upsertSQL = upsertWith("", "", "")

// upsertReasonSQL is upsertSQL keeping the reason code ($7) of the report's
// worker, for the fact of the step's end; upsertNoEndSQL is upsertSQL saying
// that what it writes is no end (factquiet).
var (
	upsertReasonSQL = upsertWith(", reasoncode, reasoncodeat", ", $7::text, now()",
		", reasoncode = EXCLUDED.reasoncode, reasoncodeat = now()")
	upsertNoEndSQL = upsertWith(", factquiet", ", statement_timestamp()", ", factquiet = statement_timestamp()")
)

// upsertWith is the upsert of a step with the columns cols, their values vals
// for a row it makes, and set for one it finds.
func upsertWith(cols, vals, set string) string {
	return `INSERT INTO ` + tbl + `
		(id, createdat, modifiedat, item_id, step, status, startedat, finishedat, attempts, error, details,
		 failures, lasterror, nextretryat, dispatchedat` + cols + `)
		SELECT gen_random_uuid()::varchar, now(), now(), i.id, $2::text, $3::text,
			CASE WHEN $3::text = 'in_progress' THEN now() ELSE NULL END,
			CASE WHEN $3::text IN ('done','failed','skipped') THEN now() ELSE NULL END,
			` + insertAttempts + `, $4::text, $5::text,
			CASE WHEN $3::text = 'failed' THEN 1 ELSE 0 END,
			CASE WHEN $3::text = 'failed' THEN $4::text ELSE NULL END,
			CASE WHEN $3::text = 'failed' THEN now() + make_interval(secs => ($6::float8[])[1]) END,
			NULL` + vals + `
		FROM ` + ofItem + `
		ON CONFLICT (item_id, step) DO UPDATE SET
			modifiedat = now(),
			status     = EXCLUDED.status,
			attempts   = ` + runAttempts + `,
			startedat  = CASE WHEN EXCLUDED.status = 'in_progress' AND ` + tbl + `.startedat IS NULL
			                  THEN now() ELSE ` + tbl + `.startedat END,
			finishedat = CASE WHEN EXCLUDED.status IN ('done','failed','skipped') THEN now()
			                  ELSE ` + tbl + `.finishedat END,
			error      = EXCLUDED.error,
			details    = EXCLUDED.details,
			failures   = CASE
				WHEN EXCLUDED.status = 'failed' AND ` + tbl + `.status <> 'failed' THEN ` + tbl + `.failures + 1
				WHEN EXCLUDED.status IN ('done','skipped','not_applicable') THEN 0
				ELSE ` + tbl + `.failures END,
			lasterror  = CASE
				WHEN EXCLUDED.status <> 'failed' THEN ` + tbl + `.lasterror
				WHEN ` + tbl + `.status = 'failed' THEN COALESCE(EXCLUDED.error, ` + tbl + `.lasterror)
				ELSE EXCLUDED.error END,
			nextretryat = CASE
				WHEN EXCLUDED.status <> 'failed' THEN NULL
				WHEN ` + tbl + `.status = 'failed' THEN ` + tbl + `.nextretryat
				ELSE now() + make_interval(secs => ($6::float8[])[` + tbl + `.failures + 1]) END,
			dispatchedat = NULL` + set
}

// ResetForItems sets the given steps back to pending for the given items
// (startedat/finishedat/error = NULL, modifiedat = now; attempts preserved).
// A step reset is waiting for its worker afresh: no failures in a row, no
// retry scheduled (its last error stays, as the record of what it met).
func (s *Steps) ResetForItems(ctx context.Context, itemIDs, steps []string) (int64, error) {
	if len(itemIDs) == 0 || len(steps) == 0 {
		return 0, nil
	}
	if !s.legacy.Load() {
		tag, err := s.pool.Exec(ctx, `UPDATE `+tbl+` SET
			status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now(),
			failures = 0, nextretryat = NULL, dispatchedat = NULL, runid = NULL
			WHERE item_id = ANY($1) AND step = ANY($2)`, itemIDs, steps)
		if !missingRetryColumns(err) {
			if err != nil {
				return 0, err
			}
			return tag.RowsAffected(), nil
		}
		s.legacy.Store(true)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE `+tbl+` SET
		status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now()
		WHERE item_id = ANY($1) AND step = ANY($2)`, itemIDs, steps)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PromoteTranscodeToPackage promotes package=pending when transcode reaches a
// non-failed terminal state (done|not_applicable|skipped). Failed transcode does
// NOT promote. Routed through Upsert so the ON CONFLICT DO UPDATE semantics match
// the Java reference (a re-run transcode regresses an existing package row back to
// pending, details rewritten) — re-transcode implies re-package. The promotion
// is no run: the package's attempts count the packager's runs.
func (s *Steps) PromoteTranscodeToPackage(ctx context.Context, itemID, transcodeStatus string) error {
	switch transcodeStatus {
	case StatusDone, StatusNotApplicable, StatusSkipped:
	default:
		return nil
	}
	details := "auto-promoted after transcode=" + transcodeStatus
	return s.Upsert(ctx, itemID, "package", StatusPending, nil, &details)
}
