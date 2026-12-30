package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C13 of the specification: collections made from enrichment.

// filmOf has TMDB know the film id, released on day, in the series of films
// series (0: in none), and the catalog hold it as item, matched with it.
func filmOf(t *testing.T, st *store.Store, f *fakeTMDB, item string, id int64, day string, series int64) {
	t.Helper()
	addTitle(t, st, item, "movie", "Film "+item, id)
	inTMDB(f, id, "Film "+item, day, series)
}

func inTMDB(f *fakeTMDB, id int64, title, day string, series int64) {
	f.movie(id, title)
	var in any
	if series != 0 {
		in = map[string]any{"id": series, "name": "a name of the film's answer"}
	}
	f.details(fmt.Sprintf("movie/%d", id), map[string]any{"release_date": day, "belongs_to_collection": in})
}

// filmSet has TMDB know a series of films with a poster and a backdrop.
func (f *fakeTMDB) filmSet(id int64, name, overview string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	poster, backdrop := fmt.Sprintf("/set%d-poster.jpg", id), fmt.Sprintf("/set%d-backdrop.jpg", id)
	f.filmSets[id] = map[string]any{"id": id, "name": name, "overview": overview, "poster_path": poster,
		"backdrop_path": backdrop, "parts": []any{}}
	f.images[poster], f.images[backdrop] = []byte("poster of "+name), []byte("backdrop of "+name)
}

func (f *fakeTMDB) changeSet(id int64, field string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if value == "absent" {
		delete(f.filmSets[id], field)
		return
	}
	f.filmSets[id][field] = value
}

// setsOf is every collection of a series of films: series, name, description,
// who made it, its titles and its pictures.
func setsOf(t *testing.T, st *store.Store) string {
	return column(t, st, `SELECT c.filmseries || ' ' || c.name || ' [' || COALESCE(c.description, '-') || '] ' || c.madeby || ': '
		|| COALESCE((SELECT string_agg(n.item_id, ' ' ORDER BY n.position) FROM com_nalet_katalog_collectionitems n
			WHERE n.collection_id = c.id), '')
		|| COALESCE((SELECT string_agg(' ' || a.kind || '=' || convert_from(a.bytes, 'UTF8'), '' ORDER BY a.kind DESC)
			FROM com_nalet_katalog_collectionartwork a WHERE a.collection_id = c.id), '')
		FROM com_nalet_katalog_collections c WHERE c.filmseries IS NOT NULL`)
}

func wantSets(t *testing.T, st *store.Store, when, want string) {
	t.Helper()
	if got := setsOf(t, st); got != want {
		t.Errorf("%s:\n got  %s\n want %s", when, got, want)
	}
}

// pass runs a pass that looks for films to ask about, whatever the last found.
func pass(t *testing.T, s *Service) {
	t.Helper()
	s.filmsAgain.Store(0)
	if err := s.FilmSeriesPass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// later moves what was asked an interval into the past.
func later(t *testing.T, st *store.Store, by string) {
	t.Helper()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseries SET triedat = triedat - $1::interval, readat = readat - $1::interval`, by)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filmseriesreads SET triedat = triedat - $1::interval, readat = readat - $1::interval`, by)
}

const seriesNine = "900 The Nine [About nine.] catalog: a b poster=poster of The Nine backdrop=backdrop of The Nine"

// The second film of a series enriched makes its collection with TMDB's name,
// description and pictures; a third joins it at its place.
func TestEnrichmentMakesTheCollectionOfASeries_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "de-CH")
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "alone", 13, "2001-05-01", 0)
	enrich(t, s, "b")
	enrich(t, s, "alone")
	wantSets(t, st, "one film", "")
	if calls := f.calls("/3/collection/"); len(calls) != 0 {
		t.Errorf("asked about a series of one film: %v", calls)
	}
	if got := column(t, st, `SELECT item_id || '=' || externalid FROM com_nalet_katalog_itemexternalids
		WHERE source = 'tmdb-collection'`); got != "b=900" {
		t.Errorf("the ids: %s", got)
	}
	enrich(t, s, "a")
	wantSets(t, st, "two films", seriesNine)
	if calls := f.calls("/3/collection/"); len(calls) != 1 || calls[0] != "/3/collection/900?language=de-CH" {
		t.Errorf("asked: %v", calls)
	}
	filmOf(t, st, f, "m", 14, "2002-05-01", 900)
	enrich(t, s, "m")
	wantSets(t, st, "a third", strings.Replace(seriesNine, "a b", "a m b", 1))
	if calls := f.calls("/3/collection/"); len(calls) != 1 {
		t.Errorf("asked again the same day: %v", calls)
	}

	// A day later its name and its poster are read anew, and the backdrop it
	// has is not fetched again.
	later(t, st, "25 hours")
	f.filmSet(900, "The Nines", "")
	f.changeSet(900, "poster_path", "/new.jpg")
	f.image("/new.jpg", []byte("new"))
	f.forget()
	enrich(t, s, "a")
	wantSets(t, st, "a day later", "900 The Nines [-] catalog: a m b poster=new backdrop=backdrop of The Nine")
	if calls := f.calls("/t/p/w1280/set900"); len(calls) != 0 {
		t.Errorf("fetched again: %v", calls)
	}
	f.forget()
	pass(t, s)
	if calls := f.calls("/"); len(calls) != 0 {
		t.Errorf("a pass with nothing to do asked %v", calls)
	}
}

