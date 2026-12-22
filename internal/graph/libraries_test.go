package graph

import (
	"context"
	"strconv"
	"strings"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C3 of the specification: the API of the operations on libraries.

// librariesAPI is the API over st with the media volume at /share, its default
// folder media on it: an admin's call, answering its data and, when it was
// refused, "CODE sentence".
func librariesAPI(t *testing.T, st *store.Store) func(query string) (string, string) {
	t.Helper()
	return librariesAPIWith(t, st, Services{})
}

func librariesAPIWith(t *testing.T, st *store.Store, svc Services) func(query string) (string, string) {
	t.Helper()
	cfg := testConfig
	cfg.Share, cfg.NFSRoot = "/share", "/share/media"
	schema := MustSchema(NewResolver(st, cfg, svc))
	return func(query string) (string, string) {
		t.Helper()
		var resp *graphql.Response = schema.Exec(as(admin), query, "", nil)
		if len(resp.Errors) == 0 {
			return string(resp.Data), ""
		}
		code, _ := resp.Errors[0].Extensions["code"].(string)
		return string(resp.Data), code + " " + resp.Errors[0].Message
	}
}

func TestLC3TheAPIKeepsTheLibraries(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	call := librariesAPI(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "s1e1", "episode", "One", "s1")
	storetest.AddItem(t, st, "t1", "track", "A Song", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind) VALUES
		('a-m1', 'm1', '/share/media/A Film (2001).mkv', 1, true, 'primary'),
		('a-s1e1', 's1e1', '/share/media/series/A Show/A.Show.S01E01.mkv', 1, true, 'primary')`)
	ask := func(query, want string) {
		t.Helper()
		if got, no := call(query); no != "" || got != want {
			t.Errorf("%s\n got  %s %s\n want %s", query, got, no, want)
		}
	}

	ask(`mutation { createLibrary(name: "Kids movies", kind: MOVIES, scanMode: SCHEDULE, scanInterval: 30) {
		id name kind scanMode scanInterval isFirst titles folders { id } } }`,
		`{"createLibrary":{"id":"kids-movies","name":"Kids movies","kind":"MOVIES","scanMode":"SCHEDULE","scanInterval":30,"isFirst":false,"titles":0,"folders":[]}}`)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries
		WHERE id = 'kids-movies' AND createdby = 'admin-1' AND modifiedby = 'admin-1'`); n != 1 {
		t.Error("the admin who made it is not kept")
	}

	list := `{ libraries { id titles isFirst folders { name volume path isDefault titles reachable } } }`
	folder := func(titles int) string {
		return `{"name":"media:/media","volume":"media","path":"/media","isDefault":true,"titles":` +
			strconv.Itoa(titles) + `,"reachable":null}`
	}
	ask(list, `{"libraries":[{"id":"kids-movies","titles":0,"isFirst":false,"folders":[]},`+
		`{"id":"movies","titles":1,"isFirst":true,"folders":[`+folder(1)+`]},`+
		`{"id":"shows","titles":1,"isFirst":true,"folders":[`+folder(1)+`]}]}`)
	ask(`{ library(id: "nothing") { id } shows: library(id: "shows") { name kind } }`,
		`{"library":null,"shows":{"name":"Shows","kind":"SHOWS"}}`)

	ask(`mutation { updateLibrary(id: "kids-movies", name: "Children", scanMode: MANUAL) { id name scanMode scanInterval } }`,
		`{"updateLibrary":{"id":"kids-movies","name":"Children","scanMode":"MANUAL","scanInterval":30}}`)

	ask(`mutation { moveTitles(itemIds: ["m1"], library: "kids-movies") }`, `{"moveTitles":1}`)
	ask(`{ film: item(id: "m1") { inLibrary { id name } } episode: item(id: "s1e1") { inLibrary { id name } }
		track: item(id: "t1") { inLibrary { id } } }`,
		`{"film":{"inLibrary":{"id":"kids-movies","name":"Children"}},"episode":{"inLibrary":{"id":"shows","name":"Shows"}},"track":{"inLibrary":null}}`)
	ask(`{ items(type: "movie") { id inLibrary { id } } }`, `{"items":[{"id":"m1","inLibrary":{"id":"kids-movies"}}]}`)

	var ids []string
	for i := range store.MaxMovedTitles + 1 {
		ids = append(ids, `"m`+strconv.Itoa(i)+`"`)
	}
	for _, c := range []struct{ mutation, no string }{
		{`createLibrary(name: " ", kind: MOVIES) { id }`, "LIBRARY_NAME Give the library a name of 1 to 60 characters."},
		{`createLibrary(name: "shows", kind: SHOWS) { id }`, "LIBRARY_NAME_TAKEN A library with this name already exists. Choose another name."},
		{`createLibrary(name: "X", kind: MOVIES, id: "X!") { id }`, "LIBRARY_ID A library's id has 1 to 32 lowercase letters, digits and hyphens, and starts with a letter."},
		{`createLibrary(name: "X", kind: MOVIES, id: "movies") { id }`, "LIBRARY_ID_TAKEN This id is in use, or was a deleted library's. Choose another id."},
		{`createLibrary(name: "X", kind: MOVIES, scanInterval: 0) { id }`, "SCAN_INTERVAL Use an interval from 1 minute to 7 days."},
		{`updateLibrary(id: "nothing", name: "X") { id }`, "NOT_FOUND unknown library: nothing"},
		{`deleteLibrary(id: "kids-movies")`, "LIBRARY_NOT_EMPTY This library still holds titles. Move them to another library of its kind first."},
		{`deleteLibrary(id: "kids-movies", moveTitlesTo: "shows")`, "LIBRARY_KIND Movies go into a movies library, and shows into a shows library."},
		{`moveTitles(itemIds: ["s1e1"], library: "shows")`, "TITLE_NOT_MOVABLE An episode moves with its series. Move the series."},
		{`moveTitles(itemIds: ["nothing"], library: "shows")`, "NOT_FOUND unknown item: nothing"},
		{`moveTitles(itemIds: [` + strings.Join(ids, ",") + `], library: "movies")`, "TOO_MANY Move 500 titles at most at a time."},
	} {
		if _, no := call(`mutation { ` + c.mutation + ` }`); no != c.no {
			t.Errorf("%.80s is refused with %q, want %q", c.mutation, no, c.no)
		}
	}

	ask(`mutation { deleteLibrary(id: "kids-movies", moveTitlesTo: "movies") }`, `{"deleteLibrary":true}`)
	ask(`{ libraries { id titles } }`, `{"libraries":[{"id":"movies","titles":1},{"id":"shows","titles":1}]}`)
}

