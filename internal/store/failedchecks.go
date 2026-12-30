package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The checks of a title's files (migration 091).

// EnsureFailedChecks applies db/migrations/091_failed_checks.sql when any of
// it is missing: what a failed check of a version or of a kept original keeps
// beside it, when each was last found whole, the indexes the next one to read
// is found by, and the triggers that keep it right whoever writes a check. It
// needs migration 089.
//
// The verifier, the retire job and what deletes for good ask it, so the service
// does not start without it. It waits for its tables as EnsureStepFacts does.
func (s *Store) EnsureFailedChecks(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, failedChecksReady, migrations.FailedChecks)
}

func failedChecksReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_attribute WHERE NOT attisdropped
			AND attrelid = to_regclass('com_nalet_katalog_itemversions')
			AND attname IN ('failedat', 'failure', 'failedfile', 'failedhow', 'failedfact', 'retryat', 'checktries', 'wholeat')) = 8
		AND (SELECT count(*) FROM pg_attribute WHERE NOT attisdropped
			AND attrelid = to_regclass('com_nalet_katalog_itemsources')
			AND attname IN ('keptsha256', 'wholeat', 'failedat', 'failure', 'failedhow', 'retryat', 'checktries')) = 7
		AND (SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_itemversions')
			AND tgname IN ('checked_version', 'check_failed_told', 'check_found_whole')) = 3
		AND (SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_itemsources')
			AND tgname IN ('checked_original', 'check_found_whole')) = 2
		AND to_regclass('ix_itemversions_new') IS NOT NULL AND to_regclass('ix_itemversions_checked') IS NOT NULL
		AND to_regclass('ix_itemversions_retry') IS NOT NULL AND to_regclass('ix_itemversions_failed') IS NOT NULL
		AND to_regclass('ix_itemsources_checked') IS NOT NULL AND to_regclass('ix_itemsources_retry') IS NOT NULL
		AND to_regclass('ix_itemsources_failed') IS NOT NULL`).Scan(&ok)
	return ok, err
}
