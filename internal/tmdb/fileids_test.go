package tmdb

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// kept is an event bus that takes every event.
type kept struct{}

func (kept) Enabled() bool { return true }

func (kept) Publish(_ context.Context, msgs []events.Message) []error {
	return make([]error, len(msgs))
}

// Change L.C11 of the specification, through the scanner and enrichment as they
// run together: the ids of a details file and a made-up reference database.
// newHousehold knows two films, Dark Cellar (10, from 18 years) and Happy
// Meadow (11, from 0), and finds both by their names.

func tmdbID(n string) string   { return `<uniqueid type="tmdb">` + n + `</uniqueid>` }
func imdbID11(n string) string { return `<uniqueid type="imdb">` + n + `</uniqueid>` }
func tvdbID11(n string) string { return `<uniqueid type="tvdb">` + n + `</uniqueid>` }

func nfo(ids ...string) string { return "<movie>" + strings.Join(ids, "") + "</movie>" }

// noAsk fails where a scan asked enrichment for a title again.
func (h *household) noAsk(t *testing.T) {
	t.Helper()
	select {
	case id := <-h.asked:
		t.Errorf("enrichment was asked again for %s", id)
	case <-time.After(300 * time.Millisecond):
	}
}

// searched is how often the reference database was searched by a name since
// the last forget.
func (h *household) searched() int { return len(h.db.calls("/3/search/")) }

func (h *household) step(t *testing.T, id string) string {
	t.Helper()
	return column(t, h.st, `SELECT status FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tmdb'`, id)
}

// said is what the title's tmdb step says, "-" for nothing.
func (h *household) said(t *testing.T, id string) string {
	t.Helper()
	return column(t, h.st, `SELECT COALESCE(error, '-') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tmdb'`, id)
}

// says fails unless what the title's step says has each of the parts in it.
func (h *household) says(t *testing.T, id string, parts ...string) {
	t.Helper()
	got := h.said(t, id)
	for _, part := range parts {
		if !strings.Contains(got, part) {
			t.Errorf("its step says %q, want %q in it", got, part)
		}
	}
}

func (h *household) match(t *testing.T, id string) string {
	t.Helper()
	m, err := h.st.MatchesOf(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return m[id]
}

// filmFound scans the film with nothing beside it and has it matched by its
// name, which TMDB says is tt0000010.
func filmFound(t *testing.T) (*household, string) {
	t.Helper()
	h := newHousehold(t, config.Config{})
	h.db.details("movie/10", map[string]any{"imdb_id": "tt0000010", "genres": []string{"Cellars"}})
	h.db.details("movie/11", map[string]any{"imdb_id": "tt0000011", "genres": []string{"Meadows"}})
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want {
		t.Fatalf("found by its name: %q, want %q", got, want)
	}
	h.db.forget()
	return h, id
}

func TestLC11ATMDBIDIsTheMatch(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	// A scan writes no id: the look-up does, once TMDB answered for it.
	if got := idsBy(t, h.st, id); got != "" {
		t.Errorf("after the scan: %q, want none", got)
	}
	sources, err := h.st.FieldSourcesOf(context.Background(), id)
	if err != nil || sources[details.Title] != store.SourceFileName {
		t.Errorf("before its match its title reads %q (%v), want %q", sources[details.Title], err, store.SourceFileName)
	}
	h.enrich(t, id)
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Matched"; got != want {
		t.Errorf("is %q, want %q", got, want)
	}
	if got, want := idsBy(t, h.st, id), "tmdb 11 details"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
	if n := h.searched(); n != 0 {
		t.Errorf("searched by its name %d times", n)
	}
}

