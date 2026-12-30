package tmdb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/ratings"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// aScanned adds a title a scan made by its file's name.
func aScanned(t *testing.T, st *store.Store, id, typ, title, parent string) {
	t.Helper()
	storetest.AddItem(t, st, id, typ, title, parent)
	if err := store.NamedBy(context.Background(), st.Pool(), store.ByFile, id); err != nil {
		t.Fatal(err)
	}
}

// handOver does to the title id what a hand-over of its file by ids does
// (source and id by turns), its texts those of the body.
func handOver(t *testing.T, st *store.Store, id string, ids ...string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
			return err
		}
		if err := store.DropFileMatch(ctx, tx, id); err != nil {
			return err
		}
		given := map[string]string{}
		for i := 0; i < len(ids); i += 2 {
			given[ids[i]] = ids[i+1]
		}
		if err := store.HandExternalIDs(ctx, tx, id, given); err != nil {
			return err
		}
		if err := st.DropRating(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = 'Handed Over', description = 'Its own', namedby = 'handover',
			handedover = true, rematch = true, fieldsources = COALESCE(fieldsources, '{}') || '{"title": "FILE_NAME", "description": "FILE_NAME"}'
			WHERE id = $1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// idsBy are the title's reference ids and where each comes from.
func idsBy(t *testing.T, st *store.Store, id string) string {
	return column(t, st, `SELECT concat_ws(' ', source, externalid, setby) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)
}

func textsOf(t *testing.T, st *store.Store, id string) string {
	return column(t, st, `SELECT concat_ws('|', title, COALESCE(description, '-')) FROM com_nalet_katalog_items WHERE id = $1`, id)
}

// twoFilms is a TMDB that finds the film 99 by the name of a file, and knows
// the film 12 it is.
func twoFilms(t *testing.T) *fakeTMDB {
	f := newFakeTMDB(t)
	f.movie(99, "By Its Name")
	f.details("movie/99", map[string]any{"imdb_id": "tt0000099", "genres": []string{"Horror"}, "poster_path": "/99.jpg"})
	f.trailers("movie/99", "t99", "Trailer")
	f.image("/99.jpg", []byte("poster of 99"))
	f.movie(12, "The Film")
	f.details("movie/12", map[string]any{"imdb_id": "tt0000012", "genres": []string{"Drama"}, "poster_path": "/12.jpg"})
	f.trailers("movie/12", "t12", "Trailer")
	f.image("/12.jpg", []byte("poster of 12"))
	f.named["movie A Film"] = []int64{99}
	return f
}

// A title handed over while it is looked up by its file's name, wherever the
// look-up is by then, ends as the title it was handed over as: with that one's
// ids, texts, genres, trailers and images, and nothing of the other's.
func TestATitleHandedOverWhileItIsLookedUpIsTheOneHandedOver(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	for name, path := range map[string]string{
		"searched by its name": "/3/search/movie",
		"its match read":       "/3/movie/99",
		"its match written":    "/3/movie/99/videos",
		"its image fetched":    "/t/p/w780/99.jpg",
	} {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			f := twoFilms(t)
			s := newTestService(t, st, f, "en-US")
			aScanned(t, st, id, "movie", "A Film", "")
			arrived, release := f.hold(path)
			defer release()
			done := make(chan string, 1)
			go func() {
				status, _, _ := s.EnrichOne(context.Background(), id)
				done <- status
			}()
			<-arrived
			handOver(t, st, id, "tmdb", "12")
			release()
			if status := <-done; status != statusDone {
				t.Errorf("it ends %s, want done", status)
			}
			if got := idsBy(t, st, id); got != "imdb tt0000012 | tmdb 12 handover" {
				t.Errorf("its ids: %s", got)
			}
			if got := textsOf(t, st, id); got != "The Film|About The Film" {
				t.Errorf("its texts: %s", got)
			}
			if got := genresOf(t, st, id) + ", " + trailersOf(t, st, id) + ", " + artworkOf(t, st, f, id); got !=
				"Drama, tmdb t12, poster /w780/12.jpg || poster=poster of 12" {
				t.Errorf("its genres, trailers and images: %s", got)
			}
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE rematch`); n != 0 {
				t.Error("its old match is still to go")
			}
		})
	}
}

