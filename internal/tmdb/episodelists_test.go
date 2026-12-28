package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const (
	pellam = "6c1f0c52-0000-4000-8000-000000000001"
	ostrow = "6c1f0c52-0000-4000-8000-000000000002"
)

// listed sets what TMDB says of a series' list: its status and seasons, and
// the episodes of each season of seasons, "number title day" each, a day left
// out where the list names none.
func (f *fakeTMDB) listed(id int64, status string, seasons map[int][]string) {
	numbers := []int{}
	for n := range seasons {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	head := []map[string]any{}
	for _, n := range numbers {
		head = append(head, map[string]any{"season_number": n, "episode_count": len(seasons[n])})
		episodes := []map[string]any{}
		for _, e := range seasons[n] {
			part := strings.SplitN(e, " ", 3)
			var number int
			fmt.Sscan(part[0], &number)
			episode := map[string]any{"episode_number": number, "season_number": n, "name": part[1]}
			if len(part) == 3 {
				episode["air_date"] = part[2]
			}
			episodes = append(episodes, episode)
		}
		f.mu.Lock()
		f.seasons[fmt.Sprintf("/3/tv/%d/season/%d", id, n)] = episodes
		f.mu.Unlock()
	}
	f.details(fmt.Sprintf("tv/%d", id), map[string]any{"status": status, "seasons": head})
}

// listOf is the list the catalog keeps of a series: "S01E02 Title 2026-01-02",
// in order; "none" where it keeps no row for it, "unread" where it was never
// read whole.
func listOf(t *testing.T, st *store.Store, series string) string {
	t.Helper()
	var out string
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE((SELECT CASE WHEN l.readat IS NULL THEN 'unread' ELSE
			COALESCE((SELECT string_agg(format('S%sE%s %s %s', lpad(x.season::text, 2, '0'), lpad(x.episode::text, 2, '0'),
				COALESCE(x.title, '-'), COALESCE(x.airdate::text, '-')), ', ' ORDER BY x.season, x.episode)
			FROM com_nalet_katalog_listedepisodes x WHERE x.series_id = l.series_id), '') END
		FROM com_nalet_katalog_episodelists l WHERE l.series_id = $1), 'none')`, series).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// seasonsAsked are the seasons of the series id asked for, in order.
func seasonsAsked(f *fakeTMDB, id int64) []string {
	var out []string
	prefix := fmt.Sprintf("/3/tv/%d/season/", id)
	for _, c := range f.calls(prefix) {
		rest := strings.TrimPrefix(c, prefix)
		if path, _, _ := strings.Cut(rest, "?"); !strings.Contains(path, "/") {
			out = append(out, path)
		}
	}
	return out
}

func listPass(t *testing.T, s *Service) {
	t.Helper()
	if err := s.EpisodeListPass(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

// aged puts the lists' reads that much into the past.
func aged(t *testing.T, st *store.Store, by time.Duration) {
	t.Helper()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_episodelists SET triedat = triedat - $1::interval,
		readat = readat - $1::interval`, fmt.Sprintf("%d seconds", int(by.Seconds())))
}

var harbour = map[int][]string{
	0: {"1 Behind 2020-01-01"},
	1: {"1 Arrival 2021-03-01", "2 Ebb 2021-03-08"},
	2: {"1 Flood 2030-01-01", "2 Untold"},
}

const harbourList = "S01E01 Arrival 2021-03-01, S01E02 Ebb 2021-03-08, S02E01 Flood 2030-01-01, S02E02 Untold -"