func TestLC11AnIMDbOrTVDBIDIsAskedFor(t *testing.T) {
	for name, c := range map[string]struct{ file, found, ids string }{
		"imdb": {imdbID11("tt0000011"), "movie imdb_id tt0000011", "imdb tt0000011 details | tmdb 11 details"},
		"tvdb": {tvdbID11("7011"), "movie tvdb_id 7011", "tmdb 11 details | tvdb 7011 details"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.db.found[c.found] = 11
			h.put(t, cellarMKV, "video")
			h.put(t, cellarNFO, nfo(c.file))
			h.scanAll(t)
			id := h.item(t, cellarMKV)
			h.enrich(t, id)
			if got := idsBy(t, h.st, id); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
			if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Matched"; got != want {
				t.Errorf("is %q, want %q", got, want)
			}
			if n := h.searched(); n != 0 {
				t.Errorf("searched by its name %d times", n)
			}
		})
	}
}

// An id nobody knows leaves the title the file's details, and not found; it is
// matched once the database knows it.
func TestLC11AnIDNobodyKnowsIsNotFound(t *testing.T) {
	for name, c := range map[string]struct {
		file  string
		known func(h *household)
	}{
		"imdb": {imdbID11("tt0000404"), func(h *household) { h.db.found["movie imdb_id tt0000404"] = 11 }},
		"tmdb": {tmdbID("404"), func(h *household) { h.db.movie(404, "Found Later") }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.put(t, cellarMKV, "video")
			h.put(t, cellarNFO, "<movie><title>The Cellar</title><plot>Its own</plot>"+c.file+"</movie>")
			h.scanAll(t)
			id := h.item(t, cellarMKV)
			for range 2 {
				h.enrich(t, id)
				if got, want := h.step(t, id), "skipped"; got != want {
					t.Errorf("its step %q, want %q", got, want)
				}
			}
			if got, want := h.match(t, id), store.MatchNotMatched; got != want {
				t.Errorf("its match %q, want %q", got, want)
			}
			if got, want := textsOf(t, h.st, id), "The Cellar|Its own"; got != want {
				t.Errorf("its texts %q, want %q", got, want)
			}
			if n := h.searched(); n != 0 {
				t.Errorf("searched by its name %d times", n)
			}
			c.known(h)
			h.enrich(t, id)
			if got, want := h.match(t, id), store.MatchMatched; got != want || h.step(t, id) != "done" {
				t.Errorf("once known: %q %q, want %q done", got, h.step(t, id), want)
			}
		})
	}
}

// No answer is not "not found": the look-up failed, the match stays, and the
// next one asks again.
func TestLC11NoAnswerIsAskedAgain(t *testing.T) {
	t.Run("a new title", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		h.db.found["movie imdb_id tt0000011"] = 11
		h.db.failing("/3/find/tt0000011", 500)
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		h.enrich(t, id)
		if got := h.step(t, id); got != "failed" || h.searched() != 0 {
			t.Errorf("without an answer: %q, %d searches", got, h.searched())
		}
		delete(h.db.fail, "/3/find/tt0000011")
		h.enrich(t, id)
		if got, want := idsBy(t, h.st, id), "imdb tt0000011 details | tmdb 11 details"; got != want {
			t.Errorf("answered: %q, want %q", got, want)
		}
	})
	t.Run("a matched title", func(t *testing.T) {
		h, id := filmFound(t)
		h.db.found["movie imdb_id tt0000011"] = 11
		h.db.failing("/3/find/tt0000011", 500)
		h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want || h.step(t, id) != "failed" {
			t.Errorf("without an answer: %q %q, want %q failed", got, h.step(t, id), want)
		}
		delete(h.db.fail, "/3/find/tt0000011")
		h.enrich(t, id)
		if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Meadows"; got != want {
			t.Errorf("answered: %q, want %q", got, want)
		}
	})
}