// Two films of a series enriched at the same moment make one collection, with
// both in it.
func TestTwoFilmsEnrichedAtOnceMakeOneCollection_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s, other := newTestService(t, st, f, "en-US"), newTestService(t, st, f, "en-US")
	var want []string
	for n := range 12 {
		series := int64(900 + n)
		f.filmSet(series, fmt.Sprintf("Set %d", series), "")
		a, b := fmt.Sprintf("a%d", n), fmt.Sprintf("b%d", n)
		filmOf(t, st, f, a, series*10+1, "2001-01-01", series)
		filmOf(t, st, f, b, series*10+2, "2002-01-01", series)
		want = append(want, fmt.Sprintf("%d Set %d [-] catalog: %s %s poster=poster of Set %d backdrop=backdrop of Set %d",
			series, series, a, b, series, series))
		arrived, release := f.hold(fmt.Sprintf("/3/movie/%d", series*10+1))
		var both sync.WaitGroup
		both.Add(2)
		go func() { defer both.Done(); _, _, _ = s.EnrichOne(context.Background(), a) }()
		<-arrived
		go func() { defer both.Done(); _, _, _ = other.EnrichOne(context.Background(), b) }()
		release()
		both.Wait()
	}
	wantSets(t, st, "both at once", strings.Join(want, " | "))
}

// withOMDb is a service with an OMDb that knows one film, "Only There",
// tt0000001, which TMDB does not.
func withOMDb(t *testing.T, st *store.Store, f *fakeTMDB) *Service {
	t.Helper()
	s := newTestServiceWith(t, st, f, config.Config{TMDBLanguage: "en-US", OMDBAPIKey: "omdb-test-key"})
	omdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != "Only There" {
			_ = json.NewEncoder(w).Encode(map[string]string{"Response": "False"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Title": "Only There", "Year": "2019", "imdbID": "tt0000001",
			"Type": "movie", "Response": "True"})
	}))
	t.Cleanup(omdb.Close)
	u, _ := url.Parse(omdb.URL)
	s.omdb.http = &http.Client{Transport: toServer{u}}
	return s
}

// OMDb's match keeps a film's series where its IMDb id says that it is the film
// it was, and takes it out where it is another one (K.C49).
func TestOMDbsMatchKeepsTheSeries_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := withOMDb(t, st, f)
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	enrich(t, s, "a")
	enrich(t, s, "b")
	imdb := func(id string) {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = 'b' AND source = 'imdb'`)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ('imdb-b', 'b', 'imdb', $1)`, id)
	}
	imdb("tt0000001")
	if status, message, err := s.IdentifyOne(context.Background(), "b", "Only There", nil); err != nil || message != "matched via OMDb" {
		t.Fatal(status, message, err)
	}
	pass(t, s)
	wantSets(t, st, "matched anew, the same IMDb id", seriesNine)

	// One that was never read is not taken for one matched to another film.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_filmseriesreads WHERE item_id = 'b'`)
	for _, again := range []func() (string, string, error){
		func() (string, string, error) { return s.EnrichOne(context.Background(), "b") },
		func() (string, string, error) {
			return s.IdentifyOne(context.Background(), "b", "Only There", nil)
		},
	} {
		if status, message, err := again(); err != nil || message != "matched via OMDb" {
			t.Fatal(status, message, err)
		}
		pass(t, s)
		wantSets(t, st, "never read", seriesNine)
	}

	imdb("tt0000009")
	if status, message, err := s.EnrichOne(context.Background(), "b"); err != nil || message != "matched via OMDb" {
		t.Fatal(status, message, err)
	}
	pass(t, s)
	wantSets(t, st, "another IMDb id", "")
}

