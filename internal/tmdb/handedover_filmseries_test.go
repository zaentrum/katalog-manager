package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// nineFiles is seriesNine with b a title a scan made, which its file's name
// matched to the film 12.
func nineFiles(t *testing.T, st *store.Store, f *fakeTMDB, s *Service) {
	t.Helper()
	f.filmSet(900, "The Nine", "About nine.")
	filmOf(t, st, f, "a", 11, "2001-05-01", 900)
	aScanned(t, st, "b", "movie", "A Film", "")
	inTMDB(f, 12, "Film b", "2003-05-01", 900)
	f.named["movie A Film"] = []int64{12}
	enrich(t, s, "a")
	enrich(t, s, "b")
	wantSets(t, st, "at first", seriesNine)
	if got := idsBy(t, st, "b"); got != "tmdb 12 file | tmdb-collection 900 file" {
		t.Fatalf("its ids: %s", got)
	}
}

// knownByID is s with an OMDb that knows the film tt0000001, which TMDB does
// not, by its IMDb id.
func knownByID(t *testing.T, s *Service) *Service {
	t.Helper()
	omdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("i") != "tt0000001" {
			_, _ = w.Write([]byte(`{"Response": "False"}`))
			return
		}
		_, _ = w.Write([]byte(`{"Title": "Only There", "Year": "2019", "imdbID": "tt0000001", "Type": "movie", "Response": "True"}`))
	}))
	t.Cleanup(omdb.Close)
	u, _ := url.Parse(omdb.URL)
	s.omdb.http = &http.Client{Transport: toServer{u}}
	return s
}

func setID(t *testing.T, st *store.Store) string {
	return column(t, st, `SELECT id FROM com_nalet_katalog_collections WHERE filmseries = '900'`)
}

// A film handed over as another one than its file's name matched stays in its
// series until TMDB has answered for the new one: a pass and a look-up while
// TMDB is down take it out of nothing. Then it belongs to what TMDB says.
func TestAFilmHandedOverLeavesItsSeriesAsTMDBAnswers(t *testing.T) {
	ctx := context.Background()
	const there, only = "tt0000050", "tt0000001" // the film 50 of TMDB's, and one OMDb alone knows
	for _, c := range []struct {
		what   string
		ids    []string
		series int64 // of the film 50
		status string
		want   string
	}{
		{"by its IMDb id alone, of the series", []string{"imdb", there}, 900, statusDone, seriesNine},
		{"by its IMDb id alone, of none", []string{"imdb", there}, 0, statusDone, ""},
		{"by another film's TMDB id, of the series", []string{"tmdb", "50"}, 900, statusDone, seriesNine},
		{"by another film's TMDB id, of none", []string{"tmdb", "50"}, 0, statusDone, ""},
		{"by an IMDb id OMDb alone knows", []string{"imdb", only}, 0, statusDone, ""},
		{"by an IMDb id nobody knows", []string{"imdb", "tt0000404"}, 0, statusNotFound, seriesNine},
	} {
		t.Run(c.what, func(t *testing.T) {
			st := storetest.Open(t)
			f := newFakeTMDB(t)
			s := knownByID(t, withOMDb(t, st, f))
			nineFiles(t, st, f, s)
			was := setID(t, st)
			inTMDB(f, 50, "Another", "2004-05-01", c.series)
			f.found["movie imdb_id "+there] = 50

			handOver(t, st, "b", c.ids...)
			f.failWhen(func(string, url.Values) int { return http.StatusServiceUnavailable })
			pass(t, s)
			wantSets(t, st, "handed over", seriesNine)
			if status, _, err := s.EnrichOne(ctx, "b"); err != nil || status != statusFailed {
				t.Fatal(status, err)
			}
			later(t, st, "2 hours")
			pass(t, s)
			wantSets(t, st, "looked up while TMDB is down", seriesNine)

			f.failWhen(nil)
			if status, message, err := s.EnrichOne(ctx, "b"); err != nil || status != c.status {
				t.Fatal(status, message, err)
			}
			pass(t, s)
			wantSets(t, st, "TMDB is back", c.want)
			if c.want != "" && setID(t, st) != was {
				t.Error("it is another collection than it was")
			}
		})
	}
}

// Handed over while it is looked up by its file's name, a film loses that match
// and stays in its series as long as TMDB does not say what the new one is.
func TestAFilmHandedOverWhileItIsLookedUpStaysInItsSeries(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := withOMDb(t, st, f)
	nineFiles(t, st, f, s)
	f.failing("/3/find/tt0000050", http.StatusServiceUnavailable)
	arrived, release := f.hold("/3/movie/12")
	defer release()
	done := make(chan string, 1)
	go func() {
		status, _, _ := s.EnrichOne(context.Background(), "b")
		done <- status
	}()
	<-arrived
	handOver(t, st, "b", "imdb", "tt0000050")
	release()
	if status := <-done; status != statusFailed {
		t.Errorf("it ends %s", status)
	}
	if got := idsBy(t, st, "b"); got != "imdb tt0000050 handover | tmdb-collection 900 file" {
		t.Errorf("its ids: %s", got)
	}
	pass(t, s)
	wantSets(t, st, "handed over meanwhile", seriesNine)
}

// The series enrichment keeps of a film that was handed over is no other
// identity of it: the film is looked up once.
func TestTheSeriesOfAFilmHandedOverIsNoIdentity(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	aScanned(t, st, "b", "movie", "A Film", "")
	inTMDB(f, 12, "Film b", "2003-05-01", 900)
	handOver(t, st, "b", "tmdb", "12")
	enrich(t, s, "b")
	if got := idsBy(t, st, "b"); !strings.Contains(got, "tmdb 12 handover | tmdb-collection 900 handover") {
		t.Errorf("its ids: %s", got)
	}
	if calls := f.calls("/3/movie/12?"); len(calls) != 1 {
		t.Errorf("looked up %d times: %v", len(calls), calls)
	}
}

// An answer that names no titles at all does not say that TMDB knows none.
func TestAnIDTMDBDoesNotAnswerForIsNotUnknown(t *testing.T) {
	s := newTestService(t, storetest.Open(t), newFakeTMDB(t), "en-US")
	for body, says := range map[string]bool{
		`{"movie_results": [], "tv_results": []}`: true,
		`{"tv_results": []}`:                      false,
		`{"movie_results": null}`:                 false,
		`<html>`:                                  false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		u, _ := url.Parse(srv.URL)
		s.tmdb.http = &http.Client{Transport: toServer{u}}
		if id, err := s.tmdb.find(context.Background(), "imdb", "tt0000001", "movie"); id != 0 || (err == nil) != says {
			t.Errorf("%s: %d %v", body, id, err)
		}
		srv.Close()
	}
}
