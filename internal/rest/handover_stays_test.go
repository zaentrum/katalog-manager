package rest

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// older is a series the catalog had before the scan.
const older = "5e500000-0000-4000-8000-000000000001"

// has adds the series older, which is tmdb 1.
func (f *scanning) has(t *testing.T) {
	t.Helper()
	storetest.AddItem(t, f.st, older, "series", "The Show", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET createdat = '2020-01-01' WHERE id = $1`, older)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES ('x', $1, 'tmdb', '1', 'handover')`, older)
}

// recorded records the item id in the library, as the service does once it was
// looked up.
func (f *scanning) recorded(t *testing.T, id string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), f.st.Pool(), func(tx pgx.Tx) error {
		if err := library.LockItem(t.Context(), tx, id); err != nil {
			return err
		}
		_, err := library.PathsOf(f.cfg).EnsureItemRecord(t.Context(), tx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// seriesOf is the series of the episode id.
func (f *scanning) seriesOf(t *testing.T, id string) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(parent_id, '') FROM com_nalet_katalog_items WHERE id = $1`, id)
}

// all is what the catalog holds of its titles and their ids.
func (f *scanning) all(t *testing.T) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(string_agg(to_jsonb(i)::text, E'\n' ORDER BY i.id), '') FROM com_nalet_katalog_items i`) +
		f.text(t, `SELECT COALESCE(string_agg(to_jsonb(e)::text, E'\n' ORDER BY e.id), '') FROM com_nalet_katalog_itemexternalids e`)
}

// A title a scan made that the hand-over contradicts, and may not change, stays
// as it is, every row of it, and the answer says why. It is no refusal: one that
// named the title of the file itself would have the file deleted as a copy.
func TestAScannedTitleThatMayNotChangeIsAnsweredAsItIs(t *testing.T) {
	show := map[string]any{"tmdb": "1"}
	byParent := func(path, series string, n int) map[string]any {
		return map[string]any{"path": path, "type": "episode", "title": "Show", "parentId": series, "seasonNumber": 1, "episodeNumber": n}
	}
	for name, c := range map[string]struct {
		file     string
		before   func(t *testing.T, f *scanning, id string)
		body     func(path string) map[string]any
		why      string
		noSeries bool // the answer names none
	}{
		"a film handed over as an episode": {file: "acquire/x7k2q9.mkv",
			body: func(p string) map[string]any { return episodeBody(p, "Show", show, 1, 1) }, why: "a movie, and not an episode"},
		"an episode handed over as a film": {file: "Show.S01E01.mkv", noSeries: true, body: func(p string) map[string]any {
			return map[string]any{"path": p, "type": "movie", "title": "Film", "identity": map[string]any{"tmdb": "5"}}
		}, why: "an episode, and not a movie"},
		"recorded, and its series is there": {file: "Show.S01E01.mkv", before: func(t *testing.T, f *scanning, id string) {
			f.has(t)
			f.recorded(t, id)
		}, body: func(p string) map[string]any { return episodeBody(p, "The Show", show, 1, 1) }, why: "keeps its series"},
		"recorded, in the show a second time": {file: "Show.S01E01.mkv", before: func(t *testing.T, f *scanning, id string) {
			f.has(t)
			f.matched(t, f.seriesOf(t, id), "file", "tmdb", "1")
			f.recorded(t, id)
		}, body: func(p string) map[string]any { return episodeBody(p, "The Show", show, 1, 1) }, why: "keeps its series"},
		"recorded, by another parent": {file: "Show.S01E01.mkv", noSeries: true, before: func(t *testing.T, f *scanning, id string) {
			f.has(t)
			f.recorded(t, id)
		}, body: func(p string) map[string]any { return byParent(p, older, 1) }, why: "keeps its series"},
		"an episode's own id of a person": {file: "Show.S01E01.mkv", before: func(t *testing.T, f *scanning, id string) {
			f.matched(t, id, "person", "tmdb-episode", "7")
		}, body: func(p string) map[string]any {
			b := episodeBody(p, "Show", show, 1, 1)
			b["identity"] = map[string]any{"tmdb": "8"}
			return b
		}, why: "which is tmdb-episode 7, not 8"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, true)
			path := f.file(t, c.file)
			f.scan(t)
			id := f.titleOf(t, path)
			if c.before != nil {
				c.before(t, f, id)
			}
			f.k.take()
			was := f.all(t)
			for range 2 {
				code, answer := f.ingest(t, c.body(path))
				why, _ := answer["notTakenOver"].(string)
				if code != http.StatusOK || answer["itemId"] != id || answer["created"] != false || answer["takenOver"] != nil ||
					!strings.Contains(why, c.why) {
					t.Errorf("%d %v, want it answered as it is: %q", code, answer, c.why)
				}
				if series, there := answer["seriesId"]; there == c.noSeries || !c.noSeries && series != f.seriesOf(t, id) {
					t.Errorf("its series: %v, want its own: %v", series, !c.noSeries)
				}
			}
			if got := f.all(t); got != was {
				t.Errorf("the catalog was\n%s\nand is\n%s", was, got)
			}
			if sent := f.k.take(); len(sent) > 0 {
				t.Errorf("sent %v", sent)
			}
		})
	}
}

