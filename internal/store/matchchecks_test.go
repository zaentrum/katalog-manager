package store_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C48: what speaks against a match, the list of the titles something
// speaks against, and what keeps the rows right.

// kcTitle adds a title of the type with the TMDB id "7", matched.
func kcTitle(t *testing.T, st *store.Store, id, typ string) {
	t.Helper()
	storetest.AddItem(t, st, id, typ, "A Title", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '7')`, id)
}

// kcKeep adds to the title's match what a lookup knows: the match's length and
// year (0: none), the year searched (0: none) and whether the name differs.
func kcKeep(t *testing.T, st *store.Store, id string, minutes, year, searched int, differs bool) {
	t.Helper()
	facts := store.MatchFacts{Searched: &store.SearchedName{}, Differs: func(string, *int32) bool { return differs }}
	if minutes != 0 {
		facts.Minutes = &minutes
	}
	if year != 0 {
		facts.Year = &year
	}
	if searched != 0 {
		y := int32(searched)
		facts.Searched.Year = &y
	}
	name := "Quorvex"
	facts.Searched.Name = &name
	if err := st.KeepMatch(context.Background(), id, "7", facts); err != nil {
		t.Fatal(err)
	}
}

// kcFile gives the title a file of the kind, ms long (0: of no known length).
func kcFile(t *testing.T, st *store.Store, id, kind string, primary bool, ms int64) {
	t.Helper()
	var long *int64
	if ms != 0 {
		long = &ms
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, kind, isprimary, durationms)
		VALUES (gen_random_uuid()::varchar, $1, '/media/' || gen_random_uuid()::varchar, $2, $3, $4)`, id, kind, primary, long)
}

// kcSigns is what speaks against the title's match, "" for nothing.
func kcSigns(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	got, err := st.MatchChecksOf(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	c := got[id]
	if c == nil {
		return "no match"
	}
	var out []string
	number := func(v *int32) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprint(*v)
	}
	if c.Length {
		out = append(out, "length "+number(c.FileMinutes)+"/"+number(c.MatchMinutes))
	}
	if c.Year {
		out = append(out, "year "+number(c.SearchedYear)+"/"+number(c.MatchYear))
	}
	if c.Name {
		out = append(out, "name")
	}
	return strings.Join(out, ", ")
}

const kcMinute = 60_000

