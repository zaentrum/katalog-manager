package tmdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// show is what the reference database says of a series of the id and the name a
// film of these tests has: everything of it says so.
func (w *wholeWorld) show(id int64) {
	of := w.lot[id]
	low, key := strings.ToLower(of.name), fmt.Sprintf("tv/%d", id)
	w.f.tv(id, of.name+" Harbour")
	w.f.details(key, map[string]any{"overview": of.name + " words", "tagline": of.name + " line", "original_name": of.name + " Original",
		"first_air_date": fmt.Sprintf("%d-03-01", of.year), "episode_run_time": []int{of.minutes}, "vote_average": of.vote,
		"original_language": of.language, "genres": []string{of.name + " Drama"}, "poster_path": "/" + low + "-p.jpg",
		"backdrop_path": "/" + low + "-b.jpg", "status": "Ended", "seasons": []map[string]any{{"season_number": 1}}})
	w.f.trailers(key, low+"key", of.name+" Trailer")
	w.f.cast(key, []string{fmt.Sprint(id * 10), of.name + " Actor"}, []string{fmt.Sprint(id*10 + 1), of.name + " Director", "Director"})
	w.f.certify(key, []byte(fmt.Sprintf(`{"id": %d, "results": [{"iso_3166_1": "DE", "rating": "%s"}]}`, id, of.cert)))
	w.f.image("/"+low+"-s.jpg", []byte(low+" still"))
	for n := 1; n <= 3; n++ {
		w.f.episode(id, 1, n, id*10+int64(n), fmt.Sprintf("%s Part %d", of.name, n), "/"+low+"-s.jpg")
	}
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	w.f.seasons[fmt.Sprintf("/3/tv/%d/season/1", id)] = []map[string]any{
		{"episode_number": 1, "name": of.name + " Part 1", "air_date": "2021-02-01"}}
}

// newShows is a whole world that has series of the films' ids and names: the
// old, the new, and one that has a name and nothing else, no episode either.
func newShows(t testing.TB) *wholeWorld {
	w := newWholeWorld(t)
	w.show(oldFilm)
	w.show(newFilm)
	w.f.tv(bareFilm, "Barefilm")
	w.f.details("tv/9303", map[string]any{"overview": "", "first_air_date": ""})
	w.f.certify("tv/9303", []byte(`{"id": 9303, "results": []}`))
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	w.f.videos["tv/9303"] = []map[string]any{}
	return w
}

