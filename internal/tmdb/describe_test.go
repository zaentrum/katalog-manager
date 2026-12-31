package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C8: a title an admin describes by hand has no match, and nothing but
// a match by hand gives it one.

// state is what the catalog says of the title's match: Item.match's answer, its
// TMDB id, its tmdb step, and how many matches it had.
func (w *wholeWorld) state(t testing.TB, id string) string {
	t.Helper()
	var match string
	if err := json.Unmarshal([]byte(w.answers(t, id)["the API"]), &struct {
		Item struct{ Match *string }
	}{struct{ Match *string }{&match}}); err != nil {
		t.Fatal(err)
	}
	return match + " " + columnOf(t, w.st, `SELECT concat_ws(' ', COALESCE((SELECT externalid FROM com_nalet_katalog_itemexternalids
				WHERE item_id = i.id AND source = 'tmdb'), '-'), COALESCE((SELECT status FROM com_nalet_katalog_itemprocessingsteps
				WHERE item_id = i.id AND step = 'tmdb'), '-'), COALESCE((SELECT revision FROM com_nalet_katalog_matches WHERE item_id = i.id), 0))
		FROM com_nalet_katalog_items i WHERE i.id = $1`, id)
}

func (w *wholeWorld) wantState(t testing.TB, id, when, want string) {
	t.Helper()
	if got := w.state(t, id); got != want {
		t.Errorf("%s: %q, want %q", when, got, want)
	}
}

func (w *wholeWorld) describe(t testing.TB, id string, on bool) {
	t.Helper()
	if err := w.s.DescribeByHand(context.Background(), id, on, nil); err != nil {
		t.Fatalf("DescribeByHand(%v): %v", on, err)
	}
}

