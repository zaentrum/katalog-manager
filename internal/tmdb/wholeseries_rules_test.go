package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const (
	titleOf    = `SELECT title FROM com_nalet_katalog_items WHERE id = $1`
	tmdbStep   = `SELECT status || COALESCE(' ' || error, '') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tmdb'`
	picturesOf = `SELECT kind || ' ' || convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1`
	dueOf      = `SELECT COALESCE(due::text, 'none') FROM com_nalet_katalog_matches WHERE item_id = $1`
)

// matchedAlone matches the series and stops before anything is fetched after it.
func (w *wholeWorld) matchedAlone(t testing.TB, id string, film int64) {
	t.Helper()
	behind := w.s.runBehind
	w.s.runBehind = func(func()) {}
	w.identify(t, id, film)
	w.s.runBehind = behind
}

// An episode looked up by itself after its series was matched anew, without an
// answer of itself or of its still: it failed, and stays due with the match.
func TestKC49AnEpisodeLookedUpInAnOutageStaysDue(t *testing.T) {
	w := newShows(t)
	for _, path := range []string{"/3/tv/9202/season/1/episode/2", "/t/p/w500/newmark-s.jpg"} {
		ids := w.series(t)
		w.matchedAlone(t, ids[0], newFilm)
		w.f.failing(path, 503)
		status, msg, err := w.s.EnrichOne(context.Background(), ids[3])
		if err != nil || status != statusFailed || !strings.HasPrefix(msg, store.NoAnswer) {
			t.Errorf("%s: %s %q %v", path, status, msg, err)
		}
		if got := columnOf(t, w.st, tmdbStep, ids[3]); got != "failed "+msg {
			t.Errorf("%s: its step is %q", path, got)
		}
		w.f.failing(path, 0)
		w.settle(t)
		if got := columnOf(t, w.st, titleOf, ids[3]) + ": " + columnOf(t, w.st, picturesOf, ids[3]); got !=
			"Newmark Part 2: backdrop newmark still | poster newmark still" {
			t.Errorf("%s: in the end %q", path, got)
		}
		// Its own retry, due now, sends it on to the analyzer.
		if got := columnOf(t, w.st, `SELECT concat_ws(' ', status, nextretryat <= now()) FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = 'tmdb'`, ids[3]); got != "failed t" {
			t.Errorf("%s: its step is left %q", path, got)
		}
		if status, _, _ := w.s.EnrichOne(context.Background(), ids[3]); status != statusDone {
			t.Errorf("%s: retried it is %s", path, status)
		}
	}
}