// An id that differs from the match replaces it, and what the old match left.
// What an admin set by hand stays.
func TestLC11AnIDThatDiffersReplacesTheMatch(t *testing.T) {
	for name, file := range map[string]string{"tmdb": tmdbID("11"), "imdb": imdbID11("tt0000011")} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.db.found["movie imdb_id tt0000011"] = 11
			said := "Mine"
			h.update(t, id, store.ItemWrite{Description: &said})
			h.put(t, cellarNFO, nfo(file))
			h.scanAll(t)
			h.enrichAsked(t, 1)
			if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Meadows"; got != want {
				t.Errorf("is %q, want %q", got, want)
			}
			if got, want := textsOf(t, h.st, id), "Happy Meadow|Mine"; got != want {
				t.Errorf("its texts %q, want %q", got, want)
			}
			if got, want := idsBy(t, h.st, id), "imdb tt0000011 "; !strings.HasPrefix(got, want) || !strings.Contains(got, "tmdb 11 details") {
				t.Errorf("its ids: %q", got)
			}
			if n := h.searched(); n != 0 {
				t.Errorf("searched by its name %d times", n)
			}
		})
	}
}

// Where the database knows nothing of the other id, nothing of the match
// changes, and the title's step says which id of which file was not found.
func TestLC11AnUnknownIDThatDiffersChangesNothing(t *testing.T) {
	for name, c := range map[string]struct{ file, said string }{
		"tmdb": {tmdbID("404"), "the TMDB id 404 of "},
		"imdb": {imdbID11("tt0000404"), "the IMDb id tt0000404 of "},
		"tvdb": {tvdbID11("404"), "the TheTVDB id 404 of "},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.put(t, cellarNFO, "<movie><title>The Cellar</title>"+c.file+"</movie>")
			h.scanAll(t)
			h.enrichAsked(t, 1)
			if got, want := textsOf(t, h.st, id), "The Cellar|About Dark Cellar"; got != want {
				t.Errorf("its texts %q, want %q", got, want)
			}
			if got := h.match(t, id); got != store.MatchMatched || h.step(t, id) != "done" {
				t.Errorf("its match %q, its step %q", got, h.step(t, id))
			}
			if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want {
				t.Errorf("its ids %q, want %q", got, want)
			}
			if got := column(t, h.st, `SELECT COALESCE(min_age::text, '-') FROM com_nalet_katalog_items WHERE id = $1`, id); got != "18" {
				t.Errorf("its age: %q", got)
			}
			if got := genresOf(t, h.st, id); got != "Cellars" {
				t.Errorf("its genres: %q", got)
			}
			if n := h.searched(); n != 0 {
				t.Errorf("searched by its name %d times", n)
			}
			h.says(t, id, c.said+filepath.Join(h.root, cellarNFO), "the match stays")
		})
	}
}

// An id the database answers for takes the old match's place with the texts of
// what it names: until then nothing of the old one goes.
func TestLC11NothingGoesBeforeTheAnswer(t *testing.T) {
	const old = "Dark Cellar|dark cellar|2020|10|18 / Cellars"
	for name, path := range map[string]string{"the look-up by the id": "/3/find/tt0000011", "the match read": "/3/movie/11"} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.db.found["movie imdb_id tt0000011"] = 11
			h.db.failing(path, 500)
			h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
			h.scanAll(t)
			h.enrichAsked(t, 1)
			if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want || h.step(t, id) != "failed" {
				t.Errorf("without an answer: %q %q, want %q failed", got, h.step(t, id), want)
			}
			if got := h.is(t, id); got != old {
				t.Errorf("without an answer is %q, want %q", got, old)
			}
			delete(h.db.fail, path)
			h.enrich(t, id)
			if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Meadows"; got != want {
				t.Errorf("answered: %q, want %q", got, want)
			}
			if got, want := column(t, h.st, `SELECT concat_ws('|', rematch::text, description) FROM com_nalet_katalog_items WHERE id = $1`, id),
				"false|About Happy Meadow"; got != want {
				t.Errorf("answered: %q, want %q", got, want)
			}
		})
	}
}

