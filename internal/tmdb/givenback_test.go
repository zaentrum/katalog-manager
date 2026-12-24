package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: what enrichment gives of a field that is
// given back, and a write of fields beside a refresh. Every title here is made up.

var everyField = []string{details.Title, store.HandSortTitle, details.OriginalTitle, details.Year, store.FieldTagline,
	details.Description, details.Genres, store.FieldTags, store.FieldMinAge}

func said(m store.MatchFields) string {
	year := "-"
	if m.Year != nil {
		year = fmt.Sprint(*m.Year)
	}
	return strings.Join([]string{m.Title, m.OriginalTitle, year, m.Tagline, m.Description, strings.Join(m.Genres, ",")}, "|")
}

// omdbFake answers every request with answer, or with status; it returns how
// many there were.
func omdbFake(t *testing.T, s *Service, status int, answer map[string]string) *int {
	t.Helper()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(srv.Close)
	s.omdb.key, s.omdb.base = func() string { return "omdb-test-key" }, srv.URL+"/"
	return &n
}

// K.C6: enrichment is asked by the title's match: a film by its own, a series
// too, an episode by its series'. It writes nothing.
func TestKC6WhatEnrichmentGivesOfAField(t *testing.T) {
	st, f, s := besideCatalog(t)
	f.details("movie/10", map[string]any{"original_title": " Der Film "})
	f.details("tv/20", map[string]any{"original_name": "Matched Show"})
	for id, want := range map[string]string{
		besideFilm: "Matched Film|Der Film|2020|A tagline.|About Matched Film|Matched",
		besideShow: "Matched Show||2021||About Matched Show|Matched",
		besideEp:   "Matched Episode||2021||About Matched Episode|",
	} {
		before := holds(t, st, id)
		m, err := s.EnrichedFields(context.Background(), id, everyField)
		if err != nil {
			t.Fatal(err)
		}
		if got := said(m); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
		if of, err := store.MatchOf(context.Background(), st.Pool(), id); err != nil || m.Of != of || of == "" {
			t.Errorf("%s: asked by %q, want %q (%v)", id, m.Of, of, err)
		}
		if got := holds(t, st, id); got != before {
			t.Errorf("asking changed %s to %s", id, got)
		}
	}
}

// K.C6: a title without a match is not searched for, and enrichment that knows
// none of it is no refusal.
func TestKC6EnrichmentThatKnowsNothingIsNoRefusal(t *testing.T) {
	st, f, s := besideCatalog(t)
	ask := func(what, id string) {
		t.Helper()
		if m, err := s.EnrichedFields(context.Background(), id, everyField); err != nil || said(m) != "||-|||" {
			t.Errorf("%s: %s %v, want nothing", what, said(m), err)
		}
	}
	f.failing("/3/movie/10", http.StatusNotFound)
	ask("a film the service has no more", besideFilm)
	f.failing("/3/tv/20/season/1/episode/2", http.StatusNotFound)
	ask("an episode it does not have", besideEp)

	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids`)
	f.searches = true
	f.forget()
	for _, id := range []string{besideFilm, besideShow, besideEp, "none"} {
		ask("a title without a match", id)
	}
	if asked := f.calls("/"); len(asked) != 0 {
		t.Errorf("titles without a match were asked for: %v", asked)
	}
	// Handed over by an id the service does not know.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES ('h', $1, 'imdb', 'tt9', 'handover')`, besideFilm)
	ask("an id nobody knows", besideFilm)
}

// K.C6: no key, a refusal, a failure and no connection are each no answer.
func TestKC6EnrichmentThatGivesNoAnswer(t *testing.T) {
	none := func(what string, s *Service, id string) {
		t.Helper()
		if _, err := s.EnrichedFields(context.Background(), id, everyField); !errors.Is(err, store.ErrEnrichmentUnavailable) {
			t.Errorf("%s: %v, want it to be unavailable", what, err)
		}
	}
	st, f, s := besideCatalog(t)
	for _, status := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusTooManyRequests} {
		for id, path := range map[string]string{besideFilm: "/3/movie/10", besideShow: "/3/tv/20", besideEp: "/3/tv/20/season/1/episode/2"} {
			f.failing(path, status)
			none(fmt.Sprint(status, " for ", path), s, id)
			f.failing(path, 0)
		}
	}
	key := s.tmdb.key
	s.tmdb.key = func() string { return "" }
	none("no key", s, besideFilm)
	none("no key for a series", s, besideShow)
	none("no key for an episode", s, besideEp)
	s.tmdb.key = key

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET source = 'imdb', externalid = 'tt1', setby = 'handover' WHERE id = 'x1'`)
	f.failing("/3/find/tt1", http.StatusInternalServerError)
	none("the ids it was handed over with", s, besideFilm)

	// Matched through OMDb, which is off, and which does not answer.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET setby = NULL WHERE id = 'x1'`)
	none("OMDb without a key", s, besideFilm)
	omdbFake(t, s, http.StatusUnauthorized, nil)
	none("OMDb that takes no key", s, besideFilm)

	f.srv.Close()
	none("no connection", s, besideShow)
}