// While TMDB is down a film stays what it is, whatever is asked of it, and
// matched to one OMDb alone knows once TMDB is back it leaves its series, also
// where it was never read before (K.C49).
func TestAFilmMatchedAnewWhileTMDBWasDown_L_C13(t *testing.T) {
	ctx := context.Background()
	enriched := func(s *Service) (string, string, error) { return s.EnrichOne(ctx, "b") }
	matched := func(s *Service) (string, string, error) { return s.IdentifyOne(ctx, "b", "Only There", nil) }
	for _, c := range []struct {
		what         string
		unread, back bool
		again        func(s *Service) (string, string, error)
		want         string
	}{
		{what: "enriched again", again: enriched, want: seriesNine},
		{what: "matched again", again: matched},
		{what: "never read, matched again", unread: true, again: matched},
		{what: "TMDB knows it by now", back: true, again: matched, want: seriesNine},
	} {
		t.Run(c.what, func(t *testing.T) {
			st := storetest.Open(t)
			f := newFakeTMDB(t)
			s := withOMDb(t, st, f)
			f.filmSet(900, "The Nine", "About nine.")
			filmOf(t, st, f, "a", 11, "2001-05-01", 900)
			filmOf(t, st, f, "b", 12, "2003-05-01", 900)
			enrich(t, s, "a")
			enrich(t, s, "b")
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
				VALUES ('imdb-b', 'b', 'imdb', 'tt0000012')`)
			if c.unread {
				storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_filmseriesreads WHERE item_id = 'b'`)
			}
			f.failWhen(func(string, url.Values) int { return http.StatusServiceUnavailable })
			for _, do := range []func(s *Service) (string, string, error){matched, enriched, matched} {
				if status, message, err := do(s); status != statusFailed && !errors.Is(err, store.ErrEnrichmentUnavailable) {
					t.Fatal(status, message, err)
				}
				pass(t, s)
				wantSets(t, st, "TMDB is down", seriesNine)
			}
			f.failWhen(nil)
			if c.back {
				inTMDB(f, 13, "Only There", "2019-05-01", 900)
				f.searches = true
			}
			if status, message, err := c.again(s); err != nil || status != statusDone {
				t.Fatal(status, message, err)
			}
			pass(t, s)
			wantSets(t, st, "TMDB is back", c.want)
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_filmseriesreads WHERE otherfilm`); n != 0 {
				t.Error("the note is still there")
			}
		})
	}
}

// TMDB knows no film of a title only where it says so, of the title and of the
// title in its year.
func TestASearchThatIsNotAnsweredSaysNothing_L_C13(t *testing.T) {
	s := newTestService(t, storetest.Open(t), newFakeTMDB(t), "en-US")
	const none = `{"results": []}`
	for _, c := range []struct {
		what, all, ofYear string
		answered          bool
	}{
		{"none", none, none, true},
		{"no list", `{}`, none, false},
		{"no list of the year", none, `{"results": null}`, false},
		{"no JSON", `<html>`, none, false},
		{"down", "", "", false},
		{"down for the year", none, "", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := c.all
			if r.URL.Query().Has("year") {
				body = c.ofYear
			}
			if body == "" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			_, _ = w.Write([]byte(body))
		}))
		u, _ := url.Parse(srv.URL)
		s.tmdb.http = &http.Client{Transport: toServer{u}}
		year := 2001
		if id, ok, answered := s.tmdb.searchMovie(context.Background(), "A Film", &year); ok || answered != c.answered {
			t.Errorf("%s: found %d %v, answered %v, want %v", c.what, id, ok, answered, c.answered)
		}
		srv.Close()
	}
}

// A pass that found no film to ask about leaves the look for them out for five
// minutes; it settles the collections all the same.
func TestAPassLooksForFilmsLessOften_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	again := func() {
		t.Helper()
		if err := s.FilmSeriesPass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	again()
	wantSets(t, st, "at first", seriesNine)
	if s.filmsAgain.Load() != 0 {
		t.Error("a pass that found films has the next one look for none")
	}
	again()
	if wait := time.Until(time.Unix(0, s.filmsAgain.Load())); wait <= 4*time.Minute || wait > 5*time.Minute {
		t.Errorf("the next look is in %v", wait)
	}
	filmOf(t, st, f, "c", 13, "2004-05-01", 0)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'b'`)
	f.forget()
	again()
	if calls := f.calls("/3/movie/"); len(calls) != 0 {
		t.Errorf("asked within the five minutes: %v", calls)
	}
	wantSets(t, st, "a film deleted meanwhile", "")
	s.filmsAgain.Store(time.Now().Add(-time.Second).UnixNano())
	again()
	if calls := f.calls("/3/movie/"); len(calls) != 1 {
		t.Errorf("asked after them: %v", calls)
	}
}