// K.C40: matching a series reads the episodes of each of its seasons of number
// 1 or more, each with its season, number, title and day, and keeps them in a
// table of its own: no item is made of them. A lock on the title keeps nothing
// of it.
func TestK_C40_AMatchReadsTheSeriesList(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true`)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)

	enrich(t, s, pellam)

	if got := listOf(t, st, pellam); got != harbourList {
		t.Errorf("list %q, want %q", got, harbourList)
	}
	if got := seasonsAsked(f, 20); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("seasons asked %v, want 1 and 2", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 1 {
		t.Errorf("%d items, want the series alone: a listed episode is never an item", n)
	}
	// Read anew, the list is the new one, whole.
	f.listed(20, "Returning Series", map[int][]string{1: {"1 Arrival 2021-03-01", "3 Slack 2021-03-15"}})
	enrich(t, s, pellam)
	if got, want := listOf(t, st, pellam), "S01E01 Arrival 2021-03-01, S01E03 Slack 2021-03-15"; got != want {
		t.Errorf("list read anew %q, want %q", got, want)
	}
}

// K.C40: a list is read again daily for a series that runs and every 30 days
// for one that ended or was cancelled; a pass reads what is due and no other.
func TestK_C40_ThePassReadsWhatIsDue(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	addTitle(t, st, ostrow, "series", "Ostrow Harbour", 21)
	addTitle(t, st, show1, "movie", "A Film", 22)
	storetest.AddItem(t, st, "unmatched", "series", "Nameless", "")
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)
	f.tv(21, "Ostrow Harbour")
	f.listed(21, "Canceled", harbour)
	asked := func() string {
		out := fmt.Sprint(len(seasonsAsked(f, 20))/2, " ", len(seasonsAsked(f, 21))/2)
		f.forget()
		return out
	}

	listPass(t, s)
	if got := asked(); got != "1 1" {
		t.Errorf("the first pass read %s times, want each once", got)
	}
	if listOf(t, st, pellam) != harbourList || listOf(t, st, ostrow) != harbourList {
		t.Errorf("lists %q and %q", listOf(t, st, pellam), listOf(t, st, ostrow))
	}
	listPass(t, s)
	aged(t, st, 23*time.Hour)
	listPass(t, s)
	if got := asked(); got != "0 0" {
		t.Errorf("within a day: read %s times, want none", got)
	}
	aged(t, st, 2*time.Hour)
	listPass(t, s)
	if got := asked(); got != "1 0" {
		t.Errorf("after a day: read %s times, want the running series alone", got)
	}
	aged(t, st, 29*24*time.Hour)
	listPass(t, s)
	if got := asked(); got != "1 1" {
		t.Errorf("after 30 days: read %s times, want both", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists`); n != 2 {
		t.Errorf("%d lists, want the two matched series'", n)
	}
}

// K.C40: a read that fails leaves the list and its day as they are and is
// tried again a day later. A list is replaced as a whole or not at all.
func TestK_C40_AFailedReadKeepsTheList(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)
	listPass(t, s)
	aged(t, st, 25*time.Hour)
	day := func() string {
		var at time.Time
		if err := st.Pool().QueryRow(context.Background(),
			`SELECT readat FROM com_nalet_katalog_episodelists`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	was := day()

	// The second season fails after the first was read.
	f.listed(20, "Returning Series", map[int][]string{1: {"9 New 2021-01-01"}, 2: {"9 New 2021-01-01"}})
	for _, fails := range []string{"/3/tv/20/season/2", "/3/tv/20"} {
		f.failing(fails, http.StatusInternalServerError)
		aged(t, st, 25*time.Hour)
		was = day()
		f.forget()
		listPass(t, s)
		if len(f.calls("/3/tv/20")) == 0 {
			t.Fatalf("%s: nothing was asked for", fails)
		}
		if got := listOf(t, st, pellam); got != harbourList {
			t.Errorf("after %s failed: %q, want the list it had", fails, got)
		}
		if day() != was {
			t.Errorf("after %s failed: the list's day moved", fails)
		}
		f.forget()
		listPass(t, s)
		if got := f.calls("/3/tv/20"); len(got) != 0 {
			t.Errorf("after %s failed: asked again at once: %v", fails, got)
		}
		f.failing(fails, 0)
	}
	aged(t, st, 25*time.Hour)
	listPass(t, s)
	if got, want := listOf(t, st, pellam), "S01E09 New 2021-01-01, S02E09 New 2021-01-01"; got != want {
		t.Errorf("a day after it failed: %q, want %q", got, want)
	}
}

// K.C40: a read that failed is tried again a day later and not sooner, however
// often the series' episodes are written meanwhile; so is one of a series that
// ended, whose lists are otherwise read every 30 days.
func TestK_C40_AFailedReadWaitsItsDay(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Ended", harbour)
	read := func() int {
		f.forget()
		listPass(t, s)
		return len(f.calls("/3/tv/20?"))
	}
	written := func() {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = 'new'`)
	}
	f.failing("/3/tv/20/season/2", http.StatusNotFound)
	if n := read(); n != 1 {
		t.Fatalf("the first pass read %d times, want once", n)
	}
	storetest.AddItem(t, st, "new", "episode", "new", pellam)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 3 WHERE id = 'new'`)
	written()
	if n := read(); n != 0 {
		t.Errorf("no list was read, and an episode came: read %d times, want none", n)
	}
	f.failing("/3/tv/20/season/2", 0)
	aged(t, st, 25*time.Hour)
	if n := read(); n != 1 || listOf(t, st, pellam) != harbourList {
		t.Fatalf("a day later: read %d times, list %q", n, listOf(t, st, pellam))
	}

	// Read, then failed: the same.
	aged(t, st, 31*24*time.Hour)
	f.failing("/3/tv/20", http.StatusInternalServerError)
	if n := read(); n != 1 {
		t.Fatalf("after 30 days: read %d times, want once", n)
	}
	written()
	if n := read(); n != 0 {
		t.Errorf("the read failed, and an episode was written: read %d times, want none", n)
	}
	aged(t, st, 25*time.Hour)
	if n := read(); n != 1 {
		t.Errorf("an ended series whose read failed: read %d times a day later, want once", n)
	}
}

// K.C40: a season that isn't there, one answered without its episodes and one
// with an episode without a number are reads that failed, not seasons with
// fewer episodes: the list stays as it was.
func TestK_C40_ASeasonThatCannotBeReadIsNotAnEmptyOne(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)
	listPass(t, s)
	const second = "/3/tv/20/season/2"
	other := map[int][]string{1: {"9 New 2021-01-01"}, 2: {"9 New 2021-01-01"}}
	for what, broken := range map[string]func(){
		"a season that is not there": func() { f.failing(second, http.StatusNotFound) },
		// The fake's injected answer names no episodes.
		"a season without its episodes": func() { f.failing(second, http.StatusOK) },
		"an episode without a number": func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.seasons[second] = []map[string]any{{"name": "Untold", "air_date": "2021-01-01"}}
		},
	} {
		f.listed(20, "Returning Series", other)
		broken()
		aged(t, st, 25*time.Hour)
		f.forget()
		listPass(t, s)
		if len(f.calls(second)) == 0 {
			t.Fatalf("%s: the season was not asked for", what)
		}
		if got := listOf(t, st, pellam); got != harbourList {
			t.Errorf("%s: %q, want the list it had", what, got)
		}
		f.failing(second, 0)
	}
}