// A second hand-over that contradicts the first is refused, and names no item:
// the one at the path plays the file handed over.
func TestASecondHandOverThatContradictsTheFirstNamesNoItem(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
	f.scan(t)
	body := func(id string) map[string]any {
		return map[string]any{"path": path, "type": "movie", "title": "The Film", "identity": map[string]any{"tmdb": id}}
	}
	if code, answer := f.ingest(t, body("1")); code != http.StatusOK || list(answer["takenOver"]) != "ids texts" {
		t.Fatalf("%d %v", code, answer)
	}
	was := f.all(t)
	code, answer := f.ingest(t, body("2"))
	if code != http.StatusConflict || keysOf(answer) != "error" || !strings.Contains(fmt.Sprint(answer["error"]), "tmdb 1, not 2") {
		t.Errorf("%d %v, want it refused, naming no item", code, answer)
	}
	if got := f.all(t); got != was {
		t.Errorf("it was\n%s\nand is\n%s", was, got)
	}
}

// A path the catalog holds that is refused for another title names no item,
// whether that one, or the episode that covers it, plays the very file too or
// another: the title at the path plays it.
func TestARefusalNamesNoTitleThatPlaysTheFile(t *testing.T) {
	f := newScanning(t, false)
	film := f.file(t, "movies/Film (2024)/Film (2024).mkv")
	part := f.file(t, "series/Show/Show.S01E01.mkv")
	f.scan(t)
	f.has(t)
	const twin, holder, covered = "f1000000-0000-4000-8000-000000000001", "e0400000-0000-4000-8000-000000000004", "e0100000-0000-4000-8000-000000000001"
	storetest.AddItem(t, f.st, twin, "movie", "Film", "")
	storetest.AddItem(t, f.st, holder, "episode", "The Show", older)
	storetest.AddItem(t, f.st, covered, "episode", "The Show", older)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES ('y', $1, 'tmdb', '5', 'handover')`, twin)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = CASE id WHEN $1 THEN 4 ELSE 1 END,
		coveredby = CASE id WHEN $1 THEN NULL ELSE $1 END WHERE id = ANY($2)`, holder, []string{holder, covered})
	for _, plays := range []bool{false, true} {
		if plays {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('z1', $1, $2, true)`, twin, film)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('z2', $1, $2, true)`, holder, part)
		} else {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('b1', $1, '/m/other.mkv', true)`, twin)
		}
		for other, body := range map[string]map[string]any{
			twin:    {"path": film, "type": "movie", "title": "Film", "identity": map[string]any{"tmdb": "5"}},
			covered: episodeBody(part, "The Show", map[string]any{"tmdb": "1"}, 1, 1),
		} {
			code, answer := f.ingest(t, body)
			if code != http.StatusConflict || keysOf(answer) != "error" || !strings.Contains(fmt.Sprint(answer["error"]), "item "+other) {
				t.Errorf("it plays the file %v: %d %v, want %s in the reason alone", plays, code, answer, other)
			}
		}
	}
}

// What someone else is changing is answered 503, and the hand-over writes
// nothing: the database gives it up as a deadlock each time, or the title is
// removed while it waits for it.
func TestAHandOverOfATitleBeingChangedIsToBeMadeAgain(t *testing.T) {
	setup := func(t *testing.T) (*scanning, string, map[string]any) {
		f := newScanning(t, false)
		path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
		f.scan(t)
		return f, f.titleOf(t, path), map[string]any{"path": path, "type": "movie", "title": "The Film", "identity": map[string]any{"tmdb": "5"}}
	}
	again := func(t *testing.T, code int, answer map[string]any) {
		t.Helper()
		if code != http.StatusServiceUnavailable || keysOf(answer) != "error" || !strings.Contains(fmt.Sprint(answer["error"]), "hand it over again") {
			t.Errorf("%d %v, want 503 and to be handed over again", code, answer)
		}
	}
	t.Run("deadlocks", func(t *testing.T) {
		f, id, body := setup(t)
		was := f.all(t)
		storetest.Exec(t, f.st, `CREATE FUNCTION dead() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no' USING ERRCODE = '40P01'; END $$`)
		storetest.Exec(t, f.st, `CREATE TRIGGER dead BEFORE INSERT ON com_nalet_katalog_itemexternalids FOR EACH ROW EXECUTE FUNCTION dead()`)
		code, answer := f.ingest(t, body)
		again(t, code, answer)
		if got := f.all(t); got != was {
			t.Errorf("it was\n%s\nand is\n%s", was, got)
		}
		storetest.Exec(t, f.st, `DROP TRIGGER dead ON com_nalet_katalog_itemexternalids`)
		if code, answer := f.ingest(t, body); code != http.StatusOK || answer["itemId"] != id || f.idsBy(t, id) != "tmdb 5 handover" {
			t.Errorf("made again: %d %v", code, answer)
		}
	})
	t.Run("removed meanwhile", func(t *testing.T) {
		f, id, body := setup(t)
		done := f.behind(t, func(tx pgx.Tx) {
			if _, _, err := store.DeleteItemsIn(t.Context(), tx, []string{id}, store.Deletion{By: "test", Reason: "a test"}); err != nil {
				t.Fatal(err)
			}
		}, body)
		again(t, done.code, done.answer)
		if code, answer := f.ingest(t, body); code != http.StatusOK || answer["created"] != true {
			t.Errorf("made again: %d %v, want a title made", code, answer)
		}
	})
}