// series is a series of the catalog matched to the old one: its first episode is
// in a season, the second directly under it, the third is described by hand and
// named by its details file. ids are the series, the season and the episodes.
func (w *wholeWorld) series(t testing.TB) (ids []string) {
	t.Helper()
	w.made++
	for i := range 5 {
		ids = append(ids, fmt.Sprintf("c4900000-0000-4000-8%03d-%012d", i, w.made))
	}
	storetest.AddItem(t, w.st, ids[0], "series", "A Folder", "")
	storetest.AddItem(t, w.st, ids[1], "season", "Season 1", ids[0])
	for n, parent := range []string{ids[1], ids[0], ids[0]} {
		id := ids[2+n]
		storetest.AddItem(t, w.st, id, "episode", fmt.Sprintf("Filed %d", n+1), parent)
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = $2 WHERE id = $1`, id, n+1)
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES (gen_random_uuid()::varchar, $1::varchar, $2, true)`, id, fmt.Sprintf("/media/%s/A.Folder.S01E%02d.Filed.%d.mkv", id, n+1, n+1))
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, startedat, finishedat)
			VALUES (gen_random_uuid()::varchar, $1, 'tidb', 'done', now(), now())`, id)
	}
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemframes (item_id, kind, contenttype, bytes)
		VALUES ($1, 'poster', 'image/jpeg', convert_to('frame poster', 'UTF8'))`, ids[2])
	if err := store.NamedBy(context.Background(), w.st.Pool(), store.ByFile, ids...); err != nil {
		t.Fatal(err)
	}
	w.identify(t, ids[0], oldFilm)
	words := "By hand"
	if _, err := w.st.UpdateItem(context.Background(), ids[4], store.ItemWrite{Description: &words}); err != nil {
		t.Fatal(err)
	}
	gives(t, w.st, ids[4], details.Gave{Title: "Of The Details"})
	for _, id := range ids[2:] {
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source, label) VALUES
			(gen_random_uuid()::varchar, $1, 'recap', 0, 5000, 'tidb', 'Oldmark Mark'),
			(gen_random_uuid()::varchar, $1, 'credits', 90000, 95000, 'manual', 'By hand')`, id)
	}
	for _, id := range ids {
		if id != ids[1] {
			w.recorded(t, id)
		}
	}
	w.projected(t)
	return ids
}

// oneShow fails where anything that can be read of a series and all under it
// says something of two, and answers which it is.
func (w *wholeWorld) oneShow(t testing.TB, ids []string, when string) int64 {
	t.Helper()
	is := films9(w.rows(t, ids[0]))
	if len(is) != 1 {
		t.Fatalf("%s the series is of %v", when, is)
	}
	texts := map[string]string{}
	for i, id := range ids {
		texts[fmt.Sprint("row ", i)] = w.rows(t, id)
		for from, text := range w.answers(t, id) {
			texts[fmt.Sprint(from, " of ", i)] = text
		}
		if i != 1 {
			if said := films9(w.record(t, id)); len(said) > 1 {
				t.Fatalf("%s the record of %d on disk is of %v", when, i, said)
			}
		}
	}
	texts["the list"] = w.listed(t, ids[0])
	for from, text := range texts {
		if of := films9(text); len(of) > 1 || len(of) == 1 && of[0] != is[0] {
			t.Fatalf("%s the series is %d, and %s says of %v: %s", when, is[0], from, of, text)
		}
	}
	return is[0]
}

func (w *wholeWorld) listed(t testing.TB, id string) string {
	t.Helper()
	return columnOf(t, w.st, `SELECT concat_ws(' ', season, episode, title) FROM com_nalet_katalog_listedepisodes WHERE series_id = $1`, id)
}

func (w *wholeWorld) wholeShow(t testing.TB, ids []string, film int64) string {
	t.Helper()
	parts := []string{w.listed(t, ids[0])}
	for _, id := range ids {
		parts = append(parts, w.whole(t, id, film), columnOf(t, w.st, `SELECT concat_ws('|', title, sorttitle, description, year, rating, durationms)
			FROM com_nalet_katalog_items WHERE id = $1`, id))
	}
	return strings.Join(parts, "\n")
}

func (w *wholeWorld) gone(t testing.TB, ids []string) {
	t.Helper()
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = ANY($1)`, ids)
}