// K.C40: a day the database can't hold is no day, and a list it refuses has
// failed: it is not asked for again at once, and the series after it are read.
func TestK_C40_AListTheDatabaseRefuses(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for i := range 6 {
		id := int64(100 + i)
		addTitle(t, st, fmt.Sprintf("series-%d", i), "series", "Series", id)
		f.tv(id, "Series")
		f.listed(id, "Ended", map[int][]string{1: {"1 Refused 2020-01-01"}})
	}
	f.listed(105, "Ended", map[int][]string{1: {"1 One 0000-01-01", "2 Two 2020-01-02"}})
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_listedepisodes ADD CHECK (title <> 'Refused')`)

	if err := s.EpisodeListPass(context.Background(), time.Now()); !errors.Is(err, errListsNotAnswered) {
		t.Fatalf("five lists the database refuses: %v", err)
	}
	f.forget()
	listPass(t, s)

	if got := f.calls("/3/tv/100?"); len(got) != 0 {
		t.Errorf("a refused list is asked for again at once: %v", got)
	}
	if got, want := listOf(t, st, "series-5"), "S01E01 One -, S01E02 Two 2020-01-02"; got != want {
		t.Errorf("the sixth series: %q, want %q", got, want)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists WHERE readat IS NULL`); n != 5 {
		t.Errorf("%d lists marked as asked for and not read, want 5", n)
	}
}

// K.C40: a list of a new match, or of none yet, is read before one that only
// aged.
func TestK_C40_NewMatchesAreReadFirst(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for id := int64(100); id <= 103; id++ {
		f.tv(id, "Series")
		f.listed(id, "Returning Series", map[int][]string{1: {"1 One 2020-01-01"}})
	}
	addTitle(t, st, "series-a", "series", "Series", 100)
	addTitle(t, st, "series-b", "series", "Series", 101)
	listPass(t, s)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_episodelists SET triedat = triedat - interval '48 hours',
		readat = readat - interval '48 hours' WHERE series_id = 'series-a'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '102' WHERE item_id = 'series-b'`)
	addTitle(t, st, "series-c", "series", "Series", 103)
	f.forget()

	listPass(t, s)

	var order []string
	for _, c := range f.calls("/3/tv/") {
		if path, _, _ := strings.Cut(strings.TrimPrefix(c, "/3/tv/"), "?"); !strings.Contains(path, "/") {
			order = append(order, path)
		}
	}
	if want := []string{"103", "102", "100"}; !slices.Equal(order, want) {
		t.Errorf("read in the order %v, want %v", order, want)
	}
}

// K.C40: five reads that fail in a row end a pass; five with others between
// them don't.
func TestK_C40_TheFailuresThatEndAPassAreInARow(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for i := range 12 {
		id := int64(100 + i)
		addTitle(t, st, fmt.Sprintf("series-%02d", i), "series", "Series", id)
		f.tv(id, "Series")
		f.listed(id, "Ended", map[int][]string{1: {"1 One 2020-01-01"}})
	}
	f.failWhen(func(path string, _ url.Values) int {
		if id, err := strconv.Atoi(strings.TrimPrefix(path, "/3/tv/")); err == nil && id%2 == 0 {
			return http.StatusInternalServerError
		}
		return 0
	})

	listPass(t, s)

	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists WHERE readat IS NOT NULL`); n != 6 {
		t.Errorf("%d read, want each of the 6 that answer", n)
	}
}