// K.C48: more than five minutes apart and more than a tenth of the match's
// length, compared in seconds, of a movie alone.
func TestKC48TheSignOfTheLength(t *testing.T) {
	st := storetest.Open(t)
	for i, c := range []struct {
		name    string
		minutes int
		ms      int64
		want    string
	}{
		{"five minutes of forty", 40, 45 * kcMinute, ""},
		{"a second more", 40, 45*kcMinute + 1000, "length 45/40"},
		{"less than half a second more", 40, 45*kcMinute + 400, ""},
		{"five minutes under", 40, 35 * kcMinute, ""},
		{"a second more under", 40, 35*kcMinute - 1000, "length 35/40"},
		{"a tenth of a hundred", 100, 110 * kcMinute, ""},
		{"a second over a tenth", 100, 110*kcMinute + 1000, "length 110/100"},
		{"a tenth under", 100, 90 * kcMinute, ""},
		{"a second over a tenth under", 100, 90*kcMinute - 1000, "length 90/100"},
		{"over five minutes, under a tenth", 100, 106 * kcMinute, ""},
		{"over a tenth, under five minutes", 30, 34 * kcMinute, ""},
		{"a match without a length", 0, 200 * kcMinute, ""},
		{"a file without a length", 100, 0, ""},
	} {
		id := fmt.Sprintf("len-%d", i)
		kcTitle(t, st, id, "movie")
		kcKeep(t, st, id, c.minutes, 0, 0, false)
		kcFile(t, st, id, "primary", true, c.ms)
		if got := kcSigns(t, st, id); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A series has no length, whatever its match says.
	kcTitle(t, st, "len-series", "series")
	kcKeep(t, st, "len-series", 40, 0, 0, false)
	kcFile(t, st, "len-series", "primary", true, 200*kcMinute)
	if got := kcSigns(t, st, "len-series"); got != "" {
		t.Errorf("a series: %q", got)
	}
}

// K.C48: which length is the file's.
func TestKC48TheLengthOfAMoviesFile(t *testing.T) {
	st := storetest.Open(t)
	title := func(id string) {
		kcTitle(t, st, id, "movie")
		kcKeep(t, st, id, 100, 0, 0, false)
	}
	check := func(id, want string) {
		t.Helper()
		if got := kcSigns(t, st, id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}

	title("its file before its package")
	kcFile(t, st, "its file before its package", "primary", true, 100*kcMinute)
	kcFile(t, st, "its file before its package", "packaged", false, 200*kcMinute)
	check("its file before its package", "")

	title("a package without its original")
	kcFile(t, st, "a package without its original", "original", false, 100*kcMinute)
	kcFile(t, st, "a package without its original", "packaged", false, 130*kcMinute)
	check("a package without its original", "length 130/100")

	title("a file of no known length")
	kcFile(t, st, "a file of no known length", "primary", true, 0)
	kcFile(t, st, "a file of no known length", "packaged", false, 130*kcMinute)
	check("a file of no known length", "length 130/100")

	// Two parts are no two copies to tell apart: their package's, and no sum.
	title("two parts")
	kcFile(t, st, "two parts", "primary", true, 50*kcMinute)
	kcFile(t, st, "two parts", "primary", true, 50*kcMinute)
	check("two parts", "")
	kcFile(t, st, "two parts", "packaged", false, 130*kcMinute)
	check("two parts", "length 130/100")

	// A length set on the title is none of its file's.
	title("a length by hand")
	kcFile(t, st, "a length by hand", "primary", true, 100*kcMinute)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET durationms = $1 WHERE id = 'a length by hand'`, 200*kcMinute)
	check("a length by hand", "")

	// The file was given another: a package made of the one it had says nothing.
	for _, file := range []string{"old", "new"} {
		id := "packaged from the " + file + " file"
		title(id)
		kcFile(t, st, id, "primary", true, 0)
		kcFile(t, st, id, "packaged", false, 130*kcMinute)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = $2 WHERE item_id = $1 AND kind = 'primary'`,
			id, "source-"+file)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, sourceids)
			VALUES (gen_random_uuid()::varchar, $1, 'complete', ARRAY['source-new']::varchar(36)[])`, id)
	}
	check("packaged from the old file", "")
	check("packaged from the new file", "length 130/100")
}

// K.C48: more than one year apart, a movie and a series; the name, unless an
// admin's match has nothing else against it.
func TestKC48TheSignsOfTheYearAndTheName(t *testing.T) {
	st := storetest.Open(t)
	for i, c := range []struct {
		name           string
		typ, by        string
		match, search  int
		differs        bool
		want           string
		wantNameStands bool
	}{
		{"the same year", "movie", "", 2000, 2000, false, "", false},
		{"a year after", "movie", "", 2000, 2001, false, "", false},
		{"a year before", "movie", "", 2000, 1999, false, "", false},
		{"two years after", "movie", "", 2000, 2002, false, "year 2002/2000", false},
		{"two years before", "series", "", 2000, 1998, false, "year 1998/2000", false},
		{"no year searched", "movie", "", 2000, 0, false, "", false},
		{"a match without a year", "movie", "", 0, 2002, false, "", false},
		{"a name", "series", "", 2000, 2000, true, "name", true},
		{"a name of an automation's match", "movie", "AUTOMATION", 2000, 2000, true, "name", true},
		{"a name of an admin's match", "movie", "ADMIN", 2000, 2000, true, "", false},
		{"a name beside a year of an admin's match", "movie", "ADMIN", 2000, 2002, true, "year 2002/2000, name", true},
	} {
		id := fmt.Sprintf("sign-%d", i)
		kcTitle(t, st, id, c.typ)
		if c.by != "" {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET matchedby = $2 WHERE item_id = $1`, id, c.by)
		}
		kcKeep(t, st, id, 0, c.match, c.search, c.differs)
		if got := kcSigns(t, st, id); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A name beside a length of an admin's match.
	kcTitle(t, st, "sign-length", "movie")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET matchedby = 'ADMIN' WHERE item_id = 'sign-length'`)
	kcKeep(t, st, "sign-length", 100, 0, 0, true)
	kcFile(t, st, "sign-length", "primary", true, 130*kcMinute)
	if got := kcSigns(t, st, "sign-length"); got != "length 130/100, name" {
		t.Errorf("a name beside a length of an admin's match: %q", got)
	}
}

// K.C48: an episode and a season have no row, and an extra is no title.
func TestKC48EpisodesAndSeasonsHaveNoRow(t *testing.T) {
	st := storetest.Open(t)
	for _, typ := range []string{"episode", "season", "album"} {
		kcTitle(t, st, "a-"+typ, typ)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matches`); n != 0 {
		t.Errorf("%d rows for titles that are no movie or series", n)
	}
}