// A film for adults whose file's name found one for everyone is rated as itself
// once it is handed over, or not at all, which hides it from whoever is held to an
// age, and never as the other: with TMDB away, with its certifications not to be
// had, with its texts locked, and when the other's were being read meanwhile.
func TestAFilmHandedOverIsNeverRatedAsItsOldMatch(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	cert := func(c string) []byte {
		return []byte(`{"id": 1, "results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "` + c + `", "type": 3}]}]}`)
	}
	for name, c := range map[string]struct {
		fails             string // the request that fails once it is handed over
		locked, meanwhile bool
		want              string
	}{
		"TMDB answers":                                 {want: "18 DE 18 fetched"},
		"TMDB is away":                                 {fails: "/3/movie/12", want: "- - -"},
		"its certifications fail":                      {fails: "/3/movie/12/release_dates", want: "- - -"},
		"locked":                                       {locked: true, want: "18 DE 18 fetched"},
		"locked, its certifications fail":              {locked: true, fails: "/3/movie/12/release_dates", want: "- - -"},
		"the other's being read":                       {meanwhile: true, want: "18 DE 18 fetched"},
		"the other's being read, and its own fail":     {meanwhile: true, fails: "/3/movie/12/release_dates", want: "- - -"},
		"the other's being read, and now TMDB is away": {meanwhile: true, fails: "/3/movie/12", want: "- - -"},
	} {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			f := twoFilms(t)
			f.certify("movie/99", cert("0"))
			f.certify("movie/12", cert("18"))
			s := newTestService(t, st, f, "en-US")
			aScanned(t, st, id, "movie", "A Film", "")
			if c.locked {
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, id)
			}
			look := func() { _, _, _ = s.EnrichOne(context.Background(), id) }
			handed := func() {
				handOver(t, st, id, "tmdb", "12")
				if c.fails != "" {
					f.failing(c.fails, 500)
				}
			}
			if c.meanwhile {
				arrived, release := f.hold("/3/movie/99/release_dates")
				defer release()
				done := make(chan struct{})
				go func() {
					defer close(done)
					look()
				}()
				<-arrived
				handed()
				release()
				<-done
			} else {
				look()
				if got := rating(t, st, id); got != "0 DE 0 fetched" {
					t.Fatalf("by its file's name it is rated %q", got)
				}
				handed()
				look()
			}
			if got := rating(t, st, id); got != c.want {
				t.Errorf("rated %q, want %q", got, c.want)
			}
		})
	}
}

// The rating of the old match that waits for the hand-over to be written is not
// written after it.
func TestARatingThatWaitsForAHandOverIsNotTheOldMatchs(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	f := twoFilms(t)
	f.certify("movie/99", []byte(`{"id": 1, "results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "0", "type": 3}]}]}`))
	s := newTestService(t, st, f, "en-US")
	aScanned(t, st, id, "movie", "A Film", "")
	enrich(t, s, id)
	ctx := context.Background()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, id).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := store.HandExternalIDs(ctx, tx, id, map[string]string{"tmdb": "12"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DropRating(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.rateTitle(ctx, id, "movie", 99, ratings.Countries(ratings.DefaultCountries))
		done <- err
	}()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the rating never waits")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := rating(t, st, id); got != "- - -" {
		t.Errorf("rated %q, want it unrated", got)
	}
}

