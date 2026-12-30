package tmdb

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/chaptersdb"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The chapters database's chapters, written for a title without its own, are of no
// original (migration 055): the read that had settled them of its original
// no longer says so, and the title misses its original's chapters until a
// read of it agrees.
func TestTheChaptersDatabasesChaptersAreOfNoOriginal(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/shows/search":
			fmt.Fprint(w, `[{"id": 7, "title": "First Film", "type": "movie", "year": 2020}]`)
		case "/api/chapters/by-show/7":
			fmt.Fprint(w, `[{"entries": [{"time": "00:00:00.000", "name": "Start"}, {"time": "00:10:00.000", "name": "Middle"}]}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(db.Close)
	s := newTestService(t, st, f, "en-US")
	s.ch = chaptersdb.New(config.Config{ChaptersDBEnabled: true, ChaptersDBBaseURL: db.URL})
	addTitle(t, st, film1, "movie", "First Film", 10)
	f.movie(10, "First Film")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemchapters (id, item_id, startms, endms, title, ordinal)
		VALUES ('c1', $1, 0, 5000, 'Read', 1)`, film1)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_chapterreads (item_id, state, readfrom, sourceid, rowssourceid)
		VALUES ($1, 'read', 'header', 's1', 's1')`, film1)

	enrich(t, s, film1)
	// The file's own chapters are never replaced by looked-up ones (K.C49), and
	// one nobody can tell the origin of is taken for the file's.
	if got := column(t, st, `SELECT title FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, film1); got != "Read" {
		t.Fatalf("beside the file's chapters: %s", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, film1)
	enrich(t, s, film1)

	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemchapters WHERE item_id = $1
		AND title IN ('Start', 'Middle') AND source = 'lookup'`, film1); n != 2 {
		t.Fatalf("%d of the chapters database's chapters written, want 2", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_chapterreads WHERE item_id = $1
		AND rowssourceid IS NULL`, film1); n != 1 {
		t.Error("the read still says the chapters in the catalog were read of its original")
	}
}

// A mark set by hand is its kind's mark, and a kind removed by hand has none:
// of the chapters database's chapters the one of such a kind is no mark, the
// others are.
func TestTheChaptersDatabaseAddsNoMarkOfAKindSetByHand(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/shows/search":
			fmt.Fprint(w, `[{"id": 7, "title": "First Film", "type": "movie", "year": 2020}]`)
		case "/api/chapters/by-show/7":
			fmt.Fprint(w, `[{"entries": [{"time": "00:00:00.000", "name": "Intro"}, {"time": "00:01:00.000", "name": "Middle"}, {"time": "00:05:00.000", "name": "Previously On"}, {"time": "00:10:00.000", "name": "End Credits"}]}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(db.Close)
	s := newTestService(t, st, f, "en-US")
	s.ch = chaptersdb.New(config.Config{ChaptersDBEnabled: true, ChaptersDBBaseURL: db.URL})
	addTitle(t, st, film1, "movie", "First Film", 10)
	f.movie(10, "First Film")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source)
		VALUES ('m1', $1, 'intro', 5000, 40000, 'manual')`, film1)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_removedmarks (item_id, kind) VALUES ($1, 'credits')`, film1)

	enrich(t, s, film1)

	for _, m := range []struct {
		kind, source string
		want         int
	}{{"intro", "manual", 1}, {"intro", "chaptersdb", 0}, {"credits", "chaptersdb", 0}, {"recap", "chaptersdb", 1}} {
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_mediasegments
			WHERE item_id = $1 AND kind = $2 AND source = $3`, film1, m.kind, m.source); n != m.want {
			t.Errorf("%d %s marks of source %s, want %d", n, m.kind, m.source, m.want)
		}
	}
}
