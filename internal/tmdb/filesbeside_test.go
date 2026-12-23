package tmdb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification, through the scanner and enrichment as they
// run together: a made-up household's folders, a scan of them, and a made-up
// reference database that knows its films and shows by name. Two films differ
// in the age they are for.

const (
	cellarID, meadowID = 10, 11
	cellarAge          = "18"
)

// askedAgain takes the titles a scan asks enrichment for again, for the test to
// hand them to the service itself.
type askedAgain chan struct {
	id     string
	genres bool
}

func (a askedAgain) EnrichAfterFile(_ context.Context, id string, genres bool) {
	a <- struct {
		id     string
		genres bool
	}{id, genres}
}

type household struct {
	st    *store.Store
	db    *fakeTMDB
	s     *Service
	scan  *scanner.Scanner
	asked askedAgain
	root  string
}

func newHousehold(t *testing.T, cfg config.Config) *household {
	t.Helper()
	st := storetest.Open(t)
	db := newFakeTMDB(t)
	db.searches = true
	for id, title := range map[int64]string{cellarID: "Dark Cellar", meadowID: "Happy Meadow"} {
		db.movie(id, title)
		db.details("movie/"+itoa(id), map[string]any{"genres": []string{"Matched"}, "vote_average": 6.0})
	}
	db.certify("movie/10", []byte(`{"results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "`+cellarAge+`", "type": 3}]}]}`))
	db.certify("movie/11", []byte(`{"results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "0", "type": 3}]}]}`))
	cfg.TMDBLanguage = "en"
	h := &household{st: st, db: db, s: newTestServiceWith(t, st, db, cfg), asked: make(askedAgain, 100), root: t.TempDir()}
	h.scan = scanner.New(st, config.Config{NFSRoot: h.root}, processing.New(st.Pool()), nil).WithEnrichment(h.asked)
	t.Cleanup(func() { h.scan.Stop(5 * time.Second) })
	return h
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func (h *household) put(t *testing.T, rel, content string) {
	t.Helper()
	p := filepath.Join(h.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *household) remove(t *testing.T, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(h.root, rel)); err != nil {
		t.Fatal(err)
	}
}

// scanAll scans the household's folders and waits for the scans to end.
func (h *household) scanAll(t *testing.T) {
	t.Helper()
	if _, err := h.scan.Trigger(context.Background(), "nfs", model.ScanByAdmin("anna")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); storetest.Count(t, h.st,
		`SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status IN ('queued', 'running')`) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the scan did not end")
		}
	}
}

// enrichAsked hands the service the n titles the last scan asks it for again.
func (h *household) enrichAsked(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case a := <-h.asked:
			h.s.EnrichAfterFile(context.Background(), a.id, a.genres)
		case <-time.After(10 * time.Second):
			t.Fatal("enrichment was not asked again")
		}
	}
}

