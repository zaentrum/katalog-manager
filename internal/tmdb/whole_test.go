package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	graphql "github.com/graph-gophers/graphql-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/chaptersdb"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/rest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C49: a movie matched to another one is wholly the one or wholly the
// other. Everything the reference database says of the film 9101 says oldmark or
// a value no other film has, and so for 9202 (newmark); 9303 (barefilm) has a
// title and nothing else. The films are made up.
const (
	oldFilm  = 9101
	newFilm  = 9202
	bareFilm = 9303
)

// marks finds what a text says of each film.
var marks = map[int64]*regexp.Regexp{
	oldFilm: regexp.MustCompile(`(?i)oldmark[a-z0-9 .-]*|"9101"|tt0009101|"year":1991|"matchyear":1991|"rating":4\.1|"certification":"6"|"min_?age":6\b` +
		`|"matchminutes":101|:6060000\b|"originallanguage":"fra"|"910"`),
	newFilm: regexp.MustCompile(`(?i)newmark[a-z0-9 .-]*|"9202"|tt0009202|"year":2012|"matchyear":2012|"rating":8\.2|"certification":"16"|"min_?age":16\b` +
		`|"matchminutes":122|:7320000\b|"originallanguage":"jpn"|"920"`),
	bareFilm: regexp.MustCompile(`(?i)barefilm[a-z0-9 .-]*|"9303"`),
}

// says are the different things text says of the film, sorted.
func says(text string, film int64) []string {
	found := marks[film].FindAllString(text, -1)
	slices.Sort(found)
	return slices.Compact(found)
}

// films9 are the films text says something of.
func films9(text string) (of []int64) {
	for _, film := range []int64{oldFilm, newFilm, bareFilm} {
		if len(says(text, film)) > 0 {
			of = append(of, film)
		}
	}
	return of
}

// wholeWorld is a catalog with its library on disk, its API and its routes, and
// a reference database, that hold films of which everything tells them apart.
type wholeWorld struct {
	st      *store.Store
	f       *fakeTMDB
	s       *Service
	cfg     config.Config
	schema  *graphql.Schema
	routes  http.Handler
	project *library.Projector
	paths   library.Paths
	made    int
	saidSeq int64 // of the last number told (wrongcounts_test.go)
	lot     map[int64]lotFilm
	// unmatched says that a title may have no match when an analyzer reads it.
	unmatched bool
}

// lotFilm is what the reference database says of a film.
type lotFilm struct {
	name, language, cert string
	year, minutes        int
	vote                 float64
	set                  int64
}

func newWholeWorld(t testing.TB) *wholeWorld {
	t.Helper()
	w := &wholeWorld{st: storetest.Open(t), f: newFakeTMDB(t), lot: map[int64]lotFilm{}}
	graphViews(t, w.st)
	w.f.searches = true
	w.film(oldFilm, "Oldmark", 1991, 101, 4.1, "fr", 910, "6")
	w.film(newFilm, "Newmark", 2012, 122, 8.2, "ja", 920, "16")
	w.f.movie(bareFilm, "Barefilm")
	w.f.details("movie/9303", map[string]any{"overview": "", "release_date": "", "belongs_to_collection": nil})
	w.f.certify("movie/9303", []byte(`{"id": 9303, "results": []}`))
	w.f.titleCredits("movie/9303", nil, nil)
	w.f.credits["movie/9303"] = []map[string]any{}
	w.f.videos["movie/9303"] = []map[string]any{}

	found := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query().Get("q"); {
		case r.URL.Path == "/api/shows/search" && strings.HasPrefix(q, "Oldmark"):
			fmt.Fprint(rw, `[{"id": 71, "title": "Oldmark Harbour", "type": "movie", "year": 1991}]`)
		case r.URL.Path == "/api/shows/search" && strings.HasPrefix(q, "Newmark"):
			fmt.Fprint(rw, `[{"id": 72, "title": "Newmark Harbour", "type": "movie", "year": 2012}]`)
		case r.URL.Path == "/api/shows/search":
			fmt.Fprint(rw, `[]`)
		case strings.HasPrefix(r.URL.Path, "/api/chapters/by-show/"):
			name := map[string]string{"71": "Oldmark", "72": "Newmark"}[filepath.Base(r.URL.Path)]
			fmt.Fprintf(rw, `[{"entries": [{"time": "00:00:00.000", "name": "%s Intro"}, {"time": "00:01:00.000", "name": "%s Chapter"}]}]`, name, name)
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(found.Close)

	root := t.TempDir()
	w.cfg = config.Config{TMDBLanguage: "en-US", AuthDisabled: true, LibraryRoot: root, WorkRoot: root + "/.work", PackagesRoot: root + "/packages",
		NFSRoot: root + "/media", ExtrasRoot: root + "/extras", ChaptersDBEnabled: true, ChaptersDBBaseURL: found.URL,
		ServiceClients: []string{"a-worker"}}
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_factbus (present) VALUES (true) ON CONFLICT DO NOTHING`)
	w.paths = library.PathsOf(w.cfg)
	return w.on(t, w.st)
}

// on is the world with all of the service on the store st.
func (w *wholeWorld) on(t testing.TB, st *store.Store) *wholeWorld {
	o := *w
	o.st, o.s = st, o.service(t, st)
	o.schema = graph.MustSchema(graph.NewResolver(st, o.cfg, graph.Services{}))
	r := chi.NewRouter()
	rest.New(rest.Deps{Store: st, Cfg: o.cfg, Steps: processing.New(st.Pool())}).Register(r)
	o.routes = r
	o.project = library.NewProjector(st.Pool(), o.cfg)
	return &o
}

// service is another server on the same catalog, its store st.
func (w *wholeWorld) service(t testing.TB, st *store.Store) *Service {
	s := newTestServiceWith(t, st, w.f, w.cfg)
	s.ch = chaptersdb.New(w.cfg)
	return s
}

func (w *wholeWorld) film(id int64, name string, year, minutes int, vote float64, language string, set int64, cert string) {
	low := strings.ToLower(name)
	w.lot[id] = lotFilm{name, language, cert, year, minutes, vote, set}
	key := fmt.Sprintf("movie/%d", id)
	w.f.movie(id, name+" Harbour")
	w.f.details(key, map[string]any{"overview": name + " words", "tagline": name + " line", "original_title": name + " Original",
		"release_date": fmt.Sprintf("%d-03-01", year), "runtime": minutes, "vote_average": vote, "original_language": language,
		"imdb_id": fmt.Sprintf("tt000%d", id), "genres": []string{name + " Drama"}, "poster_path": "/" + low + "-p.jpg",
		"backdrop_path": "/" + low + "-b.jpg", "belongs_to_collection": map[string]any{"id": set, "name": name + " Set"}})
	w.f.image("/"+low+"-p.jpg", []byte(low+" poster"))
	w.f.image("/"+low+"-b.jpg", []byte(low+" backdrop"))
	w.f.trailers(key, low+"key", name+" Trailer")
	w.f.cast(key, []string{fmt.Sprint(id * 10), name + " Actor"}, []string{fmt.Sprint(id*10 + 1), name + " Director", "Director"})
	w.f.filmSet(set, name+" Set", name+" set words")
	w.f.certify(key, []byte(fmt.Sprintf(`{"id": %d, "results": [{"iso_3166_1": "DE", "release_dates": [{"certification": "%s", "type": 3}]}]}`, id, cert)))
	w.f.person(id*10, &fakePerson{Name: name + " Actor", Bio: map[string]string{"en": "Somebody."}})
	w.f.person(id*10+1, &fakePerson{Name: name + " Director", Bio: map[string]string{"en": "Somebody."}})
}

// title is a movie of the catalog matched to the old film, with all a match can
// give a title, the frames of its own file and what a person gave it.
func (w *wholeWorld) title(t testing.TB) string {
	t.Helper()
	w.made++
	id := fmt.Sprintf("c4900000-0000-4000-8000-%012d", w.made)
	storetest.AddItem(t, w.st, id, "movie", "A File", "")
	if err := store.NamedBy(context.Background(), w.st.Pool(), store.ByFile, id); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"poster", "backdrop"} {
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_itemframes (item_id, kind, contenttype, bytes)
			VALUES ($1, $2::varchar, 'image/jpeg', convert_to('frame ' || $2::varchar, 'UTF8'))`, id, kind)
	}
	w.identify(t, id, oldFilm)
	for _, sql := range []string{
		`INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source, label) VALUES
			(gen_random_uuid()::varchar, $1, 'recap', 0, 5000, 'tidb', 'Oldmark Mark'),
			(gen_random_uuid()::varchar, $1, 'credits', 90000, 95000, 'manual', 'By hand'),
			(gen_random_uuid()::varchar, $1, 'preview', 95000, 99000, 'blackframe', 'Of the file')`,
		`INSERT INTO com_nalet_katalog_itemtrailerlinks (id, item_id, source, url, externalid) VALUES
			(gen_random_uuid()::varchar, $1, 'manual', 'https://example.com/mine.mp4', 'mine')`,
		`UPDATE com_nalet_katalog_itemtrailerlinks SET downloadedat = now(), localpath = '/media/copy.mp4' WHERE item_id = $1 AND source = 'tmdb'`,
		`INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url) VALUES (gen_random_uuid()::varchar, $1, 'logo', 'https://image.example.com/oldmark-logo.png')`,
		`INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes) VALUES (gen_random_uuid()::varchar, $1, 'logo', 'image/png', 'oldmark logo')`,
		`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, startedat, finishedat) VALUES
			(gen_random_uuid()::varchar, $1, 'tidb', 'done', now(), now())`,
		`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES
			(gen_random_uuid()::varchar, $1::varchar, '/media/' || $1::varchar || '.mkv', true)`,
	} {
		storetest.Exec(t, w.st, sql, id)
	}
	w.recorded(t, id)
	w.projected(t)
	return id
}