type answered struct {
	code   int
	answer map[string]any
}

// behind ingests body while a transaction that did do is open, and commits that
// one once the ingest waits for it.
func (f *scanning) behind(t *testing.T, do func(tx pgx.Tx), body map[string]any) answered {
	t.Helper()
	ctx := context.Background()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	do(tx)
	done := make(chan answered, 1)
	go func() {
		code, answer := f.ingest(t, body)
		done <- answered{code, answer}
	}()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the hand-over never waits")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-done
}

// An episode that is put in another series while its hand-over waits for it is
// read again: it is taken from the series it is in by then, and that one is
// removed when it is empty.
func TestAnEpisodeMovedWhileItIsHandedOverIsTakenFromWhereItIs(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "series/Show/Show.S01E01.mkv")
	f.scan(t)
	f.has(t)
	id := f.titleOf(t, path)
	const second = "5e500000-0000-4000-8000-000000000002"
	storetest.AddItem(t, f.st, second, "series", "Show", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET namedby = 'file' WHERE id = $1`, second)
	done := f.behind(t, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, id, second); err != nil {
			t.Fatal(err)
		}
	}, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
	if done.code != http.StatusOK || f.place(t, id) != older+" S1E1" {
		t.Errorf("%d %v, and it is %s", done.code, done.answer, f.place(t, id))
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, second); n != 0 {
		t.Error("the series it was moved to is empty, and there")
	}
}

// An original that moved takes its title along, also when the title's playback
// row is of another file.
func TestAMovedOriginalWhosePlaybackRowIsElsewhereIsItsTitle(t *testing.T) {
	f := newScanning(t, true)
	path := f.file(t, "Film (2024).mkv")
	body := func(p string) map[string]any {
		return map[string]any{"path": p, "type": "movie", "title": "Film", "identity": map[string]any{"tmdb": "5"}}
	}
	_, first := f.ingest(t, body(path))
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = NULL, path = '/elsewhere.mkv' WHERE item_id = $1`, first["itemId"])
	moved := filepath.Join(filepath.Dir(path), "Moved (2024).mkv")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if code, answer := f.ingest(t, body(moved)); code != http.StatusOK || answer["itemId"] != first["itemId"] || answer["created"] != false {
		t.Errorf("%d %v, want %v", code, answer, first["itemId"])
	}
}

