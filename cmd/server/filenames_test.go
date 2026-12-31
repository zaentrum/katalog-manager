package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/names"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// oneForm is an answer with every path of the media volume as a name, whichever
// form it has, and JSON as one order of its keys.
func (s *speaker) oneForm(body string) string {
	s.t.Helper()
	var v any
	if json.Unmarshal([]byte(body), &v) == nil {
		var out bytes.Buffer
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			s.t.Fatal(err)
		}
		body = out.String()
	}
	body = strings.ReplaceAll(s.steady(body), "{media}/", "media:/")
	return strings.ReplaceAll(body, "{media}", "media:/")
}

// rows are every row of every table, without what differs from one run to the
// next, a table's in the order of what they say.
func (s *speaker) rows() string {
	s.t.Helper()
	ctx := context.Background()
	names, err := s.st.Pool().Query(ctx, `SELECT c.relname::text FROM pg_class c
		WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind = 'r' ORDER BY 1`)
	if err != nil {
		s.t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			s.t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := names.Err(); err != nil {
		s.t.Fatal(err)
	}
	var out strings.Builder
	for _, table := range tables {
		rows, err := s.st.Pool().Query(ctx, `SELECT row_to_json(t)::text FROM `+table+` t`)
		if err != nil {
			s.t.Fatal(err)
		}
		var said []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				s.t.Fatal(err)
			}
			known := len(s.ids)
			row = s.steady(row)
			for n := known; n < len(s.ids); n++ { // one that no answer said
				row = strings.ReplaceAll(row, fmt.Sprintf("{id%d}", n+1), "{id}")
			}
			s.ids = s.ids[:known]
			said = append(said, row)
		}
		if err := rows.Err(); err != nil {
			s.t.Fatal(err)
		}
		slices.Sort(said)
		fmt.Fprintf(&out, "%s\n%s\n", table, strings.Join(said, "\n"))
	}
	return out.String()
}

// A title goes from its arrival to its package with everybody saying full paths,
// and one with everybody asking and saying names: the answers say the same files,
// the second never a full path, and every row of the catalog is the same.
func TestL_C39_ATitleGoesItsWayWithNamesAsWithFullPaths(t *testing.T) {
	paths := newSpeaker(t)
	paths.goes()

	named := newSpeaker(t)
	named.header = http.Header{filenames.Header: {"1"}}
	table, err := named.cfg.FileNames()
	if err != nil {
		t.Fatal(err)
	}
	named.say = func(path string) string {
		name, err := table.Name(path)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	named.goes()

	if len(named.answers) != len(paths.answers) {
		t.Fatalf("%d answers with names, %d with paths", len(named.answers), len(paths.answers))
	}
	for i, a := range named.answers {
		before := paths.answers[i]
		if a.status != before.status || a.header.Get(filenames.Header) != "1" || before.header.Get(filenames.Header) != "" {
			t.Errorf("%s\n%d %v, and with paths %d %v", a.what, a.status, a.header, before.status, before.header)
		}
		if strings.Contains(a.body, named.dir) {
			t.Errorf("%s\nsays a full path: %s", a.what, a.body)
		}
		if got, want := named.oneForm(a.body), paths.oneForm(before.body); got != want {
			t.Errorf("%s\nwith names\n%s\nwith paths\n%s", a.what, got, want)
		}
	}
	got, want := strings.Split(named.rows(), "\n"), strings.Split(paths.rows(), "\n")
	if len(want) < 60 {
		t.Fatalf("%d rows to compare", len(want))
	}
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("the catalogs differ from row %d on:\n%s\nwith paths\n%s", i, at(got, i), at(want, i))
		}
	}
}

func at(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return "nothing"
}

// notJSON are the routes whose answers name no file and are none of JSON, or go to
// a service that knows no names.
var notJSON = map[string]string{
	"GET " + capability.Path:     "what the service declares, for the CLI, which asks for no names",
	"GET " + capability.FactPath: "a fact's schema, which names no file",

	"PUT /api/library/items/{itemId}/wrong": "chino-api's number of a title, which names no file",
	"GET /api/library/wrong":                "whether such a number is taken",

	"GET /api/artwork/{itemId}/{kind}":                         "a picture",
	"GET /api/manage/artwork/{itemId}/{kind}":                  "a picture",
	"GET /api/artwork/person/{personId}/profile":               "a picture",
	"GET /api/manage/artwork/person/{personId}/profile":        "a picture",
	"GET /api/artwork/collection/{collectionId}/{kind}":        "a picture",
	"GET /api/manage/artwork/collection/{collectionId}/{kind}": "a picture",
	"GET /api/play/{itemId}":                                   "a file, by its bytes",
	"GET /api/subtitles/{subId}":                               "a subtitle, by its bytes",
	"GET " + export.Path + "{itemId}":                          "a title as one file",
	"GET /api/manage/stream":                                   "events of titles by their ids",
	"GET /api/manage/compliance.csv":                           "a person's table, with storage and path",
	"GET /compliance.csv":                                      "a person's table, with storage and path",
	"GET /api/manage/titles.csv":                               "a person's table, with storage and path",
	"GET /titles.csv":                                          "a person's table, with storage and path",
	"GET /api/manage/scans/{id}/files.csv":                     "a person's table, with storage and path",
	"GET /scans/{id}/files.csv":                                "a person's table, with storage and path",
	"GET /api/manage/gaps.csv":                                 "a person's table of episodes that have no file",
	"GET /gaps.csv":                                            "a person's table of episodes that have no file",
}