// Stopped between the scan and the answer, the step is one the ordinary retry
// takes up: it waits as one that was sent again, and the sweep takes it for
// failed once nothing was heard of it.
func TestLC11AStepLeftByAStopIsRetried(t *testing.T) {
	h, id := filmFound(t)
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	<-h.asked // the service stops before it looks the title up
	if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
	storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET dispatchedat = dispatchedat - interval '1 day'
		WHERE item_id = $1 AND step = 'tmdb' AND status = 'pending'`, id)
	sweep := retry.New(h.st, processing.DefaultPolicy(), kept{}, time.Minute)
	if _, _, err := sweep.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, want := h.step(t, id), "failed"; got != want {
		t.Fatalf("its step %q, want %q", got, want)
	}
	storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now() - interval '1 second'
		WHERE item_id = $1 AND step = 'tmdb'`, id)
	if _, sent, err := sweep.Sweep(context.Background()); err != nil || sent != 1 {
		t.Fatalf("sent %d again: %v", sent, err)
	}
	if status, _, err := h.s.EnrichDiscovered(context.Background(), id, "retry"); err != nil || status != statusDone {
		t.Fatalf("the retry: %q %v", status, err)
	}
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Meadows"; got != want {
		t.Errorf("is %q, want %q", got, want)
	}
}

// An id that is the match's asks nothing and matches nothing again.
func TestLC11TheSameIDChangesNothing(t *testing.T) {
	h, id := filmFound(t)
	h.put(t, cellarNFO, nfo(imdbID11("tt0000010")))
	h.scanAll(t)
	h.noAsk(t)
	if got, want := idsBy(t, h.st, id), "imdb tt0000010 details | tmdb 10 details"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
	h.enrich(t, id)
	if n := len(h.db.calls("/3/find/")) + h.searched(); n != 0 {
		t.Errorf("asked %d times", n)
	}
	if got, want := h.step(t, id), "done"; got != want {
		t.Errorf("its step %q, want %q", got, want)
	}
}

// An IMDb id the match does not hold is asked for: the same title stays as it
// is; where nothing tells it is another's, too.
func TestLC11AnIDTheMatchDoesNotHoldIsAskedFor(t *testing.T) {
	for name, found := range map[string]int64{"names the match": 10, "nothing knows it": 0} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.db.found["movie tvdb_id 7010"] = found
			h.put(t, cellarNFO, nfo(tvdbID11("7010")))
			h.scanAll(t)
			h.enrichAsked(t, 1)
			want := "imdb tt0000010 file | tmdb 10 file"
			if found != 0 {
				want = "imdb tt0000010 file | tmdb 10 details | tvdb 7010 details"
			}
			if got := idsBy(t, h.st, id); got != want {
				t.Errorf("its ids %q, want %q", got, want)
			}
			if got, want := h.is(t, id), "Dark Cellar|dark cellar|2020|10|18 / Cellars"; got != want {
				t.Errorf("is %q, want %q", got, want)
			}
		})
	}
}

// A file read again with the same ids, or not at all, matches nothing again;
// one whose id goes back and forth does once for each change.
func TestLC11AScanMatchesAgainOnlyForAnotherID(t *testing.T) {
	h, id := filmFound(t)
	for i, c := range []struct{ id, match, more string }{
		{"11", "11", ""}, {"10", "10", "<plot>x</plot>"}, {"11", "11", "<plot>xx</plot>"},
	} {
		h.put(t, cellarNFO, nfo(tmdbID(c.id), c.more))
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got := column(t, h.st, `SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id); got != c.match {
			t.Fatalf("change %d: matched to %s, want %s", i, got, c.match)
		}
		h.scanAll(t)
		h.noAsk(t)
	}
	// Written again, with the same id.
	h.put(t, cellarNFO, nfo(tmdbID("11"), "<plot>once more, and longer</plot>"))
	h.scanAll(t)
	h.noAsk(t)
}

// A title matched by hand is never moved, nor one whose match nobody can tell
// the maker of.
func TestLC11AMatchByHandStays(t *testing.T) {
	for name, c := range map[string]struct {
		make func(t *testing.T, h *household, id string)
		ids  string
	}{
		"by id": {func(t *testing.T, h *household, id string) { identify(t, h.s, id, 10) },
			"imdb tt0000010 | tmdb 10 person"},
		"by words": {func(t *testing.T, h *household, id string) {
			if _, _, err := h.s.IdentifyOne(context.Background(), id, "Dark Cellar", nil); err != nil {
				t.Fatal(err)
			}
		}, "imdb tt0000010 | tmdb 10 person"},
		"of before the mark": {func(t *testing.T, h *household, id string) {
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemexternalids SET setby = NULL WHERE item_id = $1`, id)
		}, "imdb tt0000010 | tmdb 10"},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			c.make(t, h, id)
			for _, file := range []string{tmdbID("11"), imdbID11("tt0000011")} {
				h.db.found["movie imdb_id tt0000011"] = 11
				h.put(t, cellarNFO, nfo(file))
				h.scanAll(t)
				h.noAsk(t)
				h.enrich(t, id)
				if got := idsBy(t, h.st, id); got != c.ids {
					t.Errorf("its ids %q, want %q", got, c.ids)
				}
				if got, want := h.is(t, id), "Dark Cellar|dark cellar|2020|10|18 / Cellars"; got != want {
					t.Errorf("is %q, want %q", got, want)
				}
			}
		})
	}
}