// An episode its series' old match knows nothing of, the answer come after the
// new one: that says nothing of the new match's.
func TestKC49AnEpisodeTheOldMatchDoesNotKnow(t *testing.T) {
	w := newShows(t)
	ids := w.series(t)
	path := "/3/tv/9101/season/1/episode/2"
	w.f.failing(path, 404)
	arrived, release := w.f.hold(path)
	other := w.service(t, w.st)
	done := make(chan struct{})
	go func() { defer close(done); _, _, _ = other.EnrichOne(context.Background(), ids[3]) }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("it is not asked")
	}
	w.matchedAlone(t, ids[0], newFilm)
	release()
	<-done
	w.settle(t)
	if got := columnOf(t, w.st, titleOf, ids[3]); got != "Newmark Part 2" {
		t.Errorf("the episode is called %q", got)
	}

	// Of the match its series has it is one: skipped, and as it was.
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET description = 'Kept' WHERE id = $1`, ids[3])
	w.f.failing("/3/tv/9202/season/1/episode/2", 404)
	if status, _, err := w.s.EnrichOne(context.Background(), ids[3]); err != nil || status != statusNotFound {
		t.Errorf("%s %v", status, err)
	}
	if got := columnOf(t, w.st, `SELECT title || ' ' || description FROM com_nalet_katalog_items WHERE id = $1`, ids[3]) + " " + columnOf(t, w.st, tmdbStep, ids[3]); got !=
		"Newmark Part 2 Kept skipped" {
		t.Errorf("it is %q", got)
	}
}

// A refresh, of the series or of an episode, while an episode's still that is due
// can't be had: it stays due.
func TestKC49AMissingStillStaysDueThroughARefresh(t *testing.T) {
	w := newShows(t)
	for k, of := range map[string]int{"the series": 0, "the episode": 2} {
		ids := w.series(t)
		w.f.failing("/t/p/w500/newmark-s.jpg", 503)
		w.identify(t, ids[0], newFilm)
		_, _, _ = w.s.EnrichOne(context.Background(), ids[of])
		if due := columnOf(t, w.st, dueOf, ids[0]); !strings.Contains(due, store.DueEpisodes) {
			t.Errorf("after a refresh of %s what is due is %s", k, due)
		}
		w.f.failing("/t/p/w500/newmark-s.jpg", 0)
		w.settle(t)
		if got := columnOf(t, w.st, picturesOf, ids[2]); got != "backdrop newmark still | poster newmark still" {
			t.Errorf("after a refresh of %s the episode's pictures are %q", k, got)
		}
	}
}

// An unanswered episode is looked up again every hour once its runs are used up.
func TestKC49AnUnansweredEpisodeIsLookedUpAgain(t *testing.T) {
	w := newShows(t)
	ids := w.series(t)
	path := "/3/tv/9101/season/1/episode/2"
	w.f.failing(path, 503)
	_, _, _ = w.s.EnrichOne(context.Background(), ids[3])
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = NULL, finishedat = localtimestamp - interval '2 hours' WHERE step = 'tmdb'`)
	if n, err := w.st.LookUpAgain(context.Background()); err != nil || n != 1 {
		t.Errorf("%d are looked up again, %v", n, err)
	}
	if got := columnOf(t, w.st, `SELECT item_id FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'tmdb' AND nextretryat <= now()`); got != ids[3] {
		t.Errorf("looked up again: %q", got)
	}
}

