package rest

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// factsFilm is a film with an external id, a title whose steps end, and the
// service's REST routes over it, its catalog writing facts.
type factsFilm struct {
	t     *testing.T
	st    *store.Store
	h     http.Handler
	token string
	steps *processing.Steps
}

func newFactsFilm(t *testing.T) *factsFilm {
	t.Helper()
	st := storetest.Open(t)
	factstest.On(t, st)
	cfg := extrasConfig(t.TempDir())
	aFilm(t, st, cfg.NFSRoot)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('e1', $1, 'tmdb', '100004')`, filmItem)
	h, iss := server(t, st, cfg)
	return &factsFilm{t: t, st: st, h: h, token: iss.Service(t, "zaentrum-manager"), steps: processing.New(st.Pool())}
}

// step seeds a step of the film: its status, its runs and its failures.
func (f *factsFilm) step(step, status string, attempts, failures int) {
	f.t.Helper()
	storetest.Exec(f.t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step,
			status, attempts, failures, startedat, factquiet)
		VALUES ($1, localtimestamp, localtimestamp, $2, $3, $4, $5, $6, localtimestamp, statement_timestamp())`,
		"st-"+step, filmItem, step, status, attempts, failures)
}

// extra seeds an extra of the film, x1.
func (f *factsFilm) extra(state string, attempts, failures int) {
	f.t.Helper()
	storetest.Exec(f.t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath,
			state, attempts, failures)
		VALUES ('x1', $1, 'trailer', 'Trailer', 'api', '/e/1.mov', $2, $3, $4)`, filmItem, state, attempts, failures)
}

// silent has the extra's worker have said nothing for three hours.
func (f *factsFilm) silent() {
	f.t.Helper()
	storetest.Exec(f.t, f.st, `UPDATE com_nalet_katalog_itemextras SET heartbeatat = now() - interval '3 hours' WHERE id = 'x1'`)
}

// reap takes the extras that are stuck for failed runs, as the sweep does. Its
// error is left to what the test expects of it.
func (f *factsFilm) reap() {
	_, _ = f.st.ReapExtras(context.Background(), store.ExtraTimeouts{Wait: time.Hour, Silent: time.Hour, WaitLabel: "1h",
		SilentLabel: "1h"}, processing.DefaultPolicy(), 10)
}

// put reports a step of the film, or with "x/" before it of the extra, as a
// worker does.
func (f *factsFilm) put(step, body string) {
	path := "/api/analyze/items/" + filmItem + "/steps/" + step
	if extraStep, ok := strings.CutPrefix(step, "x/"); ok {
		path = "/api/analyze/extras/x1/steps/" + extraStep
	}
	do(f.h, http.MethodPut, path, body, f.token)
}

// describe is a fact in a line: of which step, how it ended, why and after how
// many runs, "extra " before one of an extra.
func describe(f factstest.Fact) string {
	s := fmt.Sprintf("%s %s %s %d", f.Step, f.Outcome, f.Reason, f.Attempt)
	if f.ExtraID != "" {
		s = "extra " + s
	}
	return s
}

// Every end a step of a title or an extra comes to through the service writes
// its fact, one, by its schema; the same end rolled back writes none. What is
// no end writes none.
func TestEveryEndOfAStepIsAFact(t *testing.T) {
	report := func(step, body string) func(*factsFilm) { return func(f *factsFilm) { f.put(step, body) } }
	for _, c := range []struct {
		name string
		seed func(*factsFilm)
		end  func(*factsFilm)
		want []string // none: it is no end
	}{
		{"an analysis pass done", func(f *factsFilm) { f.step("chapter", "in_progress", 1, 0) },
			report("chapter", `{"status": "done"}`), []string{"chapter done complete 1"}},
		{"a first report that says done", nil, report("subtitle", `{"status": "done"}`), []string{"subtitle done complete 1"}},
		{"a transcode done", func(f *factsFilm) { f.step("transcode", "in_progress", 2, 0) },
			report("transcode", `{"status": "done"}`), []string{"transcode done complete 2"}},
		{"a video copied", func(f *factsFilm) { f.step("transcode", "in_progress", 1, 0) },
			report("transcode", `{"status": "not_applicable", "details": "skip codec=hevc"}`), []string{"transcode done copied 1"}},
		{"a video copied, said first", nil, report("transcode", `{"status": "not_applicable"}`),
			[]string{"transcode done copied 1"}},
		{"a pass with no other episode", func(f *factsFilm) { f.step("chromaprint", "in_progress", 1, 0) },
			report("chromaprint", `{"status": "skipped", "details": "no sibling episodes to fingerprint against"}`),
			[]string{"chromaprint skipped no-siblings 1"}},
		{"a pass that found nothing", func(f *factsFilm) { f.step("silence", "in_progress", 1, 0) },
			report("silence", `{"status": "skipped"}`), []string{"silence skipped nothing-found 1"}},
		{"a skip that says why", func(f *factsFilm) { f.step("silence", "in_progress", 1, 0) },
			report("silence", `{"status": "skipped", "reasonCode": "switched-off"}`), []string{"silence skipped switched-off 1"}},
		{"a skip whose code is a later version's", func(f *factsFilm) { f.step("silence", "in_progress", 1, 0) },
			report("silence", `{"status": "skipped", "reasonCode": "too-quiet"}`), []string{"silence skipped other 1"}},
		{"a done whose code is a later version's", func(f *factsFilm) { f.step("silence", "in_progress", 1, 0) },
			report("silence", `{"status": "done", "reasonCode": "very-quiet"}`), []string{"silence done complete 1"}},
		{"what is no video", func(f *factsFilm) { f.step("transcode", "in_progress", 1, 0) },
			report("transcode", `{"status": "skipped", "reasonCode": "not-video"}`),
			[]string{"package skipped not-video 0", "transcode skipped not-video 1"}},
		{"a failure with no attempt left", func(f *factsFilm) { f.step("transcode", "in_progress", 3, 2) },
			report("transcode", `{"status": "failed", "error": "libx265 exited 1 after 3s: broken; nothing handed off"}`),
			[]string{"transcode failed encode-failed 3"}},
		{"a failure that says why", func(f *factsFilm) { f.step("package", "in_progress", 3, 2) },
			report("package", `{"status": "failed", "error": "it went wrong", "reasonCode": "not-whole"}`),
			[]string{"package failed not-whole 3"}},
		{"a failure with an attempt left", func(f *factsFilm) { f.step("transcode", "in_progress", 1, 0) },
			report("transcode", `{"status": "failed", "error": "libx265 exited 1 after 3s"}`), nil},
		{"a lookup that found no title", nil, func(f *factsFilm) {
			_ = f.steps.Upsert(context.Background(), filmItem, "tmdb", "skipped", nil, nil)
		}, []string{"tmdb skipped no-match 1"}},
		{"a lookup without a key", nil, func(f *factsFilm) {
			msg := processing.NoKeyMessage
			_ = f.steps.Upsert(context.Background(), filmItem, "tmdb", "skipped", &msg, nil)
		}, []string{"tmdb skipped no-key 1"}},
		{"a lookup that failed for good", func(f *factsFilm) { f.step("tmdb", "in_progress", 3, 2) },
			func(f *factsFilm) {
				msg := "TMDB answered 500"
				_ = f.steps.Upsert(context.Background(), filmItem, "tmdb", "failed", &msg, nil)
			}, []string{"tmdb failed lookup-failed 3"}},
		{"the analysis broken as a whole", func(f *factsFilm) {
			f.step("scan", "done", 1, 2)
			f.step("chapter", "in_progress", 1, 0)
			f.step("silence", "pending", 0, 0)
		}, func(f *factsFilm) {
			do(f.h, http.MethodPost, "/api/analyze/items/"+filmItem+"/fail", `{"reason": "file missing: gone"}`, f.token)
		}, []string{"scan failed file-missing 1"}},
		{"the passes of a broken analysis of a new file, failed", func(f *factsFilm) {
			f.step("scan", "done", 1, 0)
			f.step("chapter", "in_progress", 3, 2)
			storetest.Exec(f.t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = $1 WHERE step = 'chapter'`,
				processing.NewFileNote)
		}, func(f *factsFilm) {
			do(f.h, http.MethodPost, "/api/analyze/items/"+filmItem+"/fail", `{"reason": "ffprobe: exited 1"}`, f.token)
		}, nil},
		{"passes that do not apply", func(f *factsFilm) { f.step("transcode", "pending", 0, 0) }, func(f *factsFilm) {
			do(f.h, http.MethodPost, "/api/analyze/items/"+filmItem+"/steps/skip", `{"steps": ["transcode", "silence"]}`, f.token)
		}, nil},
		{"a disc image", nil, func(f *factsFilm) { _ = f.steps.FailDiscImage(context.Background(), filmItem) },
			[]string{"package failed disc-image 0", "transcode failed disc-image 0"}},
		{"a failure whose next try is taken away", func(f *factsFilm) {
			f.step("transcode", "failed", 1, 1)
			storetest.Exec(f.t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now() + interval '1 hour',
				error = 'libx265 exited 1 after 3s'`)
		}, func(f *factsFilm) { _ = f.steps.FailDiscImage(context.Background(), filmItem) },
			[]string{"package failed disc-image 0", "transcode failed disc-image 1"}},
		{"an extra's transcode", func(f *factsFilm) { f.extra("transcoding", 1, 0) },
			report("x/transcode", `{"status": "done"}`), []string{"extra transcode done complete 1"}},
		{"an extra's video copied", func(f *factsFilm) { f.extra("transcoding", 1, 0) },
			report("x/transcode", `{"status": "not_applicable"}`), []string{"extra transcode done copied 1"}},
		{"an extra's package", func(f *factsFilm) { f.extra("packaging", 1, 0) }, func(f *factsFilm) {
			_, _ = f.st.CompleteExtraPackage(context.Background(), "x1", store.ExtraPackage{Path: "/p/x1"})
		}, []string{"extra package done complete 1"}},
		{"an extra's last failed run", func(f *factsFilm) { f.extra("transcoding", 3, 2) },
			report("x/transcode", `{"status": "failed", "error": "libx265 made no progress for 600 s and was killed after 900s: ; nothing handed off"}`),
			[]string{"extra transcode failed encode-failed 3"}},
		{"an extra's last failed package", func(f *factsFilm) { f.extra("packaging", 3, 2) },
			report("x/package", `{"status": "failed", "error": "the staged package is not whole: a segment is missing"}`),
			[]string{"extra package failed not-whole 3"}},
		{"an extra's failed run with an attempt left", func(f *factsFilm) { f.extra("transcoding", 1, 0) },
			report("x/transcode", `{"status": "failed", "error": "libx265 exited 1 after 3s"}`), nil},
		{"an extra missing while a retry is due", func(f *factsFilm) {
			f.extra("packaging", 1, 0)
			f.put("x/package", `{"status": "failed", "error": "it went wrong"}`)
		}, func(f *factsFilm) { _, _ = f.st.MarkExtrasMissing(context.Background(), []string{"x1"}, "scanner") },
			[]string{"extra package failed file-missing 1"}},
		{"an extra missing that had ended", func(f *factsFilm) { f.extra("ready", 1, 0) },
			func(f *factsFilm) { _, _ = f.st.MarkExtrasMissing(context.Background(), []string{"x1"}, "scanner") }, nil},
		{"the package of an extra whose file is missing", func(f *factsFilm) { f.extra("missing", 1, 0) },
			func(f *factsFilm) {
				_, _ = f.st.CompleteExtraPackage(context.Background(), "x1", store.ExtraPackage{Path: "/p/x1"})
			}, []string{"extra package done complete 1"}},
		{"an extra no packager started on", func(f *factsFilm) { f.extra("transcoded", 3, 2); f.silent() },
			func(f *factsFilm) { f.reap() }, []string{"extra package failed timed-out 3"}},
		{"an extra missing after its packager went silent", func(f *factsFilm) {
			f.extra("packaging", 1, 0)
			f.silent()
			f.reap()
		}, func(f *factsFilm) { _, _ = f.st.MarkExtrasMissing(context.Background(), []string{"x1"}, "scanner") },
			[]string{"extra package failed file-missing 1"}},
		// a report's code is the word on its own end, not on a later one
		{"a run after a copy, ended by a server that writes no code", func(f *factsFilm) {
			f.step("transcode", "in_progress", 1, 0)
			f.put("transcode", `{"status": "done", "reasonCode": "copied"}`)
			storetest.Exec(f.t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'in_progress'
				WHERE step = 'transcode'`)
		}, func(f *factsFilm) {
			_, _ = f.st.Pool().Exec(context.Background(), `UPDATE com_nalet_katalog_itemprocessingsteps
				SET status = 'done', modifiedat = localtimestamp WHERE step = 'transcode' AND status = 'in_progress'`)
		}, []string{"transcode done complete 1"}},
		{"an extra's package after its video was copied", func(f *factsFilm) {
			f.extra("transcoding", 1, 0)
			f.put("x/transcode", `{"status": "not_applicable"}`)
		}, func(f *factsFilm) {
			_, _ = f.st.CompleteExtraPackage(context.Background(), "x1", store.ExtraPackage{Path: "/p/x1"})
		}, []string{"extra package done complete 1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFactsFilm(t)
			if c.seed != nil {
				c.seed(f)
			}
			f.st.Pool().Exec(context.Background(), `DELETE FROM com_nalet_katalog_facts`)
			undo := factstest.RollBack(t, f.st)
			c.end(f)
			if n := factstest.Waiting(t, f.st); n != 0 {
				t.Errorf("the end rolled back left %d facts", n)
			}
			undo()
			c.end(f)
			c.end(f) // said twice, it is one end
			sent := factstest.Send(t, f.st)
			var got []string
			for _, fact := range sent {
				got = append(got, describe(fact))
				if fact.Source != "katalog-manager" || fact.RunID != "" || fact.EventID == "" {
					t.Errorf("the fact of %s: %+v", describe(fact), fact)
				}
				switch {
				case fact.ExtraID != "":
					if fact.ExtraID != "x1" || fact.ParentID != filmItem || fact.ItemID != "" || fact.Type != "extra" {
						t.Errorf("an extra's fact: %+v", fact)
					}
				case fact.ItemID != filmItem || fact.Type != "movie" || fact.ExternalIDs["tmdb"] != "100004":
					t.Errorf("the film's fact: %+v", fact)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("the facts %q, want %q", got, c.want)
			}
			if n := factstest.Waiting(t, f.st); n != 0 {
				t.Errorf("%d facts wait after they were sent", n)
			}
		})
	}
}