// recorded gives the title its folder in the library, with a record in it.
func (w *wholeWorld) recorded(t testing.TB, id string) {
	t.Helper()
	if _, err := w.paths.EnsureItemRecord(context.Background(), w.st.Pool(), id); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1 AND recordedat IS NULL`, id)
}

func (w *wholeWorld) identify(t testing.TB, id string, film int64) {
	t.Helper()
	if status, msg, err := w.s.IdentifyOne(context.Background(), id, "", &film); err != nil || status != statusDone {
		t.Fatalf("IdentifyOne(%d) = %s %q %v", film, status, msg, err)
	}
}

func (w *wholeWorld) projected(t testing.TB) {
	t.Helper()
	if _, _, err := w.project.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// rows is every row of the catalog that hangs off the title, in any table, with
// the names of what it links to, but for the name and year it was searched by and
// what its details file gave, which are its files'.
func (w *wholeWorld) rows(t testing.TB, id string) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	// One moment of the whole schema, as a reader's transaction sees it.
	if err := pgx.BeginTxFunc(ctx, w.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		tables, err := tx.Query(ctx, `SELECT c.table_name, EXISTS (SELECT 1 FROM information_schema.columns b
				WHERE b.table_schema = c.table_schema AND b.table_name = c.table_name AND b.column_name = 'bytes' AND b.data_type = 'bytea')
			FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
			WHERE c.table_schema = current_schema() AND c.column_name = 'item_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
		if err != nil {
			return err
		}
		type table struct {
			name  string
			bytes bool
		}
		all, err := pgx.CollectRows(tables, func(r pgx.CollectableRow) (x table, err error) { return x, r.Scan(&x.name, &x.bytes) })
		if err != nil {
			return err
		}
		read := func(name, sql string) error {
			var rows string
			if err := tx.QueryRow(ctx, `SELECT COALESCE(string_agg(x::text, E'\n'), '') FROM (`+sql+`) q(x)`, id).Scan(&rows); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			b.WriteString(name + ": " + strings.ReplaceAll(rows, `": `, `":`) + "\n")
			return nil
		}
		for _, x := range all {
			row := `to_jsonb(t) - 'searchname' - 'searchyear' - 'gave'`
			if x.bytes {
				row = `(to_jsonb(t) - 'bytes') || jsonb_build_object('bytes', encode(t.bytes, 'escape'))`
			}
			if err := read(x.name, `SELECT `+row+` FROM `+x.name+` t WHERE item_id = $1`); err != nil {
				return err
			}
		}
		for name, sql := range map[string]string{
			"items":  `SELECT to_jsonb(i) FROM com_nalet_katalog_items i WHERE id = $1`,
			"genres": `SELECT g.name FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE ig.item_id = $1`,
			"people": `SELECT p.name FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = $1`,
			"collections": `SELECT to_jsonb(c) FROM com_nalet_katalog_collectionitems ci JOIN com_nalet_katalog_collections c
				ON c.id = ci.collection_id WHERE ci.item_id = $1`,
		} {
			if err := read(name, sql); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

const wholeQuery = `query($id: ID!) { item(id: $id) { title sortTitle year description rating durationMs tagline originalTitle
	externalIds { source externalId } artwork { kind url } segments { kind source label startMs } chapters { title startMs }
	trailerLinks { source title url } genres { name } people { role person { name } } collections { name description }
	ageRating { certification minAge } posterUrl backdropUrl fieldSources { title description } match } }`

// answers are the API's answer of the title and what the routes for the apps and
// the workers answer, each by itself.
func (w *wholeWorld) answers(t testing.TB, id string) map[string]string {
	t.Helper()
	out := map[string]string{}
	admin := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "a", Unrestricted: true})
	answer := w.schema.Exec(admin, wholeQuery, "", map[string]any{"id": id})
	if len(answer.Errors) > 0 {
		t.Fatal(answer.Errors)
	}
	out["the API"] = string(answer.Data)
	for _, path := range []string{"/api/artwork/" + id + "/poster", "/api/artwork/" + id + "/backdrop", "/api/artwork/" + id + "/logo",
		"/api/analyze/items/" + id, "/api/play/" + id, "/api/library/items/" + id + "/subtitles"} {
		rec := w.get(path)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		out[strings.Replace(path, id, "{id}", 1)] = rec.Body.String()
	}
	return out
}