// K.C48: a title deleted with its ids does nothing and refuses nothing, its
// row going with it.
func TestKC48ATitleDeletedWithItsIDs(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for name, order := range map[string][]string{
		"the ids first": {`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
			`DELETE FROM com_nalet_katalog_items WHERE id = $1`},
		"the title first": {`DELETE FROM com_nalet_katalog_items WHERE id = $1`,
			`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`},
	} {
		kcTitle(t, st, name, "movie")
		if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
			for _, sql := range order {
				if _, err := tx.Exec(ctx, sql, name); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matches WHERE item_id = $1`, name); n != 0 {
			t.Errorf("%s: the row stayed", name)
		}
	}
}

// K.C48: the check reads the title's id from its ids: a row that lags behind
// says nothing.
func TestKC48ARowThatLagsBehindSaysNothing(t *testing.T) {
	st := storetest.Open(t)
	kcTitle(t, st, "lag", "movie")
	kcKeep(t, st, "lag", 0, 2000, 2005, false)
	if got := kcSigns(t, st, "lag"); got != "year 2005/2000" {
		t.Fatalf("before: %q", got)
	}
	// Another id first: the title has to have one still.
	for _, c := range []struct{ name, id string }{{"of another id", "8"}, {"of an id the title lost", "7"}} {
		name := c.name
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET tmdbid = $1 WHERE item_id = 'lag'`, c.id)
		if name == "of an id the title lost" {
			storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemexternalids DISABLE TRIGGER katalog_match_gone`)
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = 'lag'`)
		}
		if got := kcSigns(t, st, "lag"); got != "no match" {
			t.Errorf("a row %s: %q", name, got)
		}
		page, err := st.MatchChecks(context.Background(), 0, "")
		if err != nil || page.Total != 0 || len(page.Rows) != 0 {
			t.Errorf("a row %s is listed: %d %v", name, page.Total, err)
		}
	}
}

// K.C48: the match's row is the last lock: who keeps what a match is, or settles
// it, holds nothing else while it waits for the row, and keeping does not wait
// for the title.
func TestKC48TheRowIsTheLastLock(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcTitle(t, st, "held", "movie")
	beside, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = beside.Rollback(ctx) }()
	if _, err := beside.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_matches WHERE item_id = 'held' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- st.KeepMatch(ctx, "held", "7", store.MatchFacts{Differs: func(string, *int32) bool { return false }})
	}()
	waiting := func() bool {
		return storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE '%com_nalet_katalog_matches%FOR UPDATE%'
				AND pid <> pg_backend_pid()`) > 0
	}
	for end := time.Now().Add(20 * time.Second); !waiting(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing waited for the row")
		}
	}
	// The title and its ids are free while it waits.
	for _, sql := range []string{
		`SELECT 1 FROM com_nalet_katalog_items WHERE id = 'held' FOR UPDATE NOWAIT`,
		`SELECT 1 FROM com_nalet_katalog_itemexternalids WHERE item_id = 'held' FOR UPDATE NOWAIT`,
	} {
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Errorf("held while the row is waited for: %v", err)
		}
	}
	if err := beside.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// K.C48: settling a call by hand waits for whoever writes the match's row, and
// then sees the id that one committed: the match of it stays.
func TestKC48SettlingBesideAnIDThatArrives(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcTitle(t, st, "late", "movie")
	// A call by hand took the id away and left the row standing.
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemexternalids DISABLE TRIGGER katalog_match_gone`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = 'late'`)
	beside, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = beside.Rollback(ctx) }()
	// Another id is written; the trigger has run, the commit is not through.
	for _, sql := range []string{
		`INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('late-8', 'late', 'tmdb', '8')`,
		`SET CONSTRAINTS ALL IMMEDIATE`,
	} {
		if _, err := beside.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- st.SettleMatch(ctx, "late") }()
	for end := time.Now().Add(20 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND query LIKE '%com_nalet_katalog_matches%' AND pid <> pg_backend_pid()`) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing waited for the row")
		}
	}
	if err := beside.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matches
		WHERE item_id = 'late' AND tmdbid = '8' AND revision = 2`); n != 1 {
		t.Error("the match of the id that arrived was taken away")
	}
}

