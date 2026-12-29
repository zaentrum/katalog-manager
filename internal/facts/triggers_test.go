package facts_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the database writes of a step's end, whoever's statement ends it: the
// triggers of migration 088.

const steps = "com_nalet_katalog_itemprocessingsteps"

// film is a catalog of one film, m1, that writes facts.
func film(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	factstest.On(t, st)
	return st
}

// seed gives the film a step, with the run of an automation that set it back
// where runid names one.
func seed(t *testing.T, st *store.Store, step, status, runid string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO `+steps+` (id, createdat, modifiedat, item_id, step, status, attempts, startedat, runid, factquiet)
		VALUES ($1, localtimestamp, localtimestamp, 'm1', $2, $3, 1, localtimestamp, NULLIF($4, ''), statement_timestamp())`,
		"st-"+step, step, status, runid)
}

// set writes a step's status, as a server of an older release does: it names
// none of migration 088's columns.
func set(t *testing.T, st *store.Store, step, status string) {
	t.Helper()
	storetest.Exec(t, st, `UPDATE `+steps+` SET status = $2::text, modifiedat = localtimestamp,
		finishedat = CASE WHEN $2::text IN ('done', 'skipped', 'failed') THEN localtimestamp END WHERE step = $1`, step, status)
}

// A step an automation set back says its run for as long as it waits or runs,
// also when it is set to wait once more; once it had ended and is set back by
// someone else, the run is over.
func TestTheRunOfAnAutomationStaysWhileTheStepWaitsOrRuns(t *testing.T) {
	st := film(t)
	seed(t, st, "transcode", "pending", "run-1")
	for _, status := range []string{"pending", "in_progress", "pending", "done"} {
		set(t, st, "transcode", status)
	}
	sent := factstest.Send(t, st)
	if len(sent) != 1 || sent[0].RunID != "run-1" {
		t.Fatalf("the end of the run an automation asked for: %+v, want run-1", sent)
	}
	set(t, st, "transcode", "pending")
	set(t, st, "transcode", "done")
	if sent = factstest.Send(t, st); len(sent) != 1 || sent[0].RunID != "" {
		t.Errorf("the end of a run somebody else asked for: %+v, want no run", sent)
	}
}

// A version is noted for the package's fact also where it is written complete at
// once, as a title taken over from another layout has it.
func TestAVersionWrittenCompleteAtOnceIsNamed(t *testing.T) {
	st := film(t)
	seed(t, st, "package", "in_progress", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state)
		VALUES ('v1', 'm1', '{}', 'complete')`)
	set(t, st, "package", "done")
	if sent := factstest.Send(t, st); len(sent) != 1 || sent[0].VersionID != "v1" {
		t.Errorf("the package's fact: %+v, want the version v1", sent)
	}
}

// A session whose search_path is another writes a version and a step of the
// catalog by their full names: the facts are the catalog's.
func TestTheFactsAreTheCatalogsWhoeverWrites(t *testing.T) {
	st := film(t)
	ctx := context.Background()
	seed(t, st, "package", "in_progress", "")
	var schema string
	if err := st.Pool().QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	cfg := st.Pool().Config().ConnConfig
	cfg.RuntimeParams["search_path"] = "pg_catalog"
	other, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	in := pgx.Identifier{schema}.Sanitize() + "."
	for _, sql := range []string{
		`INSERT INTO ` + in + `com_nalet_katalog_itemversions (id, item_id, sourceids, state) VALUES ('v1', 'm1', '{}', 'complete')`,
		`UPDATE ` + in + steps + ` SET status = 'done' WHERE item_id = 'm1'`,
	} {
		if _, err := other.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	sent := factstest.Send(t, st)
	if len(sent) != 1 || sent[0].Step != "package" || sent[0].VersionID != "v1" {
		t.Errorf("the facts %+v, want the package's with its version", sent)
	}
}
