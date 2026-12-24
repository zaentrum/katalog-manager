package store_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: migration 076 and where the value of each of
// a title's fields comes from. Every title here is made up.

// without076 is a catalog as the service of before migration 076 leaves it.
const without076 = `DROP TRIGGER kept_by_lock_made ON com_nalet_katalog_items; DROP TRIGGER kept_by_lock ON com_nalet_katalog_items;
	DROP FUNCTION com_nalet_katalog_items_kept_by_lock();
	ALTER TABLE com_nalet_katalog_items DROP COLUMN originaltitle, DROP COLUMN fieldsources`

// sourcesOf is the sources of the item's fields, by field.
func sourcesOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	of, err := st.FieldSourcesOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range slices.Sorted(maps.Keys(of)) {
		out = append(out, f+" "+string(of[f]))
	}
	return strings.Join(out, ", ")
}

func wantSources(t *testing.T, st *store.Store, what, id, want string) {
	t.Helper()
	if got := sourcesOf(t, st, id); got != want {
		t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
}

// filled is a catalog as it is before migration 076: titles of every kind of
// past, by id.
func filled(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, without076)
	for id, locked := range map[string]bool{"locked": true, "matched": false, "scanned": false, "filed": false,
		"lockedfile": true, "handed": false, "episode": false, "byhand": false} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, year, description, tagline,
				metadatalocked, createdat, modifiedat)
			VALUES ($1::varchar, CASE WHEN $1::varchar = 'episode' THEN 'episode' ELSE 'movie' END, 'The ' || $1::varchar,
				'the ' || $1::varchar, 2001, 'About it.', 'A line.', $2, '2026-01-01', '2026-01-01')`, id, locked)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES
		('p1', 'matched', 'tmdb', 'done'), ('p2', 'scanned', 'tmdb', 'skipped'), ('p3', 'locked', 'tmdb', 'done'),
		('p4', 'handed', 'tmdb', 'pending'), ('p5', 'byhand', 'tmdb', 'done')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES
		('x1', 'handed', 'tmdb', '7', 'handover'), ('x2', 'episode', 'tmdb-episode', '8', NULL)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g', 'Kept')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		SELECT 'ig-' || id, id, 'g' FROM com_nalet_katalog_items`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ('byhand', 'title'), ('byhand', 'genres')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sidecarfiles (item_id, role, path, readat, readable, gave) VALUES
		('filed', 'details', '/films/b.nfo', now(), true, '{"title": "Another", "originalTitle": "Der Zweite"}'),
		('filed', 'details', '/films/a.nfo', now(), true, '{"title": "The filed", "originalTitle": "Der Erste", "year": 1999}'),
		('lockedfile', 'details', '/films/c.nfo', now(), true, '{"originalTitle": "Der Dritte"}')`)
	return st
}

// visible is what a reader of before migration 076 sees of the titles.
const visible = `SELECT concat_ws('|', id, type, title, sorttitle, year, description, tagline, rating, metadatalocked)
	FROM com_nalet_katalog_items ORDER BY id`

// K.C6: the update alone changes no title, a locked title's texts read as set by
// hand, and a source nobody noted is told by the stated rule.
func TestKC6TheMigrationOnAFilledCatalog(t *testing.T) {
	st := filled(t)
	before := lines(t, st, visible)
	if err := st.EnsureTitleFields(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := lines(t, st, visible); after != before {
		t.Errorf("the update changed the titles:\n%s\nwere\n%s", after, before)
	}
	byLock := "description MANUAL, genres %s, sorttitle MANUAL, tagline MANUAL, title MANUAL, year MANUAL"
	all := func(src string) string {
		return strings.ReplaceAll("description #, genres #, sorttitle #, tagline #, title #, year #", "#", src)
	}
	for id, want := range map[string]string{
		"locked":     fmt.Sprintf(byLock, "ENRICHMENT"),
		"lockedfile": fmt.Sprintf(byLock, "FILE_NAME"),
		"matched":    all("ENRICHMENT"),
		"episode":    all("ENRICHMENT"),
		"scanned":    all("FILE_NAME"),
		"handed":     all("FILE_NAME"),
		"byhand":     "description ENRICHMENT, genres MANUAL, sorttitle ENRICHMENT, tagline ENRICHMENT, title MANUAL, year ENRICHMENT",
		// the file gives the title it has and another year than it has
		"filed": "description FILE_NAME, genres FILE_NAME, originaltitle FILES, sorttitle FILES, tagline FILE_NAME, title FILES, year FILE_NAME",
	} {
		wantSources(t, st, id, id, want)
	}
	if got, want := lines(t, st, `SELECT id || ' ' || originaltitle || ' ' || (modifiedat > '2026-01-01') FROM com_nalet_katalog_items
		WHERE originaltitle IS NOT NULL`), "filed Der Erste true"; got != want {
		t.Errorf("the original titles: %q, want %q", got, want)
	}

	// Applied again, it takes back nothing an admin did since.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields WHERE item_id = 'locked' AND field = 'description'`)
	storetest.Exec(t, st, migrations.TitleFields)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_handfields WHERE item_id = 'locked'`); n != 4 {
		t.Errorf("a second run leaves %d fields of the locked title by hand, want 4", n)
	}
}

// K.C6: a title locked by whoever does not know of the fields, as a service of
// before migration 076 does, has them set by hand all the same.
func TestKC6ALockByAnyoneSetsTheFieldsByHand(t *testing.T) {
	st := sidecarCatalog(t)
	const hand = `SELECT string_agg(field, ' ' ORDER BY field) FROM com_nalet_katalog_handfields WHERE item_id = $1`
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Typed', metadatalocked = COALESCE(true, metadatalocked)
		WHERE id = $1`, sidecarTitle)
	const five = "description sorttitle tagline title year"
	if got := lines(t, st, hand, sidecarTitle); got != five {
		t.Errorf("a title locked keeps %q, want %q", got, five)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, metadatalocked) VALUES ('new', 'movie', 'Handed', true)`)
	if got := lines(t, st, hand, "new"); got != five {
		t.Errorf("a title made locked keeps %q, want %q", got, five)
	}
	// Written on while it is locked, it gets back nothing given back since.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields WHERE field = 'year'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true, rating = 5`)
	if got := lines(t, st, hand, "new"); got != "description sorttitle tagline title" {
		t.Errorf("a locked title written on keeps %q", got)
	}
}