// Matched to another film, a film leaves its series' collection, at once where
// TMDB says what the new one is.
func TestAFilmMatchedAnewLeavesItsSeries_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := withOMDb(t, st, f)
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	inTMDB(f, 50, "Another", "1999-01-01", 0)
	enrich(t, s, "a")
	enrich(t, s, "b")
	wantSets(t, st, "at first", seriesNine)

	identify(t, s, "b", 50)
	wantSets(t, st, "another film", "")
	later(t, st, "2 hours")
	identify(t, s, "b", 12)
	wantSets(t, st, "the first film again", seriesNine)

	// TMDB is down as it is matched anew: it stays what it is (K.C49).
	f.failing("/3/movie/50", http.StatusInternalServerError)
	fifty := int64(50)
	if status, _, err := s.IdentifyOne(context.Background(), "b", "", &fifty); !errors.Is(err, store.ErrEnrichmentUnavailable) {
		t.Fatal(status, err)
	}
	wantSets(t, st, "TMDB is down", seriesNine)
	f.failing("/3/movie/50", 0)
	later(t, st, "2 hours")
	pass(t, s)
	wantSets(t, st, "TMDB is back", seriesNine)
	identify(t, s, "b", 50)
	wantSets(t, st, "matched as it is back", "")
	later(t, st, "2 hours")
	identify(t, s, "b", 12)
	wantSets(t, st, "the first film once more", seriesNine)

	// A title that finds nothing changes nothing; one OMDb alone knows is
	// another film.
	if status, _, err := s.IdentifyOne(context.Background(), "b", "Nowhere", nil); err != nil || status != statusNotFound {
		t.Fatal(status, err)
	}
	pass(t, s)
	wantSets(t, st, "no match", seriesNine)
	f.failWhen(func(string, url.Values) int { return http.StatusServiceUnavailable })
	if status, _, err := s.IdentifyOne(context.Background(), "b", "Only There", nil); !errors.Is(err, store.ErrEnrichmentUnavailable) {
		t.Fatal(status, err)
	}
	pass(t, s)
	wantSets(t, st, "OMDb alone answers, as TMDB is down", seriesNine)
	f.failWhen(nil)
	if status, _, err := s.IdentifyOne(context.Background(), "b", "Only There", nil); err != nil || status != statusDone {
		t.Fatal(status, err)
	}
	pass(t, s)
	wantSets(t, st, "a film of OMDb's", "")
}

