package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// asked is what the routes answer a worker.
func (w *wholeWorld) asked(method, path, body string) *httptest.ResponseRecorder {
	as := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "worker", Client: "a-worker"})
	rec := httptest.NewRecorder()
	w.routes.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(as))
	return rec
}

// swept is how many steps the retries' sweep sends.
func (w *wholeWorld) swept(t testing.TB) int {
	t.Helper()
	_, n, err := retry.New(w.st, processing.New(w.st.Pool()).Policy(), sent{}, time.Hour).Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

const tidbStep = `SELECT status || COALESCE(' ' || details, '') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tidb'`

// The marks wait to be looked up again where the analyzer can run, and nowhere
// else: a title without its original, or whose file is a disc image, is as
// finished after an identify as before it.
func TestKC49NoStepWaitsForAFileThatIsNotThere(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	storetest.StatusView(t, w.st)
	set, err := library.ReadSettings(ctx, w.st.Pool())
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		sql   []string
		waits bool
	}{
		"its file is there": {nil, true},
		"its original was deleted after packaging": {[]string{`DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`,
			`INSERT INTO com_nalet_katalog_itemsources (id, item_id, state, filename, sizebytes) VALUES (gen_random_uuid()::varchar, $1::varchar, 'deleted', 'a.mkv', 5)`}, false},
		"its original is about to be deleted": {[]string{`INSERT INTO com_nalet_katalog_itemsources (id, item_id, state, filename, sizebytes) VALUES ($1::varchar, $1::varchar, 'retiring', 'a.mkv', 5)`,
			`UPDATE com_nalet_katalog_playbackassets SET sourceid = $1::varchar WHERE item_id = $1::varchar`}, false},
		"it is a disc image": {[]string{`UPDATE com_nalet_katalog_playbackassets SET path = '/media/a.iso' WHERE item_id = $1`}, false},
		"it has no file":     {[]string{`UPDATE com_nalet_katalog_playbackassets SET isprimary = false WHERE item_id = $1`}, false},
	} {
		t.Run(name, func(t *testing.T) {
			id := w.title(t)
			for _, sql := range c.sql {
				storetest.Exec(t, w.st, sql, id)
			}
			pl, err := library.PlaceOf(ctx, w.st.Pool(), id)
			if err != nil {
				t.Fatal(err)
			}
			see := func() string {
				fin, err := library.Finished(ctx, w.st.Pool(), set, pl, []string{id}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return fin + "; " + columnOf(t, w.st, `SELECT overallstatus FROM com_nalet_katalog_itemoverallstatus WHERE item_id = $1`, id)
			}
			const ends = `SELECT count(*) FROM com_nalet_katalog_facts WHERE itemid = $1 AND data::text LIKE '%tidb%'`
			before, told := see(), storetest.Count(t, w.st, ends, id)
			w.identify(t, id, newFilm)
			got, n := columnOf(t, w.st, tidbStep, id), w.swept(t)
			if c.waits {
				if got != "pending "+processing.NewMatchNote || n != 1 {
					t.Errorf("the step is %q, and a sweep sends %d", got, n)
				}
				// It waits yet when its file is gone and it gets another match.
				storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET isprimary = false WHERE item_id = $1`, id)
				w.identify(t, id, bareFilm)
				if got := columnOf(t, w.st, tidbStep, id); got != "skipped "+processing.NoFileNote {
					t.Errorf("matched again without its file the step is %q", got)
				}
				return
			}
			if got != "skipped "+processing.NoFileNote || n != 0 {
				t.Errorf("the step is %q, and a sweep sends %d", got, n)
			}
			if after := see(); after != before {
				t.Errorf("it is %q, was %q", after, before)
			}
			if n := storetest.Count(t, w.st, ends, id) - told; n != 0 {
				t.Errorf("%d facts of the end of a step nothing ran", n)
			}
		})
	}
}

// A locked title that a look-up, no person, gives another match has that one's
// cast, and none where its credits are locked by themselves.
func TestKC49TheCastOfALockedTitleFollowsItsMatch(t *testing.T) {
	const cast = `SELECT p.name FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = $1`
	w := newWholeWorld(t)
	for _, c := range []struct{ fields, want string }{
		{`[]`, "Newmark Actor | Newmark Director"},
		{`["credits"]`, "Oldmark Actor | Oldmark Director"},
	} {
		for _, late := range []bool{false, true} {
			id := w.title(t)
			words := "By hand"
			if _, err := w.st.UpdateItem(context.Background(), id, store.ItemWrite{Description: &words}); err != nil {
				t.Fatal(err)
			}
			for _, sql := range []string{
				`UPDATE com_nalet_katalog_items SET metadatalocked = true, namedby = 'file', rematch = true WHERE id = $1`,
				`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
				`INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
					VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '9202', 'handover')`,
			} {
				storetest.Exec(t, w.st, sql, id)
			}
			storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET lockedfields = $2::jsonb WHERE id = $1`, id, c.fields)
			if late {
				w.f.failing("/3/movie/9202/credits", 503)
			}
			if status, msg, err := w.s.EnrichOne(context.Background(), id); err != nil || status != statusDone {
				t.Fatalf("%s %q %v", status, msg, err)
			}
			w.f.failing("/3/movie/9202/credits", 0)
			w.settle(t)
			if got := columnOf(t, w.st, cast, id); got != c.want {
				t.Errorf("locked %s, its answer late %v: the cast is %q, want %q", c.fields, late, got, c.want)
			}
			if got := columnOf(t, w.st, `SELECT description FROM com_nalet_katalog_items WHERE id = $1`, id); got != words {
				t.Errorf("what a person typed is %q", got)
			}
		}
	}
}

// An analyzer's pass that read the title before an identify and goes on after
// it, whether it found marks of the old match or none: the step waits for one more
// run, which looks the new match up and ends it for good. A worker that names no
// match ends it as before.
func TestKC49AnAnalysisAcrossAnIdentify(t *testing.T) {
	w := newWholeWorld(t)
	for _, ends := range []string{"done", "skipped", "failed"} {
		t.Run(ends, func(t *testing.T) {
			id := w.title(t)
			step := func(body string) string {
				t.Helper()
				rec := w.asked(http.MethodPut, "/api/analyze/items/"+id+"/steps/tidb", body)
				if rec.Code != http.StatusOK {
					t.Fatalf("%d %s", rec.Code, rec.Body)
				}
				return rec.Body.String()
			}
			read := func() (revision int64) {
				t.Helper()
				var item struct {
					MatchRevision int64 `json:"matchRevision"`
				}
				if err := json.Unmarshal(w.asked(http.MethodGet, "/api/analyze/items/"+id, "").Body.Bytes(), &item); err != nil || item.MatchRevision == 0 {
					t.Fatalf("%v %v", item, err)
				}
				return item.MatchRevision
			}
			// A pass by the match of the revision, as the analyzer reports one.
			pass := func(revision int64, name string) {
				t.Helper()
				if ends == "done" {
					rec := w.asked(http.MethodPut, "/api/segments/items/"+id, fmt.Sprintf(`{"segments": [{"kind": "recap", "startMs": 1, "endMs": 2,
						"source": "tidb", "label": "%s"}], "matchRevision": %d}`, name, revision))
					if rec.Code != http.StatusOK {
						t.Fatalf("%d %s", rec.Code, rec.Body)
					}
				}
				step(fmt.Sprintf(`{"status": %q, "matchRevision": %d}`, ends, revision))
			}
			old := read()
			w.identify(t, id, newFilm)
			step(`{"status": "in_progress"}`)
			pass(old, "Oldmark Mark")
			if got := columnOf(t, w.st, tidbStep, id); got != "pending "+processing.NewMatchNote {
				t.Fatalf("after the old match's pass the step is %q", got)
			}
			if n := w.swept(t); n != 1 {
				t.Fatalf("a sweep sends %d", n)
			}
			step(`{"status": "in_progress"}`)
			pass(read(), "Newmark Mark")
			if got := columnOf(t, w.st, tidbStep, id); got != ends {
				t.Errorf("after the new match's pass the step is %q", got)
			}
			if n := w.swept(t); n != 0 {
				t.Errorf("looked up once more, it is sent again")
			}
			if got := columnOf(t, w.st, `SELECT label FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source = 'tidb'`, id); ends == "done" && got != "Newmark Mark" ||
				ends != "done" && got != "" {
				t.Errorf("its marks are %q", got)
			}

			w.identify(t, id, bareFilm)
			step(`{"status": "in_progress"}`)
			step(fmt.Sprintf(`{"status": %q}`, ends))
			if got := columnOf(t, w.st, tidbStep, id); got != ends {
				t.Errorf("a worker that names no match leaves it %q", got)
			}
		})
	}
	// Marks of the old match refused are not looked up of what is not there.
	id := w.title(t)
	w.identify(t, id, newFilm)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET path = '/media/a.iso' WHERE item_id = $1`, id)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'in_progress' WHERE item_id = $1 AND step = 'tidb'`, id)
	w.asked(http.MethodPut, "/api/analyze/items/"+id+"/steps/tidb", `{"status": "skipped", "matchRevision": 1}`)
	if got := columnOf(t, w.st, tidbStep, id); got != "skipped "+processing.NoFileNote {
		t.Errorf("of a disc image the step is %q", got)
	}
}

const pictureOf = `SELECT convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND kind = 'poster'`

// A frame from before the catalog kept frames is kept as a match's picture takes
// its place, and stands in again where the next match has none.
func TestKC49AFrameOfBeforeIsKeptUnderAPicture(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	for _, sql := range []string{
		`DELETE FROM com_nalet_katalog_itemframes WHERE item_id = $1`,
		`DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = $1`,
		`UPDATE com_nalet_katalog_itemartworkdata SET bytes = 'a frame of before' WHERE item_id = $1 AND kind = 'poster'`,
		`INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url) VALUES (gen_random_uuid()::varchar, $1, 'poster', '` + store.KeyframeMarker + `')`,
	} {
		storetest.Exec(t, w.st, sql, id)
	}
	for _, c := range []struct {
		film int64
		want string
	}{{newFilm, "newmark poster"}, {bareFilm, "a frame of before"}} {
		w.identify(t, id, c.film)
		w.settle(t)
		if got := columnOf(t, w.st, pictureOf, id); got != c.want {
			t.Errorf("as %d its poster is %q, want %q", c.film, got, c.want)
		}
	}
}

// heldUp returns once another connection waits for the one of the backend pid.
func (w *wholeWorld) heldUp(t testing.TB, pid int) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, w.st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing waits")
		}
	}
}

// A frame a worker sends while a match's poster is put in place waits for it,
// and is kept under it.
func TestKC49AFrameWaitsForAMatchsPicture(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id := w.title(t)
	w.identify(t, id, bareFilm)
	for _, table := range []string{"itemartwork", "itemartworkdata"} { // none stands there
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_`+table+` WHERE item_id = $1`, id)
	}
	tx, err := w.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, id).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := store.PutPicture(ctx, tx, id, "poster", "image/jpeg", []byte("a match's poster"), "https://image.example.com/p.jpg"); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- w.asked(http.MethodPut, "/api/artwork/"+id+"/poster", "a later frame").Code }()
	w.heldUp(t, pid)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != http.StatusNoContent {
		t.Fatalf("the frame: %d", code)
	}
	if got := columnOf(t, w.st, pictureOf, id); got != "a match's poster" {
		t.Errorf("its posters are %q", got)
	}
	if got := columnOf(t, w.st, `SELECT convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemframes WHERE item_id = $1 AND kind = 'poster'`, id); got != "a later frame" {
		t.Errorf("its frame is %q", got)
	}
}