// A match by hand is the person's, also of a title whose file gives an id, by
// an id as by words.
func TestLC11AMatchByHandWinsOverTheFilesID(t *testing.T) {
	for name, words := range map[string]string{"by id": "", "by words": "Dark Cellar"} {
		t.Run(name, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.put(t, cellarMKV, "video")
			h.put(t, cellarNFO, nfo(tmdbID("11")))
			h.scanAll(t)
			id := h.item(t, cellarMKV)
			h.enrich(t, id)
			if words == "" {
				identify(t, h.s, id, 10)
			} else if _, _, err := h.s.IdentifyOne(context.Background(), id, words, nil); err != nil {
				t.Fatal(err)
			}
			h.put(t, cellarNFO, nfo(tmdbID("11"), "<plot>changed</plot>"))
			h.scanAll(t)
			h.enrich(t, id)
			if got, want := idsBy(t, h.st, id), "tmdb 10 person"; got != want {
				t.Errorf("its ids %q, want %q", got, want)
			}
		})
	}
	// Words that find nothing are not answered by the file's id, and change nothing (K.C49).
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	status, _, err := h.s.IdentifyOne(context.Background(), id, "No Such Film", nil)
	if err != nil || status != statusNotFound || idsBy(t, h.st, id) != "tmdb 11 details" {
		t.Errorf("words that find nothing: %q %v, ids %q", status, err, idsBy(t, h.st, id))
	}
}

// The ids a file gives stay where the match names others.
func TestLC11TheFilesIDsStayBesideTheMatchs(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.db.details("movie/11", map[string]any{"imdb_id": "tt0000011"})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11"), imdbID11("tt0000099")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "imdb tt0000099 details | tmdb 11 details"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// A series' IMDb id beside a film leaves the film's match.
func TestLC11ASeriesIDBesideAFilmLeavesItsMatch(t *testing.T) {
	h, id := filmFound(t)
	h.db.found["tv imdb_id tt0000020"] = 20
	h.put(t, cellarNFO, nfo(imdbID11("tt0000020")))
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// A locked title takes no id of a file, also with a field given back, which a
// scan reads the file for.
func TestLC11ALockedTitleTakesNoID(t *testing.T) {
	for _, name := range []string{"locked", "a field given back"} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			yes := true
			h.update(t, id, store.ItemWrite{MetadataLocked: &yes})
			if name != "locked" {
				of, err := store.MatchOf(context.Background(), h.st.Pool(), id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.WriteFields(context.Background(), id, store.FieldsWrite{Back: []string{details.Genres}}, true,
					store.NameFields{}, &store.MatchFields{Of: of, Genres: []string{"Cellars"}}); err != nil {
					t.Fatal(err)
				}
			}
			h.put(t, cellarNFO, nfo(tmdbID("11")))
			h.scanAll(t)
			h.noAsk(t)
			h.enrich(t, id)
			if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want {
				t.Errorf("its ids %q, want %q", got, want)
			}
			// Nothing is asked about an id it does not take.
			if asked := h.db.calls("/3/movie/11?"); len(asked) != 0 || h.step(t, id) == "failed" {
				t.Errorf("asked %v, step %q", asked, h.step(t, id))
			}
		})
	}
}