// The default folder's titles are those of no added folder, and an added
// folder's are its own.
func TestLC3AFolderCountsItsOwnTitles(t *testing.T) {
	st := storetest.Open(t)
	call := librariesAPI(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind) VALUES
		('a-m1', 'm1', '/share/media/A Film (2001).mkv', 1, true, 'primary'),
		('a-m2', 'm2', '/share/media/more_/Another Film (2002).mkv', 1, true, 'primary')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('f', 'movies', 'media', '/media/more_')`)
	got, no := call(`{ library(id: "movies") { titles folders { name titles } } }`)
	want := `{"library":{"titles":2,"folders":[{"name":"media:/media","titles":1},{"name":"media:/media/more_","titles":1}]}}`
	if no != "" || got != want {
		t.Errorf("got  %s %s\nwant %s", got, no, want)
	}
}

// A folder on a further volume counts the titles whose file lies where that
// volume is mounted, and none on a volume that is not mounted.
func TestLC4AFolderOnAFurtherVolumeCountsItsTitles(t *testing.T) {
	st := storetest.Open(t)
	cfg := testConfig
	cfg.Share, cfg.NFSRoot = "/share", "/share/media"
	cfg.LibraryVolumes = map[string]string{"archive": "/volumes/archive"}
	schema := MustSchema(NewResolver(st, cfg, Services{}))
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind) VALUES
		('a-m1', 'm1', '/volumes/archive/films/A Film (2001).mkv', 1, true, 'primary'),
		('a-m2', 'm2', '/volumes/archive-2/films/Another Film (2002).mkv', 1, true, 'primary')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('f', 'movies', 'archive', '/films'), ('g', 'movies', 'gone', '/films')`)
	resp := schema.Exec(as(admin), `{ library(id: "movies") { folders { name volume path titles } } }`, "", nil)
	want := `{"library":{"folders":[{"name":"media:/media","volume":"media","path":"/media","titles":0},` +
		`{"name":"archive:/films","volume":"archive","path":"/films","titles":1},` +
		`{"name":"gone:/films","volume":"gone","path":"/films","titles":0}]}}`
	if len(resp.Errors) > 0 || string(resp.Data) != want {
		t.Errorf("got  %s %v\nwant %s", resp.Data, resp.Errors, want)
	}
}

// On a catalog older than migration 061 there is no library, and none is made.
func TestLC3ACatalogWithoutLibraries(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	call := librariesAPI(t, st)
	if got, no := call(`{ libraries { id } library(id: "movies") { id } item(id: "m1") { inLibrary { id } } }`); no != "" ||
		got != `{"libraries":[],"library":null,"item":{"inLibrary":null}}` {
		t.Errorf("got %s %s", got, no)
	}
	for _, m := range []string{`createLibrary(name: "Kids", kind: SHOWS) { id }`, `updateLibrary(id: "shows", name: "Kids") { id }`,
		`deleteLibrary(id: "shows")`, `moveTitles(itemIds: ["m1"], library: "movies")`} {
		if _, no := call(`mutation { ` + m + ` }`); no != "UNAVAILABLE The catalog's libraries can't be changed until its database is updated." {
			t.Errorf("%s: %q", m, no)
		}
	}
}

// An item answered without a page of its own has its library too.
func TestLC3AnItemWithoutAPageHasItsLibrary(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	r := &itemResolver{m: &model.Item{ID: "m1"}, s: st}
	if l, err := r.InLibrary(context.Background()); err != nil || l == nil || l.ID() != "movies" {
		t.Errorf("its library is %v, %v", l, err)
	}
}