// Every row of what becomes another, of a series, its season and its episodes.
func TestKC49WhatTheOldSeriesBroughtGoesWithIt(t *testing.T) {
	w := newShows(t)
	item := func(column string) string {
		return `SELECT COALESCE(` + column + `::text, '-') FROM com_nalet_katalog_items WHERE id = $1`
	}
	const (
		extIDs   = `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`
		pictures = `SELECT kind || ' ' || convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1`
		marked   = `SELECT source || ' ' || label FROM com_nalet_katalog_mediasegments WHERE item_id = $1`
		looks    = `SELECT status || COALESCE(' ' || details, '') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tidb'`
		people   = `SELECT p.name FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = $1`
		genres   = `SELECT g.name FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE ig.item_id = $1`
		trailers = `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1`
		facts    = `SELECT concat_ws(' ', data->>'outcome', data->'before'->>'tmdb', data->'after'->>'tmdb', data->>'by')
			FROM com_nalet_katalog_facts WHERE topic = 'catalog.item.matched' AND itemid = $1`
	)
	for _, film := range []int64{newFilm, bareFilm} {
		ids := w.series(t)
		series, first, third := ids[0], ids[2], ids[4]
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET description = 'Held' WHERE id = $1`, ids[3])
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ($1, 'description')`, ids[3])
		pick := func(ofNew, ofBare string) string {
			if film == newFilm {
				return ofNew
			}
			return ofBare
		}
		rows := []struct{ name, id, sql, before, between, after string }{
			{"the age rating", series, item(`concat_ws(' ', certification, certification_country, min_age, certification_fetched_at IS NOT NULL)`),
				"6 DE 6 t", pick("16 DE 16 t", "t"), pick("16 DE 16 t", "t")},
			{"every id", series, extIDs, "tmdb 9101", fmt.Sprint("tmdb ", film), fmt.Sprint("tmdb ", film)},
			{"the texts", series, item(`concat_ws('|', title, description, tagline, originaltitle, year, rating, originallanguage, durationms)`),
				"Oldmark Harbour|Oldmark words|Oldmark line|Oldmark Original|1991|4.1|fra|6060000",
				pick("Newmark Harbour|Newmark words|Newmark line|Newmark Original|2012|8.2|jpn|7320000", "Barefilm|und"),
				pick("Newmark Harbour|Newmark words|Newmark line|Newmark Original|2012|8.2|jpn|7320000", "Barefilm|und")},
			{"genres", series, genres, "Oldmark Drama", pick("Newmark Drama", ""), pick("Newmark Drama", "")},
			{"cast and crew", series, people, "Oldmark Actor | Oldmark Director", "", pick("Newmark Actor | Newmark Director", "")},
			{"links to trailers", series, trailers, "tmdb oldmarkkey", "", pick("tmdb newmarkkey", "")},
			{"pictures", series, pictures, "backdrop oldmark backdrop | poster oldmark poster", "", pick("backdrop newmark backdrop | poster newmark poster", "")},
			{"the match", series, `SELECT concat_ws(' ', tmdbid, revision, matchedby) FROM com_nalet_katalog_matches WHERE item_id = $1`,
				"9101 1 ADMIN", fmt.Sprint(film, " 2 ADMIN"), fmt.Sprint(film, " 2 ADMIN")},
			{"the facts", series, facts, "matched 9101 admin", fmt.Sprintf("changed 9101 %d admin | matched 9101 admin", film),
				fmt.Sprintf("changed 9101 %d admin | matched 9101 admin", film)},
			{"the list of episodes", series, `SELECT title FROM com_nalet_katalog_listedepisodes WHERE series_id = $1`,
				"Oldmark Part 1", "", pick("Newmark Part 1", "")},
			{"an episode's texts", first, item(`concat_ws('|', title, description, year)`), "Oldmark Part 1|About Oldmark Part 1|2021",
				"Filed 1", pick("Newmark Part 1|About Newmark Part 1|2021", "Filed 1")},
			{"an episode's id", first, extIDs, "tmdb-episode 91011", "", pick("tmdb-episode 92021", "")},
			{"an episode's pictures", first, pictures, "backdrop oldmark still | poster oldmark still", "poster frame poster",
				pick("backdrop newmark still | poster newmark still", "poster frame poster")},
			{"an episode's marks", first, marked, "manual By hand | tidb Oldmark Mark", "manual By hand", "manual By hand"},
			{"the look-up of an episode's marks", first, looks, "done", "pending new match", "pending new match"},
			{"an episode by hand and by its file", third, item(`concat_ws('|', title, description)`), "Of The Details|By hand",
				"Of The Details|By hand", "Of The Details|By hand"},
			{"a field a person holds, its source not noted", ids[3], item("description"), "Held", "Held", "Held"},
			{"what that one is called apart from its file", third, `SELECT concat_ws('|', title, sorttitle, year) FROM com_nalet_katalog_beforefiles WHERE item_id = $1`,
				"Oldmark Part 3|oldmark part 3|2021", "Filed 3|filed 3", pick("Newmark Part 3|newmark part 3|2021", "Filed 3|filed 3")},
		}
		look := func(when string, want func(i int) string) {
			t.Helper()
			for i, r := range rows {
				if got := columnOf(t, w.st, r.sql, r.id); got != want(i) {
					t.Errorf("to %d, %s, %s: %q, want %q", film, r.name, when, got, want(i))
				}
			}
			w.oneShow(t, ids, when)
		}
		look("before", func(i int) string { return rows[i].before })
		var rest func()
		w.s.runBehind = func(do func()) { rest = do }
		w.identify(t, series, film)
		w.projected(t)
		look("between", func(i int) string { return rows[i].between })
		rest()
		w.projected(t)
		look("after", func(i int) string { return rows[i].after })
		if due := columnOf(t, w.st, `SELECT COALESCE(due::text, '-') FROM com_nalet_katalog_matches WHERE item_id = $1`, series); due != "-" {
			t.Errorf("to %d, still due: %s", film, due)
		}
		w.s.runBehind = func(do func()) { do() }
	}
}

