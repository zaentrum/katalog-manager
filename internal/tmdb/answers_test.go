package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C50: what an admin says of a title's match and of its file is of this
// match and this file, and goes with either.

// theAnswer is the answer's own row among a title's.
var theAnswer = regexp.MustCompile(`(com_nalet_katalog_matchanswers: )\{.*\}`)

// codeOf is the code err is refused with, "" for none; any other error is itself.
func codeOf(err error) string {
	var match *store.MatchRefused
	var other *graph.ExtraRefused
	switch {
	case err == nil:
		return ""
	case errors.As(err, &match):
		return match.Code
	case errors.As(err, &other):
		return other.Code
	}
	return err.Error()
}

// ask is what one says who saw seen of the match.
func ask(seen string, wrong bool) store.MatchAsk {
	return store.MatchAsk{Seen: &seen, FileWrong: wrong}
}

// seen is what one sees of the title's match now.
func (w *wholeWorld) seen(t testing.TB, id string) string {
	t.Helper()
	return columnOf(t, w.st, `SELECT katalog_match_seen(id) FROM com_nalet_katalog_items WHERE id = $1`, id)
}

// asks is what one says who sees the title now.
func (w *wholeWorld) asks(t testing.TB, id string, wrong bool) store.MatchAsk {
	t.Helper()
	return ask(w.seen(t, id), wrong)
}

func (w *wholeWorld) revision(t testing.TB, id string) int {
	t.Helper()
	return storetest.Count(t, w.st, `SELECT COALESCE((SELECT revision FROM com_nalet_katalog_matches WHERE item_id = $1), 0)`, id)
}

// answer is the title's answer that says something still, "" for none.
func (w *wholeWorld) answer(t testing.TB, id string) string {
	t.Helper()
	of, err := w.st.MatchChecksOf(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if of[id] == nil || of[id].Answer == nil {
		return ""
	}
	return of[id].Answer.Answer
}

// source gives the title's file a source, and answers its id.
func (w *wholeWorld) source(t testing.TB, id string) string {
	t.Helper()
	source := "50" + id[2:]
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		SELECT $2, item_id, 'a.mkv', path, 1000, 'present' FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, id, source)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = $2 WHERE item_id = $1`, id, source)
	return source
}

// told are the facts of the title that wait, in the order they were written, each
// as its topic's last word, its outcome and what it names; and takes them away.
func (w *wholeWorld) told(t testing.TB, id string) string {
	t.Helper()
	out := columnOfInOrder(t, w.st, `SELECT concat_ws(' ', split_part(topic, '.', 3), data->>'outcome', COALESCE(data->>'missing', data->>'after'))
		FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic IN ('catalog.item.matched', 'catalog.file.wrong') ORDER BY id`, id)
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_facts WHERE itemid = $1`, id)
	return out
}

func columnOfInOrder(t testing.TB, st *store.Store, sql string, args ...any) string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, " | ")
}

// saying matches the title by hand to the film, with a said of the match it has.
func (w *wholeWorld) saying(id string, film int64, a store.MatchAsk) error {
	return ended(w.s.IdentifyAsked(context.Background(), id, "", &film, a))
}

// K.C50: a match by hand that says the file is another movie tells the new match
// and then that the one before is missing, by its ids alone.
func TestKC50AMatchByHandSaysThatTheFileIsAnotherMovie(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	source := w.source(t, id)
	factstest.Send(t, w.st)
	if err := w.saying(id, newFilm, w.asks(t, id, true)); err != nil {
		t.Fatal(err)
	}
	if got := w.revision(t, id); got != 2 {
		t.Errorf("the revision is %d", got)
	}
	inOrder := columnOfInOrder(t, w.st, `SELECT topic FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic IN ('catalog.item.matched', 'catalog.file.wrong') ORDER BY id`, id)
	if inOrder != "catalog.item.matched | catalog.file.wrong" {
		t.Errorf("written: %s", inOrder)
	}
	all := factstest.Send(t, w.st)
	matched, wrong := factstest.Of(factstest.ItemMatched, all), factstest.Of(factstest.FileWrong, all)
	if len(matched) != 1 || len(wrong) != 1 {
		t.Fatalf("told %+v", all)
	}
	got := wrong[0]
	if got.ItemID != id || got.Outcome != "other" || got.By != "admin" || !got.Kept || got.SourceID != source ||
		fmt.Sprint(got.Missing) != "map[imdb:tt0009101 tmdb:9101]" || fmt.Sprint(got.ExternalIDs) != "map[imdb:tt0009202 tmdb:9202]" {
		t.Errorf("told %+v", got.Fields)
	}
	if got.OccurredAt < matched[0].OccurredAt {
		t.Errorf("missing since %s, before the match of %s", got.OccurredAt, matched[0].OccurredAt)
	}
	said, _ := json.Marshal(got.Fields)
	if text := strings.ToLower(string(said)); strings.Contains(text, "harbour") || strings.Contains(text, "mkv") || strings.Contains(text, "a file") {
		t.Errorf("the fact names more than ids: %s", said)
	}
	// Without fileWrong only what was seen is looked at, and nothing is missing.
	if err := w.saying(id, oldFilm, w.asks(t, id, false)); err != nil {
		t.Fatal(err)
	}
	if got := w.told(t, id); !strings.HasPrefix(got, "matched changed ") || strings.Contains(got, "wrong") {
		t.Errorf("told %q", got)
	}
	// Who says nothing of the match goes on as before.
	w.identify(t, id, newFilm)
	if got := w.revision(t, id); got != 4 {
		t.Errorf("the revision is %d", got)
	}
}

