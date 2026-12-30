package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The failed check of a title's files (migration 091).

// EnsureFailedChecks applies db/migrations/091_failed_checks.sql when any of
// it is missing: what a failed check of a version keeps beside it, when it was
// last found whole, and the triggers that keep both right whoever writes a
// check. It needs migration 089.
//
// The verifier, the retire job and what deletes for good ask it, so the service
// does not start without it. It waits for its table as EnsureStepFacts does.
func (s *Store) EnsureFailedChecks(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, failedChecksReady, migrations.FailedChecks)
}

func failedChecksReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_attribute WHERE NOT attisdropped
			AND attrelid = to_regclass('com_nalet_katalog_itemversions')
			AND attname IN ('failedat', 'failure', 'failedfile', 'failedhow', 'failedfact', 'retryat', 'checktries', 'wholeat')) = 8
		AND (SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_itemversions')
			AND tgname IN ('checked_version', 'check_failed_told')) = 2`).Scan(&ok)
	return ok, err
}