// Locked and never matched, a title whose file gives an id is not searched by
// its name either.
func TestLC11ALockedTitleIsNotSearchedByName(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	yes := true
	h.update(t, id, store.ItemWrite{MetadataLocked: &yes})
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	h.enrich(t, id)
	if got := idsBy(t, h.st, id); got != "" || h.searched() != 0 {
		t.Errorf("its ids %q, %d searches", got, h.searched())
	}
}

// With scan.sidecars off no id is taken, and a title is searched as before.
func TestLC11WithSidecarsOffNothingHappens(t *testing.T) {
	h := newHousehold(t, config.Config{})
	if _, err := h.st.SetSettingByKey(context.Background(), "scan.sidecars", "off"); err != nil {
		t.Fatal(err)
	}
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "tmdb 10 file"; got != want || h.searched() == 0 {
		t.Errorf("its ids %q, %d searches, want %q", got, h.searched(), want)
	}
}

// Turned off after a file gave an id, the ids are followed no more: what the
// catalog recorded of the file changes nothing.
func TestLC11TurnedOffTheFilesIDsAreLeft(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(imdbID11("tt0000404")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got := h.step(t, id); got != "skipped" {
		t.Fatalf("its step %q", got)
	}
	if _, err := h.st.SetSettingByKey(context.Background(), "scan.sidecars", "off"); err != nil {
		t.Fatal(err)
	}
	h.enrich(t, id)
	if got := idsBy(t, h.st, id); !strings.Contains(got, "tmdb 10 file") || h.step(t, id) != "done" {
		t.Errorf("its ids %q, its step %q", got, h.step(t, id))
	}
}

// A file that breaks or goes keeps what it gave: the title stays matched by it,
// and one not found is still not searched by its name.
func TestLC11AFileThatBreaksOrGoesKeepsItsID(t *testing.T) {
	for name, c := range map[string]struct{ file, ids string }{
		"known":   {tmdbID("11"), "tmdb 11 details"},
		"unknown": {imdbID11("tt0000404"), "imdb tt0000404 details-unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.put(t, cellarMKV, "video")
			h.put(t, cellarNFO, nfo(c.file))
			h.scanAll(t)
			id := h.item(t, cellarMKV)
			h.enrich(t, id)
			for _, then := range []func(){
				func() { h.put(t, cellarNFO, "<movie><broken") },
				func() { h.remove(t, cellarNFO) },
			} {
				then()
				h.scanAll(t)
				h.enrich(t, id)
				if got := idsBy(t, h.st, id); got != c.ids || h.searched() != 0 {
					t.Errorf("its ids %q, %d searches, want %q", got, h.searched(), c.ids)
				}
			}
		})
	}
}

// Without a key nothing can be asked: the match stays as it is, and the step
// waits for the look-up.
func TestLC11WithoutAKeyTheStepWaits(t *testing.T) {
	h, id := filmFound(t)
	key := h.s.tmdb.key
	h.s.tmdb.key = func() string { return "" }
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 file"; got != want || h.step(t, id) != "pending" {
		t.Errorf("its ids %q, its step %q, want %q pending", got, h.step(t, id), want)
	}
	h.s.tmdb.key = key
	h.enrich(t, id)
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Meadows"; got != want {
		t.Errorf("with a key: %q, want %q", got, want)
	}
}