// Every route is asked for names here, by its pattern and in front of an answer of
// its own: one that answers JSON says that it knows the header, and the others are
// on the list above, so that a new route has to be thought of.
func TestL_C38_EveryRouteIsKnown(t *testing.T) {
	s := newSpeaker(t)
	table := map[string]bool{}
	mux := chi.NewRouter()
	service, ok := s.handler.(chi.Routes)
	if !ok {
		t.Fatalf("the service's handler is a %T", s.handler)
	}
	err := chi.Walk(service, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		pattern = strings.ReplaceAll(pattern, "/*/", "/")
		route := method + " " + pattern
		if strings.HasPrefix(pattern, "/healthz") || strings.HasPrefix(pattern, "/actuator/") || table[route] {
			return nil
		}
		table[route] = true
		mux.With(filenames.Answers(s.cfg)).MethodFunc(method, pattern, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(table) < 60 {
		t.Errorf("%d routes", len(table))
	}
	for route := range table {
		method, pattern, _ := strings.Cut(route, " ")
		r := httptest.NewRequest(method, strings.NewReplacer("{", "", "}", "", "*", "x").Replace(pattern), nil)
		r.Header.Set(filenames.Header, "1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		known, why := w.Header().Get(filenames.Header) == "1", notJSON[route]
		if known == (why != "") {
			t.Errorf("the route %s: its answers are known %v, and on the list of the others %q (filenames.routes, notJSON)", route, known, why)
		}
	}
	for route := range notJSON {
		if !table[route] {
			t.Errorf("no route %s", route)
		}
	}
}

// places are the lines of the volumes' table.
func places(t *testing.T, st *store.Store) string {
	t.Helper()
	var said string
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(name || '=' || place, ',' ORDER BY name), '')
		FROM com_nalet_katalog_volumes`).Scan(&said); err != nil {
		t.Fatal(err)
	}
	return said
}

// logged is what was logged while do ran.
func logged(t *testing.T, do func()) string {
	t.Helper()
	var said bytes.Buffer
	before := log.Writer()
	log.SetOutput(&said)
	defer log.SetOutput(before)
	do()
	return said.String()
}

// The service keeps where its volumes are at its start: a line for each, the one
// of a volume it has no more stays, and with a line that names another place, where
// a record names a file, it does not start, and changes none.
func TestL_C38_TheServiceKeepsWhereItsVolumesAre(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`) // the migration runs at the start
	starts := func(cfg config.Config) error { t.Helper(); return keepVolumes(ctx, st, cfg) }
	two := config.Config{Share: "/srv/a", NFSRoot: "/srv/a/media", PackagesRoot: "/srv/a/packages", LibraryVolumes: map[string]string{"fast": "/srv/b"}}
	for range 2 {
		if err := starts(two); err != nil || places(t, st) != "fast=/srv/b,media=/srv/a" {
			t.Fatalf("%v: %s", err, places(t, st))
		}
	}
	var since time.Time
	if err := st.Pool().QueryRow(ctx, `SELECT since FROM com_nalet_katalog_volumes WHERE name = 'fast'`).Scan(&since); err != nil ||
		time.Since(since).Abs() > time.Minute {
		t.Errorf("since %v, %v", since, err)
	}
	one := two
	one.LibraryVolumes = nil
	if err := starts(one); err != nil || places(t, st) != "fast=/srv/b,media=/srv/a" {
		t.Errorf("without fast: %v, %s", err, places(t, st))
	}

	recorded(t, st, "/srv/b/x.mkv")
	recorded(t, st, "/srv/b/y.mkv")
	moved := two
	moved.LibraryVolumes = map[string]string{"fast": "/srv/c", "new": "/srv/d"}
	err := starts(moved)
	var m *store.VolumeMoved
	if !errors.As(err, &m) || *m != (store.VolumeMoved{Volume: "fast", Kept: "/srv/b", Now: "/srv/c", Records: 2}) ||
		!strings.Contains(err.Error(), "/srv/b") || !strings.Contains(err.Error(), "/srv/c") {
		t.Errorf("fast elsewhere: %v", err)
	}
	// a volume at the place of one the catalog still names would give a file two names
	for _, at := range []string{"/srv/b", "/srv/b/deeper"} {
		other := one
		other.LibraryVolumes = map[string]string{"other": at}
		if err := starts(other); !errors.As(err, &m) || *m != (store.VolumeMoved{Volume: "fast", Kept: "/srv/b", Records: 2}) {
			t.Errorf("other at %s: %v", at, err)
		}
	}
	if got := places(t, st); got != "fast=/srv/b,media=/srv/a" {
		t.Errorf("a refused start wrote: %s", got)
	}
}

// A root in no volume's place: the service says so at its start, writes no place,
// and answers and takes full paths with everybody. A line that its places
// contradict stops it still where a record names a file there, and stays otherwise.
func TestL_C38_ARootOutsideTheVolumesKeepsToFullPaths(t *testing.T) {
	st := storetest.Open(t)
	cfg := config.Config{Share: "/srv/a", NFSRoot: "/mnt/films", PackagesRoot: "/srv/a/packages"}
	said := logged(t, func() {
		if err := keepVolumes(context.Background(), st, cfg); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(said, "SCANNER_NFS_ROOT is /mnt/films") || places(t, st) != "" {
		t.Errorf("it says %q, and wrote %q", said, places(t, st))
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_volumes (name, place) VALUES ('media', '/srv/elsewhere')`)
	if err := keepVolumes(context.Background(), st, cfg); err != nil || places(t, st) != "media=/srv/elsewhere" {
		t.Errorf("no record needs the line: %v, %s", err, places(t, st))
	}
	recorded(t, st, "/srv/elsewhere/x.mkv")
	if err := keepVolumes(context.Background(), st, cfg); err == nil {
		t.Error("it starts with the media volume at another place than its records name")
	}

	r := chi.NewRouter()
	r.With(filenames.Answers(cfg)).Get("/api/analyze/items/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path": "/mnt/films/x.mkv"}`))
	})
	req := httptest.NewRequest(http.MethodGet, "/api/analyze/items/m1", nil)
	req.Header.Set(filenames.Header, "1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Body.String() != `{"path": "/mnt/films/x.mkv"}` || w.Header().Get(filenames.Header) != "" {
		t.Errorf("asked for names it answers %v %s", w.Header(), w.Body)
	}
}