// An identify of a series killed at each of its statements: never a mix, and
// whole once another server has gone on.
func TestKC49ASeriesKilledAtAnyStatementIsNoMix(t *testing.T) {
	w := newShows(t)
	c := &cut{}
	s := w.service(t, w.beside(t, c))
	film := int64(newFilm)
	old, clean, again := w.series(t), w.series(t), w.series(t)
	was := w.wholeShow(t, old, oldFilm)
	for _, ids := range [][]string{clean, again} {
		c.set(0)
		if _, _, err := s.IdentifyOne(context.Background(), ids[0], "", &film); err != nil {
			t.Fatal(err)
		}
	}
	statements := c.set(0)
	w.settle(t)
	is := w.wholeShow(t, clean, newFilm)
	step := times(t, "KATALOG_TEST_STEP", 5)
	left := map[int64]int{}
	for at := 1; at <= statements+1; at += step {
		ids := w.series(t)
		c.set(at)
		_, _, _ = s.IdentifyOne(context.Background(), ids[0], "", &film)
		c.set(0)
		when := fmt.Sprintf("killed at statement %d of %d,", at, statements)
		of := w.oneShow(t, ids, when)
		w.projected(t)
		w.oneShow(t, ids, when+" its records written,")
		w.settle(t)
		if now := w.oneShow(t, ids, when+" and started again,"); now != of {
			t.Fatalf("%s it was %d and is %d", when, of, now)
		}
		if got, want := w.wholeShow(t, ids, of), map[int64]string{oldFilm: was, newFilm: is}[of]; got != want {
			t.Fatalf("%s in the end it is\n%s\nwant\n%s", when, got, want)
		}
		left[of]++
		w.gone(t, ids)
	}
	if left[oldFilm] == 0 || left[newFilm] == 0 {
		t.Errorf("killed before the match and after it: %v", left)
	}
	t.Logf("%d statements; killed there the series is %v", statements, left)
}