// K.C50: each refusal of identify by its name, nothing changed and nothing told.
func TestKC50WhatIdentifyRefuses(t *testing.T) {
	w := newShows(t)
	show := w.series(t)
	film := w.title(t)
	bare := w.title(t)
	w.describe(t, bare, true)
	fresh := "f0000000-0000-4000-8000-000000000001"
	storetest.AddItem(t, w.st, fresh, "movie", "A File", "")
	fileless := w.title(t)
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, fileless)
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_facts`)
	for _, c := range []struct {
		what, id string
		to       int64
		ask      store.MatchAsk
		code     string
	}{
		{"another was seen", film, newFilm, w.asks(t, bare, false), "MATCH_CHANGED"},
		{"nothing was seen, the file wrong", film, newFilm, ask("", true), "MATCH_CHANGED"},
		{"what was seen is not said", film, newFilm, store.MatchAsk{FileWrong: true}, "SEEN_NEEDED"},
		{"the match it has", film, oldFilm, w.asks(t, film, true), "SAME_MATCH"},
		{"a title described by hand", bare, newFilm, w.asks(t, bare, true), "NOT_MATCHED"},
		{"a title never matched", fresh, newFilm, store.MatchAsk{FileWrong: true}, "NOT_MATCHED"},
		{"a title without a file", fileless, newFilm, w.asks(t, fileless, true), "NO_FILE"},
		{"a series' file", show[0], newFilm, w.asks(t, show[0], true), "NOT_FOR_SERIES"},
		{"a series, another was seen", show[0], newFilm, w.asks(t, film, false), "MATCH_CHANGED"},
		{"a season's file", show[1], newFilm, w.asks(t, show[1], true), "NOT_FOR_SERIES"},
		{"an episode's file", show[2], newFilm, w.asks(t, show[2], true), "MOVIE_OR_SERIES_ONLY"},
		{"an episode, seen", show[2], newFilm, w.asks(t, show[2], false), "MOVIE_OR_SERIES_ONLY"},
	} {
		was := w.now(t, c.id)
		if got := codeOf(w.saying(c.id, c.to, c.ask)); got != c.code {
			t.Errorf("%s: %q, want %s", c.what, got, c.code)
		}
		if now := w.now(t, c.id); now != was {
			t.Errorf("%s: it changed\n%s\nwas\n%s", c.what, now, was)
		}
		if got := w.told(t, c.id); got != "" {
			t.Errorf("%s: told %s", c.what, got)
		}
	}
	// A series is matched with what was seen, too, and a title without a file with
	// another match.
	if err := w.saying(fileless, newFilm, w.asks(t, fileless, false)); err != nil {
		t.Errorf("a title without a file: %v", err)
	}
	if err := w.saying(show[0], newFilm, w.asks(t, show[0], false)); err != nil || w.revision(t, show[0]) != 2 {
		t.Errorf("a series: %v, revision %d", err, w.revision(t, show[0]))
	}
}

// K.C50: what was seen is looked at once more where the match is written: of two
// who saw the same match one is refused, whatever each asks.
func TestKC50OfTwoWhoSawTheSameMatchOneIsRefused(t *testing.T) {
	w := newWholeWorld(t)
	other := w.on(t, w.beside(t, nil))
	id := w.title(t)
	for n := range times(t, "KATALOG_TEST_ROUNDS", 20) {
		w.told(t, id)
		was, seen := w.revision(t, id), w.seen(t, id)
		to := []int64{newFilm, oldFilm}[n%2]
		errs := make(chan error, 2)
		go func() { errs <- w.saying(id, to, ask(seen, true)) }()
		go func() { errs <- other.saying(id, to, ask(seen, true)) }()
		a, b := codeOf(<-errs), codeOf(<-errs)
		if a+b != "MATCH_CHANGED" {
			t.Fatalf("round %d: %q and %q", n, a, b)
		}
		if got := w.revision(t, id); got != was+1 {
			t.Fatalf("round %d: the revision is %d, was %d", n, got, was)
		}
		if got := w.told(t, id); strings.Count(got, "wrong other") != 1 || strings.Count(got, "matched") != 1 {
			t.Fatalf("round %d: told %s", n, got)
		}
	}
}

// K.C50: an answer changes nothing but itself; PART tells that the movie is
// missing, RIGHT tells nothing and takes nothing back; the same again is none.
func TestKC50AnAnswerChangesNothingElse(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	id := w.title(t)
	source := w.source(t, id)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET searched = true, searchyear = 1950 WHERE item_id = $1`, id)
	listed := func() int32 {
		t.Helper()
		page, err := w.st.MatchChecks(ctx, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		return page.Total
	}
	if n := listed(); n != 1 {
		t.Fatalf("%d titles to check", n)
	}
	factstest.Send(t, w.st)
	was := w.now(t, id)
	at := ""
	for i, c := range []struct {
		answer string
		told   int
	}{{"RIGHT", 0}, {"RIGHT", 0}, {"PART", 1}, {"PART", 0}, {"RIGHT", 0}, {"PART", 1}} {
		before := at
		if err := w.st.AnswerMatch(ctx, id, w.seen(t, id), c.answer); err != nil {
			t.Fatal(err)
		}
		at = columnOf(t, w.st, `SELECT answer || ' ' || answeredat FROM com_nalet_katalog_matchanswers WHERE item_id = $1`, id)
		if same := i == 1 || i == 3; (at == before) != same {
			t.Errorf("%d: %s is kept as %q, was %q", i, c.answer, at, before)
		}
		if got := w.answer(t, id); got != c.answer {
			t.Errorf("%d: the answer is %q", i, got)
		}
		wrong := factstest.Of(factstest.FileWrong, factstest.Send(t, w.st))
		if len(wrong) != c.told {
			t.Fatalf("%d: %s told %+v", i, c.answer, wrong)
		}
		if c.told == 1 && (wrong[0].Outcome != "part" || !wrong[0].Kept || wrong[0].SourceID != source || wrong[0].By != "admin" ||
			fmt.Sprint(wrong[0].Missing) != "map[imdb:tt0009101 tmdb:9101]") {
			t.Errorf("%d: told %+v", i, wrong[0].Fields)
		}
		if n := listed(); n != 0 {
			t.Errorf("%d: it is listed once it is answered", i)
		}
	}
	if now := theAnswer.ReplaceAllString(w.now(t, id), "$1"); now != was {
		t.Errorf("answered it is\n%s\nwas\n%s", now, was)
	}
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'com_nalet_katalog_matchanswers'
		AND column_name ~ '(by|user|who|subject)$'`); n != 0 {
		t.Error("who answered is kept")
	}
}

// K.C50: an answer is of this match and this file: with another of either it says
// nothing, and the title is listed again; a file that only went elsewhere is the
// same.
func TestKC50AnAnswerGoesWithItsMatchAndItsFile(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	sql := func(text string) func(string) error {
		return func(id string) error { _, err := w.st.Pool().Exec(ctx, text, id); return err }
	}
	const newSource = `WITH s AS (INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
			VALUES (gen_random_uuid()::varchar, $1::varchar, 'b.mkv', '/media/b-' || $1::varchar || '.mkv', 1000, 'present') RETURNING id, arrivalpath)
		UPDATE com_nalet_katalog_playbackassets a SET sourceid = s.id, path = s.arrivalpath FROM s WHERE a.item_id = $1::varchar`
	// A move gives the file its time again, which goes with a path (066).
	moved := func(id string) error {
		for _, text := range []string{`UPDATE com_nalet_katalog_itemsources SET arrivalpath = '/fast/' || item_id WHERE item_id = $1`,
			`UPDATE com_nalet_katalog_playbackassets SET path = '/fast/' || item_id WHERE item_id = $1`,
			`UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = '2026-04-04' WHERE item_id = $1`} {
			if err := sql(text)(id); err != nil {
				return err
			}
		}
		return nil
	}
	for what, c := range map[string]struct {
		sourced bool
		do      func(id string) error
		stays   bool
	}{
		"another match":              {true, func(id string) error { return w.saying(id, newFilm, store.MatchAsk{}) }, false},
		"the same match again":       {true, func(id string) error { return w.saying(id, oldFilm, store.MatchAsk{}) }, false},
		"described by hand":          {true, func(id string) error { return w.s.DescribeByHand(ctx, id, true, nil) }, false},
		"another file":               {true, sql(newSource), false},
		"another file, none known":   {false, sql(`UPDATE com_nalet_katalog_playbackassets SET path = path || '.new' WHERE item_id = $1`), false},
		"written over":               {false, sql(`UPDATE com_nalet_katalog_playbackassets SET sizebytes = 77 WHERE item_id = $1`), false},
		"written over, as long":      {false, sql(`UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = '2026-05-05' WHERE item_id = $1`), false},
		"as long, the same hash":     {true, sql(`UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = '2026-05-05' WHERE item_id = $1`), false},
		"another file beside it":     {true, sql(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES (gen_random_uuid()::varchar, $1::varchar, '/media/c-' || $1::varchar, true)`), false},
		"its file is gone":           {true, sql(`DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`), false},
		"moved to another storage":   {true, moved, true},
		"a person's edit":            {true, sql(`UPDATE com_nalet_katalog_items SET title = 'By hand', modifiedat = now() WHERE id = $1`), true},
		"a sweep":                    {true, func(id string) error { return ended(w.s.EnrichOne(ctx, id)) }, true},
		"its first source was found": {false, func(id string) error { w.source(t, id); return nil }, true},
	} {
		t.Run(what, func(t *testing.T) {
			id := w.title(t)
			if c.sourced {
				w.source(t, id)
			}
			storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 1000, filemodifiedat = '2026-04-04' WHERE item_id = $1`, id)
			storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemsources SET qh1 = 'sha256:' || repeat('0', 64) WHERE item_id = $1`, id)
			if err := w.st.AnswerMatch(ctx, id, w.seen(t, id), store.AnswerRight); err != nil {
				t.Fatal(err)
			}
			if w.answer(t, id) != "RIGHT" {
				t.Fatal("it is not answered")
			}
			seen := w.seen(t, id)
			if err := c.do(id); err != nil {
				t.Fatal(err)
			}
			if got := w.answer(t, id); (got == "RIGHT") != c.stays {
				t.Errorf("the answer is %q after", got)
			}
			// What was seen is another then, too. That a first source is known now
			// is seen, though the file is the same.
			if same := w.seen(t, id) == seen; same != (c.stays && what != "its first source was found") {
				t.Errorf("what is seen is the same after: %v", same)
			}
		})
	}
}

