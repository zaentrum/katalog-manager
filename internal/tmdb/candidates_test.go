package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C8: the titles an admin chooses a match among.

func candidatesOf(t *testing.T, s *Service, id, words string, year int) []graph.MatchCandidate {
	t.Helper()
	var y *int
	if year != 0 {
		y = &year
	}
	found, err := s.MatchCandidates(context.Background(), id, words, y)
	if err != nil {
		t.Fatalf("matchCandidates(%q, %d): %v", words, year, err)
	}
	return found
}

func idsOf(found []graph.MatchCandidate) (ids []int64) {
	for _, c := range found {
		ids = append(ids, c.TmdbID)
	}
	return ids
}

// queries are the searches asked for: the words and the year.
func queries(f *fakeTMDB, kind string) (out []string) {
	for _, r := range f.calls("/3/search/" + kind + "?") {
		q, _ := url.ParseQuery(r[strings.Index(r, "?")+1:])
		out = append(out, q.Get("query")+"/"+q.Get("year")+q.Get("first_air_date_year"))
	}
	return out
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestKC8EachCandidateSaysWhatItIs(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	storetest.AddItem(t, st, "other", "movie", "Another", "")
	storetest.AddItem(t, st, "show", "series", "A Show", "")
	for _, id := range []string{kcFilm, "other", "show"} { // the title itself and a series are none of the others
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES (gen_random_uuid(), $1, 'tmdb', '10')`, id)
	}
	f.details("movie/10", map[string]any{"overview": strings.Repeat("ä", 250), "poster_path": "/a.jpg"})
	found := candidatesOf(t, s, kcFilm, "", 0)
	want := fmt.Sprintf(`[{"TmdbID":10,"Title":"A Film","OriginalTitle":"Een Film","Year":2020,"Minutes":100,"Description":%q,"PosterURL":%q,"InLibrary":["other"]}]`,
		strings.Repeat("ä", 200), s.tmdb.imageBase+"/w342/a.jpg")
	if got := asJSON(t, found); got != want {
		t.Errorf("the candidates are\n%s\nwant\n%s", got, want)
	}
}

func TestKC8LeftOutItAsksForTheNameKeptAndForTheTitle(t *testing.T) {
	st, f, s := films(t)
	f.movie(12, "C Film")
	f.named["movie "+kcWord] = []int64{12}
	aFilm(t, st, kcWord, 1999)
	enrichOne(t, s, context.Background(), kcFilm)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'B Film', year = 2022 WHERE id = $1`, kcFilm)
	f.forget()
	found := candidatesOf(t, s, kcFilm, "", 0)
	if got := idsOf(found); !slices.Equal(got, []int64{12, 11}) {
		t.Errorf("found %v, want the one of the kept name and the one of the title", got)
	}
	if got, want := queries(f, "movie"), []string{kcWord + "/", kcWord + "/1999", "B Film/", "B Film/2022"}; !slices.Equal(got, want) {
		t.Errorf("asked %q, want %q", got, want)
	}
	// With a year it is the year of both.
	f.forget()
	candidatesOf(t, s, kcFilm, "", 2005)
	if got, want := queries(f, "movie"), []string{kcWord + "/", kcWord + "/2005", "B Film/", "B Film/2005"}; !slices.Equal(got, want) {
		t.Errorf("with a year asked %q, want %q", got, want)
	}
	// With words, only the words are.
	f.forget()
	if got := idsOf(candidatesOf(t, s, kcFilm, "A Film", 0)); !slices.Equal(got, []int64{10}) {
		t.Errorf("by words found %v", got)
	}
	if got, want := queries(f, "movie"), []string{"A Film/"}; !slices.Equal(got, want) {
		t.Errorf("by words asked %q, want %q", got, want)
	}
}

// The name kept is in no answer, no refusal and no log line: also where the
// search by it fails, and where the metadata service is not there.
func TestKC8TheKeptNameIsInNoAnswerRefusalOrLogLine(t *testing.T) {
	st, f, s := films(t)
	graphViews(t, st)
	aFilm(t, st, kcWord, 1999)
	f.named["movie "+kcWord] = []int64{10}
	enrichOne(t, s, context.Background(), kcFilm)
	// Its search finds a film that is called otherwise.
	f.wrong("/3/search/movie", `{"results": [{"id": 10, "title": "A Film"}]}`)
	logged := &lockedBuffer{}
	was := log.Writer()
	log.SetOutput(logged)
	defer log.SetOutput(was)
	schema := graph.MustSchema(graph.NewResolver(st, config.Config{AdminRole: "zaentrum-admin", RolesClaim: auth.DefaultRolesClaim},
		graph.Services{Enricher: s, Matches: s}))
	admin := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "a", Client: "web",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-admin"}}}})
	ask := func(when, want string) {
		answer := asJSON(t, schema.Exec(admin, `{ matchCandidates(id: "`+kcFilm+`") { tmdbId title originalTitle year minutes description posterUrl inLibrary { id title } } }`, "", nil))
		if !strings.Contains(answer, want) {
			t.Errorf("%s it answers %s, want %s", when, answer, want)
		}
		for what, text := range map[string]string{"the answer": answer, "the log": logged.String()} {
			if low := strings.ToLower(text); strings.Contains(low, kcWord) {
				t.Errorf("%s: %s holds the name kept: %s", when, what, text)
			}
		}
	}
	ask("found", `"tmdbId":10`)
	for _, status := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusNotFound} {
		f.failing("/3/search/movie", status)
		ask(fmt.Sprintf("answered %d", status), `"ENRICHMENT_UNAVAILABLE"`)
	}
	f.failing("/3/search/movie", 0)
	f.wrong("/3/search/movie", `not JSON at all`)
	ask("answered no JSON", `"ENRICHMENT_UNAVAILABLE"`)
	f.srv.Close()
	ask("not there", `"ENRICHMENT_UNAVAILABLE"`)
	if !strings.Contains(logged.String(), kcFilm) {
		t.Error("no log line says which title it was")
	}
	s.tmdb.key = func() string { return "" }
	ask("without a key", `"NO_KEY"`)
}