// Every answer that does not come, or comes in part, leaves what is there.
func TestTMDBDownLosesNothing_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	enrich(t, s, "a")

	// Down as the second is enriched: no collection of no name, and none lost.
	f.failing("/3/collection/900", http.StatusInternalServerError)
	enrich(t, s, "b")
	wantSets(t, st, "down", "")
	f.forget()
	pass(t, s)
	if calls := f.calls("/3/collection/"); len(calls) != 0 {
		t.Errorf("asked again within the hour: %v", calls)
	}
	f.failing("/3/collection/900", 0)
	later(t, st, "61 minutes")
	// A picture that does not come: the collection is there without it, and it
	// is fetched an hour later.
	f.failing("/t/p/w780/set900-poster.jpg", http.StatusInternalServerError)
	pass(t, s)
	wantSets(t, st, "without its poster", strings.Replace(seriesNine, " poster=poster of The Nine", "", 1))
	f.failing("/t/p/w780/set900-poster.jpg", 0)
	later(t, st, "61 minutes")
	pass(t, s)
	wantSets(t, st, "with its poster", seriesNine)

	for what, answer := range map[string]map[string]any{
		"no name":         {"id": 900, "overview": "Other."},
		"another series":  {"id": 901, "name": "Other", "overview": "Other."},
		"an empty object": {},
	} {
		later(t, st, "25 hours")
		f.mu.Lock()
		whole := f.filmSets[900]
		f.filmSets[900] = answer
		f.mu.Unlock()
		enrich(t, s, "a")
		wantSets(t, st, what, seriesNine)
		f.mu.Lock()
		f.filmSets[900] = whole
		f.mu.Unlock()
	}
	// Only a name: the text and the pictures stay.
	later(t, st, "25 hours")
	for _, field := range []string{"overview", "poster_path", "backdrop_path"} {
		f.changeSet(900, field, "absent")
	}
	enrich(t, s, "a")
	wantSets(t, st, "only a name", seriesNine)
	// TMDB knows the series no more.
	later(t, st, "25 hours")
	f.failing("/3/collection/900", http.StatusNotFound)
	enrich(t, s, "a")
	wantSets(t, st, "unknown", seriesNine)

	// A film's answer that does not say its series, and none at all.
	f.changeMovie(12, "belongs_to_collection", "absent")
	enrich(t, s, "b")
	wantSets(t, st, "a film's answer without it", seriesNine)
	f.changeMovie(12, "belongs_to_collection", map[string]any{"name": "no id"})
	enrich(t, s, "b")
	wantSets(t, st, "a film's answer without its id", seriesNine)
	// One about another film, to an enrichment and to a pass.
	f.changeMovie(12, "belongs_to_collection", nil)
	f.changeMovie(12, "id", 999)
	if status, _, err := s.EnrichOne(context.Background(), "b"); err != nil || status != statusFailed {
		t.Fatal("an answer about another film: ", status, err)
	}
	wantSets(t, st, "an answer about another film", seriesNine)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_filmseriesreads WHERE item_id = 'b'`)
	pass(t, s)
	wantSets(t, st, "an answer about another film, to a pass", seriesNine)
	f.changeMovie(12, "id", 12)
	f.failing("/3/movie/12", http.StatusInternalServerError)
	if status, _, err := s.EnrichOne(context.Background(), "b"); err != nil || status != statusFailed {
		t.Fatal(status, err)
	}
	pass(t, s)
	wantSets(t, st, "a film's answer that does not come", seriesNine)
	// The films follow while TMDB is down, and without a key.
	f.failWhen(func(string, url.Values) int { return http.StatusInternalServerError })
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'b'`)
	pass(t, s)
	wantSets(t, st, "a film deleted while TMDB is down", "")
}

func (f *fakeTMDB) changeMovie(id int64, field string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if value == "absent" {
		delete(f.movies[id], field)
		return
	}
	f.movies[id][field] = value
}

