package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// scanning is an ingester whose files a scan takes too.
type scanning struct {
	*ingester
	s *scanner.Scanner
}

func newScanning(t *testing.T, v2 bool) *scanning {
	t.Helper()
	f := newIngester(t, v2)
	s := scanner.New(f.st, f.cfg, processing.New(f.st.Pool()), nil)
	t.Cleanup(func() { s.Stop(10 * time.Second) })
	return &scanning{ingester: f, s: s}
}

// scan walks the files, as a scan someone starts does, once those that run have
// ended.
func (f *scanning) scan(t *testing.T) {
	t.Helper()
	f.scanned(t)
	if _, err := f.s.Trigger(context.Background(), "nfs", model.ScanBy{}); err != nil {
		t.Fatal(err)
	}
	f.scanned(t)
}

// scanned is until no scan runs.
func (f *scanning) scanned(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status = 'running'`) == 0 {
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status <> 'done'`); n > 0 {
				t.Fatalf("%d scans failed", n)
			}
			return
		}
	}
	t.Fatal("the scan does not end")
}

// text reads one text of the catalog's.
func (f *ingester) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := f.st.Pool().QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// titleOf is the title of the file at path.
func (f *ingester) titleOf(t *testing.T, path string) string {
	t.Helper()
	return f.text(t, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1`, path)
}

// idsBy are an item's reference ids and where each comes from, by source.
func (f *ingester) idsBy(t *testing.T, id string) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(string_agg(concat_ws(' ', source, externalid, setby), ', ' ORDER BY source), '')
		FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)
}

// matched gives the item id what enrichment does that matched it by its file's
// name: ids ("source id" pairs), texts of the match, its step done.
func (f *ingester) matched(t *testing.T, id, by string, ids ...string) {
	t.Helper()
	for i := 0; i < len(ids); i += 2 {
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, NULLIF($4, ''))`, id, ids[i], ids[i+1], by)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET title = 'Matched', sorttitle = 'matched', description = 'Of the match',
		rating = 9, tagline = 'Its line' WHERE id = $1`, id)
	f.step(t, id, processing.StatusDone)
}

func (f *ingester) step(t *testing.T, id, status string) {
	t.Helper()
	if err := processing.New(f.st.Pool()).Upsert(context.Background(), id, "tmdb", status, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// texts are an item's title, description and year, and where its name comes
// from.
func (f *ingester) texts(t *testing.T, id string) string {
	t.Helper()
	return f.text(t, `SELECT concat_ws('|', title, COALESCE(description, '-'), COALESCE(year::text, '-'), COALESCE(namedby, '-'))
		FROM com_nalet_katalog_items WHERE id = $1`, id)
}

// place is an episode's series and numbers.
func (f *ingester) place(t *testing.T, id string) string {
	t.Helper()
	return f.text(t, `SELECT format('%s S%sE%s', parent_id, seasonnumber, episodenumber) FROM com_nalet_katalog_items WHERE id = $1`, id)
}

func list(v any) string {
	var out []string
	l, _ := v.([]any)
	for _, s := range l {
		out = append(out, fmt.Sprint(s))
	}
	return strings.Join(out, " ")
}

// A movie a scan took first takes the identity it is handed over with, and
// keeps its id: what the file's name gave it gives way, and what it was given by
// anyone else does not. It is looked up again when its match may be another by
// that identity. The same hand-over again changes nothing.
func TestAScannedMovieTakesTheIdentityItIsHandedOverWith(t *testing.T) {
	const handed = "imdb tt0111161 handover, tmdb 12345 handover"
	const ofScan, ofBody, ofMatch = "Film|-|2024|", "The Film|What it is about|2023|", "Matched|Of the match|2024|"
	for name, c := range map[string]struct {
		before    func(t *testing.T, f *scanning, id string)
		ids       string
		texts     string
		took      string
		why       string // a part of notTakenOver
		source    string // the event's, "" for none
		step      string
		rematched bool
	}{
		"never looked up": {before: func(*testing.T, *scanning, string) {},
			ids: handed, texts: ofBody + "handover", took: "ids texts", source: "handover", step: "-"},
		"no match by its name": {before: func(t *testing.T, f *scanning, id string) { f.step(t, id, processing.StatusSkipped) },
			ids: handed, texts: ofBody + "handover", took: "ids texts", source: "handover", step: "pending"},
		"its look-up failed": {before: func(t *testing.T, f *scanning, id string) { f.step(t, id, processing.StatusFailed) },
			ids: handed, texts: ofBody + "handover", took: "ids texts", source: "retry", step: "pending"},
		"being looked up": {before: func(t *testing.T, f *scanning, id string) { f.step(t, id, processing.StatusInProgress) },
			ids: handed, texts: ofBody + "handover", took: "ids texts", source: "handover", step: "in_progress"},
		"matched to another": {before: func(t *testing.T, f *scanning, id string) {
			f.matched(t, id, "file", "tmdb", "99", "imdb", "tt0000099")
		}, ids: handed, texts: ofBody + "handover", took: "ids texts", source: "handover", step: "pending", rematched: true},
		"matched to it": {before: func(t *testing.T, f *scanning, id string) { f.matched(t, id, "file", "tmdb", "12345") },
			ids: handed, texts: ofMatch + "handover", took: "ids", step: "done"},
		"locked": {before: func(t *testing.T, f *scanning, id string) {
			f.matched(t, id, "file", "tmdb", "99")
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, id)
		}, ids: handed, texts: ofMatch + "handover", took: "ids", why: "locked", step: "done"},
		"edited by hand": {before: func(t *testing.T, f *scanning, id string) {
			title := "My Film"
			if _, err := f.st.UpdateItem(t.Context(), id, store.ItemWrite{Title: &title}); err != nil {
				t.Fatal(err)
			}
		}, ids: handed, texts: "My Film|-|2024|person", took: "ids", why: "changed by hand", step: "-"},
		"matched by a person": {before: func(t *testing.T, f *scanning, id string) { f.matched(t, id, "person", "tmdb", "99") },
			ids: "tmdb 99 person", texts: ofMatch + "file", why: "which is tmdb 99, not 12345", step: "done"},
		"matched by a person, with an id of its name's match": {before: func(t *testing.T, f *scanning, id string) {
			f.matched(t, id, "file", "imdb", "tt0111161")
			f.matched(t, id, "person", "tmdb", "99")
		}, ids: "imdb tt0111161 file, tmdb 99 person", texts: ofMatch + "handover", why: "another tmdb id, 99", step: "done"},
		"ids nobody knows the origin of": {before: func(t *testing.T, f *scanning, id string) { f.matched(t, id, "", "imdb", "tt0000099") },
			ids: "imdb tt0000099", texts: ofMatch + "file", why: "which is imdb tt0000099, not tt0111161", step: "done"},
		"ids of another source": {before: func(t *testing.T, f *scanning, id string) { f.matched(t, id, "", "tvdb", "7") },
			ids: "tvdb 7", texts: ofMatch + "handover", why: "none of a source", step: "done"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
			f.scan(t)
			id := f.titleOf(t, path)
			if got := f.texts(t, id); got != ofScan+"file" {
				t.Fatalf("the scan's title: %s", got)
			}
			c.before(t, f, id)
			// What hangs on the title: a list it is in, and a version of it.
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('c', 'Mine')`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position) VALUES ('c', $1, 0)`, id)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state) VALUES ('v', $1, 'superseded')`, id)
			f.k.take()
			body := map[string]any{"path": path, "type": "movie", "title": "The Film", "year": 2023, "description": "What it is about",
				"identity": map[string]any{"tmdb": "12345", "imdb": "tt0111161"}}
			code, answer := f.ingest(t, body)
			if code != http.StatusOK || answer["itemId"] != id || answer["created"] != false {
				t.Fatalf("the hand-over: %d %v; want 200 and %s, not made", code, answer, id)
			}
			if got := list(answer["takenOver"]); got != c.took {
				t.Errorf("taken over: %q, want %q", got, c.took)
			}
			if why, _ := answer["notTakenOver"].(string); (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
				t.Errorf("not taken over: %q, want %q", why, c.why)
			}
			if got := f.idsBy(t, id); got != c.ids {
				t.Errorf("its ids: %s; want %s", got, c.ids)
			}
			if got := f.texts(t, id); got != c.texts {
				t.Errorf("its texts: %s; want %s", got, c.texts)
			}
			if got := f.text(t, `SELECT COALESCE((SELECT status FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
				AND step = 'tmdb'), '-')`, id); got != c.step {
				t.Errorf("its look-up is %s, want %s", got, c.step)
			}
			if got := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE rematch`); (got == 1) != c.rematched {
				t.Errorf("%d titles are to lose their old match, want one: %v", got, c.rematched)
			}
			sent := f.sent(t, events.TopicDiscovered)
			if c.source == "" && len(sent) > 0 || c.source != "" && (len(sent) != 1 || sent[0].ItemID != id || sent[0].Source != c.source ||
				fmt.Sprint(sent[0].ExternalIDs) != "map[imdb:tt0111161 tmdb:12345]") {
				t.Errorf("sent %+v, want the title's of source %q", sent, c.source)
			}
			if n := storetest.Count(t, f.st, `SELECT (SELECT count(*) FROM com_nalet_katalog_collectionitems WHERE item_id = $1)
				+ (SELECT count(*) FROM com_nalet_katalog_itemversions WHERE item_id = $1)
				+ (SELECT count(*) FROM com_nalet_katalog_items)`, id); n != 3 {
				t.Errorf("%d of the title, its list and its version, want one each", n)
			}
			// Again, and a scan after it.
			was := f.idsBy(t, id) + f.texts(t, id)
			code, answer = f.ingest(t, body)
			if code != http.StatusOK || answer["takenOver"] != nil {
				t.Errorf("again: %d %v", code, answer)
			}
			f.scan(t)
			if got := f.idsBy(t, id) + f.texts(t, id); got != was || len(f.sent(t, events.TopicDiscovered)) > 0 {
				t.Errorf("again, and a scan: %s; want %s, and no event", got, was)
			}
		})
	}
}

// A movie an admin describes by hand gets no ids of a hand-over, and is told so.
func TestKC8AHandOverGivesATitleDescribedByHandNoIds(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
	f.scan(t)
	id := f.titleOf(t, path)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_matches (item_id, described) VALUES ($1, now())
		ON CONFLICT (item_id) DO UPDATE SET described = now()`, id)
	code, answer := f.ingest(t, map[string]any{"type": "movie", "title": "The Film", "path": path,
		"identity": map[string]any{"tmdb": "12345", "imdb": "tt0111161"}})
	if code != http.StatusOK || strings.Contains(list(answer["takenOver"]), "ids") || !strings.Contains(fmt.Sprint(answer["notTakenOver"]), "described by hand") {
		t.Errorf("it is answered %d %v", code, answer)
	}
	if got := f.idsBy(t, id); got != "" {
		t.Errorf("it has the ids %s", got)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_matches WHERE item_id = $1 AND described IS NOT NULL`, id); n != 1 {
		t.Error("it is described by hand no more")
	}
}

// What a details file gives of a title stays when the title is handed over, and
// the rest is the body's: so is the name it is called apart from the file, which
// it is searched by and has back when the file goes. With the files not read, or
// a body that locks the title, all is the body's.
func TestWhatADetailsFileGivesOfAScannedMovieStaysAtItsHandOver(t *testing.T) {
	year, rating := int32(1960), 8.0
	all := details.Gave{Title: "Of The File", Year: &year, Description: "The file's words", Rating: &rating}
	for name, c := range map[string]struct {
		gave       details.Gave
		off, lock  bool
		has, after string // the title, description, year and rating, and once the file went
		why        string
	}{
		"all of it": {gave: all, has: "Of The File|The file's words|1960|8.0", after: "The Film|The file's words|2023|8.0",
			why: "gives its description, rating, title, year, which stays"},
		"its title": {gave: details.Gave{Title: "Of The File"}, has: "Of The File|What it is about|2023|-",
			after: "The Film|What it is about|2023|-", why: "gives its title, which stays"},
		"no file is read":    {gave: all, off: true, has: "The Film|What it is about|2023|-", after: "The Film|What it is about|2023|-"},
		"the body locks it":  {gave: all, lock: true, has: "The Film|What it is about|2023|-", after: "The Film|What it is about|2023|-"},
		"the file says none": {has: "The Film|What it is about|2023|-", after: "The Film|What it is about|2023|-"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
			f.scan(t)
			id := f.titleOf(t, path)
			f.matched(t, id, "file", "tmdb", "99")
			now := time.Now()
			if _, err := f.st.PutDetails(t.Context(), id, []store.SidecarFile{{Role: store.SidecarDetails, Path: path + ".nfo",
				Size: 1, Modified: &now, Readable: true, Gave: c.gave}}, nil); err != nil {
				t.Fatal(err)
			}
			if c.off {
				if _, err := f.st.SetSettingByKey(t.Context(), library.SettingScanSidecars, "off"); err != nil {
					t.Fatal(err)
				}
			}
			body := map[string]any{"path": path, "type": "movie", "title": "The Film", "year": 2023, "description": "What it is about",
				"identity": map[string]any{"tmdb": "12345"}}
			if c.lock {
				body["metadataLocked"] = true
			}
			code, answer := f.ingest(t, body)
			if why, _ := answer["notTakenOver"].(string); code != http.StatusOK || (why == "") != (c.why == "") && !c.lock || !strings.Contains(why, c.why) {
				t.Errorf("the hand-over: %d %v, want %q", code, answer, c.why)
			}
			has := func() string {
				return f.text(t, `SELECT concat_ws('|', title, COALESCE(description, '-'), year, COALESCE(rating::text, '-'))
					FROM com_nalet_katalog_items WHERE id = $1`, id)
			}
			if got := has(); got != c.has {
				t.Errorf("it is %s; want %s", got, c.has)
			}
			join, title, year := store.SearchNameSQL()
			if got := f.text(t, `SELECT concat_ws(' ', `+title+`, `+year+`) FROM com_nalet_katalog_items i `+join+` WHERE i.id = $1`, id); got != "The Film 2023" {
				t.Errorf("it is searched as %s", got)
			}
			if again := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_sidecarfiles WHERE modifiedat IS NULL`); (again == 1) != c.off {
				t.Errorf("%d files are read again, want one: %v", again, c.off)
			}
			if _, err := f.st.PutDetails(t.Context(), id, nil, []string{path + ".nfo"}); err != nil {
				t.Fatal(err)
			}
			if got := has(); got != c.after {
				t.Errorf("without the file it is %s; want %s", got, c.after)
			}
		})
	}
}