// filed names the title's file.
func (w *wholeWorld) filed(t testing.TB, id, name string) {
	t.Helper()
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET path = '/films/' || $2 WHERE item_id = $1`, id, name)
}

// facts are the topics of the facts of the title that wait or were sent.
func (w *wholeWorld) facts(t testing.TB, id string) string {
	t.Helper()
	return columnOf(t, w.st, `SELECT topic FROM com_nalet_katalog_facts WHERE itemid = $1`, id)
}

// theLastIDs are the ids of the match a title had last, which stay for the fact
// of its next one (092_match_whole.sql).
var theLastIDs = regexp.MustCompile(`"ids":\{[^}]*\}`)

// now is every row of the title in one order, without the ids of its last match.
func (w *wholeWorld) now(t testing.TB, id string) string {
	t.Helper()
	lines := strings.Split(theLastIDs.ReplaceAllString(w.rows(t, id), ""), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func TestKC8DescribedByHandTheMatchGoesWithAllItGave(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.filed(t, id, "A Kept Name (2001).mkv")
	facts := w.facts(t, id)
	w.describe(t, id, true)
	w.projected(t)
	if of := films9(w.now(t, id)); len(of) > 0 {
		t.Errorf("the catalog still says of %v: %s", of, says(w.now(t, id), of[0]))
	}
	for from, text := range w.answers(t, id) {
		if of := films9(text); len(of) > 0 {
			t.Errorf("%s still answers of %v: %s", from, of, text)
		}
	}
	if of := films9(w.record(t, id)); len(of) > 0 {
		t.Errorf("the record on disk is still of %v", of)
	}
	w.wantState(t, id, "described", "BY_HAND - not_applicable 1")
	for what, c := range map[string]struct{ sql, want string }{
		"the name is its file's": {`SELECT concat_ws('|', title, sorttitle, year, fieldsources->>'title', fieldsources->>'year')
			FROM com_nalet_katalog_items WHERE id = $1`, "A Kept Name|a kept name|2001|FILE_NAME|FILE_NAME"},
		"marks by hand and of the file stay": {`SELECT source || ' ' || label FROM com_nalet_katalog_mediasegments WHERE item_id = $1`,
			"blackframe Of the file | manual By hand"},
		"a trailer by hand stays": {`SELECT externalid FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1`, "mine"},
		"its pictures are its file's": {`SELECT kind || ' ' || convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1`,
			"backdrop frame backdrop | poster frame poster"},
		"nothing is due": {`SELECT COALESCE(due::text, '-') || COALESCE(tmdbid, '-') FROM com_nalet_katalog_matches WHERE item_id = $1`, "--"},
		"the step says why": {`SELECT details FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tmdb'`,
			describedByHand},
		"no series of films": {`SELECT source FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, ""},
	} {
		if got := columnOf(t, w.st, c.sql, id); got != c.want {
			t.Errorf("%s: %q, want %q", what, got, c.want)
		}
	}
	if now := w.facts(t, id); now != facts {
		t.Errorf("a fact is sent of it: %s, before %s", now, facts)
	}

	// Again: nothing changes.
	row := w.now(t, id)
	w.describe(t, id, true)
	if now := w.now(t, id); now != row {
		t.Errorf("described again it changed:\n%s\nwas\n%s", now, row)
	}
}

func TestKC8WhatAPersonWroteAndAFileGivesStays(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.filed(t, id, "A Kept Name (2001).mkv")
	words, year := "My words", int32(1950)
	if _, err := w.st.UpdateItem(context.Background(), id, store.ItemWrite{Description: &words, Year: &year}); err != nil {
		t.Fatal(err)
	}
	gives(t, w.st, id, details.Gave{Title: "Of The Details", Genres: []string{"Of The Details Too"}})
	w.describe(t, id, true)
	const sql = `SELECT concat_ws('|', i.title, i.description, i.year, i.tagline, (SELECT string_agg(g.name, ',') FROM com_nalet_katalog_itemgenres n
		JOIN com_nalet_katalog_genres g ON g.id = n.genre_id WHERE n.item_id = i.id)) FROM com_nalet_katalog_items i WHERE i.id = $1`
	if got, want := columnOf(t, w.st, sql, id), "Of The Details|My words|1950|Of The Details Too"; got != want {
		t.Errorf("it is %q, want %q", got, want)
	}
	// What it is called once no details file names it.
	if got, want := columnOf(t, w.st, `SELECT concat_ws('|', title, year) FROM com_nalet_katalog_beforefiles WHERE item_id = $1`, id),
		"A Kept Name|2001"; got != want {
		t.Errorf("without its details file it is called %q, want %q", got, want)
	}
	// What is written while it is described by hand stays: the next match is none.
	tagline := "My line"
	if _, err := w.st.UpdateItem(context.Background(), id, store.ItemWrite{Tagline: &tagline}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.s.EnrichOne(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got, want := columnOf(t, w.st, sql, id), "Of The Details|My words|1950|My line|Of The Details Too"; got != want {
		t.Errorf("after a look-up it is %q, want %q", got, want)
	}
}

func TestKC8ATitleNoFileNamesKeepsItsName(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, id)
	w.describe(t, id, true)
	if got := columnOf(t, w.st, `SELECT concat_ws('|', title, year) FROM com_nalet_katalog_items WHERE id = $1`, id); got != "Oldmark Harbour" {
		t.Errorf("it is called %q", got)
	}
	w.wantState(t, id, "described", "BY_HAND - not_applicable 1")
}

func TestKC8NothingButAMatchByHandMatchesIt(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id := w.title(t)
	w.filed(t, id, "Newmark Harbour (2012).mkv") // which a search finds
	storetest.StatusView(t, w.st)
	w.describe(t, id, true)
	w.s.sidecars = w.st
	runSync(&testing.T{}, w.s, syncNow)
	w.f.changed("movie", syncNow.Format("2006-01-02"), oldFilm, newFilm)
	for _, c := range []struct {
		what string
		do   func() error
	}{
		{"the enrich button", func() error {
			status, msg, err := w.s.EnrichOne(ctx, id)
			if status != statusSkipped || msg != describedByHand {
				t.Errorf("the enrich button says %s %q", status, msg)
			}
			return err
		}},
		{"the sweep", func() error { w.s.sweepPending(100, ""); return nil }},
		{"retryNotFound", func() error {
			_, err := w.s.RetryNotFound(ctx, "")
			w.s.sweepPending(100, "movie")
			return err
		}},
		{"a step that waits all the same", func() error {
			storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE item_id = $1 AND step = 'tmdb'`, id)
			w.s.sweepPending(100, "")
			return nil
		}},
		{"a change list", func() error { _, err := w.s.SyncChanges(ctx, syncNow.Add(24*time.Hour)); return err }},
		{"what waits for an answer", func() error { return w.s.DueMatchesPass(ctx) }},
		{"the retries", func() error { w.swept(t); return nil }},
		{"the event of a new title", func() error {
			status, _, err := w.s.EnrichDiscovered(ctx, id, "scan")
			if status != statusNotFound {
				t.Errorf("the event of a new title says %s: its pipeline would not go on", status)
			}
			return err
		}},
		{"a hand-over by ids", func() error {
			handOver(t, w.st, id, "tmdb", fmt.Sprint(newFilm))
			_, _, err := w.s.EnrichDiscovered(ctx, id, "handover")
			return err
		}},
		{"an id of its details file", func() error {
			if _, err := w.st.PutDetails(ctx, id, []store.SidecarFile{{ItemID: id, Role: store.SidecarDetails, Path: "/films/a.nfo", Readable: true,
				Gave: details.Gave{IDs: map[string]string{"tmdb": fmt.Sprint(newFilm)}}}}, nil); err != nil {
				return err
			}
			w.s.EnrichAfterFile(ctx, id)
			return nil
		}},
	} {
		if err := c.do(); err != nil {
			t.Errorf("%s: %v", c.what, err)
		}
		w.wantState(t, id, "after "+c.what, "BY_HAND - not_applicable 1")
	}
	// What a hand-over and a details file say is theirs: an id, and no more.
	if of := films9(w.now(t, id)); slices.Contains(of, oldFilm) {
		t.Errorf("it says of %v", of)
	}
	if got := columnOf(t, w.st, `SELECT concat(description, rating::text, tagline) FROM com_nalet_katalog_items WHERE id = $1`, id); got != "Its own" { // the hand-over's
		t.Errorf("it is told %q", got)
	}
}

