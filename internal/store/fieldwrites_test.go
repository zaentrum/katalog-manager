package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: the write of a title's fields one by one.
// Every title here is made up.

// nine are the fields of a title.
var nine = []string{details.Title, store.HandSortTitle, details.OriginalTitle, details.Year, store.FieldTagline,
	details.Description, details.Genres, store.FieldTags, store.FieldMinAge}

// enrichedTitle is a catalog whose title is matched, with every field but the
// tags from its match, and two tags.
func enrichedTitle(t *testing.T) *store.Store {
	t.Helper()
	st := sidecarCatalog(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Matched', sorttitle = 'matched', originaltitle = 'Gefunden',
		year = 2001, tagline = 'A line.', description = 'About it.', min_age = 12, modifiedby = 'before',
		fieldsources = '{"title": "ENRICHMENT", "sorttitle": "ENRICHMENT", "originaltitle": "ENRICHMENT", "year": "ENRICHMENT",
			"tagline": "ENRICHMENT", "description": "ENRICHMENT", "genres": "ENRICHMENT"}'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g', 'Matched')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id) VALUES ('ig', $1, 'g')`, sidecarTitle)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag) VALUES ('t1', $1, 'one'), ('t2', $1, 'two')`, sidecarTitle)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', $1, 'tmdb', '10')`,
		sidecarTitle)
	return st
}

// nineOf is what the title holds of its nine fields.
func nineOf(t *testing.T, st *store.Store) string {
	t.Helper()
	return lines(t, st, `SELECT concat_ws('|', title, COALESCE(sorttitle, '-'), COALESCE(originaltitle, '-'), COALESCE(year::text, '-'),
			COALESCE(tagline, '-'), COALESCE(description, '-'),
			COALESCE((SELECT string_agg(g.name, ',' ORDER BY g.name) FROM com_nalet_katalog_itemgenres x
				JOIN com_nalet_katalog_genres g ON g.id = x.genre_id WHERE x.item_id = i.id), '-'),
			COALESCE((SELECT string_agg(tag, ',' ORDER BY tag) FROM com_nalet_katalog_itemtags x WHERE x.item_id = i.id), '-'),
			COALESCE(min_age_override::text, '-'))
		FROM com_nalet_katalog_items i WHERE id = $1`, sidecarTitle)
}

// typed gives every field a value.
func typed(fields ...string) store.FieldsWrite {
	return store.FieldsWrite{Set: fields, Title: "Typed", SortTitle: "typed, the", OriginalTitle: "Getippt", Year: ptr(int32(1950)),
		Tagline: "Typed line.", Description: "Typed words.", Genres: []string{"Typed"}, Tags: []string{"three"}, MinAge: ptr(int32(16)), By: "someone"}
}

func write(t *testing.T, st *store.Store, w store.FieldsWrite, files bool, name store.NameFields, match *store.MatchFields) {
	t.Helper()
	found, err := st.WriteFields(context.Background(), sidecarTitle, w, files, name, match)
	if err != nil || !found {
		t.Fatalf("the write of %v and %v: %v %v", w.Set, w.Back, found, err)
	}
}

// matchNow is m, asked by the match the title has.
func matchNow(t *testing.T, st *store.Store, m store.MatchFields) *store.MatchFields {
	t.Helper()
	of, err := store.MatchOf(context.Background(), st.Pool(), sidecarTitle)
	if err != nil || of == "" {
		t.Fatalf("the match: %q %v", of, err)
	}
	m.Of = of
	return &m
}

const (
	allMatched = "Matched|matched|Gefunden|2001|A line.|About it.|Matched|one,two|-"
	allTyped   = "Typed|typed, the|Getippt|1950|Typed line.|Typed words.|Typed|three|16"
	allEmpty   = "Typed|-|-|-|-|-|-|-|-"
)

