package tmdb

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: what enrichment writes says so, field by
// field, and it writes a locked title's texts only where one was given back.
// Every title here is made up.

func originalOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	got, err := st.OriginalTitleOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func wantFrom(t *testing.T, st *store.Store, what, id string, want map[string]store.FieldSource) {
	t.Helper()
	got, err := st.FieldSourcesOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{details.Title, store.HandSortTitle, details.OriginalTitle, details.Year, store.FieldTagline,
		details.Description, details.Genres} {
		if got[f] != want[f] {
			t.Errorf("%s: the %s is from %q, want %q", what, f, got[f], want[f])
		}
	}
}

// K.C6: enrichment fills the original title where it is not the title itself,
// of a film and of a series, and each field it writes is enrichment's.
func TestKC6EnrichmentSaysWhatItWrote(t *testing.T) {
	st, f, s := besideCatalog(t)
	f.details("movie/10", map[string]any{"original_title": "Der Film"})
	f.details("tv/20", map[string]any{"original_name": " Die Serie "})
	for id, want := range map[string]string{besideFilm: "Der Film", besideShow: "Die Serie"} {
		enrichBeside(t, s, id)
		if got := originalOf(t, st, id); got != want {
			t.Errorf("the original title of %s is %q, want %q", id, got, want)
		}
	}
	all := map[string]store.FieldSource{details.Title: "ENRICHMENT", store.HandSortTitle: "ENRICHMENT", details.OriginalTitle: "ENRICHMENT",
		details.Year: "ENRICHMENT", store.FieldTagline: "ENRICHMENT", details.Description: "ENRICHMENT", details.Genres: "ENRICHMENT"}
	wantFrom(t, st, "the film", besideFilm, all)

	// The service's own title is no other one: the original title goes.
	f.details("movie/10", map[string]any{"original_title": "Matched Film"})
	enrichBeside(t, s, besideFilm)
	if got := originalOf(t, st, besideFilm); got != "" {
		t.Errorf("an original title that is the title: %q", got)
	}
	// Nor is the one the title has by hand.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Der Film' WHERE id = $1`, besideFilm)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ($1, 'title')`, besideFilm)
	f.details("movie/10", map[string]any{"original_title": "Der Film"})
	enrichBeside(t, s, besideFilm)
	if got := originalOf(t, st, besideFilm); got != "" {
		t.Errorf("an original title that is the title by hand: %q", got)
	}
}