// The age rating of a match that goes goes with it, in the hand-over itself,
// whoever set the title's texts: no one held to an age is served the title by
// another's rating until it is rated again. What a person rated it stays, and so
// does the rating of a match that is confirmed.
func TestTheRatingOfTheOldMatchGoesWithTheHandOver(t *testing.T) {
	rate := func(t *testing.T, f *scanning, id string) {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET certification = '0', certification_country = 'DE', min_age = 0,
			certification_fetched_at = now() WHERE id = $1`, id)
	}
	rated := func(t *testing.T, f *scanning, id string) string {
		return f.text(t, `SELECT concat_ws(' ', COALESCE(certification, '-'), COALESCE(certification_country, '-'), COALESCE(min_age::text, '-'),
			certification_fetched_at IS NOT NULL, COALESCE(min_age_override::text, '-')) FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
	for name, c := range map[string]struct {
		match  string
		before func(t *testing.T, f *scanning, id string)
		want   string
	}{
		"another match": {match: "99", want: "- - - f -"},
		"locked": {match: "99", before: func(t *testing.T, f *scanning, id string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, id)
		}, want: "- - - f -"},
		"edited by hand": {match: "99", before: func(t *testing.T, f *scanning, id string) {
			title := "My Film"
			if _, err := f.st.UpdateItem(t.Context(), id, store.ItemWrite{Title: &title}); err != nil {
				t.Fatal(err)
			}
		}, want: "- - - f -"},
		"rated by hand": {match: "99", before: func(t *testing.T, f *scanning, id string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET min_age_override = 16 WHERE id = $1`, id)
		}, want: "- - - f 16"},
		"the match is confirmed": {match: "12", want: "0 DE 0 t -"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
			f.scan(t)
			id := f.titleOf(t, path)
			f.matched(t, id, "file", "tmdb", c.match)
			rate(t, f, id)
			if c.before != nil {
				c.before(t, f, id)
			}
			if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film",
				"identity": map[string]any{"tmdb": "12"}}); code != http.StatusOK {
				t.Fatalf("%d %v", code, answer)
			}
			if got := rated(t, f, id); got != c.want {
				t.Errorf("it is rated %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a series", func(t *testing.T) {
		f := newScanning(t, false)
		path := f.file(t, "series/Show/Show.S01E01.mkv")
		f.scan(t)
		id := f.titleOf(t, path)
		series := f.seriesOf(t, id)
		f.matched(t, series, "file", "tmdb", "99")
		rate(t, f, series)
		if code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "12"}, 1, 1)); code != http.StatusOK || answer["seriesId"] != series {
			t.Fatalf("%d %v", code, answer)
		}
		if r, err := f.st.ItemRating(t.Context(), id); err != nil || r.Effective != nil || rated(t, f, series) != "- - - f -" {
			t.Errorf("its episode is held to %+v, the series is rated %q: %v", r, rated(t, f, series), err)
		}
	})
	t.Run("a catalog that rates none", func(t *testing.T) {
		f := newScanning(t, false)
		path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
		f.scan(t)
		f.matched(t, f.titleOf(t, path), "file", "tmdb", "99")
		storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN certification CASCADE`)
		if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film",
			"identity": map[string]any{"tmdb": "12"}}); code != http.StatusOK {
			t.Errorf("%d %v", code, answer)
		}
	})
}

// A recorded episode takes other numbers within its series, and with it the
// recorded ones its file covers, each under the parent it was recorded under.
func TestARecordedEpisodeIsNumberedAnewWithinItsSeries(t *testing.T) {
	for _, byParent := range []bool{false, true} {
		t.Run(fmt.Sprintf("by its parent %v", byParent), func(t *testing.T) {
			f := newScanning(t, true)
			path := f.file(t, "Show.S01E01E02.mkv")
			f.scan(t)
			id := f.titleOf(t, path)
			series := f.seriesOf(t, id)
			covered := f.text(t, `SELECT id FROM com_nalet_katalog_items WHERE coveredby = $1`, id)
			// The covered one is under a season of the series.
			const season = "5ea50000-0000-4000-8000-000000000001"
			storetest.AddItem(t, f.st, season, "season", "Season 1", series)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET parent_id = $2 WHERE id = $1`, covered, season)
			f.step(t, id, processing.StatusDone)
			f.recorded(t, id)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1`, covered)
			body := episodeBody(path, "Show", map[string]any{"tmdb": "1"}, 2, 5)
			if byParent {
				body = map[string]any{"path": path, "type": "episode", "title": "Show", "parentId": series, "seasonNumber": 2, "episodeNumber": 5}
			}
			code, answer := f.ingest(t, body)
			if code != http.StatusOK || answer["itemId"] != id || !strings.Contains(list(answer["takenOver"]), "numbers") || answer["notTakenOver"] != nil {
				t.Errorf("%d %v", code, answer)
			}
			if got := f.place(t, id) + ", " + f.place(t, covered); got != series+" S2E5, "+season+" S2E6" {
				t.Errorf("they are %s", got)
			}
			if got := f.text(t, `SELECT COALESCE(coveredby, '') FROM com_nalet_katalog_items WHERE id = $1`, covered); got != id {
				t.Errorf("the other is covered by %q", got)
			}
		})
	}
}

