package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// supersededColumns are the columns db/migrations/056_superseded_sources.sql
// adds to the sources.
var supersededColumns = []string{"supersededby", "supersededat", "replacekey"}

// SupersededSourcesReady reports whether migration 056 is in place: a
// source's state may be superseded, and its columns and indexes are there.
func (s *Store) SupersededSourcesReady(ctx context.Context) (bool, error) {
	return supersededReady(ctx, s.pool)
}

// supersededReady is SupersededSourcesReady read by q: the pool, or the
// transaction that holds the migrations' lock.
func supersededReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_constraint
			WHERE conrelid = to_regclass($1::text) AND contype = 'c' AND pg_get_constraintdef(oid) LIKE '%''superseded''%')
		AND to_regclass('idx_itemsources_replacekey') IS NOT NULL AND to_regclass('idx_itemsources_superseded') IS NOT NULL
		AND (SELECT count(*) FROM pg_attribute WHERE attrelid = to_regclass($1::text) AND attname = ANY($2::text[])
			AND attnum > 0 AND NOT attisdropped) = cardinality($2::text[])`, SourcesTable, supersededColumns).Scan(&ok)
	return ok, err
}

// decisionColumns are the columns db/migrations/057_superseded_decisions.sql
// adds to the sources.
var decisionColumns = []string{"supersededhold", "supersededholdfor", "supersededlosses", "supersededdecision",
	"supersededaccepted", "supersededdecidedby", "supersededdecidedat"}

// SupersededDecisionsReady reports whether migration 057 is in place.
func (s *Store) SupersededDecisionsReady(ctx context.Context) (bool, error) {
	return decisionsReady(ctx, s.pool)
}

func decisionsReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT to_regclass('idx_itemsources_supersededhold') IS NOT NULL
		AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = to_regclass($1::text)
			AND conname = 'com_nalet_katalog_itemsources_supersededdecision_check')
		AND (SELECT count(*) FROM pg_attribute WHERE attrelid = to_regclass($1::text) AND attname = ANY($2::text[])
			AND attnum > 0 AND NOT attisdropped) = cardinality($2::text[])`, SourcesTable, decisionColumns).Scan(&ok)
	return ok, err
}

// EnsureSupersededDecisions applies db/migrations/057_superseded_decisions.sql
// when any of it is missing, on a catalog that keeps sources (040), under the
// migrations' lock. Without it the retire job retires no superseded
// original: none can wait for an admin.
func (s *Store) EnsureSupersededDecisions(ctx context.Context) error {
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, SourcesTable).Scan(&sources); err != nil ||
		!sources {
		return err
	}
	return s.applyLocked(ctx, decisionsReady, migrations.SupersededDecisions)
}

// SupersededHoldCheckReady reports whether migration 074 is in place.
func (s *Store) SupersededHoldCheckReady(ctx context.Context) (bool, error) {
	return holdCheckReady(ctx, s.pool)
}

func holdCheckReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1::text)
		AND attname = 'supersededholdcheck' AND attnum > 0 AND NOT attisdropped)`, SourcesTable).Scan(&ok)
	return ok, err
}

func heldPackagesReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1::text)
		AND attname = 'holdpackages' AND attnum > 0 AND NOT attisdropped)`, SourcesTable).Scan(&ok)
	return ok, err
}

// EnsureSupersededHoldCheck applies db/migrations/074_superseded_hold_check.sql
// when it is missing, on a catalog that keeps sources (040), under the
// migrations' lock. Without it the retire job retires no superseded original:
// what an older deletion check said of one couldn't be told from what this
// one says.
func (s *Store) EnsureSupersededHoldCheck(ctx context.Context) error {
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, SourcesTable).Scan(&sources); err != nil ||
		!sources {
		return err
	}
	return s.applyLocked(ctx, holdCheckReady, migrations.SupersededHoldCheck)
}

// EnsureHeldPackages applies db/migrations/078_held_packages.sql when its
// column is missing, on a catalog that keeps sources (040), under the
// migrations' lock. Without it the retire job asks a held original again for
// another version or check alone.
func (s *Store) EnsureHeldPackages(ctx context.Context) error {
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, SourcesTable).Scan(&sources); err != nil ||
		!sources {
		return err
	}
	return s.applyLocked(ctx, heldPackagesReady, migrations.HeldPackages)
}

// EnsureSupersededSources applies db/migrations/056_superseded_sources.sql
// when any of it is missing, on a catalog that keeps sources (040), under the
// migrations' lock (applyLocked). Without it a replace keeps no old original
// superseded: one that deletes the old file is refused, and the retire job
// retires no superseded original.
func (s *Store) EnsureSupersededSources(ctx context.Context) error {
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, SourcesTable).Scan(&sources); err != nil ||
		!sources {
		return err
	}
	return s.applyLocked(ctx, supersededReady, migrations.SupersededSources)
}