// K.C6: a write keeps by hand the field it names, and changes no other, its
// value or its source; every field can be named alone, given a value or none.
func TestKC6AWriteKeepsTheFieldItNamesAndNoOther(t *testing.T) {
	for i, f := range nine {
		for kind, w := range map[string]store.FieldsWrite{"given a value": typed(f), "emptied": {Set: []string{f}, Title: "Typed", By: "someone"}} {
			t.Run(f+" "+kind, func(t *testing.T) {
				st := enrichedTitle(t)
				before := strings.Split(sourcesOf(t, st, sidecarTitle), ", ")
				write(t, st, w, true, store.NameFields{}, nil)
				from := allTyped
				if kind == "emptied" {
					from = allEmpty
				}
				want := strings.Split(allMatched, "|")
				want[i] = strings.Split(from, "|")[i]
				if got := nineOf(t, st); got != strings.Join(want, "|") {
					t.Errorf("the title holds\n%s, want\n%s", got, strings.Join(want, "|"))
				}
				for j, s := range before {
					if strings.HasPrefix(s, f+" ") {
						before[j] = f + " MANUAL"
					}
				}
				wantSources(t, st, "its sources", sidecarTitle, strings.Join(before, ", "))
				if got := lines(t, st, `SELECT concat_ws('|', modifiedby, COALESCE(namedby, '-'), metadatalocked) FROM com_nalet_katalog_items`); got != "someone|-|f" {
					t.Errorf("who wrote it, who named it and its lock: %s", got)
				}
			})
		}
	}
}

