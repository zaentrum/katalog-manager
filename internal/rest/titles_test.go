package rest

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// titles.csv: a header row and every title the filters match, in the order
// asked, by the query names of titles; numbers whole, times in UTC, nothing
// for a fact a title does not have; a title or a library's name a spreadsheet
// would take for a formula with a ' before it; named by when it was made; a
// filter it doesn't take is refused with a sentence.
func TestTheTitlesCSV(t *testing.T) {
	st := storetest.OpenInTimeZone(t, "Pacific/Chatham")
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT id AS item_id,
		'complete'::varchar AS overallstatus FROM com_nalet_katalog_items`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, year, createdat, modifiedat) VALUES
		('a', 'movie', '=HYPERLINK("x")', 1999, '2026-01-02 03:04:05.6', now()),
		('b', 'movie', '+1, "quoted"', NULL, '2026-01-01 00:00:00', now()),
		('c', 'movie', '-Minus', 2000, '2026-01-03 00:00:00', now()),
		('d', 'movie', '@Home', 2000, '2026-01-04 00:00:00', now()),
		('e', 'series', 'Über = 2', 2000, '2026-01-05 00:00:00', now())`)
	// The movies' library is made with its first title; its name is an admin's.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET name = '@Films' WHERE id = 'movies'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
		VALUES ('s', 'a', 'a.mkv', 4000000000, 'present')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, sizebytes, isprimary, kind)
		VALUES ('p', 'a', '/p/a', 'hvc1.2', 1500000000, false, 'packaged')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x', 'a', 'tmdb', '1')`)
	h := New(Deps{Store: st})
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv?"+query, nil))
		return w
	}

	w := get("")
	name := w.Header().Get("Content-Disposition")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/csv; charset=utf-8; header=present" ||
		w.Header().Get("Cache-Control") != "no-store" ||
		!regexp.MustCompile(`^attachment; filename=titles-\d{4}-\d\d-\d\dT\d{4}Z\.csv$`).MatchString(name) {
		t.Fatalf("GET: %d %v", w.Code, w.Header())
	}
	want := "title,type,year,library,match,has_original,original_bytes,package_bytes,packaged,status,added,id\r\n" +
		"Über = 2,series,2000,Shows,NOT_MATCHED,,,,false,complete,2026-01-05T00:00:00Z,e\r\n" +
		"'@Home,movie,2000,'@Films,NOT_MATCHED,false,,,false,complete,2026-01-04T00:00:00Z,d\r\n" +
		"'-Minus,movie,2000,'@Films,NOT_MATCHED,false,,,false,complete,2026-01-03T00:00:00Z,c\r\n" +
		"\"'=HYPERLINK(\"\"x\"\")\",movie,1999,'@Films,MATCHED,true,4000000000,1500000000,true,complete,2026-01-02T03:04:05Z,a\r\n" +
		"\"'+1, \"\"quoted\"\"\",movie,,'@Films,NOT_MATCHED,false,,,false,complete,2026-01-01T00:00:00Z,b\r\n"
	if w.Body.String() != want {
		t.Errorf("the file:\n%q\nwant\n%q", w.Body.String(), want)
	}

	ids := func(query string) string {
		t.Helper()
		w := get(query)
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		if w.Code != http.StatusOK || err != nil || len(rows) == 0 {
			t.Fatalf("?%s: %d %v %s", query, w.Code, err, w.Body.String())
		}
		var out []string
		for _, r := range rows[1:] {
			out = append(out, r[len(r)-1])
		}
		return strings.Join(out, " ")
	}
	for query, want := range map[string]string{
		"sort=title&descending=true":  "e a d c b", // by letters and digits, the signs as ICU orders them
		"sort=YEAR&descending=false":  "a c d e b",
		"search=%C3%BCber":            "e",
		"type=series":                 "e",
		"year=1999":                   "a",
		"hasOriginal=true":            "a",
		"hasOriginal=false":           "d c b",
		"library=shows":               "e",
		"match=matched":               "a",
		"genre=Animation":             "",
		"type=&year=&library=&match=": "e d c a b",
		"search=nothing":              "",
	} {
		got := ids(query)
		if strings.HasPrefix(query, "sort=title") {
			// the order of the signs is ICU's: what holds is that all are there
			all := strings.Fields(got)
			slices.Sort(all)
			if strings.Join(all, " ") != "a b c d e" {
				t.Errorf("?%s: %q", query, got)
			}
			continue
		}
		if got != want {
			t.Errorf("?%s: %q, want %q", query, got, want)
		}
	}

	// One title's file is gone: missing picks it, or all but it.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince)
		VALUES ('o', 'c', '/o/c', true, now())`)
	for query, want := range map[string]string{"missing=true": "c", "missing=false": "e d a b", "missing=": "e d c a b"} {
		if got := ids(query); got != want {
			t.Errorf("?%s: %q, want %q", query, got, want)
		}
	}

	for query, says := range map[string]string{
		"missing=maybe":     `missing is \"maybe\": true or false`,
		"sort=LENGTH":       `sort is \"LENGTH\": ADDED, TITLE, YEAR, ORIGINAL_SIZE or PACKAGE_SIZE`,
		"match=some":        `match is \"SOME\": MATCHED, NOT_MATCHED or BY_HAND`,
		"year=old":          `year is \"old\": a whole number`,
		"hasOriginal=maybe": `hasOriginal is \"maybe\": true or false`,
		"descending=most":   `descending is \"most\": true or false`,
		"search=a%00b":      `search holds a character that no title can hold`,
		// A filter named wrongly is refused, not read as no filter.
		"original=true":       `\"original\" is no parameter of titles.csv, which takes search, type, genre, year, hasOriginal, missing, library, match, sort, descending`,
		"type=movie&Search=x": `\"Search\" is no parameter of titles.csv`,
		"q=":                  `\"q\" is no parameter of titles.csv`,
		"type=movie;year=1":   `the query could not be read`,
	} {
		w := get(query)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), says) || w.Header().Get("Content-Disposition") != "" {
			t.Errorf("?%s: %d %s, want 400 saying %s", query, w.Code, w.Body.String(), says)
		}
	}
}