// get is what a route answers a worker of the platform.
func (w *wholeWorld) get(path string) *httptest.ResponseRecorder {
	as := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "worker", Client: "a-worker"})
	rec := httptest.NewRecorder()
	w.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(as))
	return rec
}

// record is what the title's folder says of it.
func (w *wholeWorld) record(t testing.TB, id string) string {
	t.Helper()
	pl, err := library.PlaceOf(context.Background(), w.st.Pool(), id)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(w.paths.ItemDir(pl), "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), `": `, `":`)
}

// one fails where anything that can be read of the title says something of two
// films, and answers which it is.
func (w *wholeWorld) one(t testing.TB, id, when string) int64 {
	t.Helper()
	rows := w.rows(t, id)
	of := films9(rows)
	if len(of) != 1 {
		var both []string
		for _, film := range of {
			both = append(both, fmt.Sprint(film, " ", says(rows, film)))
		}
		t.Fatalf("%s the catalog holds of the title: %s", when, strings.Join(both, "; and "))
	}
	for from, text := range w.answers(t, id) {
		if said := films9(text); len(said) > 1 || len(said) == 1 && said[0] != of[0] {
			t.Fatalf("%s %s answers of %v, the catalog holds %d: %s", when, from, said, of[0], text)
		}
	}
	if said := films9(w.record(t, id)); len(said) > 1 {
		t.Fatalf("%s the record on disk is of %v", when, said)
	}
	return of[0]
}

// whole is everything the title says of the film it is, and what stands there of
// none: to compare one title with another.
func (w *wholeWorld) whole(t testing.TB, id string, film int64) string {
	t.Helper()
	rows := w.rows(t, id)
	parts := []string{strings.Join(says(rows, film), "|")}
	for _, sql := range []string{
		`SELECT concat_ws(' ', source, externalid) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
		`SELECT concat_ws(' ', kind, url) FROM com_nalet_katalog_itemartwork WHERE item_id = $1`,
		`SELECT concat_ws(' ', kind, convert_from(bytes, 'UTF8')) FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1`,
		`SELECT concat_ws(' ', kind, source, label) FROM com_nalet_katalog_mediasegments WHERE item_id = $1`,
		`SELECT concat_ws(' ', source, title) FROM com_nalet_katalog_itemchapters WHERE item_id = $1`,
		`SELECT concat_ws(' ', source, externalid, localpath) FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1`,
		`SELECT concat_ws(' ', due::text) FROM com_nalet_katalog_matches WHERE item_id = $1`,
	} {
		parts = append(parts, columnOf(t, w.st, sql, id))
	}
	return strings.Join(parts, "\n")
}

func columnOf(t testing.TB, st *store.Store, sql string, args ...any) string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return strings.Join(out, " | ")
}

// settle has everything that is due fetched, as the passes do in time.
func (w *wholeWorld) settle(t testing.TB) {
	t.Helper()
	for range 5 {
		storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_matches SET duenext = now() - interval '1 minute' WHERE due IS NOT NULL`)
		if err := w.s.DueMatchesPass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_matches WHERE due IS NOT NULL`) == 0 {
			break
		}
	}
	if left := columnOf(t, w.st, `SELECT item_id || ' ' || due::text FROM com_nalet_katalog_matches WHERE due IS NOT NULL`); left != "" {
		t.Fatalf("still to be fetched: %s", left)
	}
	w.projected(t)
}

// ---- the two tables of the specification ----

// Every row of what becomes another: before, between the match and the rest of
// it, and after, for a film that has all and for one that has nothing.
func TestKC49WhatTheOldMovieBroughtGoesWithIt(t *testing.T) {
	w := newWholeWorld(t)
	item := func(column string) string {
		return `SELECT COALESCE(` + column + `::text, '-') FROM com_nalet_katalog_items WHERE id = $1`
	}
	picture := func(kind string) string {
		return `SELECT convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND kind = '` + kind + `'`
	}
	for _, film := range []int64{newFilm, bareFilm} {
		id := w.title(t)
		pick := func(ofNew, ofBare string) string {
			if film == newFilm {
				return ofNew
			}
			return ofBare
		}
		rows := []struct{ name, sql, before, between, after string }{
			{"the age rating", item(`concat_ws(' ', certification, certification_country, min_age, certification_fetched_at IS NOT NULL)`),
				"6 DE 6 t", pick("16 DE 16 t", "t"), pick("16 DE 16 t", "t")},
			{"every id", `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`,
				"imdb tt0009101 | tmdb 9101 | tmdb-collection 910", pick("imdb tt0009202 | tmdb 9202 | tmdb-collection 920", "tmdb 9303"),
				pick("imdb tt0009202 | tmdb 9202 | tmdb-collection 920", "tmdb 9303")},
			{"title", item("title"), "Oldmark Harbour", pick("Newmark Harbour", "Barefilm"), pick("Newmark Harbour", "Barefilm")},
			{"description", item("description"), "Oldmark words", pick("Newmark words", "-"), pick("Newmark words", "-")},
			{"tagline", item("tagline"), "Oldmark line", pick("Newmark line", "-"), pick("Newmark line", "-")},
			{"original title", item("originaltitle"), "Oldmark Original", pick("Newmark Original", "-"), pick("Newmark Original", "-")},
			{"year", item("year"), "1991", pick("2012", "-"), pick("2012", "-")},
			{"genres", `SELECT g.name FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE ig.item_id = $1`,
				"Oldmark Drama", pick("Newmark Drama", ""), pick("Newmark Drama", "")},
			{"rating", item("rating"), "4.1", pick("8.2", "-"), pick("8.2", "-")},
			{"original language", item("originallanguage"), "fra", pick("jpn", "und"), pick("jpn", "und")},
			{"the match's length", `SELECT concat_ws(' ', i.durationms, m.matchminutes, m.matchyear) FROM com_nalet_katalog_items i
				JOIN com_nalet_katalog_matches m ON m.item_id = i.id WHERE i.id = $1`, "6060000 101 1991", pick("7320000 122 2012", ""), pick("7320000 122 2012", "")},
			{"cast and crew", `SELECT p.name FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = $1`,
				"Oldmark Actor | Oldmark Director", "", pick("Newmark Actor | Newmark Director", "")},
			{"links to trailers", `SELECT source || ' ' || externalid FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1`,
				"manual mine | tmdb oldmarkkey", "manual mine", pick("manual mine | tmdb newmarkkey", "manual mine")},
			{"poster", picture("poster"), "oldmark poster", "frame poster", pick("newmark poster", "frame poster")},
			{"backdrop", picture("backdrop"), "oldmark backdrop", "frame backdrop", pick("newmark backdrop", "frame backdrop")},
			{"logo", picture("logo"), "oldmark logo", "", ""},
			{"chapters looked up", `SELECT title FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, "Oldmark Chapter", "", pick("Newmark Chapter", "")},
			{"marks looked up", `SELECT source || ' ' || label FROM com_nalet_katalog_mediasegments WHERE item_id = $1`,
				"blackframe Of the file | chaptersdb Oldmark Intro | manual By hand | tidb Oldmark Mark", "blackframe Of the file | manual By hand",
				pick("blackframe Of the file | chaptersdb Newmark Intro | manual By hand", "blackframe Of the file | manual By hand")},
			{"the look-up of marks", `SELECT status || COALESCE(' ' || details, '') FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'tidb'`,
				"done", "pending new match", "pending new match"},
			{"the search's name and year", `SELECT concat_ws(' ', searchname, searchyear, searched) FROM com_nalet_katalog_matches WHERE item_id = $1`,
				"A File t", "A File t", "A File t"},
			{"the match", `SELECT concat_ws(' ', tmdbid, revision, matchedby) FROM com_nalet_katalog_matches WHERE item_id = $1`,
				"9101 1 ADMIN", fmt.Sprint(film, " 2 ADMIN"), fmt.Sprint(film, " 2 ADMIN")},
			{"the facts", `SELECT concat_ws(' ', data->>'outcome', data->'before'->>'tmdb', data->'before'->>'imdb', data->'after'->>'tmdb', data->'after'->>'imdb',
				data->>'by') FROM com_nalet_katalog_facts WHERE topic = 'catalog.item.matched' AND itemid = $1`,
				"matched 9101 tt0009101 admin", pick("changed 9101 tt0009101 9202 tt0009202 admin", "changed 9101 tt0009101 9303 admin") + " | matched 9101 tt0009101 admin",
				pick("changed 9101 tt0009101 9202 tt0009202 admin", "changed 9101 tt0009101 9303 admin") + " | matched 9101 tt0009101 admin"},
		}
		look := func(when string, want func(i int) string) {
			t.Helper()
			for i, r := range rows {
				if got := columnOf(t, w.st, r.sql, id); got != want(i) {
					t.Errorf("to %d, %s, %s: %q, want %q", film, r.name, when, got, want(i))
				}
			}
			w.one(t, id, when)
		}
		look("before", func(i int) string { return rows[i].before })
		var rest func()
		w.s.runBehind = func(do func()) { rest = do }
		w.identify(t, id, film)
		w.projected(t)
		look("between", func(i int) string { return rows[i].between })
		if got := films9(w.record(t, id)); !slices.Equal(got, []int64{film}) {
			t.Errorf("to %d, between, the record is of %v", film, got)
		}
		rest()
		w.projected(t)
		look("after", func(i int) string { return rows[i].after })
		if got := films9(w.record(t, id)); !slices.Equal(got, []int64{film}) {
			t.Errorf("to %d, after, the record is of %v", film, got)
		}
		if due := columnOf(t, w.st, `SELECT COALESCE(due::text, '-') FROM com_nalet_katalog_matches WHERE item_id = $1`, id); due != "-" {
			t.Errorf("to %d, still due: %s", film, due)
		}
		w.s.runBehind = func(do func()) { do() }
	}
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_people WHERE name LIKE 'Oldmark%'`); n != 2 {
		t.Errorf("%d of the old movie's two people are left: a match deletes none", n)
	}
}

// A title leaves the collection of its old series of films, and joins the one of
// the new.
func TestKC49TheCollectionFollowsTheMatch(t *testing.T) {
	w := newWholeWorld(t)
	stays, joins, id := w.title(t), w.title(t), w.title(t)
	w.identify(t, joins, newFilm)
	// A series has a collection from two of its films on: a second of each.
	w.film(9105, "Oldmark Second", 1993, 90, 4.1, "fr", 910, "6")
	w.film(9205, "Newmark Second", 2013, 90, 8.2, "ja", 920, "16")
	w.identify(t, stays, 9105)
	w.identify(t, joins, 9205)
	of := `SELECT c.name FROM com_nalet_katalog_collectionitems ci JOIN com_nalet_katalog_collections c ON c.id = ci.collection_id WHERE ci.item_id = $1`
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_collections (id, name, madeby) VALUES ('mine', 'By hand', 'hand')`)
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position) VALUES ('mine', $1, 1)`, id)
	w.identify(t, id, oldFilm)
	if got := columnOf(t, w.st, of, id); got != "By hand | Oldmark Second Set" && got != "By hand | Oldmark Set" {
		t.Fatalf("before: %q", got)
	}
	w.identify(t, id, newFilm)
	if got := columnOf(t, w.st, of, id); got != "By hand | Newmark Second Set" && got != "By hand | Newmark Set" {
		t.Errorf("after: %q", got)
	}
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_collections WHERE name LIKE 'Oldmark%'`); n != 0 {
		t.Error("the collection of one film the catalog made is still there")
	}
}

