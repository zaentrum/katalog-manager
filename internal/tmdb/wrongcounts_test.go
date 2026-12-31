package tmdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C52: how many people say that a title is the wrong one is of one match
// and its last answer, and ends with either.

// matchSaid is which match the title has, and when it was last answered.
func (w *wholeWorld) matchSaid(t testing.TB, id string) store.MatchSaid {
	t.Helper()
	var m store.MatchSaid
	if err := w.st.Pool().QueryRow(context.Background(), `SELECT owner, revision, at FROM katalog_match_said($1)`, id).Scan(&m.Owner, &m.Revision, &m.At); err != nil {
		t.Fatal(err)
	}
	return m
}

// people has n of them say it of the title as it is now.
func (w *wholeWorld) people(t testing.TB, id string, n int32) {
	t.Helper()
	w.saidSeq++
	if err := w.st.SetWrongCount(context.Background(), id, store.WrongCount{Count: n, Seq: w.saidSeq, Said: w.matchSaid(t, id)}); err != nil {
		t.Fatal(err)
	}
}

// viewers is how many say it of the title, by its check.
func (w *wholeWorld) viewers(t testing.TB, id string) int32 {
	t.Helper()
	of, err := w.st.MatchChecksOf(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if of[id] == nil {
		return -1
	}
	return of[id].Viewers
}

// toCheck is the list, each title with its number and its signs.
func (w *wholeWorld) toCheck(t testing.TB) string {
	t.Helper()
	var all []string
	after := ""
	for {
		page, err := w.st.MatchChecks(context.Background(), 2, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Rows {
			signs := 0
			for _, s := range []bool{r.Check.Length, r.Check.Year, r.Check.Name} {
				if s {
					signs++
				}
			}
			all = append(all, fmt.Sprintf("%s %d %d", r.Item.Item.ID, r.Check.Viewers, signs))
		}
		if page.NextCursor == nil {
			if int(page.Total) != len(all) {
				t.Errorf("%d in all, %d on the pages", page.Total, len(all))
			}
			return strings.Join(all, " | ")
		}
		after = *page.NextCursor
	}
}

// K.C52: whatever answers the match or makes another ends the number, with its own
// commit; what does neither leaves it.
func TestKC52ANumberEndsWithTheAnswerAndWithTheMatch(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	sql := func(text string) func(string) error {
		return func(id string) error { _, err := w.st.Pool().Exec(ctx, text, id); return err }
	}
	answer := func(a string) func(string) error {
		return func(id string) error { return w.st.AnswerMatch(ctx, id, w.seen(t, id), a) }
	}
	for what, c := range map[string]struct {
		first, do func(id string) error
		stays     bool
	}{
		"RIGHT":                        {nil, answer("RIGHT"), false},
		"PART":                         {nil, answer("PART"), false},
		"RIGHT again":                  {answer("RIGHT"), answer("RIGHT"), false},
		"PART again":                   {answer("PART"), answer("PART"), false},
		"PART after RIGHT":             {answer("RIGHT"), answer("PART"), false},
		"another match":                {nil, func(id string) error { return w.saying(id, newFilm, store.MatchAsk{}) }, false},
		"the same match again":         {nil, func(id string) error { return w.saying(id, oldFilm, store.MatchAsk{}) }, false},
		"described by hand":            {nil, func(id string) error { return w.s.DescribeByHand(ctx, id, true, nil) }, false},
		"an answer of the one before":  {nil, sql(`INSERT INTO com_nalet_katalog_matchanswers (item_id, answer, answeredat, owner, revision, files) SELECT item_id, 'RIGHT', now(), item_id, revision, '[]' FROM com_nalet_katalog_matches WHERE item_id = $1`), false},
		"a sweep":                      {nil, func(id string) error { return ended(w.s.EnrichOne(ctx, id)) }, true},
		"a person's edit":              {nil, sql(`UPDATE com_nalet_katalog_items SET title = 'By hand', modifiedat = now() WHERE id = $1`), true},
		"another file":                 {nil, sql(`UPDATE com_nalet_katalog_playbackassets SET path = path || '.new' WHERE item_id = $1`), true},
		"another file after an answer": {answer("RIGHT"), sql(`UPDATE com_nalet_katalog_playbackassets SET path = path || '.new' WHERE item_id = $1`), true},
	} {
		t.Run(what, func(t *testing.T) {
			id := w.title(t)
			if c.first != nil {
				must(t, c.first(id))
			}
			w.people(t, id, 3)
			if got := w.viewers(t, id); got != 3 {
				t.Fatalf("%d say it", got)
			}
			was := w.matchSaid(t, id)
			factstest.Send(t, w.st)
			must(t, c.do(id))
			if got := w.viewers(t, id); (got == 3) != c.stays {
				t.Errorf("%d say it after", got)
			}
			if !c.stays && strings.Contains(w.toCheck(t), id+" 3") {
				t.Error("it is listed with the number still")
			}
			if strings.HasSuffix(what, " again") && what != "the same match again" {
				if told := factstest.Of(factstest.FileWrong, factstest.Send(t, w.st)); len(told) != 0 {
					t.Errorf("the answer told again %+v", told)
				}
			}
			// A number of before is refused, with what the title has now.
			w.saidSeq++
			err := w.st.SetWrongCount(ctx, id, store.WrongCount{Count: 3, Seq: w.saidSeq, Said: was})
			var other *store.WrongSaidOfAnother
			if errors.As(err, &other) == c.stays {
				t.Errorf("a number of before: %v", err)
			}
			if now := w.matchSaid(t, id); other != nil && (other.Now.Revision != now.Revision || (other.Now.At == nil) != (now.At == nil) ||
				now.At != nil && !now.At.Equal(*other.Now.At)) {
				t.Errorf("it names %+v, the title has %+v", other.Now, now)
			}
			w.people(t, id, 1)
			want := int32(1)
			if what == "described by hand" {
				want = -1 // kept, and shown once it has a match again
			}
			if got := w.viewers(t, id); got != want {
				t.Errorf("%d say it anew, want %d", got, want)
			}
		})
	}
}

// K.C52: one told twice counts once, and an older one never replaces a newer.
func TestKC52AnOlderNumberNeverReplacesANewer(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	id := w.title(t)
	said := w.matchSaid(t, id)
	tell := func(count int32, seq int64) string {
		err := w.st.SetWrongCount(ctx, id, store.WrongCount{Count: count, Seq: seq, Said: said})
		var older *store.WrongCountOlder
		if errors.As(err, &older) {
			return fmt.Sprint("older than ", older.Seq)
		}
		must(t, err)
		return "taken"
	}
	for i, c := range []struct {
		count int32
		seq   int64
		want  string
		has   int32
	}{{2, 5, "taken", 2}, {2, 5, "taken", 2}, {1, 4, "older than 5", 2}, {3, 5, "older than 5", 2}, {0, 6, "taken", 0}, {2, 5, "older than 6", 0}, {4, 9, "taken", 4}} {
		if got := tell(c.count, c.seq); got != c.want {
			t.Errorf("%d: %s, want %s", i, got, c.want)
		}
		if got := w.viewers(t, id); got != c.has {
			t.Errorf("%d: %d say it, want %d", i, got, c.has)
		}
	}
	// Told all at once the latest stays.
	errs := make(chan error)
	for n := range int32(20) {
		go func() {
			err := w.st.SetWrongCount(ctx, id, store.WrongCount{Count: n, Seq: int64(100 + n), Said: said})
			var older *store.WrongCountOlder
			if errors.As(err, &older) {
				err = nil
			}
			errs <- err
		}()
	}
	for range 20 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if got := w.viewers(t, id); got != 19 {
		t.Errorf("%d say it after all of them", got)
	}
	for _, none := range []string{"nobody", ""} {
		if got := codeOf(w.st.SetWrongCount(ctx, none, store.WrongCount{Count: 1, Seq: 1})); got != "NOT_FOUND" {
			t.Errorf("of %q: %s", none, got)
		}
	}
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_wrongcounts`); n != 0 {
		t.Errorf("%d numbers of a title that is gone", n)
	}
}

// K.C52: an episode has its own number and answer, and its series' match: matched
// anew the series ends its episodes' numbers. A season has none.
func TestKC52AnEpisodesNumberIsOfItsSeriesMatch(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	ids := w.series(t)
	inSeason, under := ids[2], ids[3]
	if got := codeOf(w.st.SetWrongCount(ctx, ids[1], store.WrongCount{Count: 1, Seq: 1, Said: w.matchSaid(t, ids[1])})); got != "NOT_FOUND" {
		t.Errorf("a season: %s", got)
	}
	w.people(t, ids[0], 1)
	w.people(t, inSeason, 2)
	w.people(t, under, 3)
	if got, want := w.toCheck(t), fmt.Sprintf("%s 3 0 | %s 2 0 | %s 1 0", under, inSeason, ids[0]); got != want {
		t.Errorf("listed %s\nwant %s", got, want)
	}
	must(t, w.st.AnswerMatch(ctx, under, w.seen(t, under), "RIGHT"))
	if got, want := w.toCheck(t), fmt.Sprintf("%s 2 0 | %s 1 0", inSeason, ids[0]); got != want {
		t.Errorf("an episode answered: listed %s\nwant %s", got, want)
	}
	must(t, w.st.AnswerMatch(ctx, ids[0], w.seen(t, ids[0]), "RIGHT"))
	if got, want := w.toCheck(t), inSeason+" 2 0"; got != want {
		t.Errorf("the series answered: listed %s\nwant %s", got, want)
	}
	w.people(t, under, 4) // answered, and said since
	must(t, w.saying(ids[0], newFilm, store.MatchAsk{}))
	if got := w.toCheck(t); got != "" {
		t.Errorf("the series matched anew: listed %s", got)
	}
	for _, id := range []string{ids[0], inSeason, under} {
		if got := w.viewers(t, id); got != 0 {
			t.Errorf("%s: %d say it", id, got)
		}
	}
}

// K.C52: an episode that comes to another series has another match, though it has
// the same revision and time: its number ends, one of before is refused, and back
// under its series it is that one's again.
func TestKC52AnEpisodeUnderAnotherSeriesHasAnotherMatch(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	a, b := w.series(t), w.series(t)
	w.identify(t, b[0], newFilm)
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET revision = 1 WHERE item_id IN ($1, $2)`, a[0], b[0])
	ep := a[3]
	w.people(t, ep, 3)
	was := w.matchSaid(t, ep)
	under := func(parent string) {
		t.Helper()
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET parent_id = $2, episodenumber = 9 WHERE id = $1`, ep, parent)
	}
	under(b[0])
	if now := w.matchSaid(t, ep); was.Owner != a[0] || now.Owner != b[0] || now.Revision != was.Revision || now.At != nil {
		t.Fatalf("its match is %+v, was %+v", now, was)
	}
	if got := w.viewers(t, ep); got != 0 {
		t.Errorf("under another series %d say it", got)
	}
	if got := w.toCheck(t); strings.Contains(got, ep) {
		t.Errorf("under another series it is listed: %s", got)
	}
	w.saidSeq++
	err := w.st.SetWrongCount(ctx, ep, store.WrongCount{Count: 3, Seq: w.saidSeq, Said: was})
	var other *store.WrongSaidOfAnother
	if !errors.As(err, &other) || other.Now.Owner != b[0] {
		t.Errorf("a number of before: %v", err)
	}
	under(a[1]) // the season of its series
	if got := w.viewers(t, ep); got != 3 {
		t.Errorf("back under its series %d say it", got)
	}
}

// K.C52: the episodes of a series without a match are not listed, whatever is said
// of them: there is no match to answer.
func TestKC52TheEpisodesOfASeriesWithoutAMatchAreNotListed(t *testing.T) {
	w := newShows(t)
	ids := w.series(t)
	must(t, w.s.DescribeByHand(context.Background(), ids[0], true, nil))
	for _, id := range ids[2:4] {
		w.people(t, id, 2)
	}
	if got := w.toCheck(t); got != "" {
		t.Errorf("listed %s", got)
	}
}

// K.C52: an episode without its numbers is listed, and RIGHT answers it and tells
// nothing; what names the missing by them is refused.
func TestKC52AnEpisodeWithoutItsNumbersIsRight(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	ep := w.series(t)[3]
	for _, none := range []string{"seasonnumber", "episodenumber"} {
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET `+none+` = NULL WHERE id = $1`, ep)
		w.people(t, ep, 2)
		if got := w.toCheck(t); got != ep+" 2 0" {
			t.Fatalf("without %s: listed %q", none, got)
		}
		factstest.Send(t, w.st)
		if got := codeOf(w.st.AnswerMatch(ctx, ep, w.seen(t, ep), "PART")); got != "NOT_MATCHED" {
			t.Errorf("without %s: PART: %q", none, got)
		}
		h, _, err := store.ReadMatch(ctx, w.st.Pool(), ep)
		must(t, err)
		if got := codeOf(h.Refuses(w.asks(t, ep, true))); got != "NOT_MATCHED" {
			t.Errorf("without %s: fileWrong: %q", none, got)
		}
		must(t, w.st.AnswerMatch(ctx, ep, w.seen(t, ep), "RIGHT"))
		if got := w.toCheck(t); got != "" || w.viewers(t, ep) != 0 || w.answer(t, ep) != "RIGHT" {
			t.Errorf("without %s: answered it is listed as %q, %d say it, the answer is %q", none, got, w.viewers(t, ep), w.answer(t, ep))
		}
		if told := factstest.Of(factstest.FileWrong, factstest.Send(t, w.st)); len(told) != 0 {
			t.Errorf("without %s: told %+v", none, told)
		}
	}
}