// K.C6: a field given back takes the value a details file gives, else
// enrichment's, else the name of the file's, and is by hand no more.
func TestKC6AFieldGivenBackTakesTheNextSource(t *testing.T) {
	file := details.Gave{Title: "From The File", OriginalTitle: "Aus der Datei", Year: ptr(int32(1960)), Description: "The file's words.",
		Genres: []string{"Filed"}}
	match := store.MatchFields{Title: "The Match", OriginalTitle: "Der Treffer", Tagline: "Its line.", Description: "Its words.",
		Year: ptr(int32(2002)), Genres: []string{"Found"}}
	name := store.NameFields{Title: "File Name", Year: ptr(int32(1999))}
	for what, c := range map[string]struct {
		gave    details.Gave
		off     bool // scan.sidecars
		match   store.MatchFields
		name    store.NameFields
		is      string
		sources string
	}{
		"a file's, and the rest enrichment's": {gave: file, match: match, name: name,
			is: "From The File|from the file|Aus der Datei|1960|Its line.|The file's words.|Filed|-|-",
			sources: "description FILES, genres FILES, minage ENRICHMENT, originaltitle FILES, sorttitle FILES, " +
				"tagline ENRICHMENT, title FILES, year FILES"},
		"the files are not read": {gave: file, off: true, match: match, name: name,
			is: "The Match|the match|Der Treffer|2002|Its line.|Its words.|Found|-|-",
			sources: "description ENRICHMENT, genres ENRICHMENT, minage ENRICHMENT, originaltitle ENRICHMENT, sorttitle ENRICHMENT, " +
				"tagline ENRICHMENT, title ENRICHMENT, year ENRICHMENT"},
		"enrichment's": {match: match, name: name, is: "The Match|the match|Der Treffer|2002|Its line.|Its words.|Found|-|-",
			sources: "description ENRICHMENT, genres ENRICHMENT, minage ENRICHMENT, originaltitle ENRICHMENT, sorttitle ENRICHMENT, " +
				"tagline ENRICHMENT, title ENRICHMENT, year ENRICHMENT"},
		"a file's name's": {name: name, is: "File Name|file name|-|1999|-|-|-|-|-",
			sources: "minage ENRICHMENT, sorttitle FILE_NAME, title FILE_NAME, year FILE_NAME"},
		"nobody's: the title stays": {is: "Typed|typed|-|-|-|-|-|-|-", sources: "minage ENRICHMENT, sorttitle FILE_NAME, title FILE_NAME"},
	} {
		t.Run(what, func(t *testing.T) {
			st := enrichedTitle(t)
			if len(c.gave.Fields()) > 0 {
				if err := putDetails(st, c.gave); err != nil {
					t.Fatal(err)
				}
			}
			write(t, st, typed(nine...), !c.off, c.name, nil)
			if got := nineOf(t, st); got != allTyped {
				t.Fatalf("all by hand: %s", got)
			}
			write(t, st, store.FieldsWrite{Back: nine}, !c.off, c.name, matchNow(t, st, c.match))
			if got := nineOf(t, st); got != c.is {
				t.Errorf("given back it holds\n%s, want\n%s", got, c.is)
			}
			wantSources(t, st, "its sources", sidecarTitle, c.sources)
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_handfields`); n != 0 {
				t.Errorf("%d fields are by hand", n)
			}
		})
	}
}

// K.C6: a title given back to a file is called what enrichment calls it once
// the file is gone, not what the admin typed.
func TestKC6ATitleGivenBackToAFileForgetsWhatWasTyped(t *testing.T) {
	st := enrichedTitle(t)
	write(t, st, typed(details.Title, details.Year, store.HandSortTitle), true, store.NameFields{}, nil)
	if err := putDetails(st, details.Gave{Title: "From The File", Year: ptr(int32(1960))}); err != nil {
		t.Fatal(err)
	}
	write(t, st, store.FieldsWrite{Back: []string{details.Title, details.Year, store.HandSortTitle, store.FieldTagline}}, true, store.NameFields{},
		matchNow(t, st, store.MatchFields{Title: "The Match", Year: ptr(int32(2002))}))
	if _, err := st.PutDetails(context.Background(), sidecarTitle, nil, []string{"/films/a.nfo"}); err != nil {
		t.Fatal(err)
	}
	if got := lines(t, st, `SELECT concat_ws('|', title, sorttitle, year) FROM com_nalet_katalog_items`); got != "The Match|the match|2002" {
		t.Errorf("without its file the title is %s", got)
	}
}

// K.C6: a sort title goes with a title given back, unless it is by hand or
// named itself; an original title that is the title's is none.
func TestKC6WhatFollowsATitleGivenBack(t *testing.T) {
	match := store.MatchFields{Title: "The Match", OriginalTitle: "The Match"}
	const names = `SELECT concat_ws('|', title, sorttitle, COALESCE(originaltitle, '-')) FROM com_nalet_katalog_items`
	for what, c := range map[string]struct {
		before []string
		w      store.FieldsWrite
		is     string
	}{
		"nobody's sort title": {[]string{details.Title}, store.FieldsWrite{Back: []string{details.Title, details.OriginalTitle}}, "The Match|the match|-"},
		"one by hand": {[]string{details.Title, store.HandSortTitle}, store.FieldsWrite{Back: []string{details.Title}},
			"The Match|typed, the|Gefunden"},
		"one set beside it": {[]string{details.Title}, store.FieldsWrite{Back: []string{details.Title}, Set: []string{store.HandSortTitle},
			SortTitle: "zzz"}, "The Match|zzz|Gefunden"},
		"the sort title alone": {[]string{details.Title, store.HandSortTitle}, store.FieldsWrite{Back: []string{store.HandSortTitle}},
			"Typed|the match|Gefunden"},
	} {
		t.Run(what, func(t *testing.T) {
			st := enrichedTitle(t)
			write(t, st, typed(c.before...), true, store.NameFields{}, nil)
			write(t, st, c.w, true, store.NameFields{}, matchNow(t, st, match))
			if got := lines(t, st, names); got != c.is {
				t.Errorf("it is %s, want %s", got, c.is)
			}
		})
	}
}

// K.C6: where a field given back is enrichment's and enrichment was not asked,
// or by another match than the title has by now, nothing of the write is written.
func TestKC6NothingIsWrittenBeforeEnrichmentIsAsked(t *testing.T) {
	st := enrichedTitle(t)
	ctx := context.Background()
	w := store.FieldsWrite{Set: []string{details.Title}, Title: "Typed", Back: []string{details.Description, store.FieldTags}}
	refused := func(what string, match *store.MatchFields) {
		t.Helper()
		if _, err := st.WriteFields(ctx, sidecarTitle, w, true, store.NameFields{}, match); !errors.Is(err, store.ErrAskEnrichment) {
			t.Errorf("%s: %v, want it to be asked", what, err)
		}
		if got := nineOf(t, st); got != allMatched {
			t.Errorf("%s, and yet the title holds %s", what, got)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_handfields`); n != 0 {
			t.Errorf("%s, and yet %d fields are by hand", what, n)
		}
	}
	refused("not asked", nil)
	match := matchNow(t, st, store.MatchFields{Description: "Its words."})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '11'`)
	refused("matched to another title since", match)
	write(t, st, w, true, store.NameFields{}, matchNow(t, st, *match))
	if got, want := nineOf(t, st), "Typed|matched|Gefunden|2001|A line.|Its words.|Matched|-|-"; got != want {
		t.Errorf("asked, the title holds %s, want %s", got, want)
	}

	// What no enrichment gives needs none asked.
	write(t, st, store.FieldsWrite{Back: []string{store.FieldTags, store.FieldMinAge}}, true, store.NameFields{}, nil)
	if found, err := st.WriteFields(ctx, "none", w, true, store.NameFields{}, nil); found || err != nil {
		t.Errorf("an item there is not: %v %v", found, err)
	}
}

// K.C6: the match of an episode is its own and its series'.
func TestKC6AnEpisodesMatchIsItsSeries(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "show", "series", "A Show", "")
	storetest.AddItem(t, st, "ep", "episode", "An Episode", "show")
	of := func() string {
		t.Helper()
		s, err := store.MatchOf(context.Background(), st.Pool(), "ep")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := of()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', 'show', 'tmdb', '20')`)
	matched := of()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET episodenumber = 9 WHERE id = 'ep'`)
	if numbered := of(); before == matched || matched == numbered {
		t.Errorf("the match reads %q, matched %q, numbered anew %q", before, matched, numbered)
	}
}

// K.C6: a locked title takes the write as any other: a field it names is by
// hand, one given back is the next source's though the lock stands, and the lock
// and the fields not named stay.
func TestKC6ALockedTitlesFieldsAreWritten(t *testing.T) {
	st := enrichedTitle(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true`)
	w := typed(details.Title)
	w.Back = []string{details.Description}
	write(t, st, w, true, store.NameFields{}, matchNow(t, st, store.MatchFields{Title: "The Match", Description: "Its words."}))
	if got, want := nineOf(t, st), "Typed|matched|Gefunden|2001|A line.|Its words.|Matched|one,two|-"; got != want {
		t.Errorf("the title holds %s, want %s", got, want)
	}
	wantSources(t, st, "its sources", sidecarTitle, "description ENRICHMENT, genres ENRICHMENT, minage ENRICHMENT, originaltitle ENRICHMENT, "+
		"sorttitle MANUAL, tagline MANUAL, tags MANUAL, title MANUAL, year MANUAL")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE metadatalocked`); n != 1 {
		t.Error("the lock went")
	}
}

// K.C6: an original title and genres given back while the title is locked are
// the next source's from then on, a changed file's too; those that were not stay,
// and so do those given back before the title was locked or set again.
func TestKC6AChangedFileGivesALockedTitleWhatWasGivenBack(t *testing.T) {
	file := func(st *store.Store, original, genre string) {
		t.Helper()
		if err := putDetails(st, details.Gave{Title: "From The File", OriginalTitle: original, Genres: []string{genre}}); err != nil {
			t.Fatal(err)
		}
	}
	both := []string{details.OriginalTitle, details.Genres}
	lock := func(t *testing.T, st *store.Store, locked bool) {
		t.Helper()
		if _, err := st.UpdateItem(context.Background(), sidecarTitle, store.ItemWrite{MetadataLocked: &locked}); err != nil {
			t.Fatal(err)
		}
	}
	for what, c := range map[string]struct {
		do func(t *testing.T, st *store.Store)
		is string // once the file changed
	}{
		"not given back": {func(*testing.T, *store.Store) {}, "From The File|Alt|Old"},
		"both": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
		}, "From The File|Neu|New"},
		"one after the other": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both[:1]}, true, store.NameFields{}, nil)
			write(t, st, store.FieldsWrite{Back: both[1:]}, true, store.NameFields{}, nil)
		}, "From The File|Neu|New"},
		"the genres": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both[1:]}, true, store.NameFields{}, nil)
		}, "From The File|Alt|New"},
		"both, and one set again": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
			write(t, st, typed(details.OriginalTitle), true, store.NameFields{}, nil)
		}, "From The File|Getippt|New"},
		"both, and the genres set by another call": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
			if err := st.SetItemGenres(context.Background(), sidecarTitle, []string{"Typed"}); err != nil {
				t.Fatal(err)
			}
		}, "From The File|Neu|Typed"},
		"both, and locked again": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
			lock(t, st, true)
		}, "From The File|Alt|Old"},
		"both, given back and locked": {func(t *testing.T, st *store.Store) {
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
			lock(t, st, false)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true`)
		}, "From The File|Alt|Old"},
		"both before it was locked": {func(t *testing.T, st *store.Store) {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = false`)
			write(t, st, store.FieldsWrite{Back: both}, true, store.NameFields{}, nil)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true`)
		}, "From The File|Alt|Old"},
	} {
		t.Run(what, func(t *testing.T) {
			st := enrichedTitle(t)
			file(st, "Alt", "Old")
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true`)
			c.do(t, st)
			file(st, "Neu", "New")
			f := strings.Split(nineOf(t, st), "|")
			if got := strings.Join([]string{f[0], f[2], f[6]}, "|"); got != c.is {
				t.Errorf("the title holds %s, want %s", got, c.is)
			}
		})
	}
}

// K.C6: a minimum age emptied by hand stays so while other fields are written.
func TestKC6AMinimumAgeEmptiedStaysAnAdmins(t *testing.T) {
	st := enrichedTitle(t)
	write(t, st, store.FieldsWrite{Set: []string{store.FieldMinAge}}, true, store.NameFields{}, nil)
	write(t, st, typed(details.Title), true, store.NameFields{}, nil)
	if got := sourcesOf(t, st, sidecarTitle); !strings.Contains(got, "minage MANUAL") {
		t.Errorf("its sources: %s", got)
	}
}

// K.C6: genres set or given back are no more those of a file that is gone, which
// the next match replaces.
func TestKC6GenresWrittenAreNoGoneFiles(t *testing.T) {
	for what, w := range map[string]store.FieldsWrite{"set": typed(details.Genres), "given back": {Back: []string{details.Genres}}} {
		t.Run(what, func(t *testing.T) {
			st := enrichedTitle(t)
			for _, g := range []details.Gave{{Genres: []string{"Filed"}}, {}} {
				if err := putDetails(st, g); err != nil {
					t.Fatal(err)
				}
			}
			gone := func() bool {
				t.Helper()
				is, err := st.GenresGone(context.Background(), st.Pool(), sidecarTitle)
				if err != nil {
					t.Fatal(err)
				}
				return is
			}
			if !gone() {
				t.Fatal("the genres of the file that gives them no more are not noted")
			}
			write(t, st, w, true, store.NameFields{}, matchNow(t, st, store.MatchFields{Genres: []string{"Found"}}))
			if gone() {
				t.Error("they are noted still")
			}
		})
	}
}

// K.C6: a sort title given back alone to a file goes with the file, though the
// title stays by hand.
func TestKC6ASortTitleGivenBackAloneGoesWithItsFile(t *testing.T) {
	st := enrichedTitle(t)
	if err := putDetails(st, details.Gave{Title: "From The File"}); err != nil {
		t.Fatal(err)
	}
	write(t, st, typed(details.Title, store.HandSortTitle), true, store.NameFields{}, nil)
	if err := putDetails(st, details.Gave{Title: "Named Anew"}); err != nil {
		t.Fatal(err)
	}
	is := func(what, want string) {
		t.Helper()
		if got := lines(t, st, `SELECT concat_ws('|', title, sorttitle) FROM com_nalet_katalog_items`); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	write(t, st, store.FieldsWrite{Back: []string{store.HandSortTitle}}, true, store.NameFields{}, nil)
	is("given back", "Typed|named anew")
	if _, err := st.PutDetails(context.Background(), sidecarTitle, nil, []string{"/films/a.nfo"}); err != nil {
		t.Fatal(err)
	}
	is("without its file", "Typed|matched")
}

// K.C6: setItemTags waits for whoever writes the title's tags, and says by hand
// of those they gave.
func TestKC6TagsWaitForTheTitlesRow(t *testing.T) {
	st := enrichedTitle(t)
	ctx := context.Background()
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemtags`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET namedby = 'person'`) // which SetItemTags would write first
	tx, holder := holding(t, st, `UPDATE com_nalet_katalog_items SET modifiedby = 'other' RETURNING pg_backend_pid()`)
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag) VALUES ('t', $1, 'one')`, sidecarTitle); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- st.SetItemTags(ctx, sidecarTitle, nil) }()
	waitedFor(t, st, holder)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := sourcesOf(t, st, sidecarTitle); storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemtags`) != 0 ||
		!strings.Contains(got, "tags MANUAL") {
		t.Errorf("no tags, by hand: %s", got)
	}
}

// holding begins a transaction that runs sql, which answers its process.
func holding(t *testing.T, st *store.Store, sql string) (tx pgx.Tx, holder int) {
	t.Helper()
	tx, err := st.Pool().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(context.Background(), sql).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	return tx, holder
}

// waitedFor returns once something waits for what holder holds.
func waitedFor(t *testing.T, st *store.Store, holder int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); storetest.Count(t, st,
		`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holder) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the write did not wait")
		}
	}
}

