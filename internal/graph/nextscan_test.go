package graph_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C7 of the specification: a library says when the catalog scans it
// next by itself.
func TestLC7ALibrarySaysWhenItIsScannedNext(t *testing.T) {
	st, ask, _ := scansAPI(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET modifiedat = now() - interval '9 days', scaninterval = 60,
		scanmode = CASE id WHEN 'films' THEN 'schedule' WHEN 'movies' THEN 'watch' ELSE 'manual' END`)
	next := func() (map[string]*time.Time, map[string]*time.Time) {
		t.Helper()
		var all struct {
			Libraries []struct {
				ID       string
				NextScan *time.Time
			}
			Films, None struct{ NextScan *time.Time }
		}
		if err := json.Unmarshal([]byte(ask(admin, `{ libraries { id nextScan } films: library(id: "films") { nextScan } none: library(id: "empty") { nextScan } }`)), &all); err != nil {
			t.Fatal(err)
		}
		out := map[string]*time.Time{}
		for _, l := range all.Libraries {
			out[l.ID] = l.NextScan
		}
		return out, map[string]*time.Time{"films": all.Films.NextScan, "empty": all.None.NextScan}
	}
	near := func(got *time.Time, want time.Time) bool { return got != nil && got.Sub(want).Abs() < time.Minute }
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind, scanmode) VALUES ('empty', 'Empty', 'movies', 'schedule')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, library_id, scope, trigger)
		SELECT id, 'nfs', 'done', now() - interval '25 minutes', now() - interval '20 minutes', id, 'full', 'admin' FROM com_nalet_katalog_libraries`)

	all, one := next()
	if !near(all["films"], time.Now().Add(40*time.Minute)) || !near(one["films"], *all["films"]) {
		t.Errorf("on a schedule: %v, asked alone %v", all["films"], one["films"])
	}
	now := time.Now()
	if last := library.DefaultScanNightly.Last(now); now.Sub(last) > 21*time.Minute && !near(all["movies"], library.DefaultScanNightly.Next(now)) {
		t.Errorf("watched: %v", all["movies"])
	}
	if all["shows"] != nil || all["empty"] != nil || one["empty"] != nil {
		t.Errorf("by hand alone: %v, without a folder: %v, %v", all["shows"], all["empty"], one["empty"])
	}

	// One that is due and not begun yet is due now.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_scanjobs SET finishedat = now() - interval '3 hours'`)
	if all, _ = next(); !near(all["films"], time.Now()) {
		t.Errorf("due for two hours: %v", all["films"])
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, library_id, scope, trigger)
		VALUES ('runs', 'nfs', 'running', now(), 'films', 'full', 'admin')`)
	if all, _ = next(); all["films"] != nil {
		t.Errorf("while a scan of it runs: %v", all["films"])
	}
	if got := ask(admin, `mutation { createSetting(key: "scan.nightly", valueText: "late") { key } }`); got == `{"createSetting":{"key":"scan.nightly"}}` {
		t.Error("scan.nightly can be set to no time of day")
	}
}

// A catalog without migration 066 knows of no scan of a library.
func TestLC7NextScanWithoutTheMigration(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	views(t, st)
	if err := st.EnsureLibraries(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FirstLibrary(t.Context(), "movies"); err != nil {
		t.Fatal(err)
	}
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{}))
	resp := schema.Exec(graph.As(admin), `{ library(id: "movies") { nextScan } }`, "", nil)
	if len(resp.Errors) > 0 || string(resp.Data) != `{"library":{"nextScan":null}}` {
		t.Errorf("%s %v", resp.Data, resp.Errors)
	}
}