// The episodes the file of an episode covers go with it to the series it is
// handed over by, but for one that is not the scan's own, or whose number the
// series has: that one stays, covered no more, and is removed with the scan's
// series when it is the scan's own.
func TestTheEpisodesAFileCoversGoWithItToAnotherSeries(t *testing.T) {
	for name, c := range map[string]struct {
		before func(t *testing.T, f *scanning, covered string)
		goes   bool // the covered one, to the other series
		gone   bool // the scan's series
		covers int  // episodes of the other series
	}{
		"the scan's own": {goes: true, gone: true, covers: 1},
		"changed by hand": {before: func(t *testing.T, f *scanning, covered string) {
			if err := f.st.ByHand(t.Context(), covered); err != nil {
				t.Fatal(err)
			}
		}, covers: 1},
		"locked": {before: func(t *testing.T, f *scanning, covered string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, covered)
		}, covers: 1},
		"recorded": {before: func(t *testing.T, f *scanning, covered string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1`, covered)
		}, covers: 1},
		"the series has one with a file": {before: func(t *testing.T, f *scanning, covered string) {
			storetest.AddItem(t, f.st, "e0200000-0000-4000-8000-000000000002", "episode", "The Show", older)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2 WHERE id = 'e0200000-0000-4000-8000-000000000002'`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
				VALUES ('a2', 'e0200000-0000-4000-8000-000000000002', '/m/Show.S01E02.mkv', true)`)
		}, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "series/Show/Show.S01E01E02.mkv")
			f.scan(t)
			f.has(t)
			id := f.titleOf(t, path)
			series := f.seriesOf(t, id)
			covered := f.text(t, `SELECT id FROM com_nalet_katalog_items WHERE coveredby = $1`, id)
			if c.before != nil {
				c.before(t, f, covered)
			}
			code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
			if code != http.StatusOK || f.place(t, id) != older+" S1E1" {
				t.Fatalf("%d %v, and it is %s", code, answer, f.place(t, id))
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE coveredby = $1 AND parent_id = $2 AND episodenumber = 2`,
				id, older); n != c.covers {
				t.Errorf("it covers %d episodes of its series, want %d", n, c.covers)
			}
			if gone := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, series) == 0; gone != c.gone {
				t.Errorf("the scan's series is gone: %v, want %v", gone, c.gone)
			}
			want := series + "  file"
			switch {
			case c.goes:
				want = older + " " + id + " handover"
			case c.gone:
				want = ""
			case name == "changed by hand":
				want = series + "  person"
			}
			if got := f.text(t, `SELECT COALESCE((SELECT format('%s %s %s', parent_id, coveredby, namedby) FROM com_nalet_katalog_items
				WHERE id = $1), '')`, covered); got != want {
				t.Errorf("the covered one is %q, want %q", got, want)
			}
		})
	}
}