// A title handed over without an id while it is looked up keeps its match, and has
// the texts of it: the look-up writes none over a name given meanwhile, and is
// made again.
func TestATitleHandedOverWithoutAnIDWhileItIsLookedUpHasItsMatchsTexts(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	f := twoFilms(t)
	s := newTestService(t, st, f, "en-US")
	aScanned(t, st, id, "movie", "A Film", "")
	arrived, release := f.hold("/3/movie/99")
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.EnrichOne(context.Background(), id)
	}()
	<-arrived
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET namedby = 'handover', handedover = true WHERE id = $1`, id)
	release()
	<-done
	if got := textsOf(t, st, id); got != "By Its Name|About By Its Name" {
		t.Errorf("its texts: %s", got)
	}
}

// Nothing of the other's ids stays either where the title handed over has none in
// their place: neither of a film, nor of an episode TMDB does not know by its new
// number, whether it moved while its series was looked up or before.
func TestNoIDOfTheOldMatchStays(t *testing.T) {
	const id, show, ep = "f1000000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000001", "e0100000-0000-4000-8000-000000000001"
	ctx := context.Background()
	st := storetest.Open(t)
	f := twoFilms(t)
	f.details("movie/12", map[string]any{"imdb_id": ""})
	f.tv(20, "One")
	f.episode(20, 1, 1, 201, "Of One", "/one.jpg")
	f.image("/one.jpg", []byte("still of one"))
	s := newTestService(t, st, f, "en-US")
	during := func(path, of string, change func()) {
		t.Helper()
		arrived, release := f.hold(path)
		defer release()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.EnrichOne(ctx, of)
		}()
		<-arrived
		change()
		release()
		<-done
	}

	aScanned(t, st, id, "movie", "A Film", "")
	during("/3/movie/99", id, func() { handOver(t, st, id, "tmdb", "12") })
	if got := idsBy(t, st, id); got != "tmdb 12 handover" {
		t.Errorf("a film's ids: %s", got)
	}

	aScanned(t, st, show, "series", "Show", "")
	handOver(t, st, show, "tmdb", "20")
	// One that had no match yet as it was handed over has none to replace.
	matched := true
	renumber := func() {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET episodenumber = 7, namedby = 'handover', rematch = $2 WHERE id = $1`, ep, matched)
	}
	for _, meanwhile := range []bool{true, false} {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, ep)
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, ep)
		aScanned(t, st, ep, "episode", "Show", show)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 1 WHERE id = $1`, ep)
		matched = !meanwhile
		if meanwhile {
			during("/t/p/w500/one.jpg", show, renumber)
		} else {
			s.EnrichOne(ctx, show)
			if got := idsBy(t, st, ep); got != "tmdb-episode 201 file" {
				t.Fatalf("the episode's ids by its file's name: %s", got)
			}
			renumber()
			s.EnrichOne(ctx, ep)
		}
		if got := idsBy(t, st, ep); got != "" {
			t.Errorf("an episode renumbered meanwhile (%v) has the ids %s", meanwhile, got)
		}
	}
}

// With files beside titles: the genres of a film's details file stay when the
// film loses the match of its name, and a show handed over while it is looked up
// is not called as the match it had by its name.
func TestALostMatchLeavesTheFilesGenresAndNotItsName(t *testing.T) {
	const film, show = "f1000000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000001"
	ctx := context.Background()
	st := storetest.Open(t)
	f := twoFilms(t)
	f.tv(20, "By Its Name")
	f.named["tv Show"] = []int64{20}
	s := newTestService(t, st, f, "en-US")

	aScanned(t, st, film, "movie", "A Film", "")
	gives(t, st, film, details.Gave{Genres: []string{"Filed"}})
	s.EnrichOne(ctx, film)
	handOver(t, st, film, "imdb", "tt0000404")
	if status, _, _ := s.EnrichOne(ctx, film); status != statusNotFound || genresOf(t, st, film) != "Filed" {
		t.Errorf("the film: %s, genres %s", status, genresOf(t, st, film))
	}

	aScanned(t, st, show, "series", "Show", "")
	arrived, release := f.hold("/3/tv/20")
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.EnrichOne(ctx, show)
	}()
	<-arrived
	handOver(t, st, show, "imdb", "tt0000405")
	release()
	<-done
	if got := column(t, st, `SELECT title FROM com_nalet_katalog_beforefiles WHERE item_id = $1`, show); got != "" {
		t.Errorf("the show is called %s apart from its files", got)
	}
}

// A title handed over by an IMDb or TheTVDB id is looked up by it, never by a
// name: TMDB's title of that id is its match, and when there is none it has
// none, what its old match left is gone, and its texts are those it was handed
// over with. A TMDB that cannot be asked has it tried again.
func TestATitleIsLookedUpByTheIDItWasHandedOverWith(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	f := twoFilms(t)
	f.tv(20, "The Show")
	f.found["movie imdb_id tt0000012"] = 12
	f.found["tv tvdb_id 7"] = 20
	s := newTestService(t, st, f, "en-US")
	ctx := context.Background()

	aScanned(t, st, id, "movie", "A Film", "")
	if status, _, _ := s.EnrichOne(ctx, id); status != statusDone || idsBy(t, st, id) != "imdb tt0000099 file | tmdb 99 file" {
		t.Fatalf("by its name: %s, ids %s", status, idsBy(t, st, id))
	}
	f.forget()

	handOver(t, st, id, "imdb", "tt0000404")
	f.failing("/3/find/tt0000404", 500)
	if status, _, _ := s.EnrichOne(ctx, id); status != statusFailed || idsBy(t, st, id) != "imdb tt0000404 handover" {
		t.Errorf("TMDB cannot be asked: %s, ids %s", status, idsBy(t, st, id))
	}
	f.failing("/3/find/tt0000404", 0)
	if status, _, _ := s.EnrichOne(ctx, id); status != statusNotFound {
		t.Errorf("TMDB does not know it: %s", status)
	}
	if got := idsBy(t, st, id) + ", " + textsOf(t, st, id) + ", " + genresOf(t, st, id) + trailersOf(t, st, id) + artworkOf(t, st, f, id); got !=
		"imdb tt0000404 handover, Handed Over|Its own,  || " {
		t.Errorf("a title TMDB does not know: %s", got)
	}

	handOver(t, st, id, "imdb", "tt0000012")
	// The match found by it is noted as the hand-over's, as whose it is decides
	// whether a details file may move it (L.C11).
	if status, _, _ := s.EnrichOne(ctx, id); status != statusDone || idsBy(t, st, id) != "imdb tt0000012 handover | tmdb 12 handover" ||
		textsOf(t, st, id) != "The Film|About The Film" {
		t.Errorf("by its IMDb id: %s, ids %s, %s", status, idsBy(t, st, id), textsOf(t, st, id))
	}

	const series = "5e500000-0000-4000-8000-000000000001"
	aScanned(t, st, series, "series", "A Show", "")
	handOver(t, st, series, "tvdb", "7")
	if status, _, _ := s.EnrichOne(ctx, series); status != statusDone || idsBy(t, st, series) != "tmdb 20 handover | tvdb 7 handover" {
		t.Errorf("a series by its TheTVDB id: %s, ids %s", status, idsBy(t, st, series))
	}
	if asked := f.calls("/3/search/"); len(asked) > 0 {
		t.Errorf("TMDB was searched by a name: %v", asked)
	}
}

// A match does not write over an id the title was handed over with, and what a
// person writes of a title while it is looked up stays; the other texts are the
// match's.
func TestAMatchLeavesWhatOthersSaid(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	f := twoFilms(t)
	s := newTestService(t, st, f, "en-US")
	aScanned(t, st, id, "movie", "A Film", "")
	handOver(t, st, id, "tmdb", "12", "imdb", "tt7777777")
	arrived, release := f.hold("/3/movie/12")
	defer release()
	done := make(chan string, 1)
	go func() {
		status, _, _ := s.EnrichOne(context.Background(), id)
		done <- status
	}()
	<-arrived
	title := "My Film"
	if _, err := st.UpdateItem(t.Context(), id, store.ItemWrite{Title: &title}); err != nil {
		t.Fatal(err)
	}
	release()
	if status := <-done; status != statusDone || idsBy(t, st, id) != "imdb tt7777777 handover | tmdb 12 handover" ||
		textsOf(t, st, id) != "My Film|About The Film" {
		t.Errorf("%s: %s, %s", status, idsBy(t, st, id), textsOf(t, st, id))
	}
}

// A match becomes a title's only while nobody gave the title an id: one found by
// its name writes nothing beside an id it was handed over with, and one found by
// that id none beside another of TMDB's.
func TestAMatchIsClaimedOnlyWhileNobodyGaveAnID(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	for name, c := range map[string]struct {
		handed []string
		byName bool
		want   bool
		ids    string
	}{
		"by its name, and it has none":          {byName: true, want: true, ids: "tmdb 99 file"},
		"by its name, and it has an IMDb id":    {handed: []string{"imdb", "tt1"}, byName: true, ids: "imdb tt1 handover"},
		"by its IMDb id":                        {handed: []string{"imdb", "tt1"}, want: true, ids: "imdb tt1 handover | tmdb 99"},
		"by its IMDb id, and it has a TMDB id":  {handed: []string{"tmdb", "12"}, ids: "tmdb 12 handover"},
		"by its name, and it is the one it has": {handed: []string{"tmdb", "99"}, byName: true, want: true, ids: "tmdb 99 handover"},
	} {
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t)
			s := newTestService(t, st, newFakeTMDB(t), "en-US")
			aScanned(t, st, id, "movie", "A Film", "")
			if c.handed != nil {
				handOver(t, st, id, c.handed...)
			}
			if got := s.claim(context.Background(), id, 99, c.byName); got != c.want || idsBy(t, st, id) != c.ids {
				t.Errorf("claimed: %v, ids %s; want %v, %s", got, idsBy(t, st, id), c.want, c.ids)
			}
		})
	}
}

// A person who matches a title has the last word: over the ids it was handed
// over with, and over a hand-over that comes later.
func TestAPersonsMatchIsAPersons(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	s := newTestService(t, st, twoFilms(t), "en-US")
	aScanned(t, st, id, "movie", "A Film", "")
	handOver(t, st, id, "tmdb", "12", "imdb", "tt7777777")
	named := func() string { return column(t, st, `SELECT namedby FROM com_nalet_katalog_items WHERE id = $1`, id) }
	pinned := int64(99)
	if status, _, err := s.IdentifyOne(context.Background(), id, "", &pinned); status != statusDone || err != nil ||
		idsBy(t, st, id) != "imdb tt0000099 | tmdb 99 person" || textsOf(t, st, id) != "By Its Name|About By Its Name" || named() != "person" {
		t.Errorf("pinned: %s %v, ids %s, %s, named by %s", status, err, idsBy(t, st, id), textsOf(t, st, id), named())
	}
	handOver(t, st, id, "tmdb", "12")
	if status, _, err := s.IdentifyOne(context.Background(), id, "A Film", nil); status != statusDone || err != nil ||
		idsBy(t, st, id) != "imdb tt0000099 | tmdb 99 person" || named() != "person" {
		t.Errorf("searched: %s %v, ids %s, named by %s", status, err, idsBy(t, st, id), named())
	}
}

// A hand-over that comes while a person matches the title takes nothing from the
// match: one that is written as the person's is waits and gives way; one that
// comes while the person's words are searched for gives way to what they find,
// and stands when they find nothing.
func TestAPersonsMatchWinsOverAHandOverMeanwhile(t *testing.T) {
	const id = "f1000000-0000-4000-8000-000000000001"
	ctx := context.Background()
	setup := func(t *testing.T) (*store.Store, *fakeTMDB, *Service) {
		st := storetest.Open(t)
		f := twoFilms(t)
		aScanned(t, st, id, "movie", "A Film", "")
		return st, f, newTestService(t, st, f, "en-US")
	}
	// handed is a hand-over by ids of a title that has none and is a person's.
	handed := func(t *testing.T, q store.Querier, ids map[string]string) {
		t.Helper()
		if err := store.HandExternalIDs(ctx, q, id, ids); err != nil {
			t.Error(err)
		}
		if _, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET handedover = true, rematch = true WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	}
	is := func(t *testing.T, st *store.Store, status, ids, title string) {
		t.Helper()
		if got := idsBy(t, st, id); status != statusDone || got != ids || textsOf(t, st, id) != title+"|About "+title {
			t.Errorf("%s, its ids %s, it is %s; want %s, %s", status, got, textsOf(t, st, id), ids, title)
		}
	}
	for name, words := range map[string]bool{"pinned": false, "by words": true} {
		t.Run(name+", a hand-over being written", func(t *testing.T) {
			st, _, s := setup(t)
			tx, err := st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var pid int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, id).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			handed(t, tx, map[string]string{"tmdb": "12", "imdb": "tt0000012"})
			pinned := int64(99)
			done := make(chan string, 1)
			go func() {
				tmdbID := &pinned
				if words {
					tmdbID = nil
				}
				status, _, _ := s.IdentifyOne(ctx, id, "A Film", tmdbID)
				done <- status
			}()
			for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
				WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the match never waits")
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			is(t, st, <-done, "imdb tt0000099 | tmdb 99 person", "By Its Name")
		})
	}
	for name, c := range map[string]struct {
		handed            map[string]string
		title, ids, isNow string
	}{
		"by its TMDB id":                   {map[string]string{"tmdb": "12", "imdb": "tt0000012"}, "A Film", "imdb tt0000099 | tmdb 99 person", "By Its Name"},
		"by its IMDb id":                   {map[string]string{"imdb": "tt0000012"}, "A Film", "imdb tt0000099 | tmdb 99 person", "By Its Name"},
		"as what they find":                {map[string]string{"tmdb": "99"}, "A Film", "imdb tt0000099 | tmdb 99 person", "By Its Name"},
		"by its TMDB id, nothing is found": {map[string]string{"tmdb": "12"}, "Nothing Like It", "tmdb 12 handover", "A Film|-"},
	} {
		t.Run("while its words are searched, "+name, func(t *testing.T) {
			st, f, s := setup(t)
			arrived, release := f.hold("/3/search/movie")
			defer release()
			done := make(chan string, 1)
			go func() {
				status, _, _ := s.IdentifyOne(ctx, id, c.title, nil)
				done <- status
			}()
			<-arrived
			handed(t, st.Pool(), c.handed)
			release()
			if c.title != "A Film" { // it changes nothing: the hand-over's own look-up comes
				if status, got := <-done, idsBy(t, st, id); status != statusNotFound || got != c.ids || textsOf(t, st, id) != c.isNow {
					t.Errorf("%s, its ids %s, it is %s", status, got, textsOf(t, st, id))
				}
				return
			}
			is(t, st, <-done, c.ids, c.isNow)
		})
	}
	t.Run("while its words are searched, and OMDb finds them", func(t *testing.T) {
		st, f, s := setup(t)
		s.omdb = newOMDbClient(func() string { return "omdb-test-key" })
		omdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"Title": "Spring Shorts", "Year": "2019", "Plot": "About Spring Shorts",
				"imdbID": "tt0000001", "Type": "movie", "Response": "True"})
		}))
		t.Cleanup(omdb.Close)
		u, _ := url.Parse(omdb.URL)
		s.omdb.http = &http.Client{Transport: toServer{u}}
		arrived, release := f.hold("/3/search/movie")
		defer release()
		done := make(chan string, 1)
		go func() {
			status, _, _ := s.IdentifyOne(ctx, id, "Spring Shorts", nil)
			done <- status
		}()
		<-arrived
		handed(t, st.Pool(), map[string]string{"tmdb": "12", "imdb": "tt0000012"})
		release()
		is(t, st, <-done, "imdb tt0000001", "Spring Shorts")
	})
	t.Run("nobody sees half of the match", func(t *testing.T) {
		st, _, s := setup(t)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES ('x', $1, 'tmdb', '7', 'file')`, id)
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var pid int
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_itemexternalids WHERE id = 'x' FOR UPDATE`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		pinned := int64(99)
		done := make(chan error, 1)
		go func() {
			_, err := s.identifying(ctx, id, &pinned)
			done <- err
		}()
		for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the match never waits")
			}
		}
		if by := column(t, st, `SELECT namedby FROM com_nalet_katalog_items WHERE id = $1`, id); by != "file" {
			t.Errorf("while its ids are written it is named by %s", by)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil || idsBy(t, st, id) != "tmdb 99 person" {
			t.Errorf("%v, its ids %s", err, idsBy(t, st, id))
		}
	})
	t.Run("the database gives it up as a deadlock", func(t *testing.T) {
		st, _, s := setup(t)
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES ('found', $1, 'tmdb', '99', 'file')`, id)
		storetest.Deadlocks(t, st, 0)
		storetest.Exec(t, st, `CREATE TRIGGER deadlock BEFORE UPDATE ON com_nalet_katalog_itemexternalids
			FOR EACH STATEMENT EXECUTE FUNCTION deadlock(2)`)
		s.identified(ctx, id)
		if got := idsBy(t, st, id); got != "tmdb 99 person" {
			t.Errorf("it has the ids %s", got)
		}
	})
	t.Run("the match as it is written", func(t *testing.T) {
		st, _, s := setup(t)
		pinned := int64(99)
		if _, err := s.identifying(ctx, id, &pinned); err != nil {
			t.Fatal(err)
		}
		if got := idsBy(t, st, id); got != "tmdb 99 person" {
			t.Errorf("before it is looked up it has the ids %s", got)
		}
		handed(t, st.Pool(), map[string]string{"tmdb": "12"})
		s.identified(ctx, id)
		if got := idsBy(t, st, id); got != "tmdb 12 handover" {
			t.Errorf("handed over since, by the ids %s: no person's", got)
		}
	})
}

