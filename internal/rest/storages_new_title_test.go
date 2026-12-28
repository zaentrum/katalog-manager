package rest

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newTitle hands a film over on the storage fast, and answers its id: it has no
// step of the analysis yet.
func (f *keeping) newTitle(t *testing.T) string {
	t.Helper()
	path := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "Big Buck Bunny")
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	return f.titleOf(t, path)
}

// pipeline is how the steps of the title stand, those of the analysis and of
// what follows it.
func (f *keeping) pipeline(t *testing.T, item string) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(string_agg(concat_ws(' ', step, status, attempts,
			CASE WHEN dispatchedat IS NULL THEN 'unsent' ELSE 'sent' END, COALESCE(details, '-')), ', ' ORDER BY step), 'none')
		FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = ANY($2::text[])`, item, pipelineSteps)
}

// reportsWaiting is the report of a worker that finds the step's storage away.
func (f *keeping) reportsWaiting(t *testing.T, item, step string) {
	t.Helper()
	w := do(f.h, http.MethodPut, "/api/analyze/items/"+item+"/steps/"+step,
		`{"status": "pending", "details": "waits_for=storage-away"}`, f.svc)
	if w.Code != http.StatusOK || decode(t, w.Body.String())["reason"] != "storage-away" {
		t.Errorf("%s: %d %s", step, w.Code, w.Body)
	}
}

// refusedRecord reads the title's record, which is refused for its storage.
func (f *keeping) refusedRecord(t *testing.T, item string) {
	t.Helper()
	w := do(f.h, http.MethodGet, "/api/analyze/items/"+item, "", f.svc)
	if w.Code != http.StatusServiceUnavailable || decode(t, w.Body.String())["reason"] != "storage-away" {
		t.Errorf("the record: %d %s", w.Code, w.Body)
	}
}

// A title whose storage is away right after it was handed over has no step of
// the analysis yet. What its worker says, or is refused, is kept, and once the
// storage is back the sweep sends the title, once, with no attempt counted.
func TestL_C23_ATitleJustHandedOverIsSentOnceItsStorageIsBack(t *testing.T) {
	passes := []string{"tidb", "chapter", "subtitle", "blackframe", "silence"}
	for name, c := range map[string]struct {
		before func(t *testing.T, f *keeping, id string)
		away   func(t *testing.T, f *keeping, id string)
		topic  string
	}{
		"the analyzer reports its passes": {away: func(t *testing.T, f *keeping, id string) {
			for _, step := range passes {
				f.reportsWaiting(t, id, step)
			}
		}, topic: events.TopicEnriched},
		"the record is refused": {away: func(t *testing.T, f *keeping, id string) {
			f.refusedRecord(t, id)
		}, topic: events.TopicEnriched},
		"the analyzer gives up": {away: func(t *testing.T, f *keeping, id string) {
			w := do(f.h, http.MethodPost, "/api/analyze/items/"+id+"/fail", `{"reason": "the file can't be read"}`, f.svc)
			if w.Code != http.StatusOK || decode(t, w.Body.String())["reason"] != "storage-away" {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		}, topic: events.TopicEnriched},
		"the transcoder reports": {away: func(t *testing.T, f *keeping, id string) {
			f.reportsWaiting(t, id, "transcode")
		}, topic: events.TopicAnalyzed},
		"the packager reports": {before: func(t *testing.T, f *keeping, id string) {
			f.sent(t, id, "transcode", "done", "")
		}, away: func(t *testing.T, f *keeping, id string) {
			f.reportsWaiting(t, id, "package")
		}, topic: events.TopicTranscoded},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeeping(t)
			id := f.newTitle(t)
			if c.before != nil {
				c.before(t, f, id)
			}
			retries := retry.New(f.st, processing.DefaultPolicy(), events.ProducerOn(f.k), 0).
				In(f.cfg).WithRooms(storageops.New(f.st, f.cfg))
			sweep := func() []string {
				t.Helper()
				if _, _, err := retries.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				var sent []string
				for topic, msgs := range f.k.take() {
					for _, m := range msgs {
						sent = append(sent, topic+" "+string(m.Key))
					}
				}
				return sent
			}
			waited := func() {
				storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps
					SET modifiedat = localtimestamp - interval '11 minutes' WHERE item_id = $1`, id)
			}
			back := f.two.Stall(f.two.Fast)
			c.away(t, f, id)
			f.k.take()
			waited()
			if sent := sweep(); len(sent) != 0 {
				t.Errorf("sent while the storage is away: %q", sent)
			}
			back()
			waited()
			if sent, want := sweep(), []string{c.topic + " " + id}; !slices.Equal(sent, want) {
				t.Errorf("with the storage back %q was sent, want %q; the steps are %s", sent, want, f.pipeline(t, id))
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
				WHERE item_id = $1 AND status = 'pending' AND (attempts <> 0 OR dispatchedat IS NULL)`, id); n != 0 {
				t.Errorf("%d steps count an attempt or are not noted as sent: %s", n, f.pipeline(t, id))
			}
			waited()
			if sent := sweep(); len(sent) != 0 {
				t.Errorf("sent again: %q", sent)
			}
		})
	}
}

// The step a worker reports for its storage is made where there is none, but
// for the take-in's. One that is done, failed or skipped stays.
func TestL_C23_AReportedStepIsMadeWhereThereIsNone(t *testing.T) {
	f := newKeeping(t)
	id := f.newTitle(t)
	back := f.two.Stall(f.two.Fast)
	defer back()
	f.reportsWaiting(t, id, "takein")
	if got := f.pipeline(t, id); got != "none" {
		t.Errorf("after the take-in's report: %s", got)
	}
	f.reportsWaiting(t, id, "silence")
	w := do(f.h, http.MethodPut, "/api/analyze/items/"+id+"/steps/chapter", `{"status": "failed", "error": "it can't be read"}`, f.svc)
	if w.Code != http.StatusOK || decode(t, w.Body.String())["status"] != "pending" {
		t.Errorf("a failure: %d %s", w.Code, w.Body)
	}
	want := "chapter pending 0 unsent waits_for=storage-away, silence pending 0 unsent waits_for=storage-away"
	if got := f.pipeline(t, id); got != want {
		t.Errorf("the steps are %s, want %s", got, want)
	}
	for _, status := range []string{"done", "failed", "skipped"} {
		f.sent(t, id, "tidb", status, "as it was")
		f.reportsWaiting(t, id, "tidb")
		if got := f.stepOf(t, id, "tidb"); got != status+" 1 0 sent - as it was" {
			t.Errorf("a step that is %s: %q", status, got)
		}
	}
}

// The record's refusal makes a step only of a movie or episode that has none of
// the analysis nor of what follows it: any other would be analysed anew.
func TestL_C23_ARefusedRecordMakesNoStepForAnOlderTitle(t *testing.T) {
	f := newKeeping(t)
	id := f.newTitle(t)
	back := f.two.Stall(f.two.Fast)
	defer back()
	only := func(step, status string) {
		t.Helper()
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step <> 'scan'`, id)
		f.sent(t, id, step, status, "")
	}
	steps := func() string {
		t.Helper()
		return f.text(t, `SELECT string_agg(concat_ws(' ', step, status), ', ' ORDER BY step) FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = ANY($2::text[])`, id, readingSteps)
	}
	// A title with analysis is refused for the transcode that follows it, which
	// is no step of the analysis.
	for _, c := range [][3]string{
		{"chapter", "done", "chapter done"},
		{"silence", "failed", "silence failed"},
		{"takein", "pending", "takein pending"},
	} {
		only(c[0], c[1])
		f.refusedRecord(t, id)
		if got := steps(); got != c[2] {
			t.Errorf("a title whose %s is %s: %s, want %s", c[0], c[1], got, c[2])
		}
	}
	only("package", "done")
	f.refusedRecord(t, id)
	if got := f.pipeline(t, id); got != "package done 1 sent -" {
		t.Errorf("a packaged title: %s", got)
	}
	// A title with a transcode and no analysis is refused for the transcode, so
	// it is the analyzer giving up that must make none.
	only("transcode", "done")
	do(f.h, http.MethodPost, "/api/analyze/items/"+id+"/fail", `{"reason": "the file can't be read"}`, f.svc)
	if got := f.pipeline(t, id); got != "transcode done 1 sent -" {
		t.Errorf("a title with a transcode: %s", got)
	}

	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`, id)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET type = 'track' WHERE id = $1`, id)
	f.refusedRecord(t, id)
	if got := f.pipeline(t, id); got != "none" {
		t.Errorf("a track: %s", got)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET type = 'episode' WHERE id = $1`, id)
	f.refusedRecord(t, id)
	if got := f.pipeline(t, id); got != "tidb pending 0 unsent waits_for=storage-away" {
		t.Errorf("a new episode: %s", got)
	}
}

// goingAway is a room check after which a storage is away.
type goingAway struct {
	Rooms
	after func()
	asked *int
}

func (g goingAway) StepRoom(ctx context.Context, id string) (string, string, error) {
	step, waits, err := g.Rooms.StepRoom(ctx, id)
	*g.asked++
	g.after()
	return step, waits, err
}

// A storage that goes away between the room check and the read of the title's
// library refuses the record, and the title waits as it does where the check
// finds it away. Where that can't be kept, the answer has the worker ask again.
func TestL_C23_AStorageThatGoesWhileTheRecordIsReadKeepsTheWait(t *testing.T) {
	for name, c := range map[string]struct {
		before func(t *testing.T, f *keeping, id string)
		code   int
		want   string
	}{
		"a new title": {code: http.StatusServiceUnavailable, want: "tidb pending 0 unsent waits_for=storage-away"},
		"a title to be transcoded": {before: func(t *testing.T, f *keeping, id string) {
			f.sent(t, id, "transcode", "pending", "")
		}, code: http.StatusServiceUnavailable, want: "transcode pending 1 unsent waits_for=storage-away"},
		"the wait can't be kept": {before: func(t *testing.T, f *keeping, id string) {
			storetest.Exec(t, f.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN RAISE EXCEPTION 'no step is written'; END $$`)
			storetest.Exec(t, f.st, `CREATE TRIGGER refuse BEFORE INSERT ON com_nalet_katalog_itemprocessingsteps
				FOR EACH ROW EXECUTE FUNCTION refuse()`)
		}, code: http.StatusInternalServerError, want: "none"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeeping(t)
			id := f.newTitle(t)
			if c.before != nil {
				c.before(t, f, id)
			}
			asked, back := 0, func() {}
			h, iss := extrasServer(t, f.st, f.cfg, f.k, func(d *Deps) {
				d.Storages = goingAway{d.Storages, func() { back = f.two.Stall(f.two.Fast) }, &asked}
			})
			defer func() { back() }()
			w := do(h, http.MethodGet, "/api/analyze/items/"+id, "", iss.Service(t, "zaentrum-manager"))
			if w.Code != c.code {
				t.Errorf("the record: %d %s, want %d", w.Code, w.Body, c.code)
			}
			if got := f.pipeline(t, id); got != c.want {
				t.Errorf("the steps are %s, want %s", got, c.want)
			}
			if asked != 1 {
				t.Errorf("the room was asked for %d times", asked)
			}
		})
	}
}