func TestKC8AHandOverGivesItNoIds(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.describe(t, id, true)
	handOver(t, w.st, id, "tmdb", fmt.Sprint(newFilm))
	if got := columnOf(t, w.st, `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id); got != "" {
		t.Errorf("it has the ids %s", got)
	}
}

// A field given back on it is the file's again: the metadata service is not
// asked, also where a server from before the setting left an id beside it.
func TestKC8AFieldGivenBackAsksNothing(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.describe(t, id, true)
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES (gen_random_uuid(), $1, 'tmdb', $2)`,
		id, fmt.Sprint(newFilm))
	w.f.forget()
	fields, err := w.s.EnrichedFields(context.Background(), id, []string{details.Title, details.Description})
	if err != nil || fields.Title != "" || fields.Description != "" {
		t.Errorf("the match gives %+v, %v", fields, err)
	}
	if asked := w.f.calls(""); len(asked) > 0 {
		t.Errorf("the service was asked %v", asked)
	}
}

func TestKC8AMatchByHandEndsIt(t *testing.T) {
	w := newWholeWorld(t)
	film := int64(newFilm)
	for name, ctx := range map[string]context.Context{"an admin": context.Background(), "an automation": anAutomation()} {
		id := w.title(t)
		w.describe(t, id, true)
		if _, _, err := w.s.IdentifyOne(ctx, id, "No Such Film", nil); err != nil {
			t.Fatal(err)
		}
		w.wantState(t, id, name+"'s identify that finds nothing", "BY_HAND - not_applicable 1")
		if status, msg, err := w.s.IdentifyOne(ctx, id, "", &film); err != nil || status != statusDone {
			t.Fatalf("%s: %s %s %v", name, status, msg, err)
		}
		w.wantState(t, id, name+"'s identify", "MATCHED 9202 done 2")
		w.projected(t)
		if of := w.one(t, id, name+"'s match"); of != newFilm {
			t.Errorf("%s's match: it is %d", name, of)
		}
		// It is enrichment's again.
		if status, msg, err := w.s.EnrichOne(context.Background(), id); err != nil || status != statusDone {
			t.Errorf("%s: enrichment leaves it still: %s %s %v", name, status, msg, err)
		}
	}
	// OMDb's, which has no TMDB id.
	id := w.title(t)
	w.describe(t, id, true)
	omdbFake(t, w.s, http.StatusOK, map[string]string{"Response": "True", "Title": "Elsewhere", "imdbID": "tt0007777", "Plot": "Known elsewhere."})
	if status, msg, err := w.s.IdentifyOne(context.Background(), id, "Elsewhere", nil); err != nil || status != statusDone {
		t.Fatalf("OMDb's: %s %s %v", status, msg, err)
	}
	w.wantState(t, id, "a match of OMDb", "NOT_MATCHED - done 1")
}