// A file whose identity is another title's is refused, and the scan's title stays
// as it is. That one plays the file, so the other is not named as an item.
func TestAScannedMovieOfATitleTheLibraryHasIsRefused(t *testing.T) {
	f := newScanning(t, false)
	ids := map[string]any{"tmdb": "12345"}
	_, first := f.ingest(t, map[string]any{"path": f.file(t, "movies/Film/Film.mkv"), "type": "movie", "title": "Film", "identity": ids})
	path := f.file(t, "movies/Copy (2024)/Copy (2024).mkv")
	f.scan(t)
	id := f.titleOf(t, path)
	was := f.idsBy(t, id) + f.texts(t, id)
	f.k.take()
	code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Film", "identity": ids})
	namesNobody(t, code, answer, fmt.Sprint("is in the library already: item ", first["itemId"]))
	if got := f.idsBy(t, id) + f.texts(t, id); got != was || len(f.sent(t, events.TopicDiscovered)) > 0 {
		t.Errorf("the scan's title: %s, want %s and no event", got, was)
	}
}

// An episode a scan took first goes to the series it is handed over by, and
// takes its numbers: the series it is in takes the identity when it has none or
// was made for this file alone; one that has another keeps it, and the episode
// leaves it. The episode keeps its id.
func TestAScannedEpisodeGoesToTheSeriesItIsHandedOverBy(t *testing.T) {
	const there = "5e500000-0000-4000-8000-000000000001"
	other := func(t *testing.T, f *scanning) {
		f.file(t, "series/Show/Show.S01E02.mkv")
	}
	exists := func(t *testing.T, f *scanning) {
		storetest.AddItem(t, f.st, there, "series", "The Show", "")
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', $1, 'tmdb', '1')`, there)
	}
	for name, c := range map[string]struct {
		files         func(t *testing.T, f *scanning) // besides the episode's
		before        func(t *testing.T, f *scanning, series, id string)
		number        int
		stays         string // why nothing changes, "409" when it is refused for another title
		series        string // "same", "there", "new"
		ids           string // the scan's series' after it, "gone" when it is removed
		took, why     string
		events        int
		matchReplaced bool // the episode's
	}{
		"a series without ids": {files: other, series: "same", ids: "tmdb 1 handover", took: "ids texts", events: 2},
		"a series matched to another, of this file alone": {before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tmdb", "99")
		}, series: "same", ids: "tmdb 1 handover", took: "ids texts", events: 2, matchReplaced: true},
		"a series matched to another, of several files": {files: other, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tmdb", "99")
		}, series: "new", ids: "tmdb 99 file", took: "series texts", events: 2, matchReplaced: true},
		"a series matched by another source": {files: other, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tvdb", "7")
		}, series: "same", ids: "tmdb 1 handover, tvdb 7 file", took: "ids texts"},
		"a series matched to it": {before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tmdb", "1")
		}, series: "same", ids: "tmdb 1 handover", took: "texts"}, // the episode's, which has no match
		"a series a person matched": {before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "person", "tmdb", "99")
		}, series: "new", ids: "tmdb 99 person", took: "series texts", why: "not of the file's name alone", events: 2, matchReplaced: true},
		"the series is there": {files: exists, series: "there", ids: "gone", took: "series texts", events: 1, matchReplaced: true},
		"the series is there, and the scan's has another episode": {files: func(t *testing.T, f *scanning) { exists(t, f); other(t, f) },
			series: "there", took: "series texts", events: 1, matchReplaced: true},
		"the series is there, and the scan's is in a list": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('c', 'Mine')`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position) VALUES ('c', $1, 0)`, series)
		}, series: "there", took: "series texts", why: "in a collection", events: 1, matchReplaced: true},
		"the series is there, and the scan's is rated by hand": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET min_age_override = 12 WHERE id = $1`, series)
		}, series: "there", took: "series texts", why: "changed by hand", events: 1, matchReplaced: true},
		"another number": {number: 5, series: "same", ids: "tmdb 1 handover", took: "ids texts numbers", events: 2, matchReplaced: true},
		"a number another file is": {files: func(t *testing.T, f *scanning) { f.file(t, "series/Show/Show.S01E05.mkv") }, number: 5,
			stays: "409"},
		"a locked episode": {files: exists, before: func(t *testing.T, f *scanning, _, id string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = $1`, id)
		}, stays: "which the identity does not name"},
		"an episode changed by hand": {files: exists, before: func(t *testing.T, f *scanning, _, id string) {
			if err := f.st.ByHand(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}, stays: "which the identity does not name"},
		"an episode recorded in the library": {files: exists, before: func(t *testing.T, f *scanning, _, id string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1`, id)
		}, stays: "keeps its series"},
		"the scan made the show a second time": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tmdb", "1")
		}, series: "there", ids: "gone", took: "series texts", events: 1, matchReplaced: true},
		"the scan made the show a second time, with another episode": {files: func(t *testing.T, f *scanning) { exists(t, f); other(t, f) },
			before: func(t *testing.T, f *scanning, series, _ string) { f.matched(t, series, "file", "tmdb", "1") },
			series: "there", ids: "tmdb 1 file", took: "series texts", events: 1, matchReplaced: true},
		"the show a second time, a person's match": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "person", "tmdb", "1")
		}, series: "same", ids: "tmdb 1 person", took: "texts"},
		"the show a second time, changed by hand": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "file", "tmdb", "1")
			if err := f.st.ByHand(t.Context(), series); err != nil {
				t.Fatal(err)
			}
		}, series: "same", ids: "tmdb 1 handover", took: "texts"},
		"the show a second time, its episode changed by hand": {files: exists, before: func(t *testing.T, f *scanning, series, id string) {
			f.matched(t, series, "file", "tmdb", "1")
			if err := f.st.ByHand(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}, series: "same", ids: "tmdb 1 handover"},
		"the series is there, and the scan's is recorded": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1`, series)
		}, series: "there", took: "series texts", why: "recorded in the library", events: 1, matchReplaced: true},
		"the series is there, and the scan's has extras": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath)
				VALUES ('x', $1, 'featurette', 'The Making', 'api', '/m/making.mkv')`, series)
		}, series: "there", took: "series texts", why: "it has extras", events: 1, matchReplaced: true},
		"the series is there, and a person matched the scan's": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			f.matched(t, series, "person", "tvdb", "7")
		}, series: "there", ids: "tvdb 7 person", took: "series texts", why: "its ids are not", events: 1, matchReplaced: true},
		"the series is there, and the scan's is of an origin nobody knows": {files: exists, before: func(t *testing.T, f *scanning, series, _ string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET namedby = NULL WHERE id = $1`, series)
		}, series: "there", took: "series texts", why: "not of the file's name alone", events: 1, matchReplaced: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "series/Show/Show.S01E01.mkv")
			if c.files != nil {
				c.files(t, f)
			}
			f.scan(t)
			id := f.titleOf(t, path)
			series := f.text(t, `SELECT parent_id FROM com_nalet_katalog_items WHERE id = $1`, id)
			f.step(t, id, processing.StatusSkipped)
			if c.before != nil {
				c.before(t, f, series, id)
			}
			f.k.take()
			n := max(c.number, 1)
			code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, n))
			if c.stays != "" {
				why, _ := answer["notTakenOver"].(string)
				if c.stays == "409" && (code != http.StatusConflict || keysOf(answer) != "error") ||
					c.stays != "409" && (code != http.StatusOK || answer["itemId"] != id || answer["seriesId"] != series || !strings.Contains(why, c.stays)) ||
					answer["takenOver"] != nil {
					t.Errorf("%d %v, want it to stay: %s", code, answer, c.stays)
				}
				if got := f.place(t, id); got != series+" S1E1" || f.idsBy(t, series) != "" || len(f.sent(t, events.TopicDiscovered)) > 0 {
					t.Errorf("refused, and yet %s, ids %q, or an event is sent", got, f.idsBy(t, series))
				}
				return
			}
			if code != http.StatusOK || answer["itemId"] != id {
				t.Fatalf("the hand-over: %d %v", code, answer)
			}
			want, _ := answer["seriesId"].(string)
			switch {
			case c.series == "same" && want != series, c.series == "there" && want != there,
				c.series == "new" && (want == series || f.idsBy(t, want) != "tmdb 1 handover"):
				t.Errorf("the series is %s (the scan's is %s); want %s", want, series, c.series)
			}
			if got := f.place(t, id); got != fmt.Sprintf("%s S1E%d", want, n) {
				t.Errorf("the episode is %s, want S1E%d of %s", got, n, want)
			}
			if got := list(answer["takenOver"]); !sameWords(got, c.took) {
				t.Errorf("taken over: %q, want %q", got, c.took)
			}
			if why, _ := answer["notTakenOver"].(string); (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
				t.Errorf("not taken over: %q, want %q", why, c.why)
			}
			msgs := f.k.take()
			gone := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, series) == 0
			if _, logged := storetest.Deleted(t, f.st, series); gone != (c.ids == "gone") || gone != logged || gone != (len(msgs[events.TopicRemoved]) == 1) {
				t.Errorf("the scan's series is gone: %v, logged %v, %d events; want it gone: %v", gone, logged, len(msgs[events.TopicRemoved]), c.ids == "gone")
			}
			if !gone && f.idsBy(t, series) != c.ids {
				t.Errorf("the scan's series' ids: %s; want %s", f.idsBy(t, series), c.ids)
			}
			if got := len(msgs[events.TopicDiscovered]); got != c.events {
				t.Errorf("%d discovered events, want %d", got, c.events)
			}
			if got := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1 AND rematch`, id); (got == 1) != c.matchReplaced {
				t.Errorf("the episode's old match is to go: %d, want %v", got, c.matchReplaced)
			}
			// Again, and a scan after it.
			was := f.place(t, id) + f.idsBy(t, want) + f.texts(t, id)
			items := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`)
			if code, answer = f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, n)); code != http.StatusOK ||
				answer["takenOver"] != nil || answer["seriesId"] != want {
				t.Errorf("again: %d %v", code, answer)
			}
			f.scan(t)
			if got := f.place(t, id) + f.idsBy(t, want) + f.texts(t, id); got != was ||
				storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`) != items {
				t.Errorf("again, and a scan: %s; want %s", got, was)
			}
		})
	}
}

// sameWords reports whether a and b are the same words in any order.
func sameWords(a, b string) bool {
	in := map[string]int{}
	for _, w := range strings.Fields(a) {
		in[w]++
	}
	for _, w := range strings.Fields(b) {
		in[w]--
	}
	for _, n := range in {
		if n != 0 {
			return false
		}
	}
	return true
}

// The episodes a file covers are those it is handed over with, whichever of the
// scan and the hand-over comes first, and the scan after it leaves them.
func TestAHandedOverFileCoversWhatItWasHandedOverWith(t *testing.T) {
	for name, c := range map[string]struct {
		file       string
		first, end int
		want       string // the numbers covered
	}{
		"its name covers fewer":       {"Show.S01E01.mkv", 1, 3, "2 3"},
		"its name covers more":        {"Show.S01E01E02E03.mkv", 1, 2, "2"},
		"its name covers the same":    {"Show.S01E01E02.mkv", 1, 2, "2"},
		"its name says other numbers": {"Show.S01E01E02.mkv", 5, 6, "6"},
		"it does not say":             {"Show.S01E01E02.mkv", 5, 0, "6"},
	} {
		for _, scanFirst := range []bool{true, false} {
			if c.end == 0 && !scanFirst {
				continue // a hand-over that does not say covers nothing
			}
			t.Run(fmt.Sprintf("%s/scan first %v", name, scanFirst), func(t *testing.T) {
				f := newScanning(t, false)
				path := f.file(t, "series/Show/"+c.file)
				if scanFirst {
					f.scan(t)
				}
				body := episodeBody(path, "Show", map[string]any{"tmdb": "1"}, 1, c.first)
				if c.end > 0 {
					body["episodeEnd"] = c.end
				}
				code, answer := f.ingest(t, body)
				if code != http.StatusOK {
					t.Fatalf("%d %v", code, answer)
				}
				f.scan(t)
				id := f.titleOf(t, path)
				if got := f.text(t, `SELECT COALESCE(string_agg(episodenumber::text, ' ' ORDER BY episodenumber), '')
					FROM com_nalet_katalog_items WHERE coveredby = $1`, id); got != c.want {
					t.Errorf("it covers %s, want %s", got, c.want)
				}
				if got := f.text(t, `SELECT episodenumber::text FROM com_nalet_katalog_items WHERE id = $1`, id); got != fmt.Sprint(c.first) {
					t.Errorf("it is episode %s, want %d", got, c.first)
				}
				if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != 1 {
					t.Errorf("%d series, want one", n)
				}
			})
		}
	}
}

// A scan and hand-overs of the same files at once, in several instances of the
// service, end with one title a file, of the identity handed over, whichever
// took it first; none fails, and none waits for another for ever.
func TestAScanAndHandOversAtOnceEndWithTheIdentityHandedOver(t *testing.T) {
	const files, instances = 6, 3
	for round := range 3 {
		f := newScanning(t, false)
		type handOver struct {
			path string
			body map[string]any
			ids  string
		}
		var all []handOver
		for i := 1; i <= files; i++ {
			film := f.file(t, fmt.Sprintf("movies/Film %d (2024)/Film %d (2024).mkv", i, i))
			all = append(all, handOver{film, map[string]any{"path": film, "type": "movie", "title": fmt.Sprintf("Handed %d", i),
				"identity": map[string]any{"tmdb": fmt.Sprint(1000 + i)}}, fmt.Sprintf("tmdb %d handover", 1000+i)})
			// Two series of one name, by the file's name alike.
			part := f.file(t, fmt.Sprintf("series/Show/Show.S01E%02dE%02d.mkv", 2*i-1, 2*i))
			show := fmt.Sprint(1 + i%2)
			body := episodeBody(part, "Show", map[string]any{"tmdb": show}, 1, 2*i-1)
			body["episodeEnd"] = 2 * i
			all = append(all, handOver{part, body, show})
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for n := range instances {
			h, iss := extrasServer(t, f.st, f.cfg, &kafkaRecorder{})
			tok := iss.Addon(t)
			for i, o := range all {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					raw, _ := json.Marshal(o.body)
					for try := 0; ; try++ {
						w := do(h, http.MethodPost, "/api/ingest", string(raw), tok)
						if w.Code == http.StatusOK {
							return
						}
						if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "hand it over again") || try == 20 {
							t.Errorf("round %d, instance %d, file %d: %d %s", round, n, i, w.Code, w.Body)
							return
						}
					}
				}()
			}
		}
		job := make(chan error, 1)
		go func() {
			<-start
			_, err := f.s.Trigger(context.Background(), "nfs", model.ScanBy{})
			job <- err
		}()
		close(start)
		wg.Wait()
		if err := <-job; err != nil {
			t.Fatal(err)
		}
		f.scan(t) // and one after them all, which waits for the first
		for _, o := range all {
			id := f.titleOf(t, o.path)
			if o.body["type"] == "movie" {
				if got := f.idsBy(t, id); got != o.ids {
					t.Errorf("round %d: %s has ids %q, want %q", round, o.path, got, o.ids)
				}
				continue
			}
			if got := f.text(t, `SELECT format('%s S%sE%s %s', (SELECT string_agg(externalid, ',') FROM com_nalet_katalog_itemexternalids x
					WHERE x.item_id = e.parent_id), e.seasonnumber, e.episodenumber,
					(SELECT string_agg(c.episodenumber::text, ',') FROM com_nalet_katalog_items c WHERE c.coveredby = e.id AND c.parent_id = e.parent_id))
				FROM com_nalet_katalog_items e WHERE e.id = $1`, id); got != fmt.Sprintf("%s S1E%v %v", o.ids, o.body["episodeNumber"], o.body["episodeEnd"]) {
				t.Errorf("round %d: %s is %s, want series %s, %v to %v", round, o.path, got, o.ids, o.body["episodeNumber"], o.body["episodeEnd"])
			}
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'movie'`); n != files {
			t.Errorf("round %d: %d movies, want %d", round, n, files)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode'`); n != 2*files {
			t.Errorf("round %d: %d episodes, want %d", round, n, 2*files)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != 2 {
			t.Errorf("round %d: %d series, want the two handed over", round, n)
		}
	}
}