// The first is what identify takes, whatever order the service has them in.
func TestKC8TheFirstIsTheOneIdentifyPicks(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "Some Film", 0)
	for id, said := range map[int64][2]string{31: {"Some Film", "1980-01-01"}, 32: {"Some Film", "2010-01-01"}, 33: {"Some Film Again", "2011-01-01"}, 34: {"Elsewhere", "2010-01-01"}} {
		f.movie(id, said[0])
		f.details(fmt.Sprintf("movie/%d", id), map[string]any{"release_date": said[1]})
	}
	const page = `{"results": [{"id": 34, "title": "Elsewhere", "release_date": "2010-01-01"}, {"id": 33, "title": "Some Film Again", "release_date": "2011-01-01"},
		{"id": 31, "title": "Some Film", "release_date": "1980-01-01"}, {"id": 32, "title": "Some Film", "release_date": "2010-01-01"}]}`
	f.wrong("/3/search/movie", page)
	for _, c := range []struct {
		words string
		year  int
		want  []int64
	}{
		{"Some Film (2010)", 0, []int64{32, 34, 33, 31}}, // of a name with a year in it one alone could be the match
		{"Some Film", 2010, []int64{32, 31, 33, 34}},
		{"Some Film", 1981, []int64{31, 32, 34, 33}},
		{"Some Film", 0, []int64{31, 32, 34, 33}},
	} {
		if got := idsOf(candidatesOf(t, s, kcFilm, c.words, c.year)); !slices.Equal(got, c.want) {
			t.Errorf("%q %d: %v, want %v", c.words, c.year, got, c.want)
		}
	}
	for _, words := range []string{"Some Film (2010)", "Some Film (1981)", "Some Film"} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = NULL WHERE id = $1`, kcFilm) // identify searches by it too
		first := candidatesOf(t, s, kcFilm, words, 0)[0].TmdbID
		if status, msg, err := s.IdentifyOne(context.Background(), kcFilm, words, nil); err != nil || status != statusDone {
			t.Fatalf("identify: %s %s %v", status, msg, err)
		}
		if got := column(t, st, `SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, kcFilm); got != fmt.Sprint(first) {
			t.Errorf("%q: identify takes %s, the first candidate is %d", words, got, first)
		}
	}
}