// Each request of an identify of a series answered late, with an error or not
// at all.
func TestKC49ASeriesAnswerThatDoesNotComeMakesNoMix(t *testing.T) {
	w := newShows(t)
	film := int64(newFilm)
	first := w.series(t)
	w.f.forget()
	w.identify(t, first[0], newFilm)
	w.settle(t)
	is := w.wholeShow(t, first, newFilm)
	var paths []string
	for _, r := range w.f.calls("/") {
		if p, _, _ := strings.Cut(r, "?"); !slices.Contains(paths, p) && !strings.HasPrefix(p, "/3/person/") {
			paths = append(paths, p)
		}
	}
	if len(paths) < 9 {
		t.Fatalf("an identify asks %v", paths)
	}
	for _, path := range paths {
		for _, status := range []int{500, 401, -1} {
			if status == -1 && (strings.HasPrefix(path, "/t/p/") || strings.Contains(path, "/episode/")) {
				continue // any bytes are a picture, and an episode without a name is none
			}
			ids := w.series(t)
			was := w.wholeShow(t, ids, oldFilm)
			when := fmt.Sprintf("%s answering %d,", path, status)
			if status == -1 {
				w.f.wrong(path, `{"id": 9101, "name": "", "results": 7}`)
			} else {
				w.f.failing(path, status)
			}
			_, _, err := w.s.IdentifyOne(context.Background(), ids[0], "", &film)
			needed := path == "/3/tv/9202" || path == "/3/tv/9202/content_ratings"
			if of := w.oneShow(t, ids, when); needed != (of == oldFilm) || needed != errors.Is(err, store.ErrEnrichmentUnavailable) {
				t.Errorf("%s it is %d, and it says %v", when, of, err)
			}
			if needed {
				if got := w.wholeShow(t, ids, oldFilm); got != was {
					t.Errorf("%s it changed all the same:\n%s\nwas\n%s", when, got, was)
				}
			}
			w.f.wrong(path, "")
			w.f.failing(path, 0)
			storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_episodelists SET triedat = triedat - interval '2 days' WHERE series_id = $1`, ids[0])
			if err := w.s.EpisodeListPass(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			w.settle(t)
			if got := w.wholeShow(t, ids, newFilm); !needed && got != is {
				t.Errorf("%s in the end it is\n%s\nwant\n%s", when, got, is)
			}
			w.gone(t, ids)
		}
		ids := w.series(t)
		arrived, release := w.f.hold(path)
		done := make(chan error, 1)
		go func() {
			_, _, err := w.s.IdentifyOne(context.Background(), ids[0], "", &film)
			done <- err
		}()
		select {
		case <-arrived:
			w.projected(t)
			w.oneShow(t, ids, "while "+path+" is asked,")
		case <-time.After(5 * time.Second):
			t.Errorf("%s is not asked", path)
		}
		release()
		if err := <-done; err != nil {
			t.Error(err)
		}
		w.settle(t)
		if got := w.wholeShow(t, ids, newFilm); got != is {
			t.Errorf("%s late: it is\n%s\nwant\n%s", path, got, is)
		}
		w.gone(t, ids)
	}
}

// What was asked for the old series before an identify, and answered after it.
func TestKC49WhatWasReadForTheOldSeriesIsNotWritten(t *testing.T) {
	w := newShows(t)
	ctx := context.Background()
	refresh := func(s *Service, ids []string) { _, _, _ = s.EnrichOne(ctx, ids[0]) }
	episode := func(s *Service, ids []string) { _, _, _ = s.EnrichOne(ctx, ids[3]) }
	for name, c := range map[string]struct {
		path string
		do   func(s *Service, ids []string)
	}{
		"a refresh, its details":        {"/3/tv/9101", refresh},
		"a refresh, its rating":         {"/3/tv/9101/content_ratings", refresh},
		"a refresh, its trailers":       {"/3/tv/9101/videos", refresh},
		"a refresh, an episode":         {"/3/tv/9101/season/1/episode/2", refresh},
		"a refresh, an episode's still": {"/t/p/w500/oldmark-s.jpg", refresh},
		"a refresh, its list":           {"/3/tv/9101/season/1", refresh},
		"an episode by itself":          {"/3/tv/9101/season/1/episode/2", episode},
		"an episode's still":            {"/t/p/w500/oldmark-s.jpg", episode},
		"a change list": {"/3/tv/9101", func(s *Service, ids []string) {
			_, _ = s.refreshChanged(ctx, "tv", changeHit{entityID: ids[0], tmdbID: oldFilm})
		}},
		"the pass of the lists": {"/3/tv/9101/season/1", func(s *Service, ids []string) {
			_ = s.readEpisodeList(ctx, ids[0], "9101", oldFilm, nil)
		}},
		"a rating's backfill":  {"/3/tv/9101/content_ratings", func(s *Service, _ []string) { _, _ = s.BackfillRatings(ctx, true) }},
		"the people's refresh": {"/3/tv/9101", func(s *Service, _ []string) { _, _ = s.RefreshPeople(ctx, true) }},
	} {
		t.Run(name, func(t *testing.T) {
			ids := w.series(t)
			other := w.service(t, w.st)
			arrived, release := w.f.hold(c.path)
			defer release()
			done := make(chan struct{})
			go func() {
				defer close(done)
				c.do(other, ids)
			}()
			select {
			case <-arrived:
			case <-done:
				t.Fatal("it asked nothing")
			}
			w.identify(t, ids[0], newFilm)
			release()
			<-done
			w.settle(t)
			if got := w.oneShow(t, ids, "after it"); got != newFilm {
				t.Errorf("it is %d", got)
			}
			if got := columnOf(t, w.st, `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, ids[3]); got != "Newmark Part 2" {
				t.Errorf("its episode is called %q", got)
			}
			w.gone(t, ids)
		})
	}
}

