package rest

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// handAndFound are the item's marks, "kind start source", by start and kind.
func handAndFound(t *testing.T, st *store.Store, item string) []string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `SELECT kind || ' ' || startms || ' ' || source
		FROM com_nalet_katalog_mediasegments WHERE item_id = $1 ORDER BY startms, kind, source`, item)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A mark set by hand is no analyzer's to replace: a set the workers' account
// sends without one keeps the title's hand-set marks, and of their kinds takes
// nothing else. A set that holds a hand-set mark is the whole set, as is every
// set an admin sends, who so removes the last hand-set mark; deleting the marks
// deletes them all.
func TestMarksSetByHandOutliveTheAnalyzers(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, v2Config(t.TempDir()))
	worker, admin := iss.Service(t, "zaentrum-manager"), iss.Admin(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	putAs := func(token, body string) {
		t.Helper()
		if w := do(h, http.MethodPut, "/api/segments/items/m1", body, token); w.Code != http.StatusOK {
			t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
		}
	}
	put := func(body string) {
		t.Helper()
		putAs(worker, body)
	}
	marks := func(what string, want ...string) {
		t.Helper()
		if got := handAndFound(t, st, "m1"); !slices.Equal(got, append([]string{}, want...)) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	put(`{"segments": [{"kind": "credits", "startMs": 500, "endMs": 900, "source": "manual"},
		{"kind": "intro", "startMs": 10, "endMs": 40, "source": "chromaprint"}]}`)
	marks("a set with a hand-set mark", "intro 10 chromaprint", "credits 500 manual")

	put(`{"segments": [{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"},
		{"kind": "recap", "startMs": 100, "endMs": 200, "source": "subtitle"}]}`)
	marks("the analyzer's set", "recap 100 subtitle", "credits 500 manual")

	put(`{"segments": []}`)
	marks("an empty set", "credits 500 manual")

	put(`{"segments": [{"kind": "intro", "startMs": 20, "endMs": 30, "source": "manual"}]}`)
	marks("a set with another hand-set mark", "intro 20 manual")

	putAs(admin, `{"segments": [{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`)
	marks("an admin's set without a hand-set mark", "credits 700 blackframe")

	put(`{"segments": [{"kind": "intro", "startMs": 20, "endMs": 30, "source": "manual"}]}`)
	putAs(admin, `{"segments": []}`)
	marks("an admin's empty set")

	put(`{"segments": [{"kind": "intro", "startMs": 20, "endMs": 30, "source": "manual"}]}`)
	if w := do(h, http.MethodDelete, "/api/segments/items/m1", "", worker); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d", w.Code)
	}
	marks("deleted")
}