func TestKC8ANumberFindsTheIdAndTheTitlesCalledSo(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	f.movie(1984, "Of That Id")
	f.details("movie/1984", map[string]any{"runtime": 77})
	f.movie(40, "1984")
	if got := idsOf(candidatesOf(t, s, kcFilm, " 1984 ", 0)); !slices.Equal(got, []int64{40, 1984}) {
		t.Errorf("1984 finds %v", got)
	}
	if n := len(f.calls("/3/movie/1984?")); n != 1 {
		t.Errorf("the title of the id is asked for %d times", n)
	}
	if got := idsOf(candidatesOf(t, s, kcFilm, "11", 0)); !slices.Equal(got, []int64{11}) {
		t.Errorf("11 finds %v", got)
	}
	// One no title has, one out of range, and none at all.
	for _, words := range []string{"77777", "99999999999999999999", "0", "Nothing Such"} {
		if found := candidatesOf(t, s, kcFilm, words, 0); found == nil || len(found) != 0 {
			t.Errorf("%q finds %v, want an empty list", words, found)
		}
	}
	f.failing("/3/movie/11", http.StatusInternalServerError)
	if _, err := s.MatchCandidates(context.Background(), kcFilm, "11", nil); !errors.Is(err, store.ErrEnrichmentUnavailable) {
		t.Errorf("the title of the id got no answer: %v", err)
	}
}

func TestKC8ASeriesFindsSeries(t *testing.T) {
	st, f, s := films(t)
	aScanned(t, st, kcSeries, "series", "A Show", "")
	f.movie(21, "A Show")
	f.details("tv/20", map[string]any{"original_name": "Een Show", "episode_run_time": []int{45}})
	for _, words := range []string{"", "A Show", "20"} {
		found := candidatesOf(t, s, kcSeries, words, 0)
		if len(found) != 1 || found[0].TmdbID != 20 || found[0].OriginalTitle != "Een Show" || found[0].Minutes != nil || *found[0].Year != 2021 {
			t.Errorf("%q finds %s", words, asJSON(t, found))
		}
	}
	if asked := f.calls("/3/search/movie"); len(asked) != 0 {
		t.Errorf("movies were asked for: %v", asked)
	}
}

// manyFilms makes every search answer 14 films, each of 90 minutes.
func manyFilms(f *fakeTMDB) {
	var page []map[string]any
	for id := int64(50); id < 64; id++ {
		f.movie(id, "Many Films")
		f.details(fmt.Sprintf("movie/%d", id), map[string]any{"runtime": 90})
		page = append(page, map[string]any{"id": id, "title": "Many Films"})
	}
	b, _ := json.Marshal(map[string]any{"results": page})
	f.wrong("/3/search/movie", string(b))
}

// counting is how many requests to a movie are under way at once, and were most.
type counting struct {
	next      http.RoundTripper
	now, most atomic.Int32
}

func (c *counting) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/movie/") {
		n := c.now.Add(1)
		defer c.now.Add(-1)
		for most := c.most.Load(); n > most && !c.most.CompareAndSwap(most, n); most = c.most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
	}
	return c.next.RoundTrip(r)
}

func TestKC8TenAtMostAndTheirLengthsFiveAtOnce(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	manyFilms(f)
	c := &counting{next: s.tmdb.http.Transport}
	s.tmdb.http = &http.Client{Transport: c}
	found := candidatesOf(t, s, kcFilm, "Many Films", 0)
	if got := idsOf(found); len(got) != 10 || got[0] != 50 || got[9] != 59 {
		t.Errorf("found %v", got)
	}
	for _, m := range found {
		if m.Minutes == nil || *m.Minutes != 90 {
			t.Errorf("%d has no length", m.TmdbID)
		}
	}
	if most := c.most.Load(); most != lengthsAtOnce {
		t.Errorf("%d lengths were asked for at once, want %d", most, lengthsAtOnce)
	}
}