// K.C6: a details file's values are the files', its original title is the
// title's, and what it gives no more is not.
func TestKC6WhatAFileGivesIsTheFiles(t *testing.T) {
	st := sidecarCatalog(t)
	put := func(g details.Gave) {
		t.Helper()
		if err := putDetails(st, g); err != nil {
			t.Fatal(err)
		}
	}
	original := func() string {
		t.Helper()
		got, err := st.OriginalTitleOf(context.Background(), sidecarTitle)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	put(details.Gave{Title: "From The File", OriginalTitle: "Aus der Datei", Year: ptr(int32(1960)), Description: "Words.",
		Genres: []string{"Filed"}})
	wantSources(t, st, "a title with a file", sidecarTitle,
		"description FILES, genres FILES, originaltitle FILES, sorttitle FILES, title FILES, year FILES")
	if got := original(); got != "Aus der Datei" {
		t.Errorf("the original title: %q", got)
	}
	put(details.Gave{Title: "From The File"})
	if got := original(); got != "" {
		t.Errorf("an original title the file gives no more: %q", got)
	}
	put(details.Gave{Description: "Words."})
	wantSources(t, st, "the title the scan gave it", sidecarTitle,
		"description FILES, genres FILES, sorttitle FILE_NAME, title FILE_NAME")

	// One by hand is no file's, and a locked title takes none.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET originaltitle = 'Typed' WHERE id = $1`, sidecarTitle)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ($1, 'originaltitle')`, sidecarTitle)
	put(details.Gave{OriginalTitle: "Aus der Datei"})
	if got := original(); got != "Typed" {
		t.Errorf("an original title by hand beside a file's: %q", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, sidecarTitle)
	put(details.Gave{OriginalTitle: "Aus der Datei"})
	if got := original(); got != "Typed" {
		t.Errorf("a locked title took a file's original title: %q", got)
	}
}

// K.C6: a text given back of a locked title is the file's again, and nothing
// else of the title is.
func TestKC6AFieldGivenBackOfALockedTitleIsTheFiles(t *testing.T) {
	st := sidecarCatalog(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true, description = 'Typed.', rating = 5 WHERE id = $1`,
		sidecarTitle)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields WHERE field = 'description'`)
	if err := putDetails(st, details.Gave{Title: "From The File", Description: "Words.", Rating: ptr(9.0),
		Genres: []string{"Filed"}, OriginalTitle: "Aus der Datei"}); err != nil {
		t.Fatal(err)
	}
	if got, want := lines(t, st, `SELECT concat_ws('|', title, description, rating, originaltitle,
			(SELECT count(*) FROM com_nalet_katalog_itemgenres)) FROM com_nalet_katalog_items`), "Scanned Name|Words.|5.0|0"; got != want {
		t.Errorf("the locked title holds %q, want %q", got, want)
	}
	wantSources(t, st, "the locked title", sidecarTitle,
		"description FILES, sorttitle MANUAL, tagline MANUAL, title MANUAL, year MANUAL")
}

func ptr[T any](v T) *T { return &v }

// K.C6: the calls of a console that does not know the fields go on: updateItem
// has what it changes set by hand, a lock keeps the five texts, and unlocking
// gives back all but what nothing else gives.
func TestKC6TheConsolesOldCalls(t *testing.T) {
	st := sidecarCatalog(t)
	ctx := context.Background()
	update := func(w store.ItemWrite) {
		t.Helper()
		if _, err := st.UpdateItem(ctx, sidecarTitle, w); err != nil {
			t.Fatal(err)
		}
	}
	update(store.ItemWrite{Title: ptr("Scanned Name"), Tagline: ptr("Typed line.")})
	wantSources(t, st, "a tagline changed", sidecarTitle, "sorttitle FILE_NAME, tagline MANUAL, title FILE_NAME")

	update(store.ItemWrite{MetadataLocked: ptr(true)})
	five := "description MANUAL, sorttitle MANUAL, tagline MANUAL, title MANUAL, year MANUAL"
	wantSources(t, st, "locked", sidecarTitle, five)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields WHERE field = 'title'`)
	update(store.ItemWrite{MetadataLocked: ptr(true), Description: ptr("Typed.")})
	wantSources(t, st, "locked again", sidecarTitle, five)

	if err := st.SetItemTags(ctx, sidecarTitle, []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetItemTags(ctx, sidecarTitle, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetItemGenres(ctx, sidecarTitle, []string{"Typed"}); err != nil {
		t.Fatal(err)
	}
	wantSources(t, st, "tags emptied, genres set", sidecarTitle, "description MANUAL, genres MANUAL, sorttitle MANUAL, "+
		"tagline MANUAL, tags MANUAL, title MANUAL, year MANUAL")

	// The title is matched by now: what was typed is not taken for the match's.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('p', $1, 'tmdb', 'done')`,
		sidecarTitle)
	update(store.ItemWrite{MetadataLocked: ptr(false)})
	wantSources(t, st, "unlocked", sidecarTitle,
		"description FILE_NAME, genres FILE_NAME, sorttitle FILE_NAME, tagline FILE_NAME, tags MANUAL, title FILE_NAME")
}

// K.C6: tags no one emptied have no source, and the minimum age is an admin's
// or its certification's.
func TestKC6TagsAndTheMinimumAge(t *testing.T) {
	st := sidecarCatalog(t)
	ctx := context.Background()
	names := "sorttitle FILE_NAME, title FILE_NAME"
	if err := st.SetItemTags(ctx, sidecarTitle, []string{""}); err != nil {
		t.Fatal(err)
	}
	wantSources(t, st, "no tags, as before", sidecarTitle, names)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET min_age = 12 WHERE id = $1`, sidecarTitle)
	wantSources(t, st, "a certification", sidecarTitle, "minage ENRICHMENT, "+names)
	if _, err := st.SetMinAgeOverride(ctx, sidecarTitle, ptr(int32(16)), "someone"); err != nil {
		t.Fatal(err)
	}
	wantSources(t, st, "an age by hand", sidecarTitle, "minage MANUAL, "+names)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ($1, 'minage')`, sidecarTitle)
	if _, err := st.SetMinAgeOverride(ctx, sidecarTitle, nil, "someone"); err != nil {
		t.Fatal(err)
	}
	wantSources(t, st, "the age cleared", sidecarTitle, "minage ENRICHMENT, "+names)
}

// K.C6: a search of the titles reads the original title, and one of a catalog
// without migration 076 goes on without it.
func TestKC6TheSearchReadsTheOriginalTitle(t *testing.T) {
	st := openTitles(t)
	addTitles(t, st, aTitle{id: "a", title: "The Lives"}, aTitle{id: "b", title: "Other"})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET originaltitle = 'Das LEBEN der Übrigen' WHERE id = 'a'`)
	search := func(st *store.Store, q string) string {
		t.Helper()
		p, err := st.Titles(context.Background(), store.TitleFilter{Search: q}, store.TitleOrder{}, 50, "")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(pageIDs(p), " ")
	}
	if got := search(st, "leben der ü"); got != "a" {
		t.Errorf("a search of the original title finds %q, want a", got)
	}
	if got := search(st, "the"); got != "a b" && got != "b a" {
		t.Errorf("a search of the titles finds %q, want both", got)
	}

	old := openTitles(t)
	storetest.Exec(t, old, without076)
	addTitles(t, old, aTitle{id: "a", title: "The Lives"})
	if got := search(old, "lives"); got != "a" {
		t.Errorf("a search without the column finds %q, want a", got)
	}
}