// K.C52: a number counts for a day after it was told, in the check, the list and
// its order. Told again it is good for another day and is no other number, and one
// that has had its day gives way to any, one of a lower order too, as after a
// database was put back.
func TestKC52ANumberNotToldForADayCountsNoMore(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	old, other := w.title(t), w.title(t)
	for _, id := range []string{old, other} {
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET searched = true, searchyear = 1950, matchedat = '2026-01-01' WHERE item_id = $1`, id)
	}
	tell := func(id string, count int32, seq int64) error {
		return w.st.SetWrongCount(ctx, id, store.WrongCount{Count: count, Seq: seq, Said: w.matchSaid(t, id)})
	}
	ago := func(id, when string) {
		t.Helper()
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_wrongcounts SET toldat = now() - $2::text::interval WHERE item_id = $1`, id, when)
	}
	must(t, tell(old, 5, 40))
	must(t, tell(other, 1, 1))
	ago(old, "23 hours 59 minutes")
	if got, want := w.toCheck(t), fmt.Sprintf("%s 5 2 | %s 1 2", old, other); got != want {
		t.Errorf("within the day: %s\nwant %s", got, want)
	}
	ago(old, "24 hours 1 second")
	if got := w.viewers(t, old); got != 0 {
		t.Errorf("a day on %d say it", got)
	}
	if got, want := w.toCheck(t), fmt.Sprintf("%s 1 2 | %s 0 2", other, old); got != want {
		t.Errorf("a day on: %s\nwant %s", got, want)
	}
	must(t, tell(old, 5, 40))
	if got := w.viewers(t, old); got != 5 {
		t.Errorf("told again %d say it", got)
	}
	// Told again within its day, it has a whole one again.
	ago(old, "23 hours")
	must(t, tell(old, 5, 40))
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_wrongcounts WHERE item_id = $1 AND toldat > now() - interval '1 minute' AND seq = 40`, old); n != 1 {
		t.Error("the same number told again does not renew its time")
	}
	ago(old, "23 hours")
	var older *store.WrongCountOlder
	if err := tell(old, 2, 3); !errors.As(err, &older) || older.Seq != 40 {
		t.Errorf("a lower order within the day: %v", err)
	}
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_wrongcounts WHERE item_id = $1 AND toldat > now() - interval '1 hour'`, old); n != 0 {
		t.Error("a refused number renewed the time")
	}
	ago(old, "25 hours")
	must(t, tell(old, 2, 3))
	if got := w.viewers(t, old); got != 2 {
		t.Errorf("a lower order after the day: %d say it", got)
	}
}