// An episode that is handed over as another series' or of another number while
// its series' episodes are looked up is looked up as what it is.
func TestAnEpisodeMovedWhileItsSeriesIsLookedUpIsWhatItIs(t *testing.T) {
	const from, to, ep = "5e500000-0000-4000-8000-000000000001", "5e500000-0000-4000-8000-000000000002",
		"e0100000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	f.tv(20, "One")
	f.episode(20, 1, 1, 201, "Of One", "/one.jpg")
	f.tv(30, "Two")
	f.episode(30, 1, 5, 305, "Of Two", "")
	f.image("/one.jpg", []byte("still of one"))
	s := newTestService(t, st, f, "en-US")
	aScanned(t, st, from, "series", "Show", "")
	aScanned(t, st, to, "series", "Show", "")
	handOver(t, st, from, "tmdb", "20")
	handOver(t, st, to, "tmdb", "30")
	move := func() {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET parent_id = $2, episodenumber = 5, namedby = 'handover', rematch = true
			WHERE id = $1`, ep, to)
	}
	for name, path := range map[string]string{"before it is written": "/3/tv/20/season/1/episode/1", "as it is written": "/t/p/w500/one.jpg"} {
		t.Run(name, func(t *testing.T) {
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, ep)
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, ep)
			aScanned(t, st, ep, "episode", "Show", from)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 1 WHERE id = $1`, ep)
			arrived, release := f.hold(path)
			defer release()
			done := make(chan string, 1)
			go func() {
				status, _, _ := s.EnrichOne(context.Background(), from)
				done <- status
			}()
			<-arrived
			move()
			release()
			<-done
			// An episode is written at once, its picture had: none of it stands
			// here, and its own event has it looked up.
			if got := textsOf(t, st, ep) + idsBy(t, st, ep); got != "Show|-" {
				t.Errorf("the sweep wrote it: %s", got)
			}
			s.EnrichOne(context.Background(), ep)
			if got := textsOf(t, st, ep) + ", " + idsBy(t, st, ep) + ", " + artworkOf(t, st, f, ep); got != "Of Two|About Of Two, tmdb-episode 305,  || " {
				t.Errorf("it is %s", got)
			}
		})
	}
}