func TestKC8NoMoreByHandIsLeftForTheSweep(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.filed(t, id, "Newmark Harbour (2012).mkv")
	w.describe(t, id, false)
	w.wantState(t, id, "one that is not", "MATCHED 9101 done 1")
	w.describe(t, id, true)
	w.describe(t, id, false)
	w.wantState(t, id, "no more", "NOT_MATCHED - pending 1")
	w.s.sweepPending(100, "")
	w.wantState(t, id, "swept", "MATCHED 9202 done 2")
}

func TestKC8ALookUpUnderWayWritesNothing(t *testing.T) {
	w := newWholeWorld(t)
	for _, path := range []string{"/3/search/movie", "/3/movie/9202", "/3/movie/9202/release_dates", "/3/movie/9202/credits", "/t/p/w780/newmark-p.jpg"} {
		id := w.title(t)
		w.filed(t, id, "Newmark Harbour (2012).mkv")
		w.describe(t, id, true)
		w.describe(t, id, false)
		arrived, release := w.f.hold(path)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = w.s.EnrichOne(context.Background(), id)
		}()
		select {
		case <-arrived:
		case <-done:
			t.Errorf("%s is not asked", path)
			release()
			continue
		}
		w.describe(t, id, true)
		release()
		<-done
		w.describedWholly(t, id, "described while "+path+" was asked")
	}
}

// describedWholly fails where the title is not described by hand, or says
// something of a film but for what its file's name says.
func (w *wholeWorld) describedWholly(t testing.TB, id, when string) {
	t.Helper()
	if got := w.state(t, id); !strings.HasPrefix(got, "BY_HAND - not_applicable ") {
		t.Errorf("%s: %q", when, got)
	}
	left := columnOf(t, w.st, `SELECT x FROM (
			SELECT 'id ' || source FROM com_nalet_katalog_itemexternalids WHERE item_id = $1
			UNION ALL SELECT 'text' FROM com_nalet_katalog_items WHERE id = $1 AND (concat(description, rating::text, durationms::text, certification) <> '')
			UNION ALL SELECT 'credit' FROM com_nalet_katalog_itempeople WHERE item_id = $1
			UNION ALL SELECT 'genre' FROM com_nalet_katalog_itemgenres WHERE item_id = $1
			UNION ALL SELECT 'trailer' FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1 AND source = 'tmdb'
			UNION ALL SELECT 'chapter' FROM com_nalet_katalog_itemchapters WHERE item_id = $1 AND source = 'lookup'
			UNION ALL SELECT 'mark' FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source IN ('tidb', 'chaptersdb')
			UNION ALL SELECT 'picture' FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND encode(bytes, 'escape') NOT LIKE '%frame%'
			UNION ALL SELECT 'due' FROM com_nalet_katalog_matches WHERE item_id = $1 AND (due IS NOT NULL OR tmdbid IS NOT NULL)) q(x)`, id)
	if left != "" {
		t.Errorf("%s it still has of a match: %s", when, left)
	}
}