// The id a details file gives moves a match of a movie and of a series whole,
// and none a person made.
func TestKC49AMatchMovedByADetailsFile(t *testing.T) {
	w := newShows(t)
	ctx := context.Background()
	gave := details.Gave{IDs: map[string]string{"tmdb": fmt.Sprint(newFilm)}}
	path := map[string]string{"movie": "/3/movie/9202/release_dates", "series": "/3/tv/9202/content_ratings"}
	for _, kind := range []string{"movie", "series"} {
		for _, hand := range []bool{false, true} {
			var ids []string
			one := func(when string) int64 { return w.oneShow(t, ids, when) }
			if kind == "movie" {
				ids = []string{w.title(t)}
				one = func(when string) int64 { return w.one(t, ids[0], when) }
			} else {
				ids = w.series(t)
			}
			if !hand {
				storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemexternalids SET setby = 'file' WHERE item_id = $1`, ids[0])
				storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET namedby = 'file' WHERE id = $1`, ids[0])
			}
			gives(t, w.st, ids[0], gave)
			want := int64(oldFilm)
			if !hand {
				want = newFilm
				w.f.failing(path[kind], 503)
				if status, _, err := w.s.EnrichOne(ctx, ids[0]); err != nil || status != statusFailed {
					t.Errorf("a %s, its rating not answered: %s %v", kind, status, err)
				}
				if got := one("without its rating,"); got != oldFilm {
					t.Errorf("a %s without the new rating is %d", kind, got)
				}
				w.f.failing(path[kind], 0)
			}
			if status, msg, err := w.s.EnrichOne(ctx, ids[0]); err != nil || status != statusDone {
				t.Errorf("a %s: %s %s %v", kind, status, msg, err)
			}
			w.settle(t)
			if got := one("after its file's id,"); got != want {
				t.Errorf("a %s, by hand %v: it is %d, want %d", kind, hand, got, want)
			}
		}
	}
}