// kcRow is the title's row: the id it speaks of, the revision, the match's
// length and year and the name searched.
func kcRow(t *testing.T, st *store.Store, id string) (row string) {
	t.Helper()
	if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws(' ', COALESCE(tmdbid, '-'), revision,
			COALESCE(matchminutes::text, '-'), COALESCE(matchyear::text, '-'), COALESCE(searchname, '-'))
		FROM com_nalet_katalog_matches WHERE item_id = $1`, id).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

// K.C48: another id has neither the length nor the year of the one before.
func TestKC48AnotherIDKeepsNoLengthAndYear(t *testing.T) {
	st := storetest.Open(t)
	kcTitle(t, st, "moved", "movie")
	kcKeep(t, st, "moved", 100, 2000, 2000, false)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '8' WHERE item_id = 'moved'`)
	if got, want := kcRow(t, st, "moved"), "8 2 - - Quorvex"; got != want {
		t.Errorf("after another id: %q, want %q", got, want)
	}
}

// K.C48: an id whose source is no longer the reference database leaves the title
// without a match.
func TestKC48AnIDOfAnotherSourceIsNoMatch(t *testing.T) {
	st := storetest.Open(t)
	kcTitle(t, st, "resourced", "movie")
	kcKeep(t, st, "resourced", 100, 2000, 2000, false)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET source = 'imdb' WHERE item_id = 'resourced'`)
	if got, want := kcRow(t, st, "resourced"), "- 1 - - Quorvex"; got != want {
		t.Errorf("after the source changed: %q, want %q", got, want)
	}
}

// K.C48: a name that is settled stays, also where it is settled as none.
func TestKC48ASettledNameStays(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	other := "Another Name"
	keep := func(id string) {
		t.Helper()
		if err := st.KeepMatch(ctx, id, "7", store.MatchFacts{Searched: &store.SearchedName{Name: &other},
			Differs: func(string, *int32) bool { return false }}); err != nil {
			t.Fatal(err)
		}
	}
	kcTitle(t, st, "named", "movie")
	kcKeep(t, st, "named", 100, 2000, 2000, false)
	keep("named")
	if got, want := kcRow(t, st, "named"), "7 1 - - Quorvex"; got != want {
		t.Errorf("a settled name: %q, want %q", got, want)
	}
	kcTitle(t, st, "forgotten", "movie")
	kcKeep(t, st, "forgotten", 100, 2000, 2000, false)
	if err := st.ForgetSearched(ctx, st.Pool(), "forgotten"); err != nil {
		t.Fatal(err)
	}
	keep("forgotten")
	if got, want := kcRow(t, st, "forgotten"), "7 1 - - -"; got != want {
		t.Errorf("a name settled as none: %q, want %q", got, want)
	}
}

// K.C48: a title whose name its details file gave is searched by the one from
// before the file only while no match has written the title.
func TestKC48TheNameFromBeforeADetailsFile(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, id := range []string{"unmatched", "matched"} {
		storetest.AddItem(t, st, id, "movie", "Name Of The File Beside", "")
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 2001,
			fieldsources = '{"title": "FILES", "year": "FILES"}' WHERE id = $1`, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_beforefiles (item_id, title, sorttitle, year)
			VALUES ($1, 'Quorvex', 'quorvex', 1999)`, id)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES ('step', 'matched', 'tmdb', 'done')`)
	got, err := st.SearchedAs(ctx, st.Pool(), "unmatched")
	if err != nil || got.Name == nil || *got.Name != "Quorvex" || got.Year == nil || *got.Year != 1999 {
		t.Errorf("before any match: %+v %v", got, err)
	}
	got, err = st.SearchedAs(ctx, st.Pool(), "matched")
	if err != nil || got.Name != nil || got.Year != nil {
		t.Errorf("of a matched title: %+v %v", got, err)
	}
}