// K.C6: OMDb gives the fields of a title matched through it, and what TMDB
// leaves blank of the fields asked for, as a look-up has it do.
func TestKC6OMDbGivesWhatItGivesALookUp(t *testing.T) {
	st, f, s := besideCatalog(t)
	answer := map[string]string{"Title": "Other Name", "Year": "2019", "Plot": "The plot.", "Genre": "Found, Other", "imdbID": "tt1", "Response": "True"}
	n := omdbFake(t, s, http.StatusOK, answer)
	ask := func(what, want string, asked int, fields ...string) {
		t.Helper()
		*n = 0
		m, err := s.EnrichedFields(context.Background(), besideFilm, fields)
		if err != nil || said(m) != want || *n != asked {
			t.Errorf("%s: %s %v, OMDb asked %d times; want %s, %d", what, said(m), err, *n, want, asked)
		}
	}
	ask("nothing blank", "Matched Film||2020|A tagline.|About Matched Film|Matched", 0, everyField...)
	f.details("movie/10", map[string]any{"overview": "", "release_date": "", "imdb_id": "tt1"})
	ask("a blank not asked for", "Matched Film||-|A tagline.||Matched", 0, details.Title)
	ask("the blanks", "Matched Film||2019|A tagline.|The plot.|Matched", 1, details.Description)
	omdbFake(t, s, http.StatusInternalServerError, nil)
	if _, err := s.EnrichedFields(context.Background(), besideFilm, []string{details.Year}); !errors.Is(err, store.ErrEnrichmentUnavailable) {
		t.Errorf("OMDb that does not answer: %v", err)
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET source = 'imdb', externalid = 'tt1' WHERE id = 'x1'`)
	n = omdbFake(t, s, http.StatusOK, answer)
	ask("matched through it", "Other Name||2019||The plot.|Found,Other", 1, details.Title)
	n = omdbFake(t, s, http.StatusOK, map[string]string{"Response": "False", "Error": "Incorrect IMDb ID."})
	ask("it knows no such title", "||-|||", 1, details.Title)
}

// K.C6: what enrichment gives is of the match read before it was asked: where the
// title is matched anew meanwhile, it is not written, but asked for again.
func TestKC6EnrichmentAnswersForTheMatchItWasAskedBy(t *testing.T) {
	st, f, s := besideCatalog(t)
	ctx := context.Background()
	was, err := store.MatchOf(ctx, st.Pool(), besideFilm)
	if err != nil {
		t.Fatal(err)
	}
	arrived, release := f.hold("/3/movie/10")
	defer release()
	type answer struct {
		m   store.MatchFields
		err error
	}
	done := make(chan answer, 1)
	back := []string{details.Description}
	go func() {
		m, err := s.EnrichedFields(ctx, besideFilm, back)
		done <- answer{m, err}
	}()
	<-arrived
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '11' WHERE item_id = $1 AND source = 'tmdb'`, besideFilm)
	release()
	got := <-done
	if got.err != nil || got.m.Of != was {
		t.Fatalf("asked by %q, %v, want %q", got.m.Of, got.err, was)
	}
	if _, err := st.WriteFields(ctx, besideFilm, store.FieldsWrite{Back: back}, true, store.NameFields{}, &got.m); !errors.Is(err, store.ErrAskEnrichment) {
		t.Errorf("the old match's words: %v, want it to be asked again", err)
	}
}

// K.C6: a number that is no year is given as none.
func TestKC6ANumberThatIsNoYear(t *testing.T) {
	for y, is := range map[int]bool{-5: false, 0: false, 1: true, 9999: true, 10000: false, 1<<32 + 2020: false} {
		if got := year32(&y); (got != nil) != is || is && int(*got) != y {
			t.Errorf("%d: %v", y, got)
		}
	}
}