func (h *household) item(t *testing.T, rel string) string {
	t.Helper()
	return column(t, h.st, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1`, filepath.Join(h.root, rel))
}

// is is what a title holds: "title|sort title|year|TMDB id|least age|genres".
func (h *household) is(t *testing.T, id string) string {
	t.Helper()
	return column(t, h.st, `SELECT concat_ws('|', title, sorttitle, COALESCE(year::text, '-'),
			COALESCE((SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = i.id AND source = 'tmdb'), '-'),
			COALESCE(min_age::text, '-')) FROM com_nalet_katalog_items i WHERE id = $1`, id) + " / " + genresOf(t, h.st, id)
}

func (h *household) enrich(t *testing.T, id string) {
	t.Helper()
	if _, _, err := h.s.EnrichOne(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

func (h *household) update(t *testing.T, id string, w store.ItemWrite) {
	t.Helper()
	if _, err := h.st.UpdateItem(context.Background(), id, w); err != nil {
		t.Fatal(err)
	}
}

func movieFile(title, more string) string {
	return "<movie><title>" + title + "</title>" + more + "</movie>"
}

const (
	cellar    = "Dark Cellar (2020)/Dark Cellar (2020)"
	cellarMKV = cellar + ".mkv"
	cellarNFO = cellar + ".nfo"
	wrong     = "<movie><title>Happy Meadow</title><year>1999</year><genre>Family</genre></movie>"
)

// A file cannot say which film a title is, and so not what age it is for:
// enrichment searches by the scanner's name, for a new title, one it did not
// match before, one whose file is put right, and one whose file is deleted.
func TestLC9AFilesNameChoosesNoFilm(t *testing.T) {
	t.Run("a new title", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, wrong)
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		h.enrich(t, id)
		if got, want := h.is(t, id), "Happy Meadow|happy meadow|1999|10|18 / Family"; got != want {
			t.Fatalf("is %q, want %q", got, want)
		}
		// Put right, it is the same film still: the year and the genre the
		// wrong file gave go.
		h.put(t, cellarNFO, movieFile("The Cellar", ""))
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got, want := h.is(t, id), "The Cellar|the cellar|2020|10|18 / Matched"; got != want {
			t.Errorf("put right: %q, want %q", got, want)
		}
	})
	t.Run("a title enrichment did not match", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		const harbor = "Quiet Harbor (2015)/Quiet Harbor (2015)"
		h.put(t, harbor+".mkv", "video")
		h.scanAll(t)
		id := h.item(t, harbor+".mkv")
		h.enrich(t, id)
		h.put(t, harbor+".nfo", wrong)
		h.scanAll(t)
		h.enrich(t, id)
		if got, want := h.is(t, id), "Happy Meadow|happy meadow|1999|-|- / Family"; got != want {
			t.Errorf("with a wrong file: %q, want %q", got, want)
		}
		rows, err := h.s.pendingQueue(context.Background(), 10, "movie")
		if err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE item_id = $1 AND step = 'tmdb'`, id)
		if rows, err = h.s.pendingQueue(context.Background(), 10, "movie"); err != nil || len(rows) != 1 ||
			rows[0].title != "Quiet Harbor" || rows[0].year == nil || *rows[0].year != 2015 {
			t.Errorf("the sweep searches %+v %v, want Quiet Harbor of 2015", rows, err)
		}
		// Identified again without a title, too.
		if _, _, err := h.s.IdentifyOne(context.Background(), id, "", nil); err != nil {
			t.Fatal(err)
		}
		if got, want := h.is(t, id), "Happy Meadow|happy meadow|1999|-|- / Family"; got != want {
			t.Errorf("identified again: %q, want %q", got, want)
		}
		// The file goes: the title and year the scanner read are back, and
		// enrichment is asked. The genre stays: nothing knows the title.
		h.remove(t, harbor+".nfo")
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got, want := h.is(t, id), "Quiet Harbor|quiet harbor|2015|-|- / Family"; got != want {
			t.Errorf("the file gone: %q, want %q", got, want)
		}
	})
	t.Run("a wrong file deleted", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, wrong)
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		// Enrichment first meets the title once the file is gone again.
		h.remove(t, cellarNFO)
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got, want := h.is(t, id), "Dark Cellar|dark cellar|2020|10|18 / Matched"; got != want {
			t.Errorf("is %q, want %q", got, want)
		}
	})
}