// No step that waits for its storage is made for a title whose removal has not
// committed.
func TestL_C23_NoWaitingStepIsMadeForATitleBeingRemoved(t *testing.T) {
	for name, say := range map[string]func(h *Handlers, ctx context.Context, id string) error{
		"a report": func(h *Handlers, ctx context.Context, id string) error {
			return h.reportedStepWaits(ctx, id, "chapter", storage.WaitsAway)
		},
		"a refused record": func(h *Handlers, ctx context.Context, id string) error {
			return h.waitForAnalysis(ctx, id, storage.WaitsAway, readingSteps)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeeping(t)
			id := f.newTitle(t)
			h := &Handlers{d: Deps{Store: f.st}}
			ctx := t.Context()
			tx, err := f.st.Pool().Begin(ctx)
			must(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			var pid int
			must(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			for _, sql := range []string{
				`SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
				`DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`,
				`DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`,
				`DELETE FROM com_nalet_katalog_items WHERE id = $1`,
			} {
				_, err := tx.Exec(ctx, sql, id)
				must(t, err)
			}
			said := make(chan error, 1)
			go func() { said <- say(h, ctx, id) }()
			// until it waits for the removal, or is through beside it
			through := false
			for end := time.Now().Add(30 * time.Second); !through && storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
				WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
				select {
				case err = <-said:
					through = true
				default:
					if time.Now().After(end) {
						t.Fatal("it neither waits for the removal nor is through")
					}
				}
			}
			must(t, tx.Commit(ctx))
			if !through {
				err = <-said
			}
			if err != nil {
				t.Errorf("beside the removal: %v", err)
			}
			if got := f.pipeline(t, id); got != "none" {
				t.Errorf("a removed title has the steps %s", got)
			}
		})
	}
}