// The films matched before are asked for theirs by the passes, 30 each, one
// request a film, and not again after a restart.
func TestTheFilmsMatchedBeforeGetTheirSeries_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	f.filmSet(900, "The Nine", "About nine.")
	for n := range 70 {
		series := int64(0)
		if n == 0 || n == 69 {
			series = 900
		}
		filmOf(t, st, f, fmt.Sprintf("f%02d", n), int64(1000+n), fmt.Sprintf("%d-01-01", 1950+n), series)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = 'f69'`)
	for i, want := range []int{30, 60, 70, 70} {
		if i == 2 {
			s = newTestService(t, st, f, "en-US") // a restart
		}
		pass(t, s)
		if got := len(f.calls("/3/movie/")); got != want {
			t.Errorf("after %d passes %d films were asked for, want %d", i+1, got, want)
		}
	}
	if all := f.calls("/3/"); len(all) != 71 {
		t.Errorf("%d requests, want one a film and one for the series", len(all))
	}
	wantSets(t, st, "read", strings.Replace(seriesNine, "a b", "f00 f69", 1))
}

// While TMDB does not answer a pass stops asking after three films, and asks
// for them again an hour later. Without a key it asks nothing.
func TestAPassStopsWhenTMDBIsDown_L_C13(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for n := range 10 {
		filmOf(t, st, f, fmt.Sprintf("f%02d", n), int64(1000+n), "2000-01-01", 0)
	}
	delete(f.movies, 1009) // TMDB does not know it: it is in no series
	unread := func() int {
		t.Helper()
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items i WHERE NOT EXISTS (
			SELECT 1 FROM com_nalet_katalog_filmseriesreads r WHERE r.item_id = i.id AND r.readat IS NOT NULL)`)
	}
	f.failWhen(func(string, url.Values) int { return http.StatusInternalServerError })
	pass(t, s)
	asked := map[string]bool{}
	for _, c := range f.calls("/3/movie/") {
		asked[c] = true
	}
	if len(asked) != 3 || unread() != 10 {
		t.Errorf("asked for %d films, %d are unread", len(asked), unread())
	}
	f.failWhen(nil)
	pass(t, s)
	if n := unread(); n != 3 {
		t.Errorf("%d unread within the hour, want the 3 that failed", n)
	}
	later(t, st, "61 minutes")
	pass(t, s)
	if n := unread(); n != 0 {
		t.Errorf("%d unread an hour later", n)
	}

	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_filmseriesreads`)
	keyless := New(st, config.Config{}, s.steps, nil, nil)
	keyless.tmdb.apiBase, keyless.tmdb.http = s.tmdb.apiBase, s.tmdb.http
	f.forget()
	pass(t, keyless)
	if calls := f.calls("/"); len(calls) != 0 {
		t.Errorf("without a key it asked %v", calls)
	}
}

// A collection an admin changed or deleted is not touched by an enrichment or a
// pass; handed back, the next pass sets it anew, the pictures too.
func TestEnrichmentLeavesAnAdminsCollection_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	enrich(t, s, "a")
	enrich(t, s, "b")
	id := column(t, st, `SELECT id FROM com_nalet_katalog_collections`)
	if _, err := st.RemoveFromCollection(ctx, id, "a", "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	byHand := strings.Replace(seriesNine, "catalog: a b", "hand: b", 1)
	later(t, st, "25 hours")
	f.filmSet(900, "Renamed", "Other.")
	f.forget()
	for range 2 {
		enrich(t, s, "a")
		pass(t, s)
	}
	wantSets(t, st, "by hand", byHand)
	if calls := f.calls("/3/collection/"); len(calls) != 0 {
		t.Errorf("asked about one by hand: %v", calls)
	}
	if _, err := st.ReleaseCollection(ctx, id, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	pass(t, s)
	wantSets(t, st, "handed back", "900 Renamed [Other.] catalog: a b poster=poster of The Nine backdrop=backdrop of The Nine")

	if err := st.DeleteCollection(ctx, id, "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	later(t, st, "25 hours")
	filmOf(t, st, f, "c", 13, "2004-05-01", 900)
	enrich(t, s, "c")
	enrich(t, s, "a")
	pass(t, s)
	wantSets(t, st, "deleted", "")
}

// On a catalog without 070 and 072 a film is enriched as ever, its series kept,
// and a pass does nothing; the migrations there, the next one makes the
// collection.
func TestEnrichmentOnACatalogWithoutCollections_L_C13(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	filmOf(t, st, f, "b", 12, "2003-05-01", 900)
	enrich(t, s, "a")
	enrich(t, s, "b")
	pass(t, s)
	if got := column(t, st, `SELECT item_id || '=' || externalid FROM com_nalet_katalog_itemexternalids
		WHERE source = 'tmdb-collection'`); got != "a=900 | b=900" {
		t.Errorf("the ids: %s", got)
	}
	if calls := f.calls("/3/collection/"); len(calls) != 0 {
		t.Errorf("asked: %v", calls)
	}
	if err := st.EnsureCollections(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureFilmSeries(ctx); err != nil {
		t.Fatal(err)
	}
	pass(t, s)
	wantSets(t, st, "with the migrations", seriesNine)
}

// One instance runs a pass at a time.
func TestOneInstanceRunsAPass_L_C13(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	filmOf(t, st, f, "a", 11, "2001-05-01", 0)
	conn, err := st.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, hashtext(current_schema()))`, filmSeriesLock); err != nil {
		t.Fatal(err)
	}
	pass(t, s)
	if calls := f.calls("/"); len(calls) != 0 {
		t.Errorf("a second instance asked %v", calls)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1, hashtext(current_schema()))`, filmSeriesLock); err != nil {
		t.Fatal(err)
	}
	// It lets go of the lock itself: another session can have it, not only the
	// one the pass ran in, which the next pass may be given again.
	pass(t, s)
	var free bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, hashtext(current_schema()))`, filmSeriesLock).
		Scan(&free); err != nil || !free {
		t.Error("a pass keeps its lock: ", err)
	}
	if calls := f.calls("/3/movie/"); len(calls) != 1 {
		t.Errorf("asked %v", calls)
	}
}
