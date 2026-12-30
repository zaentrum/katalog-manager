package store

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The facts of an original, of a version's check and of a scan (migration 089).

// EnsureOtherFacts applies db/migrations/089_other_facts.sql when any of it is
// missing: why the gate keeps an original as it was told last (keptfor), the
// triggers that write the facts, and the function a statement writes one with.
// It needs migration 088.
//
// The retire job, the holds and the scans' ends are written with it, so the
// service does not start without it. It waits for its tables as
// EnsureStepFacts does.
func (s *Store) EnsureOtherFacts(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, otherFactsReady, migrations.OtherFacts)
}

func otherFactsReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regproc('fact_write') IS NOT NULL
		AND (SELECT count(*) FROM pg_attribute WHERE attname = 'keptfor' AND NOT attisdropped
			AND attrelid IN (to_regclass('com_nalet_katalog_itemsources'), to_regclass('com_nalet_katalog_itemextras'))) = 2
		AND NOT EXISTS (SELECT 1 FROM (VALUES
				('com_nalet_katalog_itemsources', 'fact_original_retired'), ('com_nalet_katalog_itemextras', 'fact_original_retired'),
				('com_nalet_katalog_itemsources', 'fact_original_kept'), ('com_nalet_katalog_itemextras', 'fact_original_kept'),
				('com_nalet_katalog_itemsources', 'fact_another_file'), ('com_nalet_katalog_itemextras', 'fact_another_file'),
				('com_nalet_katalog_itemsources', 'fact_superseded_decided'), ('com_nalet_katalog_itemversions', 'fact_version_whole'),
				('com_nalet_katalog_scanjobs', 'fact_scan_finished')) AS w (tab, trig)
			WHERE NOT EXISTS (SELECT 1 FROM pg_trigger t WHERE t.tgrelid = to_regclass(w.tab) AND t.tgname = w.trig))`).Scan(&ok)
	return ok, err
}

// tellHold writes the fact that the hold of each of the titles ids was set or
// let go, by an automation or an admin, in the transaction that did.
func tellHold(ctx context.Context, tx pgx.Tx, hold bool, automation string, ids ...string) error {
	outcome, by := "released", "admin"
	if hold {
		outcome = "held"
	}
	if automation != "" {
		by = "automation"
	}
	_, err := tx.Exec(ctx, `SELECT fact_write('catalog.original.settled', t.id, NULL,
		jsonb_build_object('outcome', $2::text, 'by', $3::text)) FROM unnest($1::text[]) AS t (id)`, ids, outcome, by)
	return err
}

// factWarning begins what the database warns of a fact it could not write.
const factWarning = "catalog facts: "

// warnings logs what the database warns of a fact it left out, once in ten
// minutes at most.
type warnings struct {
	mu   sync.Mutex
	said time.Time
	log  func(string)
}

// noticed is the connections' notice handler: before, where one is set, hears
// every notice too.
func (w *warnings) noticed(before func(*pgconn.PgConn, *pgconn.Notice)) func(*pgconn.PgConn, *pgconn.Notice) {
	return func(c *pgconn.PgConn, n *pgconn.Notice) {
		if before != nil {
			before(c, n)
		}
		if !strings.HasPrefix(n.Message, factWarning) {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.said.IsZero() && time.Since(w.said) < 10*time.Minute {
			return
		}
		w.said = time.Now()
		if w.log != nil {
			w.log(n.Message)
			return
		}
		log.Print(n.Message)
	}
}