// An intro set by hand stays as it is through a new analysis, the retry of a
// single pass, which reports that pass's marks alone, and a series' reset with
// the analysis that follows it.
func TestACorrectedIntroSurvivesANewAnalysisARetryAndAReset(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, v2Config(t.TempDir()))
	worker, admin := iss.Service(t, "zaentrum-manager"), iss.Admin(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "e1", "episode", "An Episode", "s1")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a1', 'e1', '/media/episode.mkv', true)`)
	call := func(method, path, body, token string) {
		t.Helper()
		if w := do(h, method, path, body, token); w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	const marksOf, analysis = "/api/segments/items/e1", `{"segments": [
		{"kind": "intro", "startMs": 10, "endMs": 40, "source": "chromaprint"},
		{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`
	marks := func(what string, want ...string) {
		t.Helper()
		if got := handAndFound(t, st, "e1"); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	call(http.MethodPut, marksOf, analysis, worker)
	call(http.MethodPut, marksOf, `{"segments": [
		{"kind": "intro", "startMs": 20, "endMs": 50, "source": "manual"},
		{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`, admin)

	call(http.MethodPut, marksOf, analysis, worker)
	marks("a new analysis", "intro 20 manual", "credits 700 blackframe")

	call(http.MethodPut, marksOf, `{"segments": [{"kind": "intro", "startMs": 11, "endMs": 41, "source": "chapter"}]}`, worker)
	marks("a retry of one pass", "intro 20 manual")

	call(http.MethodPost, "/api/analyze/series/s1/reset", "", worker)
	marks("a series' reset", "intro 20 manual")
	call(http.MethodPut, marksOf, analysis, worker)
	marks("the analysis after the reset", "intro 20 manual", "credits 700 blackframe")
}

// A credits mark an admin removed stays removed, and a corrected intro stays,
// through a new analysis, the retry of a single pass and a series' reset with
// the analysis that follows it. Given up, the next analysis writes the kind.
func TestARemovedCreditsMarkAndACorrectedIntroStayUntilGivenUp(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, v2Config(t.TempDir()))
	worker, admin := iss.Service(t, "zaentrum-manager"), iss.Admin(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "e1", "episode", "An Episode", "s1")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a1', 'e1', '/media/episode.mkv', true)`)
	call := func(method, path, body, token string) {
		t.Helper()
		if w := do(h, method, path, body, token); w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	const marksOf, analysis = "/api/segments/items/e1", `{"segments": [
		{"kind": "intro", "startMs": 10, "endMs": 40, "source": "chromaprint"},
		{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`
	marks := func(what string, want ...string) {
		t.Helper()
		if got := handAndFound(t, st, "e1"); !slices.Equal(got, append([]string{}, want...)) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	call(http.MethodPut, marksOf, analysis, worker)
	call(http.MethodPut, marksOf, `{"segments": [
		{"kind": "intro", "startMs": 20, "endMs": 50, "source": "manual"},
		{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`, admin)
	call(http.MethodPut, marksOf+"/byhand/credits", "", admin)
	call(http.MethodPut, marksOf+"/byhand/credits", "", admin)
	marks("credits removed", "intro 20 manual")

	call(http.MethodPut, marksOf, analysis, worker)
	marks("a new analysis", "intro 20 manual")
	call(http.MethodPut, marksOf, `{"segments": [{"kind": "credits", "startMs": 710, "endMs": 900, "source": "subtitle"}]}`, worker)
	marks("a retry of one pass", "intro 20 manual")
	call(http.MethodPut, marksOf, `{"segments": [{"kind": "credits", "startMs": 710, "endMs": 900, "source": "manual"}]}`, worker)
	marks("the workers' set with a hand-set mark of the removed kind", "intro 20 manual")
	call(http.MethodPost, "/api/analyze/series/s1/reset", "", worker)
	call(http.MethodPut, marksOf, analysis, worker)
	marks("the analysis after a reset", "intro 20 manual")

	// A set is no way to say or unsay that there is none: deleting the marks
	// and an admin's set without one keep the record.
	call(http.MethodDelete, marksOf, "", worker)
	call(http.MethodPut, marksOf, analysis, admin)
	marks("an admin's set with the analyzer's marks", "intro 10 chromaprint")

	call(http.MethodDelete, marksOf+"/byhand/credits", "", admin)
	call(http.MethodPut, marksOf, analysis, worker)
	marks("the analysis after the record was cleared", "intro 10 chromaprint", "credits 700 blackframe")

	call(http.MethodPut, marksOf, `{"segments": [{"kind": "intro", "startMs": 20, "endMs": 50, "source": "manual"},
		{"kind": "credits", "startMs": 700, "endMs": 900, "source": "blackframe"}]}`, admin)
	call(http.MethodDelete, marksOf+"/byhand/intro", "", admin)
	marks("the hand-set intro given up", "credits 700 blackframe")
	call(http.MethodDelete, marksOf+"/byhand/credits", "", admin)
	marks("nothing set by hand to give up", "credits 700 blackframe")
	call(http.MethodPut, marksOf, analysis, worker)
	marks("the analysis after the intro was given up", "intro 10 chromaprint", "credits 700 blackframe")

	// A mark an admin sets by hand takes the record's place.
	call(http.MethodPut, marksOf+"/byhand/intro", "", admin)
	call(http.MethodPut, marksOf, `{"segments": [{"kind": "intro", "startMs": 25, "endMs": 45, "source": "manual"}]}`, admin)
	marks("a hand-set mark of a removed kind", "intro 25 manual")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_removedmarks`); n != 0 {
		t.Errorf("%d records left beside the hand-set mark", n)
	}

	for path, want := range map[string]int{
		marksOf + "/byhand/outro":             http.StatusBadRequest,
		"/api/segments/items/no/byhand/intro": http.StatusNotFound,
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if w := do(h, method, path, "", admin); w.Code != want {
				t.Errorf("%s %s: %d, want %d", method, path, w.Code, want)
			}
		}
	}
}

// A title deleted while a request about its marks waits for it is answered as
// unknown, and nothing is recorded of it.
func TestATitleDeletedMeanwhileGetsNoRecord(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, v2Config(t.TempDir()))
	admin := iss.Admin(t)
	ctx := context.Background()
	for i, req := range []struct{ method, path, body string }{
		{http.MethodPut, "/byhand/intro", ""},
		{http.MethodDelete, "/byhand/intro", ""},
		{http.MethodPut, "", `{"segments": [{"kind": "intro", "startMs": 1, "endMs": 2, "source": "manual"}]}`},
	} {
		id := "m" + strconv.Itoa(i)
		storetest.AddItem(t, st, id, "movie", "Sintel", "")
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		answered := make(chan int, 1)
		go func() { answered <- do(h, req.method, "/api/segments/items/"+id+req.path, req.body, admin).Code }()
		// until the request waits for the deletion
		for end := time.Now().Add(20 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
			WHERE $1::int = ANY(pg_blocking_pids(pid))`, int(tx.Conn().PgConn().PID())) == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the request did not wait for the title")
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if code := <-answered; code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", req.method, req.path, code)
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_removedmarks`); n != 0 {
		t.Errorf("%d records of titles that are gone", n)
	}
}