// Every row of what stays.
func TestKC49WhatIsNotTheMatchsStays(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id := w.title(t)
	own, year := "My own words", int32(1955)
	if _, err := w.st.UpdateItem(ctx, id, store.ItemWrite{Description: &own, Year: &year}); err != nil {
		t.Fatal(err)
	}
	gives(t, w.st, id, details.Gave{Title: "The File's Name", Genres: []string{"Filed"}})
	for _, sql := range []string{
		`UPDATE com_nalet_katalog_items SET min_age_override = 12 WHERE id = $1`,
		`INSERT INTO com_nalet_katalog_itemchapters (id, item_id, startms, endms, title, ordinal, source) VALUES
			(gen_random_uuid()::varchar, $1, 0, 5, 'Of the file', 7, 'file'), (gen_random_uuid()::varchar, $1, 5, 9, 'Of nobody knows', 8, NULL)`,
		`INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, lang) VALUES (gen_random_uuid()::varchar, $1, '/media/a.de.srt', 'de')`,
		`INSERT INTO com_nalet_katalog_itemtracks (item_id, kind, ordinal, language) VALUES ($1, 'audio', 0, 'de')`,
		`INSERT INTO com_nalet_katalog_itemversions (id, item_id, state) VALUES (gen_random_uuid()::varchar, $1, 'complete')`,
		`INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby) VALUES (gen_random_uuid()::varchar, $1, 'trailer', 'An addon''s', 'api')`,
		`INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag) VALUES (gen_random_uuid()::varchar, $1, 'mine')`,
	} {
		storetest.Exec(t, w.st, sql, id)
	}
	stays := map[string]string{
		"a field by hand, and an age":       `SELECT concat_ws('|', description, year, min_age_override) FROM com_nalet_katalog_items WHERE id = $1`,
		"what a details file gives":         `SELECT i.title || ' ' || g.name FROM com_nalet_katalog_items i JOIN com_nalet_katalog_itemgenres ig ON ig.item_id = i.id JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE i.id = $1`,
		"the file, its package, its tracks": `SELECT x FROM (SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1 UNION ALL SELECT state FROM com_nalet_katalog_itemversions WHERE item_id = $1 UNION ALL SELECT language FROM com_nalet_katalog_itemtracks WHERE item_id = $1) q(x)`,
		"a subtitle":                        `SELECT path FROM com_nalet_katalog_subtitleassets WHERE item_id = $1`,
		"its own chapters":                  `SELECT title FROM com_nalet_katalog_itemchapters WHERE item_id = $1 AND source IS DISTINCT FROM 'lookup'`,
		"its own marks, and one by hand":    `SELECT label FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source IN ('manual', 'blackframe')`,
		"its frame":                         `SELECT convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemframes WHERE item_id = $1`,
		"an extra, a trailer by hand, tags": `SELECT x FROM (SELECT title FROM com_nalet_katalog_itemextras WHERE item_id = $1 UNION ALL SELECT externalid FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1 AND source = 'manual' UNION ALL SELECT tag FROM com_nalet_katalog_itemtags WHERE item_id = $1) q(x)`,
	}
	before := map[string]string{}
	for name, sql := range stays {
		if before[name] = columnOf(t, w.st, sql, id); before[name] == "" {
			t.Fatalf("%s: nothing is there", name)
		}
	}
	for _, film := range []int64{newFilm, bareFilm} {
		w.identify(t, id, film)
		for name, sql := range stays {
			if got := columnOf(t, w.st, sql, id); got != before[name] {
				t.Errorf("to %d, %s: %q, was %q", film, name, got, before[name])
			}
		}
		// What it is called once no file names it any more is the match's.
		apart := map[int64]string{newFilm: "Newmark Harbour|newmark harbour|2012", bareFilm: "Barefilm|barefilm"}[film]
		if got := columnOf(t, w.st, `SELECT concat_ws('|', title, sorttitle, year) FROM com_nalet_katalog_beforefiles WHERE item_id = $1`, id); got != apart {
			t.Errorf("to %d, apart from its file it is called %q, want %q", film, got, apart)
		}
	}
	if got := columnOf(t, w.st, `SELECT title FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, id); got != "Of nobody knows | Of the file" {
		t.Errorf("beside the file's own chapters: %q", got)
	}
}

// A person who names the match the title has has all of it read again: what the
// match does not have is empty after it, and nothing goes that comes again.
func TestKC49TheSameMatchAgainMendsATitle(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	// As a server of before left it: the id of the one, the rest of the other.
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '9303' WHERE item_id = $1 AND source = 'tmdb'`, id)
	if of := films9(w.rows(t, id)); len(of) != 2 {
		t.Fatalf("it is no mix: %v", of)
	}
	facts := `SELECT count(*) FROM com_nalet_katalog_facts WHERE topic = 'catalog.item.matched' AND itemid = $1`
	n := storetest.Count(t, w.st, facts, id)
	var rest func()
	w.s.runBehind = func(do func()) { rest = do }
	w.identify(t, id, bareFilm)
	if got := columnOf(t, w.st, `SELECT convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND kind = 'poster'`, id); got != "oldmark poster" {
		t.Errorf("its poster went before another was there: %q", got)
	}
	rest()
	for _, sql := range []string{
		`DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source IN ('tidb', 'chaptersdb')`,
		`DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = $1 AND source = 'lookup'`,
	} {
		if tag, err := w.st.Pool().Exec(context.Background(), sql, id); err != nil || tag.RowsAffected() == 0 {
			t.Errorf("what was looked up went: %v %v", tag, err)
		}
	}
	// The logo is no picture a match gives today: nobody can tell that it is not this one's.
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = 'logo'`, id)
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND kind = 'logo'`, id)
	w.projected(t)
	if got := w.one(t, id, "after it"); got != bareFilm {
		t.Errorf("it is %d", got)
	}
	if got := storetest.Count(t, w.st, facts, id); got != n {
		t.Errorf("%d facts of a match it had", got-n)
	}
}