// A collection a person made theirs keeps the film whatever it is matched to,
// also one that stands for a series of films.
func TestKC49ACollectionByHandKeepsTheFilm(t *testing.T) {
	w := newWholeWorld(t)
	id, second := w.title(t), w.title(t)
	w.film(9105, "Oldmark Second", 1993, 90, 4.1, "fr", 910, "6")
	w.identify(t, second, 9105)
	const of = `SELECT c.madeby FROM com_nalet_katalog_collectionitems ci JOIN com_nalet_katalog_collections c ON c.id = ci.collection_id WHERE ci.item_id = $1`
	if got := columnOf(t, w.st, of, id); got != "catalog" {
		t.Fatalf("before it is in the collections by %q", got)
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_collections SET name = 'Mine', madeby = 'hand' WHERE filmseries = '910'`)
	w.identify(t, id, newFilm)
	w.settle(t)
	if got := columnOf(t, w.st, of, id); got != "hand" {
		t.Errorf("after it is in the collections by %q", got)
	}
}

// A title that has an id and was given another, whose look-up got no answer as
// often as a step is run, is taken up again an hour later; one that failed for
// another reason is not.
func TestKC49AnUnansweredTitleWithAnIDIsLookedUpAgain(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id, other := w.title(t), w.title(t)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET namedby = 'file', rematch = true WHERE id = $1`, id)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '9202', setby = 'handover' WHERE item_id = $1 AND source = 'tmdb'`, id)
	w.f.failing("/3/movie/9202", 503)
	if status, msg, err := w.s.EnrichOne(ctx, id); err != nil || status != statusFailed {
		t.Fatalf("%s %q %v", status, msg, err)
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'failed', error = 'its row is broken' WHERE item_id = $1 AND step = 'tmdb'`, other)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = NULL, finishedat = localtimestamp - interval '2 hours' WHERE step = 'tmdb'`)
	if err := w.s.DueMatchesPass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := columnOf(t, w.st, `SELECT item_id FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'tmdb' AND nextretryat <= now()`); got != id {
		t.Errorf("looked up again: %q, want %q", got, id)
	}
}

// A title put right to a film OMDb alone knows has no TMDB match any more: its
// row says so, and nothing of the match before.
func TestKC49AMatchOfOMDbAloneIsNoneOfTMDB(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	omdbFake(t, w.s, http.StatusOK, map[string]string{"Response": "True", "Title": "Barefilm", "imdbID": "tt0009303", "Plot": "Known elsewhere."})
	if status, msg, err := w.s.IdentifyOne(context.Background(), id, "Nowhere Else", nil); err != nil || status != statusDone {
		t.Fatalf("%s %q %v", status, msg, err)
	}
	w.settle(t)
	if got := columnOf(t, w.st, `SELECT concat_ws(' ', COALESCE(tmdbid, 'none'), matchminutes, matchyear, namediffers) FROM com_nalet_katalog_matches WHERE item_id = $1`, id); got != "none f" {
		t.Errorf("the row of its match says %q", got)
	}
	if got := columnOf(t, w.st, `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id); got != "imdb tt0009303" {
		t.Errorf("its ids are %q", got)
	}
}

// between runs do once, before the statement numbered at of its pool; it counts
// them.
type between struct {
	mu    sync.Mutex
	n, at int
	do    func()
}

func (b *between) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n++; b.n == b.at {
		b.do()
	}
	return ctx
}

func (b *between) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A record is read at one moment: an identify between any two of the statements
// that read it leaves the record of the one film or of the other.
func TestKC49ARecordIsReadAtOneMoment(t *testing.T) {
	w := newWholeWorld(t)
	b := &between{}
	reader := w.on(t, w.beside(t, b))
	id := w.title(t)
	write := func(at int, do func()) (made int) {
		t.Helper()
		b.mu.Lock()
		b.n, b.at, b.do = 0, at, do
		b.mu.Unlock()
		if _, err := reader.project.ProjectItem(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		return b.n
	}
	n := write(0, nil)
	if n < 5 {
		t.Fatalf("a record is read by %d statements", n)
	}
	for at := 1; at <= n; at++ {
		film := []int64{newFilm, oldFilm}[at%2]
		write(at, func() { w.identify(t, id, film) })
		if of := films9(w.record(t, id)); len(of) != 1 {
			t.Fatalf("matched before statement %d of %d, the record is of %v", at, n, of)
		}
		w.settle(t)
	}
}