// K.C48: a package of no length is as one without any: it says nothing.
func TestKC48APackageOfNoLength(t *testing.T) {
	st := storetest.Open(t)
	kcTitle(t, st, "empty", "movie")
	kcKeep(t, st, "empty", 100, 0, 0, false)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, kind, isprimary, durationms)
		VALUES ('empty-package', 'empty', '/media/empty', 'packaged', false, 0)`)
	if got := kcSigns(t, st, "empty"); got != "" {
		t.Errorf("a package of length 0: %q", got)
	}
}

// kcUnmigrated takes the migration away again.
func kcUnmigrated(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `DROP FUNCTION katalog_match_id() CASCADE`)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_matches`)
}

// K.C48: the migration waits its turn behind who reads and writes the titles,
// and gets it.
func TestKC48TheMigrationTakesItsTurn(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcUnmigrated(t, st)
	for _, table := range []string{"com_nalet_katalog_items", "com_nalet_katalog_itemexternalids"} {
		beside, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := beside.Exec(ctx, `LOCK TABLE `+table+` IN ROW EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- st.EnsureMatchChecks(ctx) }()
		select {
		case err := <-done:
			t.Fatalf("applied while %s was written: %v", table, err)
		case <-time.After(1500 * time.Millisecond):
		}
		if err := beside.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'katalog_match_%'
			AND tgrelid = to_regclass('com_nalet_katalog_itemexternalids')`); n != 3 {
			t.Fatalf("%d triggers", n)
		}
		kcUnmigrated(t, st)
	}
}

// K.C48: a title matched before has revision 1, nobody and no time, no name,
// and the length and year of its row where they are its match's.
func TestKC48TheTitlesFromBefore(t *testing.T) {
	st := storetest.Open(t)
	kcUnmigrated(t, st)
	title := func(id, typ string, ids ...string) {
		storetest.AddItem(t, st, id, typ, "A Title", "")
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 2000, durationms = 6000000 WHERE id = $1`, id)
		for i := 0; i+1 < len(ids); i += 2 {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
				VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2, NULLIF($3, ''))`, id, ids[i], ids[i+1])
		}
	}
	done := func(id string) {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
			VALUES (gen_random_uuid()::varchar, $1, 'tmdb', 'done')`, id)
	}
	title("matched", "movie", "7", "")
	done("matched")
	title("a series", "series", "7", "")
	done("a series")
	title("locked", "movie", "7", "")
	done("locked")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = 'locked'`)
	title("a length no match wrote", "movie", "7", "")
	done("a length no match wrote")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET durationms = 6000123 WHERE id = 'a length no match wrote'`)
	title("a year by hand", "movie", "7", "")
	done("a year by hand")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ('a year by hand', 'year')`)
	title("a year of the file's name", "movie", "7", "")
	done("a year of the file's name")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET fieldsources = '{"year": "FILE_NAME"}' WHERE id = $1`,
		"a year of the file's name")
	title("handed over, not yet looked up", "movie", "7", "handover")
	title("not matched", "movie")
	title("an episode", "episode", "7", "")

	if err := st.EnsureMatchChecks(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Pool().Query(context.Background(), `SELECT concat_ws(' ', item_id, ':', tmdbid, revision,
			COALESCE(matchedby, '-'), COALESCE(matchedat::text, '-'), COALESCE(matchminutes::text, '-'),
			COALESCE(matchyear::text, '-'), COALESCE(searchname, '-'), COALESCE(searchyear::text, '-'), searched::text)
		FROM com_nalet_katalog_matches ORDER BY item_id COLLATE "C"`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a length no match wrote : 7 1 - - - 2000 - - true",
		"a series : 7 1 - - - 2000 - - true",
		"a year by hand : 7 1 - - 100 - - - true",
		"a year of the file's name : 7 1 - - 100 - - - true",
		"handed over, not yet looked up : 7 1 - - - - - - true",
		// A lock notes the year as set by hand (076).
		"locked : 7 1 - - - - - - true",
		"matched : 7 1 - - 100 2000 - - true",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the titles from before:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// K.C48: the migration of 20,000 titles beside writes that go on: it is applied,
// no write is refused, and every title's row has the id the title has.
func TestKC48TheMigrationBesideWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("a catalog of 20,000 titles")
	}
	st := storetest.Open(t)
	ctx := context.Background()
	kcUnmigrated(t, st)
	const titles = 20000
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, year, durationms, createdat, modifiedat)
		SELECT 't' || g, 'movie', 'A Title ' || g, 2000, 6000000, now(), now() FROM generate_series(1, $1::int) g`, titles)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		SELECT 'e' || g, 't' || g, 'tmdb', g::text FROM generate_series(1, $1::int) g`, titles)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		SELECT 's' || g, 't' || g, 'tmdb', 'done' FROM generate_series(1, $1::int) g`, titles)
	storetest.Exec(t, st, `ANALYZE`)

	// Writers take the two tables in either order: the ids first, as an id's
	// write does, and the title first, as a match by hand does.
	rename := `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = $1`
	again := `UPDATE com_nalet_katalog_itemexternalids SET externalid = externalid || '0' WHERE item_id = $1`
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var writes atomic.Int64
	var longest atomic.Int64
	for w, order := range [][]string{{rename, again}, {again, rename}, {rename}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				id := fmt.Sprintf("t%d", 1+(i*3+w)%titles)
				began := time.Now()
				if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
					for _, sql := range order {
						if _, err := tx.Exec(ctx, sql, id); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Errorf("a write beside the migration: %v", err)
					return
				}
				for took := int64(time.Since(began)); ; {
					was := longest.Load()
					if took <= was || longest.CompareAndSwap(was, took) {
						break
					}
				}
				writes.Add(1)
			}
		}()
	}
	for writes.Load() < 50 {
		time.Sleep(time.Millisecond)
	}
	before, began := writes.Load(), time.Now()
	err := st.EnsureMatchChecks(ctx)
	took, during := time.Since(began), writes.Load()-before
	for after := writes.Load(); writes.Load() < after+50 && !t.Failed(); {
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the migration of %d titles took %v beside %d writes; the longest write took %v", titles, took, during,
		time.Duration(longest.Load()))
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids e
		LEFT JOIN com_nalet_katalog_matches m ON m.item_id = e.item_id
		WHERE m.tmdbid IS DISTINCT FROM e.externalid`); n != 0 {
		t.Errorf("%d titles' rows have another id than the title, or none", n)
	}
}

// kcListed are the ids of a page of the titles to check, the total and the
// cursor of the next.
func kcListed(t *testing.T, st *store.Store, first int32, after string) (string, int32, string) {
	t.Helper()
	page, err := st.MatchChecks(context.Background(), first, after)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range page.Rows {
		ids = append(ids, r.Item.ID)
		if r.Check.ItemID != r.Item.ID {
			t.Errorf("the check of %s stands beside %s", r.Check.ItemID, r.Item.ID)
		}
	}
	next := ""
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	return strings.Join(ids, " "), page.Total, next
}

// kcListedTitle adds a movie to check with that many signs, matched when.
func kcListedTitle(t *testing.T, st *store.Store, id string, signs int, when string) {
	t.Helper()
	kcTitle(t, st, id, "movie")
	searched, minutes := 2000, 0
	if signs >= 2 {
		searched = 2005
	}
	if signs >= 3 {
		minutes = 100
		kcFile(t, st, id, "primary", true, 130*kcMinute)
	}
	kcKeep(t, st, id, minutes, 2000, searched, signs >= 1)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET matchedat = NULLIF($2, '')::timestamptz WHERE item_id = $1`, id, when)
}