// An episode with no file that the hand-over has the file cover from now on keeps
// its texts and match, and so does a covered one that a person changed.
func TestAnEpisodeCoveredByAHandedOverFileKeepsWhatIsItsOwn(t *testing.T) {
	const own = "e0200000-0000-4000-8000-000000000002"
	is := func(t *testing.T, f *scanning, id string) string {
		return f.texts(t, id) + f.text(t, `SELECT format(' %s %s %s', coveredby IS NOT NULL, handedover, rematch) FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
	t.Run("covered from now on", func(t *testing.T) {
		f := newScanning(t, false)
		path := f.file(t, "series/Show/Show.S01E01.mkv")
		f.scan(t)
		f.has(t)
		storetest.AddItem(t, f.st, own, "episode", "The Show", older)
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2, namedby = 'file' WHERE id = $1`, own)
		f.matched(t, own, "file")
		body := episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1)
		body["episodeEnd"] = 2
		code, answer := f.ingest(t, body)
		if code != http.StatusOK || list(answer["covered"]) != own || is(t, f, own) != "Matched|Of the match|-|file t f f" {
			t.Errorf("%d %v, and it is %s", code, answer, is(t, f, own))
		}
	})
	t.Run("changed by hand", func(t *testing.T) {
		f := newScanning(t, false)
		path := f.file(t, "series/Show/Show.S01E01E02.mkv")
		f.scan(t)
		covered := f.text(t, `SELECT id FROM com_nalet_katalog_items WHERE coveredby = $1`, f.titleOf(t, path))
		if err := f.st.ByHand(t.Context(), covered); err != nil {
			t.Fatal(err)
		}
		was := is(t, f, covered)
		code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
		if code != http.StatusOK || answer["notTakenOver"] != nil || is(t, f, covered) != was {
			t.Errorf("%d %v, and it is %s, want %s", code, answer, is(t, f, covered), was)
		}
	})
}

// What nobody says the origin of keeps the episodes its file covers, and so does
// one handed over already.
func TestAHandOverLeavesTheEpisodesCoveredOfWhatIsNotTheScans(t *testing.T) {
	f := newScanning(t, false)
	old := f.file(t, "series/Show/Show.S01E01E02.mkv")
	twice := f.file(t, "series/Show/Show.S01E05E06.mkv")
	f.scan(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET namedby = NULL WHERE id = $1`, f.titleOf(t, old))
	hand := func(path string, first, end int) (int, map[string]any) {
		b := episodeBody(path, "Show", map[string]any{"tmdb": "1"}, 1, first)
		b["episodeEnd"] = end
		return f.ingest(t, b)
	}
	if code, answer := hand(old, 1, 3); code != http.StatusOK || len(answer["covered"].([]any)) != 1 {
		t.Errorf("of an origin nobody knows: %d %v, want the one it covered", code, answer)
	}
	for _, end := range []int{6, 7} {
		if code, answer := hand(twice, 5, end); code != http.StatusOK || len(answer["covered"].([]any)) != 1 {
			t.Errorf("handed over up to %d: %d %v, want the one it covered", end, code, answer)
		}
	}
}

// A series made of the identity, in place of the one the episode leaves, is of
// that one's library.
func TestASeriesMadeForAScannedEpisodeIsOfItsLibrary(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "series/Show/Show.S01E01.mkv")
	f.file(t, "series/Show/Show.S01E02.mkv")
	f.scan(t)
	id := f.titleOf(t, path)
	series := f.seriesOf(t, id)
	f.matched(t, series, "file", "tmdb", "99")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = $1`, series)
	code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
	if code != http.StatusOK || answer["seriesId"] == series {
		t.Fatalf("%d %v, want a series made", code, answer)
	}
	if got := f.text(t, `SELECT COALESCE(library_id, '') FROM com_nalet_katalog_items WHERE id = $1`, answer["seriesId"]); got != "kids" {
		t.Errorf("it is of the library %q, want kids", got)
	}
}

// An episode handed over by a parent goes to that one's series, and stays where
// it is when the parent is a season of its own.
func TestAScannedEpisodeGoesToTheParentItIsHandedOverBy(t *testing.T) {
	const season = "5ea50000-0000-4000-8000-000000000001"
	for name, own := range map[string]bool{"another series": false, "a season of its own": true} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "series/Show/Show.S01E01.mkv")
			f.scan(t)
			f.has(t)
			id := f.titleOf(t, path)
			series := f.seriesOf(t, id)
			parent, want := older, older+" S1E1"
			if own {
				storetest.AddItem(t, f.st, season, "season", "Season 1", series)
				parent, want = season, series+" S1E1"
			}
			f.k.take()
			code, answer := f.ingest(t, map[string]any{"path": path, "type": "episode", "title": "The Show", "parentId": parent,
				"seasonNumber": 1, "episodeNumber": 1})
			if code != http.StatusOK || f.place(t, id) != want {
				t.Errorf("%d %v, and it is %s, want %s", code, answer, f.place(t, id), want)
			}
			if n := len(f.sent(t, events.TopicRemoved)); (n == 1) == own {
				t.Errorf("%d titles removed", n)
			}
		})
	}
}