func TestKC8ASeriesIsDescribedWithItsEpisodes(t *testing.T) {
	w := newShows(t)
	ids := w.series(t)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET scantitle = 'A Folder' WHERE id = $1`, ids[0])
	if err := w.s.DescribeByHand(context.Background(), ids[0], true, nil); err != nil {
		t.Fatal(err)
	}
	w.projected(t)
	if got := columnOf(t, w.st, `SELECT concat_ws('|', title, year) FROM com_nalet_katalog_items WHERE id = $1`, ids[0]); got != "A Folder" {
		t.Errorf("it is called %q", got)
	}
	for i, id := range ids {
		if of := films9(w.now(t, id)); len(of) > 0 {
			t.Errorf("%d still says of %v: %s", i, of, says(w.now(t, id), of[0]))
		}
		if i == 1 {
			continue // a season has no match
		}
		if got := w.state(t, id); !strings.HasPrefix(got, "BY_HAND ") {
			t.Errorf("%d is %q", i, got)
		}
	}
	if got := w.listed(t, ids[0]); got != "" {
		t.Errorf("its list of episodes stays: %s", got)
	}
	// By hand it is matched again, its episodes with it.
	w.identify(t, ids[0], newFilm)
	w.projected(t)
	if of := w.oneShow(t, ids, "matched again"); of != newFilm {
		t.Errorf("it is %d", of)
	}
}

func TestKC8WhoIsDescribedByHandInTheLists(t *testing.T) {
	w := newWholeWorld(t)
	matched, by, none := w.title(t), w.title(t), w.title(t)
	w.describe(t, by, true)
	w.describe(t, none, true)
	w.describe(t, none, false)
	for _, c := range []struct{ match, want string }{{store.MatchMatched, matched}, {store.MatchByHand, by}, {store.MatchNotMatched, none}} {
		page, err := w.st.Titles(context.Background(), store.TitleFilter{Match: c.match}, store.TitleOrder{}, 10, "")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range page.Rows {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s picks %v, want %s", c.match, got, c.want)
		}
	}
	if page, err := w.st.MatchChecks(context.Background(), 50, ""); err != nil {
		t.Fatal(err)
	} else if slices.ContainsFunc(page.Rows, func(r store.MatchCheckRow) bool { return r.Item.ID == by }) {
		t.Error("a title described by hand is a match to check")
	}
}

func TestKC8WhatIsRefused(t *testing.T) {
	w := newShows(t)
	ids := w.series(t)
	for id, code := range map[string]string{"nobody": "NOT_FOUND", ids[1]: "MOVIE_OR_SERIES_ONLY", ids[2]: "MOVIE_OR_SERIES_ONLY"} {
		for what, do := range map[string]func() error{
			"describeByHand": func() error { return w.s.DescribeByHand(context.Background(), id, true, nil) },
			"matchCandidates": func() error {
				_, err := w.s.MatchCandidates(context.Background(), id, "", nil)
				return err
			},
		} {
			var refused *graph.ExtraRefused
			if err := do(); !errors.As(err, &refused) || refused.Code != code {
				t.Errorf("%s of %s: %v, want %s", what, id, err, code)
			}
		}
	}
}

// K.C8: killed at any of its statements, the title has its match or is described
// by hand, wholly.
func TestKC8KilledAtAnyStatementItIsTheOneOrTheOther(t *testing.T) {
	w := newWholeWorld(t)
	c := &cut{}
	s := w.service(t, w.beside(t, c))
	warm := w.title(t)
	if err := s.DescribeByHand(context.Background(), warm, true, nil); err != nil {
		t.Fatal(err)
	}
	again := w.title(t)
	was := w.whole(t, again, oldFilm)
	c.set(0)
	if err := s.DescribeByHand(context.Background(), again, true, nil); err != nil {
		t.Fatal(err)
	}
	statements := c.set(0)
	left := map[bool]int{}
	for at := 1; at <= statements+1; at++ {
		id := w.title(t)
		c.set(at)
		err := s.DescribeByHand(context.Background(), id, true, nil)
		c.set(0)
		when := fmt.Sprintf("killed at statement %d of %d", at, statements)
		described := strings.HasPrefix(w.state(t, id), "BY_HAND")
		if left[described]++; described {
			w.describedWholly(t, id, when)
		} else {
			if err == nil {
				t.Errorf("%s it says that it is done", when)
			}
			if got := w.whole(t, id, oldFilm); got != was {
				t.Errorf("%s it is\n%s\nwas\n%s", when, got, was)
			}
		}
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		if t.Failed() {
			return
		}
	}
	if left[true] == 0 || left[false] == 0 {
		t.Errorf("killed before and after: %v", left)
	}
}

// K.C8: beside each other writer of the title, over and over: none waits for
// good, none is lost, and after each round the title is described by hand,
// wholly, or is one film an identify made it.
func TestKC8DescribedBesideEveryOtherWriter(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 12)
	base := newWholeWorld(t)
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	other.unmatched = true
	for name, do := range writers(t, other) {
		t.Run(name, func(t *testing.T) {
			dead.take()
			id := base.title(t)
			ends := map[string]int{}
			for n := range rounds {
				ahead := time.Duration(rand.IntN(4000)-2000) * time.Microsecond
				both := make(chan error, 2)
				// In every second round with what was seen before both.
				var seen *string
				if n%2 == 1 {
					s := base.seen(t, id)
					seen = &s
				}
				changed := false
				go func() {
					time.Sleep(max(0, -ahead))
					err := w.s.DescribeByHand(ctx, id, true, seen)
					code := codeOf(err)
					if changed = seen != nil && code == "MATCH_CHANGED"; changed || name == "a delete" && code == "NOT_FOUND" {
						err = nil
					}
					both <- err
				}()
				go func() {
					time.Sleep(max(0, ahead))
					both <- do(id, n)
				}()
				for range 2 {
					select {
					case err := <-both:
						if err != nil {
							t.Fatalf("round %d: %v", n, err)
						}
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				if storetest.Count(t, base.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, id) == 0 {
					ends["gone"]++
					id = base.title(t)
					continue
				}
				described := columnOf(t, base.st, `SELECT (described IS NOT NULL)::text FROM com_nalet_katalog_matches WHERE item_id = $1`, id) == "true"
				if changed {
					if ends["changed since"]++; described {
						t.Fatalf("round %d: refused it is described by hand all the same", n)
					}
				} else if described {
					ends["described"]++
					if of := films9(columnOf(t, base.st, `SELECT source || ' "' || externalid || '"' FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)); len(of) > 0 {
						t.Fatalf("round %d: described by hand it has the ids of %v", n, of)
					}
					if name != "an age by hand" && name != "a person's edit" && name != "a scan" && name != "an analyzer's chapters" {
						base.describedWholly(t, id, fmt.Sprintf("round %d", n))
					}
				} else {
					if ends["matched"]++; name != "another identify" {
						t.Fatalf("round %d: it is described by hand no more", n)
					}
					if of := films9(base.rows(t, id)); !slices.Equal(of, []int64{oldFilm}) {
						t.Fatalf("round %d: it is of %v", n, of)
					}
				}
				if t.Failed() {
					return
				}
				base.identify(t, id, oldFilm)
			}
			if gave := dead.take(); len(gave) > 0 {
				t.Errorf("%d deadlocks, the first: %s", len(gave), gave[0])
			}
			t.Logf("%d rounds: %v", rounds, ends)
			storetest.Exec(t, base.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		})
	}
}