// K.C48: the most signs first, then the match made last, those without a time at
// the end, then the id; a cursor holds while titles come and go.
func TestKC48TheListOfTheMatchesToCheck(t *testing.T) {
	st := storetest.Open(t)
	kcListedTitle(t, st, "c", 1, "2026-01-01 10:00:00+00")
	kcListedTitle(t, st, "d", 1, "2026-01-02 10:00:00+00")
	kcListedTitle(t, st, "e", 1, "")
	kcListedTitle(t, st, "f", 1, "")
	kcListedTitle(t, st, "a", 2, "")
	kcListedTitle(t, st, "b", 3, "2025-01-01 10:00:00+00")
	kcListedTitle(t, st, "g", 1, "2026-01-02 10:00:00+00")
	kcListedTitle(t, st, "nothing against it", 0, "2026-01-03 10:00:00+00")

	const all = "b a d g c e f"
	for _, first := range []int32{0, 201, -1, 7} {
		if ids, total, next := kcListed(t, st, first, ""); ids != all || total != 7 || next != "" {
			t.Errorf("first %d: %q of %d, next %q", first, ids, total, next)
		}
	}
	for _, size := range []int32{1, 2, 3} {
		var got []string
		for after, pages := "", 0; pages < 10; pages++ {
			ids, total, next := kcListed(t, st, size, after)
			if total != 7 {
				t.Errorf("a page of %d says %d in all", size, total)
			}
			got = append(got, ids)
			if after = next; after == "" {
				break
			}
		}
		if strings.Join(got, " ") != all {
			t.Errorf("by %d: %q", size, got)
		}
	}

	// Titles come and go between two pages: none is given twice, and those left
	// are given once.
	ids, _, next := kcListed(t, st, 3, "")
	if ids != "b a d" {
		t.Fatalf("the first page: %q", ids)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id IN ('d', 'a')`)
	kcListedTitle(t, st, "new, before the page", 3, "2026-02-01 10:00:00+00")
	kcListedTitle(t, st, "h", 1, "2025-12-01 10:00:00+00")
	rest, total, _ := kcListed(t, st, 10, next)
	if rest != "g c h e f" || total != 7 {
		t.Errorf("after the cursor: %q of %d", rest, total)
	}
	// A page past the last says how many there are.
	_, _, next = kcListed(t, st, 6, "")
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'f'`)
	if ids, total, _ := kcListed(t, st, 6, next); ids != "" || total != 6 {
		t.Errorf("past the last: %q of %d", ids, total)
	}

	for _, bad := range []string{"no cursor", "e30", "eyJsIjoidGl0bGVzIiwidiI6MSwibiI6MSwiaSI6ImEifQ"} {
		_, err := st.MatchChecks(context.Background(), 0, bad)
		var refused *store.TitleRefused
		if !errors.As(err, &refused) || refused.Code != "BAD_CURSOR" {
			t.Errorf("after %q: %v", bad, err)
		}
	}
}