// An admin who names a match twice, the second time before what belongs to it was
// fetched: the second fetches what the first took away and did not get.
func TestKC49ASameMatchFetchesWhatTheOneBeforeLeft(t *testing.T) {
	w := newWholeWorld(t)
	once, twice := w.title(t), w.title(t)
	w.identify(t, once, newFilm)
	var rest []func()
	w.s.runBehind = func(do func()) { rest = append(rest, do) }
	w.identify(t, twice, newFilm)
	w.identify(t, twice, newFilm)
	for _, do := range rest {
		do()
	}
	if got, want := w.whole(t, twice, newFilm), w.whole(t, once, newFilm); got != want {
		t.Errorf("named twice it is\n%s\nwant\n%s", got, want)
	}
}

// ---- the mix ----

// cut fails every statement of a pool from the one numbered at on, as a server
// that is killed there makes none; 0 fails none. It counts them.
type cut struct {
	mu    sync.Mutex
	n, at int
}

func (c *cut) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n++; c.at == 0 || c.n < c.at {
		return ctx
	}
	dead, stop := context.WithCancel(ctx)
	stop()
	return dead
}

func (c *cut) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *cut) set(at int) (made int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	made = c.n
	c.n, c.at = 0, at
	return made
}

// beside is a second store on the catalog, its pool traced by c.
func (w *wholeWorld) beside(t testing.TB, trace pgx.QueryTracer) *store.Store {
	t.Helper()
	st, err := store.New(context.Background(), w.st.Pool().Config().ConnString(), "", "", func(c *pgxpool.Config) {
		c.ConnConfig.Tracer = trace
		c.MaxConns = 4
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// An identify is killed at each of its statements in turn, before and after its
// match is in place: whatever can be read of the title is of one film then, and
// all of that film once another server has gone on.
func TestKC49AMatchKilledAtAnyStatementIsNoMix(t *testing.T) {
	w := newWholeWorld(t)
	c := &cut{}
	s := w.service(t, w.beside(t, c))
	clean := w.title(t)
	film := int64(newFilm)
	was := w.whole(t, w.title(t), oldFilm)
	if _, _, err := s.IdentifyOne(context.Background(), clean, "", &film); err != nil {
		t.Fatal(err)
	}
	c.set(0)
	again := w.title(t)
	if _, _, err := s.IdentifyOne(context.Background(), again, "", &film); err != nil {
		t.Fatal(err)
	}
	statements := c.set(0)
	w.settle(t)
	is := w.whole(t, clean, newFilm)
	step := 1
	if testing.Short() {
		step = 7
	}
	left := map[int64]int{}
	for at := 1; at <= statements+1; at += step {
		id := w.title(t)
		c.set(at)
		_, _, _ = s.IdentifyOne(context.Background(), id, "", &film)
		c.set(0)
		when := fmt.Sprintf("killed at statement %d of %d,", at, statements)
		of := w.one(t, id, when)
		w.projected(t)
		w.one(t, id, when+" its record written,")
		w.settle(t)
		if now := w.one(t, id, when+" and started again,"); now != of {
			t.Fatalf("%s it was %d and is %d", when, of, now)
		}
		want := map[int64]string{oldFilm: was, newFilm: is}[of]
		if got := w.whole(t, id, of); got != want {
			t.Fatalf("%s in the end it is\n%s\nwant\n%s", when, got, want)
		}
		left[of]++
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
	if left[oldFilm] == 0 || left[newFilm] == 0 {
		t.Errorf("killed before the match and after it: %v", left)
	}
	t.Logf("%d statements; killed there the title is %v", statements, left)
}

// Each request of an identify answered late, wrong, with an error or not at all:
// before the match is in place nothing changes and the identify says so; after
// it, what did not come is fetched once it can be.
func TestKC49AnAnswerThatDoesNotComeMakesNoMix(t *testing.T) {
	w := newWholeWorld(t)
	film := int64(newFilm)
	w.f.forget()
	first := w.title(t)
	w.f.forget()
	w.identify(t, first, newFilm)
	w.settle(t)
	is := w.whole(t, first, newFilm)
	var paths []string
	for _, r := range w.f.calls("/") {
		if p, _, _ := strings.Cut(r, "?"); !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if len(paths) < 6 {
		t.Fatalf("an identify asks %v", paths)
	}
	for _, path := range paths {
		for _, status := range []int{500, 429, 401, -1} {
			if status == -1 && strings.HasPrefix(path, "/t/p/") {
				continue // any bytes are a picture
			}
			id := w.title(t)
			when := fmt.Sprintf("%s answering %d,", path, status)
			was := w.whole(t, id, oldFilm)
			if status == -1 {
				w.f.wrong(path, `{"id": 9101, "title": "", "results": 7}`)
			} else {
				w.f.failing(path, status)
			}
			_, _, err := w.s.IdentifyOne(context.Background(), id, "", &film)
			of := w.one(t, id, when)
			if of == oldFilm {
				if !errors.Is(err, store.ErrEnrichmentUnavailable) {
					t.Errorf("%s nothing changed, and it says %v", when, err)
				}
				if got := w.whole(t, id, oldFilm); got != was {
					t.Errorf("%s it changed all the same:\n%s\nwas\n%s", when, got, was)
				}
			}
			if path == "/3/movie/9202" || path == "/3/movie/9202/release_dates" {
				if of != oldFilm {
					t.Errorf("%s it was matched", when)
				}
			} else if err != nil {
				t.Errorf("%s %v", when, err)
			}
			w.f.wrong(path, "")
			w.f.failing(path, 0)
			w.settle(t)
			if of == newFilm {
				if got := w.whole(t, id, newFilm); got != is {
					t.Errorf("%s in the end it is\n%s\nwant\n%s", when, got, is)
				}
			}
			storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		}
		// Late: what can be read while it is asked. A person is asked for once.
		if strings.HasPrefix(path, "/3/person/") {
			continue
		}
		id := w.title(t)
		arrived, release := w.f.hold(path)
		done := make(chan error, 1)
		go func() {
			_, _, err := w.s.IdentifyOne(context.Background(), id, "", &film)
			done <- err
		}()
		select {
		case <-arrived:
			w.one(t, id, "while "+path+" is asked,")
			w.projected(t)
			w.one(t, id, "while "+path+" is asked, its record written,")
		case <-time.After(5 * time.Second):
			t.Errorf("%s is not asked", path)
		}
		release()
		if err := <-done; err != nil {
			t.Error(err)
		}
		w.settle(t)
		if got := w.whole(t, id, newFilm); got != is {
			t.Errorf("%s late: it is\n%s\nwant\n%s", path, got, is)
		}
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
	}
}

// What an admin is answered: refused by a code while the reference database does
// not answer or there is no key for it, and "not_found" of a match that is none.
func TestKC49WhatAnIdentifyAnswers(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	was := w.whole(t, id, oldFilm)
	admin := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "a", Unrestricted: true})
	schema := graph.MustSchema(graph.NewResolver(w.st, w.cfg, graph.Services{Enricher: w.s}))
	ask := func(args string) string {
		answer := schema.Exec(admin, `mutation { identify(id: "`+id+`", `+args+`) { status } }`, "", nil)
		if len(answer.Errors) > 0 {
			return fmt.Sprint(answer.Errors[0].Extensions["code"])
		}
		return string(answer.Data)
	}
	key := w.s.tmdb.key
	for _, c := range []struct{ what, args, want string }{
		{"/3/movie/9202", "tmdbId: 9202", "ENRICHMENT_UNAVAILABLE"},
		{"/3/movie/9202/release_dates", "tmdbId: 9202", "ENRICHMENT_UNAVAILABLE"},
		{"/3/search/movie", `title: "Newmark Harbour"`, "ENRICHMENT_UNAVAILABLE"},
		{"no key", "tmdbId: 9202", "ENRICHMENT_UNAVAILABLE"},
		{"", "tmdbId: 777", `{"identify":{"status":"not_found"}}`},
		{"", `title: "No Such Film"`, `{"identify":{"status":"not_found"}}`},
	} {
		if c.what == "no key" {
			w.s.tmdb.key = func() string { return "" }
		} else if c.what != "" {
			w.f.failing(c.what, 503)
		}
		if got := ask(c.args); got != c.want {
			t.Errorf("%s, %s: %s, want %s", c.what, c.args, got, c.want)
		}
		if got := w.whole(t, id, oldFilm); got != was {
			t.Errorf("%s, %s: it changed to\n%s", c.what, c.args, got)
		}
		w.s.tmdb.key = key
		w.f.failing(c.what, 0)
	}
	if got := ask(`title: "Newmark Harbour"`); got != `{"identify":{"status":"done"}}` {
		t.Errorf("found: %s", got)
	}
}

// wrong has the path answer body; "" as before.
func (f *fakeTMDB) wrong(path, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wrongly == nil {
		f.wrongly = map[string]string{}
	}
	f.wrongly[path] = body
}

// ---- what was read for another match ----

// A look-up, a change list, a rating and what is fetched after a match that were
// asked before an identify, and answered after it, write nothing of the old film.
func TestKC49WhatWasReadForTheOldMatchIsNotWritten(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		path string
		do   func(s *Service, id string)
	}{
		"a refresh, its details":  {"/3/movie/9101", func(s *Service, id string) { _, _, _ = s.EnrichOne(ctx, id) }},
		"a refresh, its rating":   {"/3/movie/9101/release_dates", func(s *Service, id string) { _, _, _ = s.EnrichOne(ctx, id) }},
		"a refresh, its credits":  {"/3/movie/9101/credits", func(s *Service, id string) { _, _, _ = s.EnrichOne(ctx, id) }},
		"a refresh, its trailers": {"/3/movie/9101/videos", func(s *Service, id string) { _, _, _ = s.EnrichOne(ctx, id) }},
		"a refresh, its poster":   {"/t/p/w780/oldmark-p.jpg", func(s *Service, id string) { _, _, _ = s.EnrichOne(ctx, id) }},
		"a change list": {"/3/movie/9101", func(s *Service, id string) {
			_, _ = s.refreshChanged(ctx, "movie", changeHit{entityID: id, tmdbID: oldFilm})
		}},
		"a rating's backfill":         {"/3/movie/9101/release_dates", func(s *Service, id string) { _, _ = s.BackfillRatings(ctx, true) }},
		"the people's refresh":        {"/3/movie/9101/credits", func(s *Service, id string) { _, _ = s.RefreshPeople(ctx, true) }},
		"an identify to the old film": {"/t/p/w780/oldmark-p.jpg", func(s *Service, id string) { film := int64(oldFilm); _, _, _ = s.IdentifyOne(ctx, id, "", &film) }},
	} {
		t.Run(name, func(t *testing.T) {
			id := w.title(t)
			other := w.service(t, w.st)
			arrived, release := w.f.hold(c.path)
			defer release()
			done := make(chan struct{})
			go func() {
				defer close(done)
				c.do(other, id)
			}()
			select {
			case <-arrived:
			case <-done:
				t.Fatal("it asked nothing")
			}
			w.identify(t, id, newFilm)
			release()
			<-done
			w.settle(t)
			if got := w.one(t, id, "after it"); got != newFilm {
				t.Errorf("it is %d", got)
			}
			storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		})
	}
}

// The marks a worker looked up are written only of the match the title has.
func TestKC49MarksLookedUpByTheOldMatchAreRefused(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	var item struct {
		Item struct {
			MatchRevision *int64 `json:"matchRevision"`
		} `json:"item"`
		MatchRevision *int64 `json:"matchRevision"`
	}
	read := func() int64 {
		rec := w.get("/api/analyze/items/" + id)
		item.MatchRevision, item.Item.MatchRevision = nil, nil
		if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		for _, r := range []*int64{item.MatchRevision, item.Item.MatchRevision} {
			if r != nil {
				return *r
			}
		}
		t.Fatalf("no revision: %s", rec.Body)
		return 0
	}
	if got := read(); got != 1 {
		t.Errorf("the revision of its first match: %d", got)
	}
	w.identify(t, id, newFilm)
	if got := read(); got != 2 {
		t.Errorf("the revision of its second match: %d", got)
	}
}

// ---- which match a look-up began with ----

// Two look-ups of a new title at once: it had no match, which counts as match 0
// of no id, so the second to write finds another one and looks up again.
func TestKC49TwoFirstLookUpsMakeOneMatch(t *testing.T) {
	w := newWholeWorld(t)
	id := "c4900000-0000-4000-8000-00000000f1f1"
	storetest.AddItem(t, w.st, id, "movie", "Newmark Harbour", "")
	if err := store.NamedBy(context.Background(), w.st.Pool(), store.ByFile, id); err != nil {
		t.Fatal(err)
	}
	arrived, release := w.f.hold("/3/movie/9202/release_dates")
	defer release()
	var both sync.WaitGroup
	for range 2 {
		s := w.service(t, w.st)
		both.Add(1)
		go func() {
			defer both.Done()
			if status, msg, err := s.EnrichOne(context.Background(), id); err != nil || status != statusDone {
				t.Errorf("%s %s %v", status, msg, err)
			}
		}()
	}
	<-arrived
	release()
	both.Wait()
	if got := columnOf(t, w.st, `SELECT concat_ws(' ', tmdbid, revision) FROM com_nalet_katalog_matches WHERE item_id = $1`, id); got != "9202 1" {
		t.Errorf("its match: %s", got)
	}
	if n := storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_facts WHERE topic = 'catalog.item.matched' AND itemid = $1`, id); n != 1 {
		t.Errorf("%d facts of one match", n)
	}
}

// A first match whose rating does not come fails and is tried again, as often as
// a step is and then by the sweep, until it comes: no title stays unmatched.
func TestKC49AFirstMatchWaitsForItsRating(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id := "c4900000-0000-4000-8000-00000000f2f2"
	storetest.AddItem(t, w.st, id, "movie", "Newmark Harbour", "")
	w.f.failing("/3/movie/9202/release_dates", 503)
	for range 4 {
		if status, msg, err := w.s.EnrichOne(ctx, id); err != nil || status != statusFailed || !strings.HasPrefix(msg, store.NoAnswer) {
			t.Fatalf("%s %q %v", status, msg, err)
		}
	}
	if got := columnOf(t, w.st, `SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id); got != "" {
		t.Errorf("it was matched: %s", got)
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = NULL WHERE item_id = $1`, id)
	due := func() bool {
		if err := w.s.DueMatchesPass(ctx); err != nil {
			t.Fatal(err)
		}
		return storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND nextretryat <= now()`, id) == 1
	}
	if due() {
		t.Error("tried again at once")
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET finishedat = finishedat - interval '61 minutes' WHERE item_id = $1`, id)
	if !due() {
		t.Error("given up after its runs")
	}
	// That it has none is an answer.
	w.f.failing("/3/movie/9202/release_dates", 404)
	if status, msg, err := w.s.EnrichOne(ctx, id); err != nil || status != statusDone {
		t.Errorf("without a rating: %s %q %v", status, msg, err)
	}
}

// Nothing writes an id of the title once its match is counted: the last lock
// and the last statement of its ids.
func TestKC49NoIDIsWrittenAfterTheMatchIsCounted(t *testing.T) {
	w := newWholeWorld(t)
	seen := &statements{}
	s := w.service(t, w.beside(t, seen))
	id := w.title(t)
	film := int64(newFilm)
	seen.take()
	if _, _, err := s.IdentifyOne(context.Background(), id, "", &film); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnrichOne(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	counted, writes := false, 0
	for _, sql := range seen.take() {
		switch {
		case strings.HasPrefix(sql, "SET CONSTRAINTS"):
			counted, writes = true, writes+1
		case strings.EqualFold(sql, "commit") || strings.EqualFold(sql, "rollback"):
			counted = false
		case counted && regexp.MustCompile(`(?i)(insert into|update|delete from) com_nalet_katalog_(itemexternalids|items)\b`).MatchString(sql):
			t.Errorf("after the match is counted: %s", sql)
		}
	}
	if writes != 2 {
		t.Errorf("%d matches were counted, want 2", writes)
	}
}

// statements keeps what a pool is asked.
type statements struct {
	mu  sync.Mutex
	all []string
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, strings.TrimSpace(q.SQL))
	return ctx
}

func (s *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statements) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.all
	s.all = nil
	return out
}

// An id TMDB gives the same match later makes no fact, and the next match's says
// that the title had it.
func TestKC49TheFactSaysTheIdsAMatchHadLast(t *testing.T) {
	w := newWholeWorld(t)
	id := w.title(t)
	w.f.details("movie/9101", map[string]any{"imdb_id": "tt0009111"})
	storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'imdb'`, id)
	if status, msg, err := w.s.EnrichOne(context.Background(), id); err != nil || status != statusDone {
		t.Fatalf("a refresh: %s %q %v", status, msg, err)
	}
	const facts = `SELECT concat_ws(' ', data->'before'->>'tmdb', data->'before'->>'imdb', data->'after'->>'tmdb', data->'after'->>'imdb')
		FROM com_nalet_katalog_facts WHERE topic = 'catalog.item.matched' AND itemid = $1`
	if got := columnOf(t, w.st, facts, id); got != "9101 tt0009101" {
		t.Errorf("after a refresh the facts are %q", got)
	}
	w.identify(t, id, newFilm)
	if got := columnOf(t, w.st, facts, id); got != "9101 tt0009101 | 9101 tt0009111 9202 tt0009202" {
		t.Errorf("after the next match the facts are %q", got)
	}
}

// The fact is written while the match's row is held, and waits for no sender;
// where it cannot be written the match is made all the same.
func TestKC49AFactIsNoHindranceToAMatch(t *testing.T) {
	w := newWholeWorld(t)
	ctx := context.Background()
	id := w.title(t)
	// A sender at work: it holds the rows it sends, and its lock.
	tx, err := w.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_facts`); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	w.identify(t, id, newFilm)
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("beside a sender a match takes %v", took)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, w.st, `DROP TABLE com_nalet_katalog_facts`)
	w.identify(t, id, bareFilm)
	if got := w.one(t, id, "without the facts' table"); got != bareFilm {
		t.Errorf("it is %d", got)
	}
}