// K.C6: a write waits for whoever writes the title, a scan or a refresh, and
// what they wrote of the fields it does not name stays.
func TestKC6AWriteWaitsForTheTitlesRow(t *testing.T) {
	st := enrichedTitle(t)
	ctx := context.Background()
	tx, holder := holding(t, st, `UPDATE com_nalet_katalog_items SET title = 'Refreshed', description = 'Refreshed.' RETURNING pg_backend_pid()`)
	defer func() { _ = tx.Rollback(ctx) }()
	done := make(chan error, 1)
	go func() {
		_, err := st.WriteFields(ctx, sidecarTitle, typed(details.Title), true, store.NameFields{}, nil)
		done <- err
	}()
	waitedFor(t, st, holder)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := nineOf(t, st), "Typed|matched|Gefunden|2001|A line.|Refreshed.|Matched|one,two|-"; got != want {
		t.Errorf("the title holds %s, want %s", got, want)
	}
}

// K.C6: a catalog without migration 076 refuses the write, and holds what it
// held.
func TestKC6NoWriteWithoutTheMigration(t *testing.T) {
	st := sidecarCatalog(t)
	storetest.Exec(t, st, without076)
	if _, err := st.WriteFields(context.Background(), sidecarTitle, typed(details.Title), true, store.NameFields{}, nil); err == nil ||
		!strings.Contains(err.Error(), "076") {
		t.Errorf("the write: %v", err)
	}
	if got := lines(t, st, `SELECT title FROM com_nalet_katalog_items`); got != "Scanned Name" {
		t.Errorf("the title is %q", got)
	}
}