// The list of the old match's episodes, saved while the new match is put in
// place, waits for it and is not written.
func TestKC49AListOfTheOldMatchIsNotSavedAfterTheNew(t *testing.T) {
	w := newShows(t)
	ctx := context.Background()
	ids := w.series(t)
	tx, err := w.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, ids[0]).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
		`INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '9202')`,
		`DELETE FROM com_nalet_katalog_episodelists WHERE series_id = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	saved := make(chan error, 1)
	go func() {
		saved <- w.st.SaveEpisodeList(ctx, ids[0], "9101", true, []store.ListedEpisode{{Season: 1, Episode: 1, Title: "Oldmark Part 1"}}, time.Now())
	}()
	w.heldUp(t, pid)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if got := w.listed(t, ids[0]); got != "" {
		t.Errorf("the list is %q", got)
	}
}

// bigSeries is a series with a second season, an episode the first one's file
// covers, one of the second season, a special under no season, and an extra.
func (w *wholeWorld) bigSeries(t testing.TB) []string {
	t.Helper()
	ids := w.series(t)
	for _, film := range []int64{oldFilm, newFilm} {
		name := w.lot[film].name
		still := "/" + strings.ToLower(name) + "-s.jpg"
		w.f.episode(film, 1, 4, film*10+4, name+" Part 4", still)
		w.f.episode(film, 2, 1, film*10+5, name+" Part 5", still)
		w.f.episode(film, 0, 1, film*10+6, name+" Part 6", still)
	}
	var more []string
	for i := range 4 {
		more = append(more, fmt.Sprintf("c4900000-0000-4000-8%03d-%012d", 100+i, w.made))
	}
	storetest.AddItem(t, w.st, more[0], "season", "Season 2", ids[0])
	storetest.AddItem(t, w.st, more[1], "episode", "Filed 1", ids[1])
	storetest.AddItem(t, w.st, more[2], "episode", "Filed 5", more[0])
	storetest.AddItem(t, w.st, more[3], "episode", "Filed 6", ids[0])
	for i, at := range [][2]int{{1, 4}, {2, 1}, {0, 1}} {
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET seasonnumber = $2, episodenumber = $3, namedby = 'file' WHERE id = $1`, more[1+i], at[0], at[1])
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET coveredby = $2 WHERE id = $1`, more[1], ids[2])
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES (gen_random_uuid()::varchar, $1, 'tidb', 'not_applicable')`, more[1])
	for n, id := range more[2:] {
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES (gen_random_uuid()::varchar, $1::varchar, $2, true)`, id, fmt.Sprintf("/media/%s/A.Folder.S%02dE01.Filed.%d.mkv", id, 2-2*n, n+5))
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
			VALUES (gen_random_uuid()::varchar, $1, 'tidb', 'done')`, id)
	}
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby) VALUES
		(gen_random_uuid()::varchar, $1, 'trailer', 'An addon''s', 'api')`, ids[0])
	for _, id := range more[1:] {
		w.recorded(t, id)
	}
	return append(ids, more...)
}

// An episode whose file is another's is called what that file says, as a scan
// calls it, where the new match does not name it, and its marks are not waited
// for.
func TestKC49AnEpisodeInAnothersFileIsCalledByIt(t *testing.T) {
	w := newShows(t)
	ids := w.bigSeries(t)
	covered := ids[6]
	w.identify(t, ids[0], oldFilm)
	w.settle(t)
	if got := columnOf(t, w.st, titleOf, covered); got != "Oldmark Part 4" {
		t.Fatalf("before it is called %q", got)
	}
	w.matchedAlone(t, ids[0], bareFilm)
	if got := columnOf(t, w.st, titleOf, covered); got != "Filed 1" {
		t.Errorf("before the new match's episodes are read it is called %q", got)
	}
	w.settle(t)
	if got := columnOf(t, w.st, titleOf, covered); got != "Filed 1" {
		t.Errorf("after it is called %q", got)
	}
	if got := columnOf(t, w.st, tidbStep, covered); got != "not_applicable" {
		t.Errorf("the look-up of its marks is %q", got)
	}

	// Without its original an episode's marks are not looked up, as a movie's.
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, ids[7])
	w.identify(t, ids[0], newFilm)
	if got := columnOf(t, w.st, tidbStep, ids[7]); got != "skipped "+processing.NoFileNote {
		t.Errorf("without a file the look-up of an episode's marks is %q", got)
	}
}

// snap is everything of a series and all under it at one moment of the catalog.
func (w *wholeWorld) snap(ids []string) (string, error) {
	var out string
	err := w.st.Pool().QueryRow(context.Background(), `SELECT concat_ws(E'\n',
		(SELECT string_agg((to_jsonb(i))::text, E'\n') FROM com_nalet_katalog_items i WHERE id = ANY($1)),
		(SELECT string_agg(to_jsonb(x)::text, E'\n') FROM com_nalet_katalog_itemexternalids x WHERE item_id = ANY($1)),
		(SELECT string_agg(encode(x.bytes, 'escape'), E'\n') FROM com_nalet_katalog_itemartworkdata x WHERE item_id = ANY($1)),
		(SELECT string_agg(x.url, E'\n') FROM com_nalet_katalog_itemartwork x WHERE item_id = ANY($1)),
		(SELECT string_agg(to_jsonb(x)::text, E'\n') FROM com_nalet_katalog_itemtrailerlinks x WHERE item_id = ANY($1)),
		(SELECT string_agg(to_jsonb(x)::text, E'\n') FROM com_nalet_katalog_mediasegments x WHERE item_id = ANY($1)),
		(SELECT string_agg(to_jsonb(x)::text, E'\n') FROM com_nalet_katalog_beforefiles x WHERE item_id = ANY($1)),
		(SELECT string_agg(x.tmdbid || ' ' || COALESCE(x.ids::text, ''), E'\n') FROM com_nalet_katalog_matches x WHERE item_id = ANY($1)),
		(SELECT string_agg(x.title, E'\n') FROM com_nalet_katalog_listedepisodes x WHERE x.series_id = ANY($1)),
		(SELECT string_agg(p.name, E'\n') FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = ANY($1)),
		(SELECT string_agg(g.name, E'\n') FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE ig.item_id = ANY($1)))`,
		ids).Scan(&out)
	return strings.ReplaceAll(out, `": `, `":`), err
}

// Random sequences on series with two seasons, a file of two episodes, a special
// and an extra, by four servers, while anything asked for may go unanswered:
// whoever reads one meanwhile reads of one match, and in the end each is wholly
// what the last match makes of it. KATALOG_TEST_SEED and KATALOG_TEST_SEQUENCES
// choose others.
func TestKC49RandomSequencesOfSeries(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	seed := uint64(times(t, "KATALOG_TEST_SEED", 4711))
	n := times(t, "KATALOG_TEST_SEQUENCES", 60)
	rng := rand.New(rand.NewPCG(seed, 2))
	dead := &gaveUp{}
	var worlds [4]*wholeWorld
	for i := range worlds {
		worlds[i] = w.on(t, w.beside(t, dead))
	}
	what := func(id string) string {
		var parts []string
		for _, sql := range []string{
			`SELECT concat_ws('|', title, sorttitle, description, year, rating, durationms, tagline, certification, originallanguage) FROM com_nalet_katalog_items WHERE id = $1`,
			`SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
			picturesOf,
			`SELECT source || ' ' || label FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source <> 'tidb'`,
			`SELECT title FROM com_nalet_katalog_itemextras WHERE item_id = $1`,
		} {
			parts = append(parts, columnOf(t, w.st, sql, id))
		}
		return strings.Join(parts, "\n")
	}
	clean := map[int64][]string{}
	for _, film := range []int64{oldFilm, newFilm, bareFilm} {
		ids := w.bigSeries(t)
		for _, to := range []int64{oldFilm, film} {
			w.identify(t, ids[0], to)
			w.settle(t)
		}
		for _, id := range ids {
			clean[film] = append(clean[film], what(id))
		}
		w.gone(t, ids)
	}
	const shows = 3
	var all [shows][]string
	for i := range all {
		all[i] = w.bigSeries(t)
		w.identify(t, all[i][0], oldFilm)
	}
	w.settle(t)
	match := func(ids []string) string {
		return columnOf(t, w.st, `SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, ids[0])
	}
	did, looks := map[string]int{}, 0
	for seq := range n {
		failing := rng.IntN(3) == 0
		if failing {
			w.f.failWhen(func(string, url.Values) int {
				if rand.IntN(6) == 0 {
					return 503
				}
				return 0
			})
		}
		stop := make(chan struct{})
		var reader sync.WaitGroup
		reader.Add(1)
		go func() {
			defer reader.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				text, err := w.snap(all[i%shows])
				if err != nil {
					t.Error(err)
					return
				}
				looks++
				if of := films9(text); len(of) > 1 {
					t.Errorf("seed %d, sequence %d: read meanwhile: %q and %q", seed, seq, says(text, of[0]), says(text, of[1]))
					return
				}
			}
		}()
		var mu sync.Mutex
		hands := map[int][]int64{}
		var log []string
		var was [shows]string
		for i := range all {
			was[i] = match(all[i])
		}
		var wg sync.WaitGroup
		for i, o := range worlds {
			type op struct {
				kind, show, ep int
				film           int64
				wait           time.Duration
			}
			var ops []op
			for range 3 {
				ops = append(ops, op{rng.IntN(100), rng.IntN(shows), []int{2, 3, 4, 6, 7, 8}[rng.IntN(6)],
					[]int64{oldFilm, newFilm, bareFilm}[rng.IntN(3)], time.Duration(rng.IntN(20000)) * time.Microsecond})
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, p := range ops {
					time.Sleep(p.wait)
					ids := all[p.show]
					name, said := "", ""
					switch {
					case p.kind < 35:
						name = "identify"
						status, _, err := o.s.IdentifyOne(ctx, ids[0], "", &p.film)
						if err == nil && status == statusDone {
							mu.Lock()
							hands[p.show] = append(hands[p.show], p.film)
							mu.Unlock()
						} else if !failing {
							t.Errorf("seed %d, sequence %d: identify %s %v", seed, seq, status, err)
						}
						said = fmt.Sprint(status, err)
					case p.kind < 50:
						name = "sweep"
						status, msg, err := o.s.EnrichOne(ctx, ids[0])
						said = fmt.Sprint(status, msg, err)
					case p.kind < 65:
						name = "an episode"
						status, msg, err := o.s.EnrichOne(ctx, ids[p.ep])
						said = fmt.Sprint(status, msg, err)
					case p.kind < 75:
						name = "what is due"
						_ = o.s.DueMatchesPass(ctx)
					case p.kind < 82:
						name = "hold"
						_, _ = o.st.SetHold(ctx, ids[0], p.kind%2 == 0, "test", "")
					case p.kind < 92:
						name = "analyzer"
						at := "/api/analyze/items/" + ids[[]int{2, 3, 4, 7, 8}[p.ep%5]]
						var item map[string]any
						_ = json.Unmarshal(o.asked(http.MethodGet, at, "").Body.Bytes(), &item)
						time.Sleep(p.wait / 4)
						body, _ := json.Marshal(map[string]any{"segments": []map[string]any{{"kind": "recap", "startMs": 1, "endMs": 2, "source": "tidb",
							"label": map[string]string{"9101": "Oldmark Mark", "9202": "Newmark Mark", "9303": "Barefilm Mark"}[fmt.Sprint(item["seriesTmdbId"])]}},
							"matchRevision": item["matchRevision"]})
						said = o.asked(http.MethodPut, strings.Replace(at, "analyze", "segments", 1), string(body)).Body.String()
						body, _ = json.Marshal(map[string]any{"status": "done", "matchRevision": item["matchRevision"]})
						said += o.asked(http.MethodPut, at+"/steps/tidb", string(body)).Body.String()
					default:
						name = "scan"
						_, _ = o.st.PutDetails(ctx, ids[4], []store.SidecarFile{{ItemID: ids[4], Role: store.SidecarDetails,
							Path: "/shows/" + ids[4] + ".nfo", Readable: true, Gave: details.Gave{Title: "Of The Details"}}}, nil)
					}
					mu.Lock()
					did[name]++
					log = append(log, fmt.Sprintf("server %d: %s of show %d ep %d film %d: %s", i, name, p.show, p.ep, p.film, said))
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		close(stop)
		reader.Wait()
		if t.Failed() {
			t.Fatal(strings.Join(log, "\n"))
		}
		if failing {
			w.f.failWhen(nil)
		}
		w.settle(t)
		for i, ids := range all {
			is := match(ids)
			if len(hands[i]) == 0 && is != was[i] || len(hands[i]) > 0 && !slices.ContainsFunc(hands[i], func(f int64) bool { return fmt.Sprint(f) == is }) {
				t.Fatalf("seed %d, sequence %d: series %d was %s, by hand %v, is %s\n%s", seed, seq, i, was[i], hands[i], is, strings.Join(log, "\n"))
			}
			var film int64
			_, _ = fmt.Sscan(is, &film)
			for k, id := range ids {
				if got := what(id); got != clean[film][k] {
					t.Fatalf("seed %d, sequence %d, failing %v: series %d, title %d is\n%s\nwant\n%s\n%s", seed, seq, failing, i, k, got, clean[film][k], strings.Join(log, "\n"))
				}
			}
			w.oneShow(t, slices.Concat(ids[:5], ids[6:]), fmt.Sprintf("seed %d, sequence %d, at its end", seed, seq))
		}
	}
	if gave := dead.take(); len(gave) > 0 {
		t.Errorf("%d deadlocks, the first %s", len(gave), gave[0])
	}
	t.Logf("seed %d: %v; read %d times", seed, did, looks)
}