// K.C50: a series takes RIGHT alone, an episode both, to its series' match; and an
// episode's answer is of its numbers.
func TestKC50AnswersOfASeriesAndItsEpisodes(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	ids := w.series(t)
	unnumbered := "f0000000-0000-4000-8000-000000000002"
	storetest.AddItem(t, w.st, unnumbered, "episode", "No Number", ids[0])
	empty := "f0000000-0000-4000-8000-000000000003"
	storetest.AddItem(t, w.st, empty, "episode", "No File", ids[0])
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 9 WHERE id = $1`, empty)
	factstest.Send(t, w.st)
	for _, c := range []struct {
		what, id string
		seen     string
		answer   string
		code     string
	}{
		{"PART of a series", ids[0], ids[0], "PART", "NOT_FOR_SERIES"},
		{"PART of a season", ids[1], ids[1], "PART", "NOT_FOR_SERIES"},
		{"RIGHT of a season", ids[1], ids[1], "RIGHT", "NOT_MATCHED"},
		{"no title", "nobody", ids[0], "RIGHT", "NOT_FOUND"},
		{"what was seen of another episode", ids[2], ids[3], "PART", "MATCH_CHANGED"},
		{"what was seen of its series", ids[2], ids[0], "PART", "MATCH_CHANGED"},
		{"an episode without its numbers", unnumbered, unnumbered, "PART", "NOT_MATCHED"},
		{"RIGHT of an episode without its numbers", unnumbered, unnumbered, "RIGHT", ""},
		{"an episode without a file", empty, empty, "PART", "NO_FILE"},
		{"RIGHT of a series", ids[0], ids[0], "RIGHT", ""},
		{"RIGHT of an episode", ids[3], ids[3], "RIGHT", ""},
		{"PART of an episode in a season", ids[2], ids[2], "PART", ""},
	} {
		if got := codeOf(w.st.AnswerMatch(ctx, c.id, w.seen(t, c.seen), c.answer)); got != c.code {
			t.Errorf("%s: %q, want %q", c.what, got, c.code)
		}
		want := c.answer
		if c.code != "" {
			want = ""
		}
		if got := w.answer(t, c.id); got != want {
			t.Errorf("%s: the answer is %q", c.what, got)
		}
	}
	wrong := factstest.Of(factstest.FileWrong, factstest.Send(t, w.st))
	if len(wrong) != 1 || wrong[0].ItemID != ids[2] || wrong[0].Missing["seasonNumber"] != float64(1) || wrong[0].Missing["episodeNumber"] != float64(1) ||
		wrong[0].Missing["tmdb"] != "9101" {
		t.Fatalf("told %+v", wrong)
	}
	// Another number is another episode.
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET episodenumber = 5 WHERE id = $1`, ids[3])
	if got := w.answer(t, ids[3]); got != "" {
		t.Errorf("of another episode number the answer is %q", got)
	}
	// The series' next match ends every answer.
	w.identify(t, ids[0], newFilm)
	for _, id := range ids {
		if got := w.answer(t, id); got != "" {
			t.Errorf("%s is answered %q once its series has another match", id, got)
		}
	}
}