// K.C6: a match by hand leaves what was there before it, and that it does not
// give, as it was: not enrichment's.
func TestKC6AMatchByHandNotesWhatWasThereBefore(t *testing.T) {
	st, f, s := besideCatalog(t)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET description = 'Handed over.', fieldsources = NULL`)
	f.details("movie/10", map[string]any{"overview": ""})
	if status, message, err := s.IdentifyOne(context.Background(), besideFilm, "", ptrTo(int64(10))); err != nil || status != statusDone {
		t.Fatalf("the match: %s %s %v", status, message, err)
	}
	of, err := st.FieldSourcesOf(context.Background(), besideFilm)
	if err != nil {
		t.Fatal(err)
	}
	if of[details.Title] != store.SourceEnrichment || of[details.Description] != store.SourceFileName {
		t.Errorf("the sources %v, want the match's title and nobody's description", of)
	}
}

// K.C6: the order of the sources holds for a locked title too: a refresh leaves
// what a file gives, also of a field given back to it.
func TestKC6ARefreshLeavesTheFilesFieldsOfALockedTitle(t *testing.T) {
	for _, locked := range []bool{false, true} {
		t.Run(fmt.Sprintf("locked %v", locked), func(t *testing.T) {
			st, f, s := besideCatalog(t)
			ctx := context.Background()
			f.details("movie/10", map[string]any{"original_title": "Der Film"})
			g := details.Gave{Title: "From The File", OriginalTitle: "Aus der Datei", Description: "The file's words.", Genres: []string{"Filed"}}
			gives(t, st, besideFilm, g)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = $1 WHERE id = $2`, locked, besideFilm)
			all := []string{details.Title, details.OriginalTitle, details.Description, details.Genres}
			for _, w := range []store.FieldsWrite{{Set: all, Title: "T", OriginalTitle: "O", Description: "D", Genres: []string{"G"}}, {Back: all}} {
				if _, err := st.WriteFields(ctx, besideFilm, w, true, store.NameFields{}, nil); err != nil {
					t.Fatal(err)
				}
			}
			is := func(what, want string) {
				t.Helper()
				if got := column(t, st, `SELECT concat_ws('|', title, COALESCE(originaltitle, '-'), description) FROM com_nalet_katalog_items WHERE id = $1`,
					besideFilm) + "|" + genresOf(t, st, besideFilm); got != want {
					t.Errorf("%s: %s, want %s", what, got, want)
				}
			}
			is("given back", "From The File|Aus der Datei|The file's words.|Filed")
			enrichBeside(t, s, besideFilm)
			is("refreshed", "From The File|Aus der Datei|The file's words.|Filed")
			g.OriginalTitle, g.Genres = "Neu", []string{"New"}
			gives(t, st, besideFilm, g)
			is("the file changed", "From The File|Neu|The file's words.|New")
			g.OriginalTitle, g.Genres = "", nil
			gives(t, st, besideFilm, g)
			enrichBeside(t, s, besideFilm)
			is("the file gives them no more", "From The File|Der Film|The file's words.|Matched")
		})
	}
}

// K.C6: fields written while a refresh runs stay as written, and the refresh
// writes the others; one given back meanwhile is enrichment's.
func TestKC6AWriteWhileARefreshRuns(t *testing.T) {
	st, f, s := besideCatalog(t)
	ctx := context.Background()
	arrived, release := f.hold("/3/movie/10")
	defer release()
	done := make(chan string, 1)
	go func() {
		status, message, err := s.EnrichOne(ctx, besideFilm)
		done <- fmt.Sprint(status, message, err)
	}()
	<-arrived
	if _, err := st.WriteFields(ctx, besideFilm, store.FieldsWrite{Set: []string{details.Title, store.FieldTagline, details.Genres},
		Title: "Typed", Genres: []string{"Typed"}}, true, store.NameFields{}, nil); err != nil {
		t.Fatal(err)
	}
	release()
	if got := <-done; got != "done<nil>" {
		t.Errorf("the refresh: %s", got)
	}
	// The sort title stays with the title.
	if got, want := holds(t, st, besideFilm), "Typed|scanned name|2020|About Matched Film|6.0|- / Typed"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}

	// A re-match leaves them too, and given back they are the match's.
	if _, _, err := s.IdentifyOne(ctx, besideFilm, "", ptrTo(int64(10))); err != nil {
		t.Fatal(err)
	}
	if got, want := holds(t, st, besideFilm), "Typed|scanned name|2020|About Matched Film|6.0|- / Typed"; got != want {
		t.Errorf("after a re-match it holds %q, want %q", got, want)
	}
	back := []string{details.Title, store.FieldTagline, details.Genres}
	m, err := s.EnrichedFields(ctx, besideFilm, back)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.WriteFields(ctx, besideFilm, store.FieldsWrite{Back: back}, true, store.NameFields{}, &m); err != nil {
		t.Fatal(err)
	}
	is := holds(t, st, besideFilm)
	if want := "Matched Film|matched film|2020|About Matched Film|6.0|A tagline. / Matched"; is != want {
		t.Errorf("given back it holds %q, want %q", is, want)
	}
	// What the answer said is what the next refresh writes.
	enrichBeside(t, s, besideFilm)
	if got := holds(t, st, besideFilm); got != is {
		t.Errorf("the next refresh makes it %q, it was %q", got, is)
	}
}