// An identify of a series beside each other writer of it and of its episodes.
func TestKC49AnIdentifyOfASeriesBesideEveryOtherWriter(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 6)
	base := newShows(t)
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	for name, do := range map[string]func(ids []string, n int) error{
		"a sweep": func(ids []string, _ int) error { _, _, err := other.s.EnrichOne(ctx, ids[0]); return err },
		"another identify": func(ids []string, _ int) error {
			film := int64(bareFilm)
			_, _, err := other.s.IdentifyOne(ctx, ids[0], "", &film)
			return err
		},
		"an episode by itself": func(ids []string, n int) error { _, _, err := other.s.EnrichOne(ctx, ids[2+n%3]); return err },
		"what is still due":    func([]string, int) error { return other.s.DueMatchesPass(ctx) },
		"a hold": func(ids []string, n int) error {
			_, err := other.st.SetHold(ctx, ids[n%3], n%2 == 0, "test", "")
			return err
		},
		"the people's refresh": func([]string, int) error { _, err := other.s.RefreshPeople(ctx, true); return err },
		"the lists":            func(ids []string, _ int) error { return other.s.readEpisodeList(ctx, ids[0], "9202", newFilm, nil) },
		"the records on disk":  func([]string, int) error { _, _, err := other.project.Pass(ctx); return err },
		"an analyzer's marks": func(ids []string, n int) error {
			as := auth.WithPrincipal(ctx, &auth.Principal{Subject: "worker", Client: "a-worker"})
			rec := httptest.NewRecorder()
			other.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/segments/items/"+ids[2+n%3],
				strings.NewReader(`{"segments": [], "matchRevision": 1}`)).WithContext(as))
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
				return fmt.Errorf("%d %s", rec.Code, rec.Body)
			}
			return nil
		},
		"a person's edit of an episode": func(ids []string, _ int) error {
			tagline := "By hand"
			_, err := other.st.UpdateItem(ctx, ids[3], store.ItemWrite{Tagline: &tagline})
			return err
		},
		"a scan of an episode": func(ids []string, n int) error {
			_, err := other.st.PutDetails(ctx, ids[4], []store.SidecarFile{{ItemID: ids[4], Role: store.SidecarDetails,
				Path: "/shows/" + ids[4] + ".nfo", Readable: true, Gave: details.Gave{Title: fmt.Sprintf("Of the file, %d", n)}}}, nil)
			return err
		},
		"a delete of an episode": func(ids []string, _ int) error {
			_, err := other.st.DeleteItem(ctx, ids[3], store.Deletion{By: "test"})
			return err
		},
		"a delete": func(ids []string, _ int) error {
			_, err := other.st.DeleteItem(ctx, ids[0], store.Deletion{By: "test"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ids := base.series(t)
			dead.take()
			longest := time.Duration(0)
			for n := range rounds {
				film := []int64{newFilm, oldFilm, bareFilm}[n%3]
				ahead := time.Duration(rand.IntN(16000)-4000) * time.Microsecond
				both := make(chan error, 2)
				began := time.Now()
				go func() {
					time.Sleep(max(0, -ahead))
					_, _, err := w.s.IdentifyOne(ctx, ids[0], "", &film)
					if name == "a delete" {
						err = nil
					}
					both <- err
				}()
				go func() {
					time.Sleep(max(0, ahead))
					both <- do(ids, n)
				}()
				for range 2 {
					select {
					case err := <-both:
						if err != nil {
							t.Errorf("round %d: %v", n, err)
						}
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				longest = max(longest, time.Since(began))
				var is []int64
				for _, id := range ids {
					is = append(is, films9(base.rows(t, id))...)
				}
				slices.Sort(is)
				if is = slices.Compact(is); len(is) > 1 {
					t.Fatalf("round %d: it is of %v", n, is)
				}
				if t.Failed() {
					break
				}
				if strings.HasPrefix(name, "a delete") {
					base.gone(t, ids)
					ids = base.series(t)
				}
			}
			if gave := dead.take(); len(gave) > 0 {
				t.Errorf("%d deadlocks, the first: %s", len(gave), gave[0])
			}
			base.settle(t)
			w.identify(t, ids[0], newFilm)
			base.projected(t)
			if got := base.oneShow(t, ids, "at the end"); got != newFilm {
				t.Errorf("at the end it is %d", got)
			}
			t.Logf("%d rounds, the longest %v", rounds, longest.Round(time.Millisecond))
			base.gone(t, ids)
		})
	}
}

// How long the identify of a series of many episodes holds them. KM_SPEED=1 runs
// it.
func TestKC49SpeedOfASeries(t *testing.T) {
	if os.Getenv("KM_SPEED") == "" {
		t.Skip("KM_SPEED is not set")
	}
	episodes := times(t, "KATALOG_TEST_EPISODES", 2000)
	w := newShows(t)
	id := w.series(t)[0]
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_items (id, createdat, modifiedat, type, title, sorttitle, namedby, parent_id, seasonnumber, episodenumber)
		SELECT 'c4930000-0000-4000-8000-' || lpad(n::text, 12, '0'), now(), now(), 'episode', 'Filed', 'filed', 'file', $1, 1 + n / 100, 10 + n % 100
		FROM generate_series(1, $2::int) n`, id, episodes)
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		SELECT gen_random_uuid()::varchar, id, '/media/' || id || '.S01E01.Filed.mkv', true FROM com_nalet_katalog_items WHERE id LIKE 'c493%'`)
	for _, film := range []int64{oldFilm, newFilm} {
		for n := 1; n <= episodes; n++ {
			w.f.episode(film, 1+n/100, 10+n%100, film*100_000+int64(n), "Part", "/"+strings.ToLower(w.lot[film].name)+"-s.jpg")
		}
	}
	held := &txTimes{began: map[*pgx.Conn]time.Time{}, counted: map[*pgx.Conn]bool{}}
	s := w.service(t, w.beside(t, held))
	for n := range 6 {
		film := []int64{newFilm, oldFilm}[n%2]
		began := time.Now()
		var rest func()
		s.runBehind = func(do func()) { rest = do }
		if _, _, err := s.IdentifyOne(context.Background(), id, "", &film); err != nil {
			t.Fatal(err)
		}
		answered := time.Since(began)
		began = time.Now()
		rest()
		t.Logf("%d episodes: identify answers after %v, the episodes are there %v later", episodes, answered.Round(time.Millisecond),
			time.Since(began).Round(time.Millisecond))
	}
	t.Logf("its transactions: %s", held.said())
}