// K.C48: a cursor that isn't one a page answered is refused as such: of another
// version, or written otherwise, which the database would refuse in its words.
func TestKC48ACursorThatIsNotOursIsRefused(t *testing.T) {
	st := storetest.Open(t)
	kcListedTitle(t, st, "a", 1, "2026-01-01 10:00:00+00")
	cursor := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	ours := cursor(`{"l":"matchChecks","v":1,"n":1,"a":"2026-01-01T10:00:00Z","i":"a"}`)
	if _, total, _ := kcListed(t, st, 1, ours); total != 1 {
		t.Fatalf("a cursor of ours: %d in all", total)
	}
	for name, bad := range map[string]string{
		"an older version": `{"l":"matchChecks","v":0,"n":1,"a":"2026-01-01T10:00:00Z","i":"a"}`,
		"a newer version":  `{"l":"matchChecks","v":2,"n":1,"a":"2026-01-01T10:00:00Z","i":"a"}`,
		"a zone too far":   `{"l":"matchChecks","v":1,"n":1,"a":"2026-01-01T10:00:00+23:00","i":"a"}`,
		"another zone":     `{"l":"matchChecks","v":1,"n":1,"a":"2026-01-01T11:00:00+01:00","i":"a"}`,
		"another form":     `{"l":"matchChecks","v":1,"n":1,"a":"2026-01-01T10:00:00.000Z","i":"a"}`,
		"another order":    `{"v":1,"l":"matchChecks","n":1,"i":"a"}`,
		"a field more":     `{"l":"matchChecks","v":1,"n":1,"i":"a","x":1}`,
		"an id of no text": "{\"l\":\"matchChecks\",\"v\":1,\"n\":1,\"i\":\"\xff\"}",
		"half of a pair":   `{"l":"matchChecks","v":1,"n":1,"i":"\ud800"}`,
	} {
		_, err := st.MatchChecks(context.Background(), 0, cursor(bad))
		var refused *store.TitleRefused
		if !errors.As(err, &refused) || refused.Code != "BAD_CURSOR" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// K.C48: without its migration the service keeps nothing and answers nothing.
func TestKC48WithoutTheMigration(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	kcUnmigrated(t, st)
	kcTitle(t, st, "a", "movie")
	if page, err := st.MatchChecks(ctx, 0, ""); err != nil || page.Total != 0 || len(page.Rows) != 0 {
		t.Errorf("the list: %d %v", page.Total, err)
	}
	if got, err := st.MatchChecksOf(ctx, []string{"a"}); err != nil || got["a"] != nil {
		t.Errorf("the check: %v %v", got["a"], err)
	}
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error { return st.ForgetSearched(ctx, tx, "a") }); err != nil {
		t.Errorf("a replaced file: %v", err)
	}
}