// A details file that names another show does not make the two one, and a
// series keeps being found by the name it was made under.
func TestLC9ATvshowFileMergesNoShows(t *testing.T) {
	const amber, birch = "series/Amber Lane/", "series/Birch Court/"
	shows := func(t *testing.T, h *household) string {
		return column(t, h.st, `SELECT string_agg(concat_ws('|', s.title, COALESCE(s.scantitle, '-'),
				(SELECT count(*) FROM com_nalet_katalog_items e WHERE e.parent_id = s.id)::text), ', ' ORDER BY s.title)
			FROM com_nalet_katalog_items s WHERE s.type = 'series'`)
	}
	t.Run("a wrong file", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		h.put(t, amber+"Season 1/Amber Lane S01E01.mkv", "a")
		h.scanAll(t)
		h.put(t, amber+"tvshow.nfo", "<tvshow><title>Birch Court</title></tvshow>")
		h.scanAll(t)
		h.put(t, birch+"Season 1/Birch Court S01E01.mkv", "b")
		h.scanAll(t)
		h.put(t, birch+"Season 1/Birch Court S01E02.mkv", "c")
		h.put(t, amber+"Season 1/Amber Lane S01E02.mkv", "d")
		h.scanAll(t)
		if got, want := shows(t, h), "Birch Court|amber lane|2, Birch Court|birch court|2"; got != want {
			t.Errorf("shows %q, want %q", got, want)
		}
	})
	t.Run("a series without a scan title", func(t *testing.T) {
		h := newHousehold(t, config.Config{})
		h.put(t, amber+"Season 1/Amber Lane S01E01.mkv", "a")
		h.scanAll(t)
		storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_items SET scantitle = NULL WHERE type = 'series'`)
		h.put(t, amber+"tvshow.nfo", "<tvshow><title>Die Bernsteingasse</title></tvshow>")
		h.put(t, amber+"Season 1/Amber Lane S01E02.mkv", "b")
		h.scanAll(t)
		h.put(t, amber+"Season 1/Amber Lane S01E03.mkv", "c")
		h.scanAll(t)
		if got, want := shows(t, h), "Die Bernsteingasse|amber lane|3"; got != want {
			t.Errorf("shows %q, want %q", got, want)
		}
	})
}

// What an admin set by hand stays: against a refresh, a re-match, a details
// file and a file that goes, through enrichment as it runs.
func TestLC9WhatAnAdminSetStays(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	title, sortTitle, year, rating, description := "Typed By Hand", "cellar 02", int32(1975), 5.0, "Typed words."
	h.update(t, id, store.ItemWrite{Title: &title, SortTitle: &sortTitle, Year: &year, Rating: &rating, Description: &description})
	if err := h.st.SetItemGenres(context.Background(), id, []string{"Typed"}); err != nil {
		t.Fatal(err)
	}
	holding := func() string {
		return h.is(t, id) + " / " + column(t, h.st, `SELECT rating::text || '|' || description FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
	want := "Typed By Hand|cellar 02|1975|10|18 / Typed / 5.0|Typed words."
	step := func(what string) {
		t.Helper()
		if got := holding(); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	h.enrich(t, id)
	step("after a refresh")
	if _, _, err := h.s.IdentifyOne(context.Background(), id, "Dark Cellar", nil); err != nil {
		t.Fatal(err)
	}
	step("after a re-match")
	h.put(t, cellarNFO, movieFile("File Title", "<year>1999</year><rating>9</rating><plot>File words.</plot><genre>Filed</genre>"))
	h.scanAll(t)
	h.enrich(t, id)
	step("with a file")
	h.remove(t, cellarNFO)
	h.scanAll(t)
	h.enrich(t, id)
	step("the file gone")
}

// A sort title typed by hand stays when a file renames the title, and when the
// file goes.
func TestLC9ASortTitleByHandStays(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	sortTitle := "cellar 02"
	h.update(t, id, store.ItemWrite{SortTitle: &sortTitle})
	h.put(t, cellarNFO, movieFile("File Title", ""))
	h.scanAll(t)
	h.enrich(t, id)
	if got, want := h.is(t, id), "File Title|cellar 02|2020|10|18 / Matched"; got != want {
		t.Errorf("with a file: %q, want %q", got, want)
	}
	h.remove(t, cellarNFO)
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := h.is(t, id), "Dark Cellar|cellar 02|2020|10|18 / Matched"; got != want {
		t.Errorf("the file gone: %q, want %q", got, want)
	}
}

// With scan.sidecars off the genres of a file are taken back as enrichment
// next meets the title; those an admin set stay.
func TestLC9SwitchedOffTheFilesGenresGo(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, movieFile("Dark Cellar", "<genre>Filed</genre>"))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got, want := genresOf(t, h.st, id), "Filed"; got != want {
		t.Fatalf("genres %q, want %q", got, want)
	}
	if _, err := h.st.SetSettingByKey(context.Background(), "scan.sidecars", "off"); err != nil {
		t.Fatal(err)
	}
	h.scanAll(t)
	h.enrich(t, id)
	if got, want := genresOf(t, h.st, id), "Matched"; got != want {
		t.Errorf("switched off: genres %q, want %q", got, want)
	}
	if err := h.st.SetItemGenres(context.Background(), id, []string{"Typed"}); err != nil {
		t.Fatal(err)
	}
	h.enrich(t, id)
	if got, want := genresOf(t, h.st, id), "Typed"; got != want {
		t.Errorf("by hand: genres %q, want %q", got, want)
	}
}

// A file that went while the title was locked gives its fields back when the
// title is given back, at the next scan.
func TestLC9AFileGoneWhileLockedIsTakenBackAtTheUnlock(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, wrong)
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	locked, unlocked := true, false
	h.update(t, id, store.ItemWrite{MetadataLocked: &locked})
	h.remove(t, cellarNFO)
	h.scanAll(t)
	h.scanAll(t)
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|1999|10|18 / Family"; got != want {
		t.Errorf("locked: %q, want %q", got, want)
	}
	h.update(t, id, store.ItemWrite{MetadataLocked: &unlocked})
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := h.is(t, id), "Dark Cellar|dark cellar|2020|10|18 / Matched"; got != want {
		t.Errorf("given back: %q, want %q", got, want)
	}
	if n := storetest.Count(t, h.st, `SELECT (SELECT count(*) FROM com_nalet_katalog_sidecarfiles)
		+ (SELECT count(*) FROM com_nalet_katalog_beforefiles)`); n != 0 {
		t.Errorf("%d records left", n)
	}
}