// A file read while its title is searched by name has the last word.
func TestLC11AnIDReadWhileTheTitleIsSearchedSettlesIt(t *testing.T) {
	const meadow = "Happy Meadow|happy meadow|2020|11|0 / Matched"
	for name, c := range map[string]struct{ at, imdb, ids string }{
		"searched":       {"/3/search/movie", "tt0000011", "imdb tt0000011 details | tmdb 11 details"},
		"its match read": {"/3/movie/10", "tt0000011", "imdb tt0000011 details | tmdb 11 details"},
		// The name's answer is not taken beside an id nobody knows.
		"searched, an id nobody knows": {"/3/search/movie", "tt0000404", "imdb tt0000404 details-unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.db.found["movie imdb_id tt0000011"] = 11
			h.put(t, cellarMKV, "video")
			h.scanAll(t)
			id := h.item(t, cellarMKV)
			arrived, release := h.db.hold(c.at)
			defer release()
			done := make(chan struct{})
			go func() {
				defer close(done)
				if _, _, err := h.s.EnrichOne(context.Background(), id); err != nil {
					t.Error(err)
				}
			}()
			<-arrived
			h.put(t, cellarNFO, nfo(imdbID11(c.imdb)))
			h.scanAll(t)
			release()
			<-done
			if got := idsBy(t, h.st, id); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
			if c.imdb == "tt0000404" {
				if got := h.match(t, id); got != store.MatchNotMatched {
					t.Errorf("its match %q", got)
				}
			} else if got := h.is(t, id); got != meadow {
				t.Errorf("is %q, want %q", got, meadow)
			}
		})
	}
}

// Shows: ids of another kind change nothing, and two shows stay two.
const (
	lane  = "series/Amber Lane/"
	court = "series/Birch Court/"
)

func twoShows(t *testing.T) (*household, string, string) {
	t.Helper()
	h := newHousehold(t, config.Config{})
	h.db.tv(20, "Amber Lane")
	h.db.tv(21, "Birch Court")
	h.db.episode(20, 1, 1, 2001, "The Lane", "")
	h.db.episode(21, 1, 1, 2101, "The Court", "")
	h.put(t, lane+"Season 1/Amber Lane S01E01.mkv", "a")
	h.put(t, court+"Season 1/Birch Court S01E01.mkv", "b")
	h.scanAll(t)
	series := func(path string) string {
		return column(t, h.st, `SELECT parent_id FROM com_nalet_katalog_items WHERE id = $1`, h.item(t, path))
	}
	a, b := series(lane+"Season 1/Amber Lane S01E01.mkv"), series(court+"Season 1/Birch Court S01E01.mkv")
	return h, a, b
}

func TestLC11AnIDOfAnotherKindChangesNothing(t *testing.T) {
	h, a, b := twoShows(t)
	h.db.found["movie imdb_id tt0000011"] = 11
	h.enrich(t, a)
	for _, show := range []string{lane, court} {
		h.put(t, show+"tvshow.nfo", "<tvshow>"+imdbID11("tt0000011")+"</tvshow>")
	}
	h.db.forget()
	h.scanAll(t)
	h.enrichAsked(t, 1) // the matched show; the other was not looked up yet
	if got, want := idsBy(t, h.st, a), "tmdb 20 file"; got != want {
		t.Errorf("the matched show: %q, want %q", got, want)
	}
	h.says(t, a, "the IMDb id tt0000011 of ", "is a film's, not a series'")
	h.enrich(t, b)
	if got := idsBy(t, h.st, b); got != "" || h.step(t, b) != "skipped" || h.searched() != 0 {
		t.Errorf("the other show: %q, %q, %d searches", got, h.step(t, b), h.searched())
	}
}