// Instances that start at once, on a catalog without the table, take turns: each
// starts, and there is one line of each volume. Of two that have a volume at two
// places the one that has it where the records say starts, whichever is first.
func TestL_C38_InstancesThatStartAtOnce(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`)
	cfg := config.Config{Share: "/srv/a", LibraryVolumes: map[string]string{"fast": "/srv/b"}}
	if errs := startAtOnce(st, cfg, cfg, cfg, cfg); errors.Join(errs...) != nil || places(t, st) != "fast=/srv/b,media=/srv/a" {
		t.Errorf("%v, %s", errs, places(t, st))
	}
	other := config.Config{Share: "/srv/other"}
	for range 5 {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_volumes`)
		errs := startAtOnce(st, cfg, other)
		if got := places(t, st); errors.Join(errs...) != nil || got != "fast=/srv/b,media=/srv/a" && got != "fast=/srv/b,media=/srv/other" {
			t.Errorf("without a record: %v, %s", errs, got)
		}
	}
	recorded(t, st, "/srv/a/x.mkv")
	for range 5 {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_volumes`)
		if errs := startAtOnce(st, cfg, other); errs[0] != nil || places(t, st) != "fast=/srv/b,media=/srv/a" {
			t.Errorf("with a record: %v, %s", errs, places(t, st))
		}
	}
}

// startAtOnce has an instance of each of cfgs start, all at once.
func startAtOnce(st *store.Store, cfgs ...config.Config) []error {
	errs := make([]error, len(cfgs))
	var all sync.WaitGroup
	for i := range cfgs {
		all.Add(1)
		go func() {
			defer all.Done()
			errs[i] = keepVolumes(context.Background(), st, cfgs[i])
		}()
	}
	all.Wait()
	return errs
}

// One that starts while another writes the same places waits for it, and starts.
func TestL_C38_AStartWaitsForTheOneBeforeIt(t *testing.T) {
	st := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	var pid int
	if err := first.QueryRow(ctx, `SELECT pg_backend_pid() FROM (SELECT pg_advisory_xact_lock(hashtext('katalog-volumes/' || current_schema()))) l`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(ctx, `INSERT INTO com_nalet_katalog_volumes (name, place) VALUES ('media', '/srv/a')`); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- keepVolumes(ctx, st, config.Config{Share: "/srv/a"}) }()
	for waits := 0; waits == 0; {
		time.Sleep(5 * time.Millisecond)
		if err := first.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil || places(t, st) != "media=/srv/a" {
		t.Errorf("%v, %s", err, places(t, st))
	}
}

// The newer release starts while the older one still works on the catalog's
// titles: neither waits for the other.
func TestL_C38_TheNewerReleaseStartsBesideTheOlder(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	older, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(context.Background()) }()
	if _, err := older.Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES ('m1', 'movie', 'A Film')`); err != nil {
		t.Fatal(err)
	}
	if err := keepVolumes(ctx, st, config.Config{Share: "/srv/a"}); err != nil || places(t, st) != "media=/srv/a" {
		t.Errorf("%v", err)
	}
	if err := older.Commit(ctx); err != nil {
		t.Error(err)
	}
}