// The fallback metadata service writes no title and no genres a file gives.
func TestLC9TheFallbackServiceLeavesWhatTheFileGives(t *testing.T) {
	h := newHousehold(t, config.Config{OMDBAPIKey: "omdb-test-key"})
	omdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Title": "Another Name", "Year": "2011", "Genre": "Short",
			"Plot": "Other words.", "imdbRating": "7.1", "imdbID": "tt0000001", "Type": "movie", "Response": "True"})
	}))
	t.Cleanup(omdb.Close)
	u, err := url.Parse(omdb.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.s.omdb.http = &http.Client{Transport: toServer{u}}
	const harbor = "Quiet Harbor (2015)/Quiet Harbor (2015)"
	h.put(t, harbor+".mkv", "video")
	h.put(t, harbor+".nfo", movieFile("File Title", "<genre>Filed</genre>"))
	h.scanAll(t)
	id := h.item(t, harbor+".mkv")
	h.enrich(t, id)
	if got, want := h.is(t, id), "File Title|file title|2015|-|- / Filed"; got != want {
		t.Errorf("is %q, want %q", got, want)
	}
	if got := column(t, h.st, `SELECT description FROM com_nalet_katalog_items WHERE id = $1`, id); got != "Other words." {
		t.Errorf("description %q: the fallback gave nothing", got)
	}
}

// Enrichment holds the title's row while it decides what to write: a scan that
// writes a file's title meanwhile is waited for, not written over.
func TestLC9EnrichmentWaitsForAScansWrite(t *testing.T) {
	ctx := context.Background()
	st, _, s := besideCatalog(t)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var holder int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		besideFilm).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.applyMovie(ctx, besideFilm, &tmdbMovie{Title: "Matched Film"}, false)
	}()
	for deadline := time.Now().Add(10 * time.Second); storetest.Count(t, st,
		`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holder) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("enrichment did not wait for the row")
		}
	}
	// What a scan writes: the file's record and its title.
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_sidecarfiles (item_id, role, path, readat, readable, gave)
		VALUES ($1, 'details', '/films/a.nfo', now(), true, '{"title": "From The File"}')`, besideFilm); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = 'From The File' WHERE id = $1`, besideFilm); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := column(t, st, `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, besideFilm); got != "From The File" {
		t.Errorf("title %q: enrichment wrote over the file's", got)
	}
}