// K.C40: after a pass that kept failing the next one waits an hour, not the
// few minutes between two passes.
func TestK_C40_APassThatKeptFailingIsNotTriedAgainSoon(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for i := range 12 {
		addTitle(t, st, fmt.Sprintf("series-%02d", i), "series", "Series", int64(100+i))
	}
	f.failWhen(func(string, url.Values) int { return http.StatusInternalServerError })
	first, tick := episodeListFirst, episodeListTick
	episodeListFirst, episodeListTick = time.Millisecond, time.Millisecond
	t.Cleanup(func() { episodeListFirst, episodeListTick = first, tick })

	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		s.RunEpisodeLists(ctx, time.Hour)
		close(over)
	}()
	for end := time.Now().Add(20 * time.Second); len(f.calls("/3/tv/")) < episodeListFailures && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // many times the wait between two passes
	stop()
	<-over

	if n := len(f.calls("/3/tv/")); n != episodeListFailures {
		t.Errorf("%d reads of a database that does not answer, want the %d of one pass", n, episodeListFailures)
	}
}

// K.C40: a pass whose lock is gone reads no further series: another instance
// may be reading by then.
func TestK_C40_APassStopsWhereItsLockIsLost(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for i, name := range []string{"series-a", "series-b"} {
		id := int64(100 + i)
		addTitle(t, st, name, "series", "Series", id)
		f.tv(id, "Series")
		f.listed(id, "Ended", map[int][]string{1: {"1 One 2020-01-01"}})
	}
	arrived, release := f.hold("/3/tv/100/season/1")
	t.Cleanup(release)
	done := make(chan error, 1)
	go func() { done <- s.EpisodeListPass(context.Background(), time.Now()) }()
	<-arrived
	if n := storetest.Count(t, st, `SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_locks
		WHERE locktype = 'advisory' AND classid = $1::int4::oid AND objid = hashtext(current_schema())::oid
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, episodeListLock); n != 1 {
		t.Errorf("%d holders of the pass's lock, want 1", n)
	}
	release()

	if err := <-done; !errors.Is(err, dblock.ErrLost) {
		t.Errorf("a pass whose lock is lost: %v", err)
	}
	if got := f.calls("/3/tv/101"); len(got) != 0 {
		t.Errorf("read on without the lock: %v", got)
	}
}

// K.C40: a series the database gives no list for has none; an answer that
// names no seasons says nothing.
func TestK_C40_NoListAndNoAnswer(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 404)
	addTitle(t, st, ostrow, "series", "Ostrow Harbour", 21)
	f.tv(21, "Ostrow Harbour") // no seasons named

	listPass(t, s)

	if got := listOf(t, st, pellam); got != "" {
		t.Errorf("a series TMDB does not know: %q, want a list without an episode", got)
	}
	if got := listOf(t, st, ostrow); got != "unread" {
		t.Errorf("an answer without seasons: %q, want unread", got)
	}
}

// K.C40: the list of a series' new match is read with the match; one of the
// earlier match is not kept in its place.
func TestK_C40_ANewMatchReadsItsList(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)
	f.tv(30, "Another Bay")
	f.listed(30, "Returning Series", map[int][]string{1: {"1 Other 2019-01-01"}})
	enrich(t, s, pellam)

	to := int64(30)
	if status, msg, err := s.IdentifyOne(context.Background(), pellam, "", &to); err != nil || status != statusDone {
		t.Fatalf("identify: %s %q %v", status, msg, err)
	}
	if got, want := listOf(t, st, pellam), "S01E01 Other 2019-01-01"; got != want {
		t.Errorf("after another match: %q, want %q", got, want)
	}

	// A match whose list can't be read: the earlier match's list goes.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '20' WHERE source = 'tmdb'`)
	f.failing("/3/tv/20", http.StatusInternalServerError)
	listPass(t, s)
	if got := listOf(t, st, pellam); got != "unread" {
		t.Errorf("the new match's list failed: %q, want none read", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_listedepisodes`); n != 0 {
		t.Errorf("%d listed episodes of the earlier match, want none", n)
	}
}

// K.C40: before a number is unknown for an episode the list doesn't have, the
// list is read once more, so that a new episode is not taken for a wrong one.
func TestK_C40_AnEpisodeTheListLacksReadsItOnceMore(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Ended", harbour)
	listPass(t, s)
	episode := func(id string, season, number int) {
		storetest.AddItem(t, st, id, "episode", id, pellam)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = $2, episodenumber = $3 WHERE id = $1`,
			id, season, number)
	}
	read := func() int {
		f.forget()
		listPass(t, s)
		return len(f.calls("/3/tv/20?"))
	}
	episode("listed", 1, 2)
	episode("special", 0, 7)
	if n := read(); n != 0 {
		t.Errorf("an episode the list has, and a special: read %d times, want none", n)
	}
	episode("new", 1, 3)
	if n := read(); n != 1 {
		t.Errorf("an episode the list lacks: read %d times, want once", n)
	}
	if n := read(); n != 0 {
		t.Errorf("the list lacks it still: read %d times again, want none", n)
	}
}

