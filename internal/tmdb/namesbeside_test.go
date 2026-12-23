package tmdb

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: a file's title chooses no match and tears
// no show apart, and its genres go once it gives them no more. Every title
// here is made up.

// seenAt6 says whether a person held to the age of 6 is shown the title id:
// "true", "false" or "unrated".
func (h *household) seenAt6(t *testing.T, id string) string {
	t.Helper()
	return column(t, h.st, `SELECT COALESCE((`+store.RatedAgeSQL+` <= 6)::text, 'unrated')
		FROM com_nalet_katalog_items i LEFT JOIN com_nalet_katalog_items par ON par.id = i.parent_id WHERE i.id = $1`, id)
}

func (h *household) identify(t *testing.T, id, title string, tmdbID *int64) {
	t.Helper()
	if _, _, err := h.s.IdentifyOne(context.Background(), id, title, tmdbID); err != nil {
		t.Fatal(err)
	}
}

func (h *household) set(t *testing.T, value string) {
	t.Helper()
	if _, err := h.st.SetSettingByKey(context.Background(), "scan.sidecars", value); err != nil {
		t.Fatal(err)
	}
}

// A match by hand confirmed with the title shown, which a wrong file gave, is
// searched by the title's own name: the film stays hidden from a child. Other
// words and an id are used as typed.
func TestLC9AMatchByHandSearchesNoFilesTitle(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.db.movie(12, "Quiet Harbor")
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, movieFile("Happy Meadow", "<year>1999</year>"))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	const kept = "Happy Meadow|happy meadow|1999|10|18 / Matched"
	for _, sent := range []string{"Happy Meadow", "  happy  MEADOW ", "Happy Meadow (1999)", ""} {
		h.identify(t, id, sent, nil)
		if got := h.is(t, id); got != kept {
			t.Errorf("identified with %q: %q, want %q", sent, got, kept)
		}
		if got := h.seenAt6(t, id); got != "false" {
			t.Errorf("identified with %q, seen at 6: %s", sent, got)
		}
	}
	// Not read any more, the title is the file's still.
	h.set(t, "off")
	h.identify(t, id, "Happy Meadow", nil)
	if got := h.seenAt6(t, id); got != "false" {
		t.Errorf("switched off, seen at 6: %s, %s", got, h.is(t, id))
	}

	h = newHousehold(t, config.Config{})
	h.db.movie(12, "Quiet Harbor")
	h.db.details("movie/12", map[string]any{"genres": []string{"Harbor"}})
	h.db.certify("movie/12", []byte(`{"results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "6", "type": 3}]}]}`))
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, movieFile("Happy Meadow", ""))
	h.scanAll(t)
	id = h.item(t, cellarMKV)
	h.enrich(t, id)
	h.identify(t, id, "Quiet Harbor", nil)
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|12|6 / Harbor"; got != want {
		t.Errorf("other words: %q, want %q", got, want)
	}
	meadow := int64(meadowID)
	h.identify(t, id, "Happy Meadow", &meadow)
	if got, want := h.is(t, id), "Happy Meadow|happy meadow|2020|11|0 / Matched"; got != want {
		t.Errorf("by its id: %q, want %q", got, want)
	}
}