// The package's fact names the version its run made, also with the version
// completed by packaging-complete before the packager's last word; a run that
// made none names none.
func TestThePackagesFactNamesItsVersion(t *testing.T) {
	f := newV2Film(t)
	factstest.On(t, f.st)
	put := func(status string) {
		t.Helper()
		if w := do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/package", `{"status": "`+status+`"}`, f.svc); w.Code != http.StatusOK {
			t.Fatalf("package %s: %d %s", status, w.Code, w.Body.String())
		}
	}
	put("in_progress")
	complete := f.version(t, filmVersion, filmPackage)
	if code, answer := f.complete(t, f.payload(filmVersion, filmPackage, complete)); code != http.StatusOK {
		t.Fatalf("packaging-complete: %d %v", code, answer)
	}
	undo := factstest.RollBack(t, f.st)
	do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/package", `{"status": "done"}`, f.svc)
	if n := factstest.Waiting(t, f.st); n != 0 {
		t.Fatalf("the end rolled back left %d facts", n)
	}
	undo()
	put("done")
	sent := factstest.Send(t, f.st)
	if len(sent) != 1 || describe(sent[0]) != "package done complete 1" || sent[0].VersionID != filmVersion {
		t.Fatalf("the facts %+v, want the package done with version %s", sent, filmVersion)
	}
	// run again, and the version taken already: this run made none
	put("in_progress")
	if code, answer := f.complete(t, f.payload(filmVersion, filmPackage, complete)); code != http.StatusOK {
		t.Fatalf("packaging-complete again: %d %v", code, answer)
	}
	put("done")
	again := factstest.Send(t, f.st)
	if len(again) != 1 || describe(again[0]) != "package done complete 2" || again[0].VersionID != "" {
		t.Fatalf("the run after: %+v, want it done with no version", again)
	}
	if again[0].EventID == sent[0].EventID {
		t.Error("two ends have one eventId")
	}
}