// K.C50: the fact and its change are one: where the fact can't be written, neither
// the match nor the answer is there.
func TestKC50NoChangeWithoutItsFact(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.told(t, id)
	was := w.now(t, id)
	storetest.Exec(t, w.st, `CREATE FUNCTION no_wrong() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.topic = 'catalog.file.wrong' THEN RAISE EXCEPTION 'no fact today'; END IF; RETURN NEW; END $$`)
	storetest.Exec(t, w.st, `CREATE TRIGGER no_wrong BEFORE INSERT ON com_nalet_katalog_facts FOR EACH ROW EXECUTE FUNCTION no_wrong()`)
	if err := w.saying(id, newFilm, w.asks(t, id, true)); err == nil {
		t.Error("identify says that it is done")
	}
	if err := w.st.AnswerMatch(context.Background(), id, w.seen(t, id), store.AnswerPart); err == nil {
		t.Error("answerMatch says that it is done")
	}
	if now := w.now(t, id); now != was || w.answer(t, id) != "" || w.told(t, id) != "" {
		t.Errorf("it is\n%s\nwas\n%s", now, was)
	}
}

// K.C50: killed at any statement, an identify that says the file is wrong has both
// the match and its two facts, or none of them.
func TestKC50AnIdentifyKilledAtAnyStatementTellsWhatItDid(t *testing.T) {
	w := newWholeWorld(t)
	c := &cut{}
	s := w.service(t, w.beside(t, c))
	film := int64(newFilm)
	warm := w.title(t)
	if err := ended(s.IdentifyAsked(context.Background(), warm, "", &film, w.asks(t, warm, true))); err != nil {
		t.Fatal(err)
	}
	again := w.title(t)
	said := w.asks(t, again, true)
	c.set(0)
	if err := ended(s.IdentifyAsked(context.Background(), again, "", &film, said)); err != nil {
		t.Fatal(err)
	}
	statements := c.set(0)
	step := 1
	if testing.Short() {
		step = 7
	}
	left := map[string]int{}
	for at := 1; at <= statements+1; at += step {
		id := w.title(t)
		w.told(t, id)
		said := w.asks(t, id, true)
		c.set(at)
		_, _, _ = s.IdentifyAsked(context.Background(), id, "", &film, said)
		c.set(0)
		got := fmt.Sprint(w.revision(t, id), " ", w.told(t, id))
		left[got]++
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
	delete(left, `1 `)
	delete(left, `2 matched changed {"imdb": "tt0009202", "tmdb": "9202"} | wrong other {"imdb": "tt0009101", "tmdb": "9101"}`)
	if len(left) != 0 {
		t.Errorf("killed at each of %d statements it is also %v", statements, left)
	}
}

// movers are the other writers of a movie with those that move or replace its file.
func movers(t *testing.T, other *wholeWorld) map[string]func(id string, n int) error {
	t.Helper()
	ctx := context.Background()
	all := maps.Clone(writers(t, other))
	exec := func(texts ...string) func(string, int) error {
		return func(id string, n int) error {
			return store.Again(func() error {
				return pgx.BeginFunc(ctx, other.st.Pool(), func(tx pgx.Tx) error {
					for _, text := range texts {
						if _, err := tx.Exec(ctx, text, id, fmt.Sprint(n)); err != nil {
							return err
						}
					}
					return nil
				})
			})
		}
	}
	all["a replaced file"] = exec(
		`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
			SELECT left(md5($1 || $2 || random()), 36), id, 'r.mkv', '/media/' || $1 || '-' || $2 || '-' || random(), 1000, 'present' FROM com_nalet_katalog_items WHERE id = $1`,
		`UPDATE com_nalet_katalog_playbackassets a SET sourceid = s.id, path = s.arrivalpath FROM com_nalet_katalog_itemsources s
			WHERE a.item_id = $1 AND $2 <> '' AND s.item_id = $1 AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources l
				WHERE l.item_id = $1 AND l.createdat > s.createdat)`)
	all["a file that moved to another storage"] = exec(
		`SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 AND $2 <> '' FOR NO KEY UPDATE`,
		`UPDATE com_nalet_katalog_itemsources SET arrivalpath = '/fast/' || $2 || '/' || id WHERE item_id = $1`,
		`UPDATE com_nalet_katalog_playbackassets a SET path = s.arrivalpath FROM com_nalet_katalog_itemsources s WHERE a.item_id = $1 AND $2 <> '' AND s.id = a.sourceid`)
	all["a details file's id"] = func(id string, n int) error {
		tmdb := []string{"9202", "9303", "9101"}[n%3]
		_, err := other.st.PutDetails(ctx, id, []store.SidecarFile{{ItemID: id, Role: store.SidecarDetails, Path: "/films/" + id + ".nfo",
			Readable: true, Gave: details.Gave{IDs: map[string]string{"tmdb": tmdb}}}}, nil)
		if err != nil {
			return err
		}
		return ended(other.s.EnrichOne(ctx, id))
	}
	return all
}

// K.C50: beside each writer that changes a title's match, its file or the title
// itself, over and over: neither waits for good and the database gives neither up;
// an answer is there with its match and its file alone; and there are as many
// facts as answers and matches that say they are done, each naming the match its
// caller saw.
func TestKC50BesideEveryOtherWriter(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 12)
	base := newWholeWorld(t)
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	other.unmatched = true
	for name, do := range movers(t, other) {
		t.Run(name, func(t *testing.T) {
			dead.take()
			fresh := func() string {
				id := base.title(t)
				base.source(t, id)
				base.told(t, id)
				return id
			}
			id := fresh()
			ends := map[string]int{}
			for n := range rounds {
				revision, seen := base.revision(t, id), base.seen(t, id)
				was := columnOf(t, base.st, `SELECT tmdbid FROM com_nalet_katalog_matches WHERE item_id = $1`, id)
				answers := n%2 == 0
				ahead := time.Duration(rand.IntN(4000)-2000) * time.Microsecond
				said, theirs := make(chan error, 1), make(chan error, 1)
				go func() {
					time.Sleep(max(0, -ahead))
					if answers {
						said <- w.st.AnswerMatch(ctx, id, seen, store.AnswerPart)
						return
					}
					to := int64(oldFilm)
					if was == "9101" {
						to = newFilm
					}
					said <- w.saying(id, to, ask(seen, true))
				}()
				go func() {
					time.Sleep(max(0, ahead))
					theirs <- do(id, n)
				}()
				var err error
				for range 2 {
					select {
					case err = <-said:
					case no := <-theirs:
						if no != nil {
							t.Fatalf("round %d: %v", n, no)
						}
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				code := codeOf(err)
				if ends[code]++; code != "" && code != "MATCH_CHANGED" && code != "NOT_MATCHED" &&
					!(name == "a delete" && (code == "NOT_FOUND" || strings.Contains(code, "not found") || strings.Contains(code, errNoTitle.Error()))) {
					t.Fatalf("round %d: %s", n, code)
				}
				want := 0
				if code == "" {
					want = 1
				}
				if got := columnOf(t, base.st, `SELECT data->'missing'->>'tmdb' FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic = 'catalog.file.wrong'`, id); got != map[int]string{1: was}[want] {
					t.Fatalf("round %d: it ended with %q, and %q is told missing, was %s", n, code, got, was)
				}
				if storetest.Count(t, base.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, id) == 0 {
					if n := storetest.Count(t, base.st, `SELECT count(*) FROM com_nalet_katalog_matchanswers WHERE item_id = $1`, id); n != 0 {
						t.Fatal("an answer outlives its title")
					}
					id = fresh()
					continue
				}
				if got := base.answer(t, id); got != "" {
					if columnOf(t, base.st, `SELECT (m.revision = a.revision AND a.revision = $2)::text FROM com_nalet_katalog_matches m
							JOIN com_nalet_katalog_matchanswers a USING (item_id) WHERE item_id = $1`, id, revision) != "true" {
						t.Fatalf("round %d: the answer outlives its match", n)
					}
				} else if answers && code == "" && base.revision(t, id) == revision && name != "a replaced file" {
					t.Fatalf("round %d: the answer is lost", n)
				}
				if answers && code == "" && name == "a replaced file" {
					var same bool
					if err := base.st.Pool().QueryRow(ctx, `SELECT files->0->>'source' = (SELECT sourceid FROM com_nalet_katalog_playbackassets
						WHERE item_id = $1 AND isprimary) FROM com_nalet_katalog_matchanswers WHERE item_id = $1`, id).Scan(&same); err != nil {
						t.Fatal(err)
					}
					if same != (base.answer(t, id) != "") {
						t.Fatalf("round %d: given to the file it has: %v, and the answer is %q", n, same, base.answer(t, id))
					}
				}
				storetest.Exec(t, base.st, `DELETE FROM com_nalet_katalog_facts WHERE itemid = $1`, id)
				if !strings.HasPrefix(base.state(t, id), "MATCHED") {
					base.identify(t, id, oldFilm)
					base.told(t, id)
				}
			}
			if gave := dead.take(); len(gave) > 0 {
				t.Errorf("%d deadlocks, the first: %s", len(gave), gave[0])
			}
			t.Logf("%d rounds: %v", rounds, ends)
			storetest.Exec(t, base.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		})
	}
}

// K.C50: the removal of a title that says its file is another movie, beside each of
// the same writers, over and over: the title is gone and told once, or it is
// refused, is there and is told nothing.
func TestKC50ARemovalBesideEveryOtherWriter(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 8)
	base := newWholeWorld(t)
	for _, dir := range []string{base.cfg.PackagesRoot, base.cfg.NFSRoot, base.cfg.ExtrasRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	other.unmatched = true
	actions := itemactions.New(w.st, w.cfg, processing.New(w.st.Pool()), nil)
	for name, do := range movers(t, other) {
		t.Run(name, func(t *testing.T) {
			dead.take()
			ends := map[string]int{}
			for n := range rounds {
				id := base.title(t)
				base.source(t, id)
				base.told(t, id)
				ahead := time.Duration(rand.IntN(12000)-3000) * time.Microsecond
				ask := base.asks(t, id, true)
				said, theirs := make(chan error, 1), make(chan error, 1)
				go func() {
					time.Sleep(max(0, -ahead))
					res, err := actions.RemoveAsked(ctx, id, false, false, "", nil, ask)
					if err == nil && !res.Deleted {
						err = errNoTitle // another removed it first
					}
					said <- err
				}()
				go func() {
					time.Sleep(max(0, ahead))
					theirs <- do(id, n)
				}()
				var err error
				for range 2 {
					select {
					case err = <-said:
					case <-theirs: // of a title that may be gone
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				gone := storetest.Count(t, base.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, id) == 0
				told := columnOf(t, base.st, `SELECT concat_ws(' ', data->>'outcome', data->>'kept', data->'missing'->>'tmdb')
					FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic = 'catalog.file.wrong'`, id)
				switch code := codeOf(err); {
				case err == nil && (!gone || told != "other false 9101"):
					t.Fatalf("round %d: removed it is gone: %v, told %q", n, gone, told)
				case err != nil && told != "":
					t.Fatalf("round %d: refused with %v it is told %q", n, err, told)
				case err != nil && gone && name != "a delete":
					t.Fatalf("round %d: refused with %v it is gone", n, err)
				default:
					if err != nil && len(code) > 30 {
						code = "another"
					}
					ends[code]++
				}
				storetest.Exec(t, base.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
			}
			// In a few rounds one that changes what was seen may be first each time.
			if ends[""] == 0 && (rounds >= 100 || name != "another identify" && name != "a replaced file") {
				t.Errorf("none was removed: %v", ends)
			}
			t.Logf("%d rounds: %v, %d deadlocks tried again", rounds, ends, len(dead.take()))
		})
	}
}

// K.C50: what is said of an episode beside a new match of its series, which holds
// the series and then its episodes, as an answer and a removal do: over and over
// none is lost, and an answer and a fact are of the match that was seen.
func TestKC50AnEpisodeBesideANewMatchOfItsSeries(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 8)
	base := newShows(t)
	for _, dir := range []string{base.cfg.PackagesRoot, base.cfg.NFSRoot, base.cfg.ExtrasRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	actions := itemactions.New(w.st, w.cfg, processing.New(w.st.Pool()), nil)
	for name, do := range map[string]func(id, seen string) error{
		"an answer": func(id, seen string) error { return w.st.AnswerMatch(ctx, id, seen, store.AnswerPart) },
		"a removal": func(id, seen string) error {
			_, err := actions.RemoveAsked(ctx, id, false, false, "", nil, ask(seen, true))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ends := map[string]int{}
			dead.take()
			for n := range rounds {
				ids := base.series(t)
				id := ids[2+n%2] // in a season, and directly under the series
				base.told(t, id)
				seen := base.seen(t, id)
				ahead := time.Duration(rand.IntN(16000)-4000) * time.Microsecond
				said, matched := make(chan error, 1), make(chan error, 1)
				go func() {
					time.Sleep(max(0, -ahead))
					film := int64(newFilm)
					matched <- ended(other.s.IdentifyOne(ctx, ids[0], "", &film))
				}()
				go func() {
					time.Sleep(max(0, ahead))
					said <- do(id, seen)
				}()
				var err error
				for range 2 {
					select {
					case err = <-said:
					case no := <-matched:
						if no != nil {
							t.Fatalf("round %d: the match is lost: %v", n, no)
						}
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				code := codeOf(err)
				if ends[code]++; code != "" && code != "MATCH_CHANGED" {
					t.Fatalf("round %d: %v", n, err)
				}
				told := columnOf(t, base.st, `SELECT data->'missing'->>'tmdb' FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic = 'catalog.file.wrong'`, id)
				if (told == "9101") != (code == "") || code != "" && told != "" {
					t.Fatalf("round %d: it ended with %q and told %q", n, code, told)
				}
				if got := base.answer(t, id); got != "" {
					t.Fatalf("round %d: the series has another match, and the answer is %q", n, got)
				}
				base.gone(t, ids)
			}
			t.Logf("%d rounds: %v, deadlocks tried again: %.300q", rounds, ends, dead.take())
		})
	}
}

// K.C50: a server of the release before takes the id rows and the match's row in
// the other order. A match by hand or an answer that the database gives up for it
// is made again and lands, each fact once.
func TestKC50AnotherLockOrderIsTriedAgain(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	dead := &gaveUp{}
	mine := w.on(t, w.beside(t, dead))
	for what, do := range map[string]func(id, seen string) error{
		"identify":    func(id, seen string) error { return mine.saying(id, newFilm, ask(seen, true)) },
		"answerMatch": func(id, seen string) error { return mine.st.AnswerMatch(ctx, id, seen, store.AnswerPart) },
	} {
		t.Run(what, func(t *testing.T) {
			id := w.title(t)
			seen := w.seen(t, id)
			w.told(t, id)
			dead.take()
			tx, err := w.st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// The other one waits long before it looks for a deadlock: so the
			// one tested is given up.
			for _, sql := range []string{`SET LOCAL deadlock_timeout = '20s'`,
				`SELECT 1 FROM com_nalet_katalog_matches WHERE item_id = '` + id + `' FOR UPDATE`} {
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() { done <- do(id, seen) }()
			holder := tx.Conn().PgConn().PID() // others wait in this database for others
			for storetest.Count(t, w.st, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND $1::int = ANY (pg_blocking_pids(pid))`, holder) == 0 {
				select {
				case err := <-done:
					t.Fatalf("it waits for nobody: %v", err)
				case <-time.After(5 * time.Millisecond):
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET externalid = externalid WHERE item_id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("it is lost: %v", err)
			}
			// Once, or twice where it was back before the other one had the rows
			// it waited for.
			if len(dead.take()) == 0 {
				t.Error("it was never given up")
			}
			if got := w.told(t, id); strings.Count(got, "wrong") != 1 {
				t.Errorf("told %s", got)
			}
		})
	}
}