// A hand-over that is refused, or fails, once it began to write leaves the
// scan's title and its series as they were.
func TestAHandOverThatFailsWritesNothing(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "series/Show/Show.S01E01.mkv")
	f.scan(t)
	id := f.titleOf(t, path)
	was := f.place(t, id) + f.texts(t, id)
	storetest.Exec(t, f.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no'; END $$`)
	storetest.Exec(t, f.st, `CREATE TRIGGER refuse BEFORE UPDATE OF rematch ON com_nalet_katalog_items FOR EACH ROW EXECUTE FUNCTION refuse()`)
	f.k.take()
	code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 7))
	if code != http.StatusInternalServerError {
		t.Errorf("%d %v, want it to fail", code, answer)
	}
	series := f.text(t, `SELECT parent_id FROM com_nalet_katalog_items WHERE id = $1`, id)
	if got := f.place(t, id) + f.texts(t, id); got != was || f.idsBy(t, series) != "" || len(f.k.take()) > 0 {
		t.Errorf("it is %s, its series' ids %q; want %s, none, and no event", got, f.idsBy(t, series), was)
	}
}

// A file a scan took for an extra of a title is that title's extra no more once
// it is handed over as a title; one someone registered stays.
func TestAFileHandedOverAsATitleIsNoExtraOfAScan(t *testing.T) {
	for by, stays := range map[string]int{model.ExtraByScanner: 0, "api": 1} {
		f := newScanning(t, false)
		const film = "f1000000-0000-4000-8000-000000000001"
		storetest.AddItem(t, f.st, film, "movie", "Film", "")
		path := f.file(t, "movies/Film (2024)/The Making.mkv")
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath)
			VALUES ('x', $1, 'featurette', 'The Making', $2, $3)`, film, by, path)
		code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Making", "identity": map[string]any{"tmdb": "5"}})
		if code != http.StatusOK || answer["created"] != true {
			t.Fatalf("%d %v", code, answer)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = 'x' AND removedat IS NULL`); n != stays {
			t.Errorf("registered by %s: %d extras of the file, want %d", by, n, stays)
		}
	}
}

// Without migration 073 a hand-over of a file a scan took answers as before.
func TestAHandOverBeforeTheMigrationChangesNothing(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
	f.scan(t)
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN namedby, DROP COLUMN handedover, DROP COLUMN rematch`)
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemexternalids DROP COLUMN setby`)
	code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film", "identity": map[string]any{"tmdb": "5"}})
	if code != http.StatusOK || keysOf(answer) != "created itemId" || externalIDs(t, f.st, f.titleOf(t, path)) != "" {
		t.Errorf("%d %v", code, answer)
	}
	// One that contradicts it neither: nobody knows whether it was handed over.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', $1, 'tmdb', '99')`, f.titleOf(t, path))
	code, answer = f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film", "identity": map[string]any{"tmdb": "5"}})
	if code != http.StatusOK || keysOf(answer) != "created itemId notTakenOver" || externalIDs(t, f.st, f.titleOf(t, path)) != "tmdb 99" {
		t.Errorf("a contradiction: %d %v, ids %q", code, answer, externalIDs(t, f.st, f.titleOf(t, path)))
	}
}