// A catalog that can't be read is a 500 and no file; one that can't be read
// to its end is cut off, never ended as a whole file.
func TestTheTitlesCSVThatCannotBeRead(t *testing.T) {
	st := storetest.Open(t)
	h := New(Deps{Store: st})
	w := httptest.NewRecorder()
	// No status view: the query fails before anything is sent.
	h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv", nil))
	if w.Code != http.StatusInternalServerError || w.Header().Get("Content-Disposition") != "" {
		t.Errorf("an unreadable catalog: %d %s", w.Code, w.Body.String())
	}

	// The database's session is ended while the titles are read: there are more
	// of them than the connection holds, so most are still to come.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'i' || n, 'movie', 'Film ' || n || ' ' || repeat('x', 200),
		timestamp '2026-01-01' + n * interval '1 second', now() FROM generate_series(1, 40000) n`)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT id AS item_id,
		'complete'::varchar AS overallstatus FROM com_nalet_katalog_items`)
	broken := &breaking{ResponseRecorder: httptest.NewRecorder(), once: func() {
		if n := storetest.Count(t, st, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'
			AND query LIKE 'SELECT i.id, i.type, i.title, i.year, %'`); n != 1 {
			t.Fatalf("sessions reading the titles: %d", n)
		}
	}}
	var cut any
	func() {
		defer func() { cut = recover() }()
		h.getTitlesCSV(broken, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv", nil))
	}()
	body := broken.Body.String()
	if cut != http.ErrAbortHandler || !strings.Contains(body, "Film 40000 ") || strings.Contains(body, ",i1\r\n") {
		t.Errorf("a read that fails midway: panic %v after %d bytes, status %d", cut, len(body), broken.Code)
	}
}

// A cell is as the title is, a carriage return in it too, and one that begins
// with a line feed or a full-width equals sign has a ' before it.
func TestTheTitlesCSVKeepsItsCells(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT id AS item_id,
		'complete'::varchar AS overallstatus FROM com_nalet_katalog_items`)
	titles := []string{"a\rb", "c\r\nd", "\n=1+1", "\uff1d1+1", "\t=1", "\r=1"}
	for i, title := range titles {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
			VALUES ($1, 'movie', $2, timestamp '2026-01-01' + $3 * interval '1 second', now())`,
			fmt.Sprint("i", i), title, i)
	}
	w := httptest.NewRecorder()
	New(Deps{Store: st}).getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/titles.csv?descending=false", nil))
	body := w.Body.String()
	for _, cell := range []string{"\r\n\"a\rb\",movie", "\r\n\"c\r\nd\",movie", "\r\n\"'\n=1+1\",movie",
		"\r\n'\uff1d1+1,movie", "\r\n'\t=1,movie", "\r\n\"'\r=1\",movie"} {
		if !strings.Contains(body, cell) {
			t.Errorf("no record %q in %q", cell, body)
		}
	}
}

// A response that takes no more has its CSV cut off: while titles are still to
// be written, and at the last bytes of one that is written.
func TestTheTitlesCSVThatCannotBeWritten(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT id AS item_id,
		'complete'::varchar AS overallstatus FROM com_nalet_katalog_items`)
	h := New(Deps{Store: st})
	said := &bytes.Buffer{}
	out := log.Writer()
	log.SetOutput(said)
	t.Cleanup(func() { log.SetOutput(out) })
	write := func(take int) (cut any) {
		defer func() { cut = recover() }()
		h.getTitlesCSV(&full{header: http.Header{}, take: take}, httptest.NewRequest(http.MethodGet, "/titles.csv", nil))
		return nil
	}

	// A CSV that fits the writer's buffer fails as its end is sent.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		VALUES ('one', 'movie', 'One', '2026-01-01', now())`)
	if cut := write(0); cut != http.ErrAbortHandler {
		t.Errorf("a failure at the end: panic %v", cut)
	}

	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'i' || n, 'movie', 'Film ' || n, timestamp '2026-01-01' + n * interval '1 second', now()
		FROM generate_series(1, 5000) n`)
	said.Reset()
	if cut := write(10_000); cut != http.ErrAbortHandler {
		t.Errorf("a failure midway: panic %v", cut)
	}
	// Some rows were written before it failed, and far from all.
	m := regexp.MustCompile(`was cut off after (\d+) rows: ` + errFull.Error()).FindStringSubmatch(said.String())
	if m == nil {
		t.Fatalf("what was said: %q", said.String())
	}
	if rows, _ := strconv.Atoi(m[1]); rows == 0 || rows > 1000 {
		t.Errorf("%d rows were written of 5001, cut off midway", rows)
	}
}

var errFull = errors.New("no more is taken")

// full is a response that takes so many bytes and no more.
type full struct {
	header http.Header
	take   int
}

func (f *full) Header() http.Header { return f.header }
func (f *full) WriteHeader(int)     {}
func (f *full) Write(p []byte) (int, error) {
	if len(p) > f.take {
		return 0, errFull
	}
	f.take -= len(p)
	return len(p), nil
}

// breaking is a response that calls once before it takes its first bytes.
type breaking struct {
	*httptest.ResponseRecorder
	once func()
}

func (b *breaking) Write(p []byte) (int, error) {
	if b.once != nil {
		b.once()
		b.once = nil
	}
	return b.ResponseRecorder.Write(p)
}