func TestLC11AShowsIDTwiceMakesNoShowsOne(t *testing.T) {
	h, a, b := twoShows(t)
	h.enrich(t, a)
	h.enrich(t, b)
	h.put(t, court+"tvshow.nfo", "<tvshow>"+tmdbID("20")+"</tvshow>")
	h.scanAll(t)
	h.enrichAsked(t, 1)
	// The id another show has is never a second one's.
	if got, want := idsBy(t, h.st, b), "tmdb 21 file"; got != want {
		t.Errorf("the show with the file: %q, want %q", got, want)
	}
	h.says(t, b, "the TMDB id 20 of ", "is item "+a+"'s", "the match stays")
	h.put(t, lane+"Season 1/Amber Lane S01E02.mkv", "c")
	h.put(t, court+"Season 1/Birch Court S01E02.mkv", "d")
	h.scanAll(t)
	if got, want := h.shows(t), "amber lane|2, birch court|2"; got != want {
		t.Errorf("shows %q, want %q", got, want)
	}
}

// An episode's file gives the episode's own ids, which its series' match leaves.
func TestLC11AnEpisodesIDsAreItsOwn(t *testing.T) {
	h, a, _ := twoShows(t)
	const e1 = lane + "Season 1/Amber Lane S01E01"
	h.put(t, e1+".nfo", "<episodedetails>"+tmdbID("555")+imdbID11("tt0000555")+"</episodedetails>")
	h.scanAll(t)
	h.noAsk(t)
	e := h.item(t, e1+".mkv")
	const want = "imdb tt0000555 details | tmdb-episode 555 details"
	if got := idsBy(t, h.st, e); got != want {
		t.Errorf("the episode: %q, want %q", got, want)
	}
	h.enrich(t, a)
	h.enrich(t, e)
	if got := idsBy(t, h.st, e); got != want {
		t.Errorf("after its series' match: %q, want %q", got, want)
	}
	if got, want := idsBy(t, h.st, a), "tmdb 20 file"; got != want {
		t.Errorf("the series: %q, want %q", got, want)
	}
	// An episode is never looked up by its file's ids, and another's id is not
	// its own.
	h.put(t, e1+".nfo", "<episodedetails>"+tmdbID("555")+imdbID11("tt0000556")+"</episodedetails>")
	const e2 = court + "Season 1/Birch Court S01E01"
	h.put(t, e2+".nfo", "<episodedetails>"+tmdbID("555")+"</episodedetails>")
	h.scanAll(t)
	h.noAsk(t)
	if got, want := idsBy(t, h.st, e), "imdb tt0000556 details | tmdb-episode 555 details"; got != want {
		t.Errorf("the episode's new id: %q, want %q", got, want)
	}
	if got := idsBy(t, h.st, h.item(t, e2+".mkv")); got != "" {
		t.Errorf("another episode's id: %q", got)
	}
}

// A show matched again by another id has its episodes matched again.
func TestLC11AShowMatchedAgainHasItsEpisodesMatched(t *testing.T) {
	h, a, _ := twoShows(t)
	h.enrich(t, a)
	h.put(t, lane+"tvshow.nfo", "<tvshow>"+tmdbID("21")+"</tvshow>")
	h.scanAll(t)
	h.enrichAsked(t, 1)
	got := column(t, h.st, `SELECT concat_ws('|', s.title, e.title) FROM com_nalet_katalog_items s
		JOIN com_nalet_katalog_items e ON e.parent_id = s.id WHERE s.id = $1`, a)
	if want := "Birch Court|The Court"; got != want {
		t.Errorf("is %q, want %q", got, want)
	}
}

// A file's id wins over one a title was handed over with, as a file does.
func TestLC11AFilesIDReplacesAHandedOverOne(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	handOver(t, h.st, id, "tmdb", "10")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "tmdb 11 details"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// Giving a field back asks by the file's id, and by nothing where TMDB knows
// none of it.
func TestLC11AFieldGivenBackAsksByTheFilesID(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	m, err := h.s.EnrichedFields(context.Background(), id, []string{details.Description})
	if err != nil || m.Description != "" {
		t.Errorf("unknown: %q %v", m.Description, err)
	}
	h.db.found["movie imdb_id tt0000011"] = 11
	m, err = h.s.EnrichedFields(context.Background(), id, []string{details.Description})
	if err != nil || m.Description != "About Happy Meadow" {
		t.Errorf("known: %q %v", m.Description, err)
	}
}
