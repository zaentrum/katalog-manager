package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// told are the facts that wait, in one line each.
func told(t *testing.T, st *store.Store) []string {
	t.Helper()
	out := []string{}
	for _, f := range factstest.Send(t, st) {
		out = append(out, f.Settled())
	}
	return out
}

// A hold is told where it changes, by whom, once for a series; rolled back, or
// where nothing changes, it is not.
func TestAHoldIsToldWhereItChanges(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "e1", "episode", "Pilot", "s1")
	storetest.AddItem(t, st, "e2", "episode", "Second", "s1")
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	factstest.On(t, st)
	const a = "ops.one"
	for _, c := range []struct {
		name string
		do   func() error
		want []string
	}{
		{"an admin holds a series", func() error { _, err := st.SetHold(ctx, "s1", true, "person-1", ""); return err },
			[]string{"original.settled held item=s1 by=admin"}},
		{"an automation holds what is held", func() error { _, err := st.SetHold(ctx, "s1", true, "run r1", a); return err }, nil},
		{"an admin lets one episode go", func() error { _, err := st.SetHold(ctx, "e1", false, "person-1", ""); return err },
			[]string{"original.settled released item=e1 by=admin"}},
		{"the series held again, for that episode", func() error { _, err := st.SetHold(ctx, "s1", true, "person-1", ""); return err },
			[]string{"original.settled held item=s1 by=admin"}},
		{"an admin lets it go", func() error { _, err := st.SetHold(ctx, "s1", false, "person-1", ""); return err },
			[]string{"original.settled released item=s1 by=admin"}},
		{"an automation holds a film", func() error { _, err := st.SetHold(ctx, "m1", true, "run r1", a); return err },
			[]string{"original.settled held item=m1 by=automation"}},
		{"it lets its own go", func() error { return st.ReleaseOwnHold(ctx, "m1", a) },
			[]string{"original.settled released item=m1 by=automation"}},
		{"it lets go what nothing holds", func() error { return st.ReleaseOwnHold(ctx, "m1", a) }, nil},
		{"a hold that names nobody", func() error { _, err := st.SetHoldOfNobody(ctx, "m1", true); return err },
			[]string{"original.settled held item=m1 by=admin"}},
		{"a title there is not", func() error { _, err := st.SetHold(ctx, "nobody", true, "person-1", ""); return err }, nil},
	} {
		if len(c.want) > 0 {
			undo := factstest.RollBack(t, st)
			if err := c.do(); err == nil {
				t.Errorf("%s, rolled back: no error", c.name)
			}
			undo()
			if n := factstest.Waiting(t, st); n != 0 {
				t.Errorf("%s: rolled back it left %d facts", c.name, n)
			}
		}
		for range 2 { // said again, it changes nothing
			if err := c.do(); err != nil && !errors.Is(err, store.ErrNotItsHold) {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		if got := told(t, st); !slices.Equal(got, c.want) {
			t.Errorf("%s: told %q, want %q", c.name, got, c.want)
		}
	}
}

// Where an automation lets go of a series of which somebody else holds an
// episode still, one fact for the series would say too much: each episode let
// go has its own, and none names the series. Where nothing stays held, one fact
// names the series.
func TestASeriesLetGoWhileAnotherHoldsAnEpisodeNamesEachEpisode(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "n1", "season", "A Season", "s1")
	storetest.AddItem(t, st, "e1", "episode", "Pilot", "n1")
	storetest.AddItem(t, st, "e2", "episode", "Second", "n1")
	storetest.AddItem(t, st, "e3", "episode", "Third", "s1")
	factstest.On(t, st)
	const a = "ops.one"
	hold := func(id, automation string) {
		t.Helper()
		if _, err := st.SetHold(ctx, id, true, "person-1", automation); err != nil {
			t.Fatal(err)
		}
	}
	letsGo := func(when string, want ...string) {
		t.Helper()
		told(t, st)
		if err := st.ReleaseOwnHold(ctx, "s1", a); err != nil {
			t.Fatal(err)
		}
		got := told(t, st)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: told %q, want %q", when, got, want)
		}
	}
	const released = "original.settled released item=%s by=automation"
	of := func(id string) string { return fmt.Sprintf(released, id) }

	hold("s1", a)
	letsGo("nothing of another's", of("s1"))
	hold("e1", "")
	hold("s1", a)
	letsGo("an admin's episode among them", of("e2"), of("e3"))
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold`); n != 1 {
		t.Errorf("%d are held, want the admin's episode alone", n)
	}
	// the series' own hold alone is the automation's: it lets go of no episode
	hold("e2", "")
	hold("e3", "")
	hold("s1", a)
	letsGo("every episode another's")
}

// The end of a scan is written also where its fact can't be: nobody ends a
// scan a second time.
func TestAScanEndsWithoutItsFact(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	factstest.On(t, st)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_facts ADD CONSTRAINT zz_none CHECK (topic <> 'catalog.scan.finished')`)
	id := library(t, st, "host/a")()
	if err := st.EndScan(ctx, id, store.ScanCounts{}, store.ScanJobResult{Status: "done"}); err != nil {
		t.Fatalf("the end of the scan: %v", err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE id = $1 AND status = 'done'`, id); n != 1 {
		t.Error("the scan has not ended")
	}
	if n := factstest.Waiting(t, st); n != 0 {
		t.Errorf("%d facts wait", n)
	}
}

// A hold of a series as an admin sets it is the example of facts/v1.
func TestTheExampleOfAHoldIsMadeByTheService(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	factstest.On(t, st)
	if _, err := st.SetHold(context.Background(), "s1", true, "person-1", ""); err != nil {
		t.Fatal(err)
	}
	sent := factstest.Send(t, st)
	if len(sent) != 1 {
		t.Fatalf("told %+v", sent)
	}
	factstest.Same(t, "catalog.original.settled.held.json", sent[0])
}

// A scan's end is told once, whoever says it first, with what it had written by
// then: its own, a process that finds it left running, the sweep that takes a
// silent one for lost, the service as it stops.
func TestTheEndOfAScanIsToldOnce(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	factstest.On(t, st)
	message := "the folder /media/films is gone"
	for _, c := range []struct {
		name     string
		of       func() string // the job, as the scan began it
		ends     func(id string) error
		outcome  string
		add, has int
	}{
		{"a library's, done", library(t, st, "host/a"), func(id string) error {
			return st.EndScan(ctx, id, store.ScanCounts{Seen: 125, Added: 3, Changed: 1}, store.ScanJobResult{Status: "done", ItemsInserted: 2, ItemsUpdated: 120})
		}, "done", 3, 120},
		{"a library's, failed", library(t, st, "host/a"), func(id string) error {
			return st.EndScan(ctx, id, store.ScanCounts{Added: 1}, store.ScanJobResult{Status: "failed", ErrorMessage: &message, ItemsUpdated: 4})
		}, "failed", 1, 4},
		{"the service stops", library(t, st, "host/b"), func(string) error { _, err := st.FailScansOf(ctx, "host/b", "it stops"); return err },
			"failed", 0, 0},
		{"stopped after files were listed", func() string {
			id := library(t, st, "host/c")()
			if runs, err := st.ListScanFiles(ctx, id, store.ScanCounts{Seen: 9, Added: 7}, 0, nil); err != nil || !runs {
				t.Fatal(runs, err)
			}
			return id
		}, func(string) error { _, err := st.FailScansOf(ctx, "host/c", "it stops"); return err }, "failed", 7, 0},
		{"left running by a process before", library(t, st, "host/old"), func(string) error {
			_, err := st.FailInterruptedScanJobs(ctx, "host/new", "its process ended")
			return err
		}, "failed", 0, 0},
		{"silent", func() string {
			id := library(t, st, "other/x")()
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_scanjobs SET heartbeatat = now() - interval '3 hours' WHERE id = $1`, id)
			return id
		}, func(string) error { _, err := st.FailSilentScanJobs(ctx, time.Hour, "it said nothing"); return err }, "failed", 0, 0},
		{"one of no library", func() string {
			job, err := st.StartScanJob(ctx, "nfs", "host/a")
			if err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_scanjobs SET added = NULL WHERE id = $1`, job.ID)
			return job.ID
		}, func(id string) error {
			return st.FinishScanJob(ctx, id, store.ScanJobResult{Status: "done", ItemsInserted: 5, ItemsUpdated: 6})
		}, "done", 5, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := c.of()
			if n := factstest.Waiting(t, st); n != 0 {
				t.Errorf("a scan that runs is told %d times", n)
			}
			undo := factstest.RollBack(t, st)
			if err := c.ends(id); err == nil {
				t.Error("rolled back: no error")
			}
			undo()
			if n := factstest.Waiting(t, st); n != 0 {
				t.Errorf("rolled back it left %d facts", n)
			}
			for range 2 {
				if err := c.ends(id); err != nil {
					t.Fatal(err)
				}
			}
			// the scan's own word after another's, which stands over it
			if err := st.FinishScanJob(ctx, id, store.ScanJobResult{Status: "done"}); err != nil {
				t.Fatal(err)
			}
			sent := factstest.Send(t, st)
			if len(sent) != 1 {
				t.Fatalf("told %+v, want once", sent)
			}
			f := sent[0]
			if f.ScanID != id || f.Outcome != c.outcome || f.Added != c.add || f.Known != c.has || f.ItemID != "" || f.Type != "" {
				t.Errorf("told %s, want scan %s %s with %d added and %d known", f.Settled(), id, c.outcome, c.add, c.has)
			}
		})
	}
	// the example's: nothing added is said too
	id := library(t, st, "host/a")()
	if err := st.EndScan(ctx, id, store.ScanCounts{Seen: 120}, store.ScanJobResult{Status: "done", ItemsUpdated: 120}); err != nil {
		t.Fatal(err)
	}
	factstest.Same(t, "catalog.scan.finished.json", factstest.Send(t, st)[0])
}

// library begins a scan of a library that runner runs.
func library(t *testing.T, st *store.Store, runner string) func() string {
	return func() string {
		t.Helper()
		job, started, err := st.StartLibraryScan(context.Background(), "", model.ScanBy{Trigger: "schedule"}, runner)
		if err != nil || !started {
			t.Fatalf("a scan: %v, %v", started, err)
		}
		return job.ID
	}
}

// Without an event bus none of these facts is written.
func TestWithoutABusNoOtherFactIsWritten(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	if _, err := st.SetHold(context.Background(), "m1", true, "person-1", ""); err != nil {
		t.Fatal(err)
	}
	if n := factstest.Waiting(t, st); n != 0 {
		t.Errorf("%d facts wait of a service that has no bus", n)
	}
}

// Migration 089 waits for its tables a few seconds at a time, as 088 does:
// behind a transaction that stays open it gives up and says so.
func TestTheOtherFactsMigrationGivesWayToReaders(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	storetest.Exec(t, st, `DROP TRIGGER fact_scan_finished ON com_nalet_katalog_scanjobs`)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM com_nalet_katalog_itemsources`); err != nil {
		t.Fatal(err)
	}
	defer store.SetStyledLockWaits("100ms", 2, 10*time.Millisecond)()
	waiting, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	var pe *pgconn.PgError
	if err := st.EnsureOtherFacts(waiting); !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Errorf("behind a reader that stays: %v; want it to give up on the lock", err)
	}
	_ = tx.Rollback(ctx)
	if err := st.EnsureOtherFacts(ctx); err != nil {
		t.Errorf("once the table was let go: %v", err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM pg_trigger WHERE tgname = 'fact_scan_finished'
		AND tgrelid = 'com_nalet_katalog_scanjobs'::regclass`); n != 1 {
		t.Errorf("%d triggers on the scans, want the one the migration makes", n)
	}
}

// Each part of migration 089 that is missing has it applied: its columns, its
// function and each trigger by its table and name.
func TestTheOtherFactsMigrationIsAppliedWhereAnyOfItIsMissing(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	rows, err := st.Pool().Query(ctx, `SELECT tgrelid::regclass::text || '.' || tgname FROM pg_trigger WHERE tgname LIKE 'fact\_%'
		AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace = current_schema()::regnamespace) ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	if len(triggers) != 9 {
		t.Fatalf("the triggers %q, want nine", triggers)
	}
	drops := []string{`ALTER TABLE com_nalet_katalog_itemsources DROP COLUMN keptfor CASCADE`,
		`ALTER TABLE com_nalet_katalog_itemextras DROP COLUMN keptfor CASCADE`, `DROP FUNCTION fact_write(text, text, text, jsonb)`}
	for _, name := range triggers {
		table, trigger, _ := strings.Cut(name, ".")
		drops = append(drops, `DROP TRIGGER `+trigger+` ON `+table)
	}
	for _, drop := range drops {
		storetest.Exec(t, st, drop)
		if err := st.EnsureOtherFacts(ctx); err != nil {
			t.Fatalf("after %s: %v", drop, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'fact\_%'
			AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace = current_schema()::regnamespace)`); n != 9 {
			t.Errorf("after %s: %d triggers, want nine", drop, n)
		}
	}
}

// The release before this one starts on a database that has migration 089: it
// counts six triggers whose names begin with katalog_fact_, and there are six.
// This one names its six, so that a further one stops nothing.
func TestTheReleaseBeforeStartsBesideTheOtherFacts(t *testing.T) {
	st := storetest.Open(t)
	const counted = `SELECT count(*) FROM pg_trigger WHERE NOT tgisinternal AND tgname LIKE 'katalog\_fact\_%'
		AND tgrelid IN (to_regclass('com_nalet_katalog_itemprocessingsteps'),
			to_regclass('com_nalet_katalog_itemextras'), to_regclass('com_nalet_katalog_itemversions'))`
	if n := storetest.Count(t, st, counted); n != 6 {
		t.Errorf("the release before counts %d triggers, and does not start but with six", n)
	}
	storetest.Exec(t, st, `CREATE TRIGGER katalog_fact_later AFTER INSERT ON com_nalet_katalog_itemextras
		FOR EACH ROW WHEN (false) EXECUTE FUNCTION fact_original_kept()`)
	// it finds its own six, and applies nothing: a lock on their tables is no hindrance
	tx, err := st.Pool().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps`); err != nil {
		t.Fatal(err)
	}
	defer store.SetStyledLockWaits("100ms", 2, 10*time.Millisecond)()
	if err := st.EnsureStepFacts(context.Background()); err != nil {
		t.Errorf("with a trigger of a later release: %v", err)
	}
}