// K.C40: the pass reads one series after another; broken off and started again
// it reads on; a database that does not answer ends it after a few reads.
func TestK_C40_ThePassReadsOn(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	for i := range 8 {
		id := int64(100 + i)
		addTitle(t, st, fmt.Sprintf("series-%d", i), "series", "Series", id)
		f.tv(id, "Series")
		f.listed(id, "Ended", map[int][]string{1: {"1 One 2020-01-01"}})
	}
	read := func() int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists WHERE readat IS NOT NULL`)
	}
	// Broken off while the third series is read.
	ctx, stop := context.WithCancel(context.Background())
	arrived, release := f.hold("/3/tv/102")
	done := make(chan error, 1)
	go func() { done <- s.EpisodeListPass(ctx, time.Now()) }()
	<-arrived
	stop()
	release()
	if err := <-done; err == nil {
		t.Fatal("a pass broken off says nothing")
	}
	if got := read(); got != 2 {
		t.Fatalf("%d read before it broke off, want 2", got)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_episodelists`); n != 2 {
		t.Errorf("%d rows: the read broken off is none, and not one that failed", n)
	}
	f.forget()
	listPass(t, s)
	if got := read(); got != 8 {
		t.Errorf("%d read after the next pass, want all 8", got)
	}
	if got := f.calls("/3/tv/100"); len(got) != 0 {
		t.Errorf("read again from the start: %v", got)
	}

	// The database answers no read.
	aged(t, st, 40*24*time.Hour)
	f.failWhen(func(string, url.Values) int { return http.StatusInternalServerError })
	f.forget()
	if err := s.EpisodeListPass(context.Background(), time.Now()); err == nil {
		t.Error("a database that does not answer says nothing")
	}
	if n := len(f.calls("/3/tv/")); n != episodeListFailures {
		t.Errorf("%d reads of a database that does not answer, want %d", n, episodeListFailures)
	}
}

// K.C40: one instance reads at a time; without a key and without following the
// database's changes there is no pass.
func TestK_C40_WhenThereIsNoPass(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	addTitle(t, st, pellam, "series", "Pellam Bay", 20)
	f.tv(20, "Pellam Bay")
	f.listed(20, "Returning Series", harbour)

	other, err := dblock.Open(context.Background(), st.Pool(), dblock.Check, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close) // a failure before the Close below must not hold the pool open
	var held bool
	if err := other.QueryRow(context.Background(), `SELECT pg_try_advisory_lock($1, hashtext(current_schema()))`,
		episodeListLock).Scan(&held); err != nil || !held {
		t.Fatalf("lock: %t %v", held, err)
	}
	listPass(t, s)
	other.Close()
	if n := len(f.calls("/3/")); n != 0 {
		t.Errorf("while another instance reads: %d requests, want none", n)
	}

	over := make(chan struct{})
	go func() {
		s.RunEpisodeLists(context.Background(), 0) // TMDB_REFRESH_INTERVAL 0
		close(over)
	}()
	select {
	case <-over:
	case <-time.After(10 * time.Second):
		t.Fatal("with TMDB_REFRESH_INTERVAL 0 the pass runs")
	}

	keyless := New(st, s.cfg, nil, nil, nil)
	keyless.tmdb.key = func() string { return "" }
	listPass(t, keyless)
	if n := len(f.calls("/3/")); n != 0 {
		t.Errorf("without a key: %d requests, want none", n)
	}
}