// K.C6: what the match does not say stays the file's name's, though the title
// is matched now.
func TestKC6WhatAMatchDoesNotSayIsNotItsOwn(t *testing.T) {
	st, f, s := besideCatalog(t)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Matched Film', year = 2020, description = 'Handed over.' WHERE id = $1`,
		besideFilm)
	f.searches = true
	f.details("movie/10", map[string]any{"release_date": "", "overview": ""})
	enrichBeside(t, s, besideFilm)
	wantFrom(t, st, "a match without a year", besideFilm, map[string]store.FieldSource{details.Title: "ENRICHMENT",
		store.HandSortTitle: "ENRICHMENT", details.Year: "FILE_NAME", store.FieldTagline: "ENRICHMENT",
		details.Description: "FILE_NAME", details.Genres: "ENRICHMENT"})

	// Nor is it an episode's, which its series' look-up matches.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x2', $1, 'tmdb', '20')`,
		besideShow)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET tagline = 'Handed over.' WHERE id = $1`, besideEp)
	enrichBeside(t, s, besideShow)
	wantFrom(t, st, "an episode", besideEp, map[string]store.FieldSource{details.Title: "ENRICHMENT",
		store.HandSortTitle: "ENRICHMENT", details.Year: "ENRICHMENT", store.FieldTagline: "FILE_NAME", details.Description: "ENRICHMENT"})
}

// K.C6: a tagline changed by hand stays through a refresh and a re-match.
func TestKC6ATaglineByHandStays(t *testing.T) {
	st, _, s := besideCatalog(t)
	if _, err := st.UpdateItem(context.Background(), besideFilm, store.ItemWrite{Tagline: ptrTo("Typed line.")}); err != nil {
		t.Fatal(err)
	}
	enrichBeside(t, s, besideFilm)
	if _, _, err := s.IdentifyOne(context.Background(), besideFilm, "", ptrTo(int64(10))); err != nil {
		t.Fatal(err)
	}
	if got, want := holds(t, st, besideFilm), "Matched Film|matched film|2020|About Matched Film|6.0|Typed line. / Matched"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}
}

// K.C6: a refresh gives a locked title the text given back and nothing else of
// what the lock keeps: not the others, the rating or the runtime.
func TestKC6ALockedTitleIsRefreshedWhereAFieldWasGivenBack(t *testing.T) {
	st, f, s := besideCatalog(t)
	f.details("movie/10", map[string]any{"runtime": 90, "original_title": "Der Film"})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true, description = 'Typed.', tagline = 'Typed line.',
		rating = 5, durationms = 1000, modifiedat = '2026-01-01' WHERE id = $1`, besideFilm)
	enrichBeside(t, s, besideFilm)
	const row = `SELECT concat_ws('|', title, description, tagline, rating, durationms, originaltitle) FROM com_nalet_katalog_items WHERE id = $1`
	if got, want := column(t, st, row, besideFilm), "Scanned Name|Typed.|Typed line.|5.0|1000|Der Film"; got != want {
		t.Errorf("a locked title holds %q, want %q", got, want)
	}

	// Texts that change nothing of it do not make it a changed title.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = '2026-01-01' WHERE id = $1`, besideFilm)
	for original, want := range map[string]int64{"Der Film": 0, "Le Film": 1} {
		s.writeBeside(context.Background(), besideFilm, func(q writer, keep keeps) bool {
			writeTexts(context.Background(), q, besideFilm, keep, matchTexts{rating: ptrTo(6.0), taglines: true, retitles: true, original: original})
			return false
		})
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND modifiedat > '2026-01-01'
			AND originaltitle = $2`, besideFilm, original); int64(n) != want {
			t.Errorf("the original title %q marks %d locked titles changed, want %d", original, n, want)
		}
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = '2026-01-01', originaltitle = 'Der Film' WHERE id = $1`, besideFilm)
	}

	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields WHERE field = 'description'`)
	enrichBeside(t, s, besideFilm)
	if got, want := column(t, st, row, besideFilm), "Scanned Name|About Matched Film|Typed line.|5.0|1000|Der Film"; got != want {
		t.Errorf("with the description given back it holds %q, want %q", got, want)
	}
}

// K.C6: a file's original title and one by hand stay; one of an old match goes
// with it.
func TestKC6WhoseTheOriginalTitleIs(t *testing.T) {
	st, f, s := besideCatalog(t)
	f.details("movie/10", map[string]any{"original_title": "Der Film"})
	gives(t, st, besideFilm, details.Gave{OriginalTitle: "Aus der Datei"})
	enrichBeside(t, s, besideFilm)
	if got := originalOf(t, st, besideFilm); got != "Aus der Datei" {
		t.Errorf("beside a file's: %q", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_sidecarfiles`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ($1, 'originaltitle')`, besideFilm)
	enrichBeside(t, s, besideFilm)
	if got := originalOf(t, st, besideFilm); got != "Aus der Datei" {
		t.Errorf("one by hand: %q", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields`)
	enrichBeside(t, s, besideFilm)
	if got := originalOf(t, st, besideFilm); got != "Der Film" {
		t.Errorf("nobody's but the match's: %q", got)
	}
	// OMDb names none: matched to it instead, the title has none.
	s.applyOMDb(context.Background(), besideFilm, &omdbResult{Title: "Another Film", Year: 1990}, false, rematch)
	if got, want := holds(t, st, besideFilm)+originalOf(t, st, besideFilm),
		"Another Film|another film|2020|About Matched Film|6.0|A tagline. / "; got != want {
		t.Errorf("matched to another service: %q, want %q", got, want)
	}
}

// K.C6: a service that finds the catalog without migration 076 enriches as
// before: an open title whole, a locked one not at all.
func TestKC6EnrichmentWithoutTheMigration(t *testing.T) {
	st, f, s := besideCatalog(t)
	f.details("movie/10", map[string]any{"original_title": "Der Film"})
	storetest.Exec(t, st, `DROP TRIGGER kept_by_lock ON com_nalet_katalog_items`)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN originaltitle, DROP COLUMN fieldsources`)
	enrichBeside(t, s, besideFilm)
	if got, want := holds(t, st, besideFilm), "Matched Film|matched film|2020|About Matched Film|6.0|A tagline. / Matched"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true, title = 'Typed', tagline = NULL WHERE id = $1`, besideFilm)
	enrichBeside(t, s, besideFilm)
	if got, want := holds(t, st, besideFilm), "Typed|matched film|2020|About Matched Film|6.0|- / Matched"; got != want {
		t.Errorf("locked, it holds %q, want %q", got, want)
	}
}