// blockedBy waits until a session waits for a lock the transaction tx holds.
func blockedBy(t *testing.T, st *store.Store, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) > 0 {
			return
		}
	}
	t.Fatal("nobody waits for the transaction's lock")
}

// Completing a version locks the title's package step (migration 088). It takes
// the title's row first, as whoever covers or removes a title does before its
// steps, so neither is given up as a deadlock; and it takes the step last, so
// the packager's reports wait for the commit alone.
func TestCompletingAVersionTakesTheTitlesRowFirstAndItsStepLast(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, held string
		meanwhile  func(t *testing.T, f *v2Film, tx pgx.Tx)
	}{
		{"the title's row is held: its step is free", `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = '` + filmItem + `'`,
			func(t *testing.T, _ *v2Film, tx pgx.Tx) {
				if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = 'x'
					WHERE item_id = $1 AND step = 'package'`, filmItem); err != nil {
					t.Errorf("the step of a title whose row is held: %v", err)
				}
			}},
		{"the completion is at its source: the step is reported", `SELECT 1 FROM com_nalet_katalog_itemsources WHERE id = '` + filmSource + `' FOR UPDATE`,
			func(t *testing.T, f *v2Film, _ pgx.Tx) {
				soon, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if err := processing.New(f.st.Pool()).Upsert(soon, filmItem, "package", processing.StatusInProgress, nil, nil); err != nil {
					t.Errorf("a report of the package while its version is completed: %v", err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newV2Film(t)
			factstest.On(t, f.st)
			if err := processing.New(f.st.Pool()).Upsert(ctx, filmItem, "package", processing.StatusInProgress, nil, nil); err != nil {
				t.Fatal(err)
			}
			payload := f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))
			tx, err := storetest.OneConn(t, f.st).Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, c.held); err != nil {
				t.Fatal(err)
			}
			answered := make(chan int, 1)
			go func() {
				code, _ := f.complete(t, payload)
				answered <- code
			}()
			blockedBy(t, f.st, tx)
			c.meanwhile(t, f, tx)
			if err := tx.Commit(ctx); err != nil {
				t.Error(err)
			}
			if code := <-answered; code != http.StatusOK {
				t.Errorf("packaging-complete: %d", code)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemversions v
				JOIN com_nalet_katalog_itemprocessingsteps s ON s.factversion = v.id
				WHERE v.id = $1 AND v.state = 'complete' AND s.step = 'package'`, filmVersion); n != 1 {
				t.Error("the version is not complete and noted on the package step")
			}
		})
	}
}