func TestLC9TheTitleAFileGaveIsNotTyped(t *testing.T) {
	st, _, s := besideCatalog(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'From The File', year = 1999 WHERE id = $1`, besideFilm)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 1999 WHERE id = $1`, besideShow)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_beforefiles (item_id, title, year, filetitle, fileyear)
		VALUES ($1, 'Scanned Name', 2001, 'From The File', 1999), ($2, 'Scanned Name', 2001, NULL, 1999)`,
		besideFilm, besideShow)
	for _, c := range []struct{ id, sent, want string }{
		{besideFilm, "From The File", ""},
		{besideFilm, " from the  file ", ""},
		{besideFilm, "From The File (1999)", ""},
		{besideFilm, "From The File (1984)", "From The File (1984)"},
		{besideFilm, "From The File 2", "From The File 2"},
		{besideFilm, "Other Words (1999)", "Other Words (1999)"},
		// Its own title with a file's year: the year is left out.
		{besideShow, "Scanned Name (1999)", "Scanned Name"},
		{besideShow, "Scanned Name (1984)", "Scanned Name (1984)"},
		// A title no file named or dated.
		{besideEp, "Scanned Name", "Scanned Name"},
	} {
		if got, err := s.typedTitle(context.Background(), c.id, c.sent); err != nil || got != c.want {
			t.Errorf("sent %q of %s: %q %v, want %q", c.sent, c.id, got, err, c.want)
		}
	}
}

func (h *household) shows(t *testing.T) string {
	t.Helper()
	return column(t, h.st, `SELECT string_agg(concat_ws('|', s.scantitle,
			(SELECT count(*) FROM com_nalet_katalog_items e WHERE e.parent_id = s.id)::text), ', ' ORDER BY s.scantitle)
		FROM com_nalet_katalog_items s WHERE s.type = 'series'`)
}

func (h *household) series(t *testing.T) string {
	t.Helper()
	return column(t, h.st, `SELECT id FROM com_nalet_katalog_items WHERE type = 'series'`)
}

// A show a tvshow.nfo names as the reference database does is one show with a
// folder of that name, with the files read and not.
func TestLC9AShowAFileNamedStaysOne(t *testing.T) {
	for _, set := range []string{"on", "off"} {
		t.Run(set, func(t *testing.T) {
			h := newHousehold(t, config.Config{})
			h.db.tv(20, "Lamp Street")
			h.put(t, "series/Lamp St/Lamp St S01E01.mkv", "a")
			h.put(t, "series/Lamp St/tvshow.nfo", "<tvshow><title>Lamp Street</title></tvshow>")
			h.scanAll(t)
			h.set(t, set)
			show := int64(20)
			h.identify(t, h.series(t), "", &show)
			h.put(t, "series/Lamp Street/Lamp Street S02E01.mkv", "b")
			h.scanAll(t)
			if got, want := h.shows(t), "lamp st|2"; got != want {
				t.Errorf("shows %q, want %q", got, want)
			}
		})
	}
}

// A wrong tvshow.nfo makes no two shows one, also once its show is matched and
// the files are not read any more.
func TestLC9AWrongShowFileMergesNothingOnceMatched(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.db.tv(21, "Amber Lane")
	h.put(t, "series/Amber Lane/Amber Lane S01E01.mkv", "a")
	h.put(t, "series/Amber Lane/tvshow.nfo", "<tvshow><title>Birch Court</title></tvshow>")
	h.scanAll(t)
	amber := h.series(t)
	h.enrich(t, amber)
	h.put(t, "series/Birch Court/Birch Court S01E01.mkv", "b")
	h.scanAll(t)
	if got, want := h.shows(t), "amber lane|1, birch court|1"; got != want {
		t.Fatalf("shows %q, want %q", got, want)
	}
	h.set(t, "off")
	h.enrich(t, amber)
	h.put(t, "series/Birch Court/Birch Court S01E02.mkv", "c")
	h.put(t, "series/Amber Lane/Amber Lane S01E02.mkv", "d")
	h.scanAll(t)
	if got, want := h.shows(t), "amber lane|2, birch court|2"; got != want {
		t.Errorf("not read: shows %q, want %q", got, want)
	}
}

// A file that goes brings no old title back over one the title got since: a
// match's, while the files were not read.
func TestLC9AFileGoneLeavesATitleGivenSince(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.db.movie(12, "Quiet Harbor")
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, movieFile("File Title", ""))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.set(t, "off")
	harbor := int64(12)
	h.identify(t, id, "", &harbor)
	h.remove(t, cellarNFO)
	h.set(t, "on")
	h.scanAll(t)
	if got := column(t, h.st, `SELECT title || '|' || sorttitle FROM com_nalet_katalog_items WHERE id = $1`, id); got != "Quiet Harbor|quiet harbor" {
		t.Errorf("is %q, want the match's", got)
	}
}

// A wrong file's genres go also where the reference database gives no answer as
// the file goes: the catalog keeps that they are to go, over a restart.
func TestLC9AFilesGenresGoLater(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, wrong)
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	h.remove(t, cellarNFO)
	h.scanAll(t)
	h.db.mu.Lock()
	h.db.fail["/3/movie/10"] = 500
	h.db.mu.Unlock()
	h.enrichAsked(t, 1)
	if got := genresOf(t, h.st, id); got != "Family" {
		t.Fatalf("genres %q while the database is down", got)
	}
	h.db.mu.Lock()
	delete(h.db.fail, "/3/movie/10")
	h.db.mu.Unlock()
	h.s = newTestServiceWith(t, h.st, h.db, config.Config{TMDBLanguage: "en"})
	h.enrich(t, id)
	if got := genresOf(t, h.st, id); got != "Matched" {
		t.Errorf("genres %q at the next refresh", got)
	}
	// Taken back once: a refresh after adds to them as before.
	if n := storetest.Count(t, h.st, `SELECT count(*) FROM com_nalet_katalog_genresgone`); n != 0 {
		t.Errorf("%d still to be taken back", n)
	}
}

// A file put right while its title is locked takes its genre back once the
// title is given back, and not before.
func TestLC9AFilesGenresGoOnceTheTitleIsGivenBack(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, wrong)
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	locked, unlocked := true, false
	h.update(t, id, store.ItemWrite{MetadataLocked: &locked})
	h.put(t, cellarNFO, movieFile("Dark Cellar", ""))
	h.scanAll(t)
	// A locked title keeps its genres; a refresh adds the match's, as to any.
	h.enrich(t, id)
	if got := genresOf(t, h.st, id); got != "Family | Matched" {
		t.Fatalf("locked: genres %q", got)
	}
	h.update(t, id, store.ItemWrite{MetadataLocked: &unlocked})
	h.scanAll(t)
	h.enrich(t, id)
	if got := genresOf(t, h.st, id); got != "Matched" {
		t.Errorf("given back: genres %q", got)
	}
}