// A role that may not make the table: the service starts, says so, and katalog-api
// keeps to full paths.
func TestL_C38_WithoutTheMigrationTheServiceStarts(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`)
	// what has the name of its index makes the migration fail
	storetest.Exec(t, st, `CREATE TABLE uq_volumes_place ()`)
	said := logged(t, func() {
		if err := keepVolumes(context.Background(), st, config.Config{Share: "/srv/a"}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(said, "083_volumes.sql is missing and could not be applied") {
		t.Errorf("it says %q", said)
	}
}

// Whoever may read the titles may read the volumes.
func TestL_C38_TheTitlesReadersReadTheVolumes(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`)
	role := fmt.Sprintf("names_ro_%d_%d", os.Getpid(), time.Now().UnixNano())
	storetest.Exec(t, st, `CREATE ROLE `+role)
	t.Cleanup(func() {
		storetest.Exec(t, st, `DROP OWNED BY `+role)
		storetest.Exec(t, st, `DROP ROLE `+role)
	})
	storetest.Exec(t, st, `GRANT SELECT, UPDATE ON com_nalet_katalog_items TO `+role)
	if err := st.EnsureVolumes(context.Background()); err != nil {
		t.Fatal(err)
	}
	for may, want := range map[string]int{"SELECT": 1, "INSERT": 0, "UPDATE": 0, "DELETE": 0} {
		if got := storetest.Count(t, st, `SELECT has_table_privilege($1, 'com_nalet_katalog_volumes', $2)::int`, role, may); got != want {
			t.Errorf("%s: %d, want %d", may, got, want)
		}
	}
}

// An addon that mounts the volume at a place of its own asks where a film goes,
// copies it into its own place of that folder and hands it over by name; one
// that mounts it where the catalog does hands over the full path, as ever, and
// is answered no name.
func TestL_C41_AnAddonHandsAFileOverByItsName(t *testing.T) {
	s := newSpeaker(t)
	mount := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(s.dir, mount); err != nil {
		t.Fatal(err)
	}
	own, err := names.ParseTable("media=" + mount)
	if err != nil {
		t.Fatal(err)
	}
	arrivals := library.PathsOf(s.cfg).Arrivals
	film := strings.Repeat("the picture and the sound ", 4000)
	place := func(fields string) string {
		return s.graph(`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 104000) { `+fields+` } }`, nil)
	}
	handOver := func(path, title string) string {
		return s.ask(http.MethodPost, "/api/ingest", map[string]any{"path": path, "type": "movie", "title": title, "year": 2010})
	}
	taken := func(item, path string) {
		t.Helper()
		if n := storetest.Count(t, s.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND path = $2`, item, path); item == "" || n != 1 {
			t.Errorf("%q: %d files at %s; %s", item, n, path, s.answers[len(s.answers)-1].body)
		}
	}

	name := s.in(place("folder folderName"), "data.takePlace.folderName")
	at, err := own.Path(name)
	if err != nil {
		t.Fatalf("%q: %v", name, err)
	}
	if at == arrivals {
		t.Fatalf("the addon mounts it where the catalog does: %s", at)
	}
	s.write(at+"/Sintel (2010).mkv", film)
	taken(s.in(handOver(name+"/Sintel (2010).mkv", "Sintel"), "itemId"), arrivals+"/Sintel (2010).mkv")

	before := len(s.answers)
	folder := s.in(place("folder"), "data.takePlace.folder")
	if folder != arrivals {
		t.Fatalf("the folder is %q, want %q", folder, arrivals)
	}
	s.write(folder+"/Big Buck Bunny.mkv", film+"another")
	taken(s.in(handOver(folder+"/Big Buck Bunny.mkv", "Big Buck Bunny"), "itemId"), arrivals+"/Big Buck Bunny.mkv")
	for _, a := range s.answers[before:] {
		if a.header.Get(filenames.Header) != "" || strings.Contains(a.body, "media:/") {
			t.Errorf("%s\n%v %s", a.what, a.header, a.body)
		}
	}
}