// The report of an analysis that breaks as a whole names why in reasonCode as
// a step's report does: it is the scan step's, over what the text would say,
// and a code this version does not know is other.
func TestTheFailureOfAnAnalysisNamesItsReason(t *testing.T) {
	for code, want := range map[string]string{
		"":                `scan failed file-missing 1`,
		"file-unreadable": `scan failed file-unreadable 1`,
		"brand-new":       `scan failed other 1`,
	} {
		f := newFactsFilm(t)
		f.step("scan", "done", 1, 2)
		f.step("chapter", "in_progress", 1, 0)
		w := do(f.h, http.MethodPost, "/api/analyze/items/"+filmItem+"/fail",
			`{"reason": "file missing: gone", "reasonCode": "`+code+`"}`, f.token)
		if w.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", code, w.Code, w.Body.String())
		}
		var got []string
		for _, fact := range factstest.Send(t, f.st) {
			got = append(got, describe(fact))
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("reasonCode %q: the facts %q, want %q", code, got, want)
		}
	}
}

// The service makes each example facts/v1 gives of catalog.step.ended, but for
// the ids and the time, which are its own, and the profile, which the pipeline
// does not have yet (S.C6).
func TestTheSchemasExamplesAreMadeByTheService(t *testing.T) {
	// the one fact of those sent that is of step and outcome
	of := func(t *testing.T, sent []factstest.Fact, step, outcome string) factstest.Fact {
		t.Helper()
		for _, f := range sent {
			if f.Step == step && f.Outcome == outcome {
				return f
			}
		}
		t.Fatalf("no fact of %s %s among %+v", step, outcome, sent)
		return factstest.Fact{}
	}
	// same holds the fact to the example: its fields, and the values of those
	// that do not differ from one catalog to another
	same := func(t *testing.T, example string, got factstest.Fact) {
		t.Helper()
		want := factstest.Example(t, example)
		delete(want, "profile")
		for name, value := range want {
			have, ok := got.Fields[name]
			switch {
			case !ok:
				t.Errorf("%s: the fact has no %s", example, name)
			case slices.Contains([]string{"eventId", "itemId", "extraId", "parentId", "versionId", "occurredAt"}, name):
			case fmt.Sprint(have) != fmt.Sprint(value):
				t.Errorf("%s: %s is %v, want %v", example, name, have, value)
			}
		}
		for name := range got.Fields {
			if _, ok := want[name]; !ok {
				t.Errorf("%s: the fact has a %s the example has not: %v", example, name, got.Fields[name])
			}
		}
	}
	t.Run("a disc image", func(t *testing.T) {
		st := storetest.Open(t)
		factstest.On(t, st)
		storetest.AddItem(t, st, "m1", "movie", "A Film", "")
		if err := processing.New(st.Pool()).FailDiscImage(context.Background(), "m1"); err != nil {
			t.Fatal(err)
		}
		same(t, "catalog.step.ended.disc.json", of(t, factstest.Send(t, st), "package", "failed"))
	})
	t.Run("an extra's transcode", func(t *testing.T) {
		f := newFactsFilm(t)
		f.extra("transcoding", 3, 2)
		f.put("x/transcode", `{"status": "failed", "error": "libx265 exited 1 after 3s: broken; nothing handed off"}`)
		same(t, "catalog.step.ended.extra.json", of(t, factstest.Send(t, f.st), "transcode", "failed"))
	})
	t.Run("a package", func(t *testing.T) {
		f := newV2Film(t)
		factstest.On(t, f.st)
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ('e1', $1, 'tmdb', '100004')`, filmItem)
		put := func(status string) {
			t.Helper()
			if w := do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/package", `{"status": "`+status+`"}`, f.svc); w.Code != http.StatusOK {
				t.Fatalf("package %s: %d %s", status, w.Code, w.Body.String())
			}
		}
		put("in_progress")
		if code, answer := f.complete(t, f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))); code != http.StatusOK {
			t.Fatalf("packaging-complete: %d %v", code, answer)
		}
		put("done")
		same(t, "catalog.step.ended.json", of(t, factstest.Send(t, f.st), "package", "done"))
	})
}

// A version completed after the step's write, in the same transaction, is the
// fact's too.
func TestAVersionCompletedAfterTheStepInOneTransactionIsItsFacts(t *testing.T) {
	st := storetest.Open(t)
	factstest.On(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	steps := processing.New(st.Pool())
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state)
		VALUES ('v1', 'm1', '{}', 'building')`)
	if err := steps.Upsert(ctx, "m1", "package", "in_progress", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := steps.InTx(ctx, func(tx pgx.Tx) error {
		if err := steps.UpsertIn(ctx, tx, "m1", "package", "done", nil, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET state = 'complete' WHERE id = 'v1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if sent := factstest.Send(t, st); len(sent) != 1 || sent[0].VersionID != "v1" {
		t.Errorf("the facts %+v, want the version v1", sent)
	}
}