func TestKC8ALengthThatDoesNotComeInTimeIsNull(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	manyFilms(f)
	f.failing("/3/movie/53", http.StatusInternalServerError)
	_, release := f.hold("/3/movie/51")
	defer release()
	s.lengthsWait = 700 * time.Millisecond
	began := time.Now()
	found := candidatesOf(t, s, kcFilm, "Many Films", 0)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
	for _, m := range found {
		if missing := m.TmdbID == 51 || m.TmdbID == 53; missing != (m.Minutes == nil) {
			t.Errorf("%d has the length %v", m.TmdbID, m.Minutes)
		}
	}
	if len(found) != 10 {
		t.Errorf("found %v", idsOf(found))
	}
}

// One limit holds for all that is asked: past it a search is one that got no
// answer, and a length is not known.
func TestKC8AllThatIsAskedHasOneLimit(t *testing.T) {
	if candidatesWait != 20*time.Second {
		t.Errorf("the limit is %s", candidatesWait)
	}
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	manyFilms(f)
	s.candidatesWait = time.Second
	for _, c := range []struct{ held, words string }{{"/3/search/movie", "Many Films"}, {"/3/movie/11", "11"}} {
		_, release := f.hold(c.held)
		began := time.Now()
		_, err := s.MatchCandidates(context.Background(), kcFilm, c.words, nil)
		if took := time.Since(began); !errors.Is(err, store.ErrEnrichmentUnavailable) || took > 5*time.Second {
			t.Errorf("%s held: %v after %s, want that the service is not to be asked", c.held, err, took)
		}
		release()
	}
	_, release := f.hold("/3/movie/51")
	defer release()
	began := time.Now()
	found := candidatesOf(t, s, kcFilm, "Many Films", 0)
	if took := time.Since(began); took > 4*time.Second || len(found) != 10 || found[1].TmdbID != 51 || found[1].Minutes != nil {
		t.Errorf("a length held: %s after %s", asJSON(t, found), took)
	}
}

// Of an answer 8 MiB are read: a longer one is no answer.
func TestKC8AnAnswerWithoutEndIsNone(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2020)
	page := func(length int) string {
		text := `{"results": [{"id": 10, "title": "A Film"}]}`
		return text + strings.Repeat(" ", length-len(text))
	}
	f.wrong("/3/search/movie", page(8<<20))
	if got := idsOf(candidatesOf(t, s, kcFilm, "A Film", 0)); !slices.Equal(got, []int64{10}) {
		t.Errorf("of 8 MiB: %v", got)
	}
	f.wrong("/3/search/movie", page(8<<20+1))
	if _, err := s.MatchCandidates(context.Background(), kcFilm, "A Film", nil); !errors.Is(err, store.ErrEnrichmentUnavailable) {
		t.Errorf("of a byte more: %v", err)
	}
}

// An id the service does not know is of no title: who has it is not in the
// library with it.
func TestKC8AnIdTheServiceDoesNotKnowIsOfNoTitle(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 2020)
	for _, by := range []string{store.ByDetails, store.ByDetailsUnknown} {
		storetest.AddItem(t, st, by, "movie", "Another", "")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			VALUES (gen_random_uuid(), $1, 'tmdb', '10', $1)`, by)
	}
	if got := candidatesOf(t, s, kcFilm, "A Film", 0)[0].InLibrary; !slices.Equal(got, []string{store.ByDetails}) {
		t.Errorf("in the library with it are %v", got)
	}
}

// Nothing is changed, and a title someone holds is asked for all the same.
func TestKC8LookingForCandidatesChangesAndHoldsNothing(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	was := w.now(t, id)
	ctx := context.Background()
	tx, err := w.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{`SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		`SELECT 1 FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 FOR UPDATE`,
		`SELECT 1 FROM com_nalet_katalog_matches WHERE item_id = $1 FOR UPDATE`} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			t.Fatal(err)
		}
	}
	soon, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if found, err := w.s.MatchCandidates(soon, id, "Newmark Harbour", nil); err != nil || len(found) != 1 || found[0].TmdbID != newFilm {
		t.Fatalf("found %v %v", found, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if now := w.now(t, id); now != was {
		t.Errorf("it changed:\n%s\nwas\n%s", now, was)
	}
}
