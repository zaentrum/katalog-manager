package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// EnsureStepFacts applies db/migrations/088_step_facts.sql when any of it is
// missing: the facts that wait to be sent, the columns a step and an extra say
// their end with, and the triggers that write a fact in the transaction that
// ends one. It needs migrations 033, 039, 040 and 043.
//
// The statements that report and set back steps name its columns, so the
// service does not start without it. It waits for its tables a few seconds at
// a time, as their writers wait behind it (applyLockedInTurns): a transaction
// that stays open, a dump's, holds no report up for long.
func (s *Store) EnsureStepFacts(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, stepFactsReady, migrations.StepFacts)
}

func stepFactsReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_facts') IS NOT NULL
		AND to_regclass('com_nalet_katalog_factbus') IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM (VALUES
				('com_nalet_katalog_itemprocessingsteps', 'katalog_fact_step_added'),
				('com_nalet_katalog_itemprocessingsteps', 'katalog_fact_step_ended'),
				('com_nalet_katalog_itemprocessingsteps', 'katalog_fact_set_back'),
				('com_nalet_katalog_itemversions', 'katalog_fact_version_added'),
				('com_nalet_katalog_itemversions', 'katalog_fact_version_completed'),
				('com_nalet_katalog_itemextras', 'katalog_fact_extra_ended')) AS w (tab, trig)
			WHERE NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = to_regclass(w.tab) AND t.tgname = w.trig))
		AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_reencodequeue')
			AND attname = 'runid' AND NOT attisdropped)`).Scan(&ok)
	return ok, err
}

// SetFactBus notes whether the service has an event bus: without one, no fact
// is written.
func (s *Store) SetFactBus(ctx context.Context, bus bool) error {
	sql := `DELETE FROM com_nalet_katalog_factbus`
	if bus {
		sql = `INSERT INTO com_nalet_katalog_factbus (present) VALUES (true) ON CONFLICT (present) DO NOTHING`
	}
	_, err := s.pool.Exec(ctx, sql)
	return err
}