// K.C52: whatever ends a number is later than what was said last, also where that
// is dated ahead of the clock, a series' description than its episodes' answers.
func TestKC52AnAnswerIsLaterThanTheOneBefore(t *testing.T) {
	ctx := context.Background()
	w := newShows(t)
	byHand := func(id string) error { return w.s.DescribeByHand(ctx, id, true, nil) }
	answer := func(a string) func(string) error {
		return func(id string) error { return w.st.AnswerMatch(ctx, id, w.seen(t, id), a) }
	}
	film := func() (string, string) { id := w.title(t); return id, id }
	for what, c := range map[string]struct {
		title func() (said, done string)
		do    func(string) error
	}{
		"RIGHT again":       {film, answer("RIGHT")},
		"PART after RIGHT":  {film, answer("PART")},
		"described by hand": {film, byHand},
		"the series of an episode described": {func() (string, string) {
			ids := w.series(t)
			return ids[3], ids[0]
		}, byHand},
		"the series of an episode in a season described": {func() (string, string) {
			ids := w.series(t)
			return ids[2], ids[0]
		}, byHand},
	} {
		said, done := c.title()
		must(t, w.st.AnswerMatch(ctx, said, w.seen(t, said), "RIGHT"))
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matchanswers SET answeredat = now() + interval '1 hour' WHERE item_id = $1`, said)
		w.people(t, said, 2)
		was := w.matchSaid(t, said)
		must(t, c.do(done))
		if now := w.matchSaid(t, said); now.At == nil || !now.At.After(*was.At) {
			t.Errorf("%s: said at %v, after %v", what, now.At, was.At)
		}
	}
}

// K.C52: those the most people say it of come first, then those with the most
// signs, then the match made last, those without a time at the end; a title
// answered comes back with the first who says it since, its answer beside it.
func TestKC52TheListIsOrderedByHowManySayIt(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	var ids []string
	for _, set := range []string{
		`searchyear = 1950, matchedat = '2026-01-01'`, // a sign
		`matchedat = '2026-01-05'`,                    // none
		`searchyear = 1950, matchedat = NULL`,         // a sign, no time
		`searchyear = 1950, matchedat = '2026-01-02'`, // a sign
		`matchedat = '2026-01-06'`,                    // none, said by nobody
		`searchyear = 1950, namediffers = true, matchedby = 'ENRICHMENT', matchedat = '2026-01-01'`, // two signs
		`matchedat = '2026-01-07'`, // none
	} {
		id := w.title(t)
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET searched = true, searchyear = NULL, namediffers = false WHERE item_id = $1`, id)
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET `+set+` WHERE item_id = $1`, id)
		ids = append(ids, id)
	}
	says := func(rows ...string) string {
		var out []string
		for _, r := range rows {
			var n int
			var rest string
			if _, err := fmt.Sscanf(r, "%d %s", &n, &rest); err != nil {
				t.Fatal(err)
			}
			out = append(out, ids[n]+" "+strings.ReplaceAll(rest, "/", " "))
		}
		return strings.Join(out, " | ")
	}
	if got, want := w.toCheck(t), says("5 0/2", "3 0/1", "0 0/1", "2 0/1"); got != want {
		t.Errorf("nobody says it: %s\nwant %s", got, want)
	}
	w.people(t, ids[1], 2)
	w.people(t, ids[2], 2)
	w.people(t, ids[6], 2)
	w.people(t, ids[0], 1)
	if got, want := w.toCheck(t), says("2 2/1", "6 2/0", "1 2/0", "0 1/1", "5 0/2", "3 0/1"); got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
	must(t, w.st.AnswerMatch(ctx, ids[2], w.seen(t, ids[2]), "RIGHT"))
	if got, want := w.toCheck(t), says("6 2/0", "1 2/0", "0 1/1", "5 0/2", "3 0/1"); got != want {
		t.Errorf("answered: %s\nwant %s", got, want)
	}
	w.people(t, ids[2], 1)
	if got, want := w.toCheck(t), says("6 2/0", "1 2/0", "0 1/1", "2 1/1", "5 0/2", "3 0/1"); got != want {
		t.Errorf("said since: %s\nwant %s", got, want)
	}
	page, err := w.st.MatchChecks(ctx, 0, "")
	must(t, err)
	at := slices.IndexFunc(page.Rows, func(r store.MatchCheckRow) bool { return r.Item.Item.ID == ids[2] })
	if at < 0 || page.Rows[at].Check.Answer == nil || page.Rows[at].Check.Answer.Answer != "RIGHT" {
		t.Error("the answer it had is not beside it")
	}
	// A title that loses its match is not listed, whatever is said of it.
	must(t, w.s.DescribeByHand(ctx, ids[6], true, nil))
	w.people(t, ids[6], 9)
	if got := w.toCheck(t); strings.Contains(got, ids[6]) {
		t.Errorf("without a match it is listed: %s", got)
	}
}
