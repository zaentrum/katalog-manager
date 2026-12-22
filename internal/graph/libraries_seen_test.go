package graph

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const libraryChanged = "LIBRARY_CHANGED This library was changed meanwhile. Nothing was changed now. Look at it again."

// print is the fingerprint of the library id.
func (f *foldersAPI) print(t *testing.T, id string) string {
	t.Helper()
	var a struct{ Library struct{ Fingerprint string } }
	if err := json.Unmarshal([]byte(f.ask(`{ library(id: "`+id+`") { fingerprint } }`)), &a); err != nil || len(a.Library.Fingerprint) != 32 {
		t.Fatalf("the fingerprint of %s: %q %v", id, a.Library.Fingerprint, err)
	}
	return a.Library.Fingerprint
}

// A library's fingerprint is another once an admin changed anything of it, and
// the same while titles come and a scan says what it found.
func TestALibrarysFingerprintNamesWhatAnAdminSet(t *testing.T) {
	f := newFoldersAPI(t, "archive/kids")
	before := f.print(t, "movies")
	storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_libraryfolders SET reachable = false, unreachablesince = now(), unreachablereason = 'x'`)
	if now := f.print(t, "movies"); now != before {
		t.Error("a title and a scan changed the fingerprint")
	}
	if f.print(t, "shows") == before {
		t.Error("two libraries have one fingerprint")
	}
	seen := map[string]string{before: "as it was"}
	for _, change := range []string{
		`updateLibrary(id: "movies", name: "Films") { id }`,
		`updateLibrary(id: "movies", scanMode: SCHEDULE) { id }`,
		`updateLibrary(id: "movies", scanInterval: 7) { id }`,
		`addLibraryFolder(library: "movies", volume: "archive", path: "/kids") { id }`,
	} {
		if got := f.ask(`mutation { ` + change + ` }`); !strings.HasPrefix(got, "{") {
			t.Fatalf("%s: %s", change, got)
		}
		now := f.print(t, "movies")
		if was, ok := seen[now]; ok {
			t.Errorf("after %s the fingerprint is that of %s", change, was)
		}
		seen[now] = change
	}
	// The same folder on another volume, or with another path, is another.
	for _, set := range []string{`volume = 'attic'`, `path = '/Kids'`} {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_libraryfolders SET `+set+` WHERE library_id = 'movies' AND NOT isdefault`)
		now := f.print(t, "movies")
		if was, ok := seen[now]; ok {
			t.Errorf("after %s the fingerprint is that of %s", set, was)
		}
		seen[now] = set
	}
	f.want(t, `{ library(id: "movies") { now: unchangedSince(fingerprint: "`+f.print(t, "movies")+`") was: unchangedSince(fingerprint: "`+before+`") none: unchangedSince } }`,
		`{"library":{"now":true,"was":false,"none":false}}`)
}

// Every change of a library that is given what the caller was shown of it is
// refused, nothing changed, when the library is another by then, and done when
// it is not.
func TestAChangeOfALibraryIsHeldToWhatWasShown(t *testing.T) {
	f := newFoldersAPI(t, "archive/kids", "archive/old")
	withItemView(t, f.st)
	storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
	for _, m := range []string{
		`createLibrary(name: "Kids", kind: MOVIES, volume: "archive", path: "/old") { id }`,
		`moveTitles(itemIds: ["m1"], library: "kids")`,
	} {
		if got := f.ask(`mutation { ` + m + ` }`); !strings.HasPrefix(got, "{") {
			t.Fatalf("%s: %s", m, got)
		}
	}
	var folder struct {
		Library struct{ Folder struct{ ID string } }
	}
	if err := json.Unmarshal([]byte(f.ask(`{ library(id: "kids") { folder(folder: "archive:/old") { id } } }`)), &folder); err != nil || folder.Library.Folder.ID == "" {
		t.Fatalf("the folder by its name: %+v %v", folder, err)
	}
	f.want(t, `{ library(id: "kids") { folderNames folder(folder: "`+folder.Library.Folder.ID+`") { name } none: folder(folder: "archive:/kids") { id } case: folder(folder: "archive:/Old") { id } addedFolder { name } } }`,
		`{"library":{"folderNames":["archive:/old"],"folder":{"name":"archive:/old"},"none":null,"case":null,"addedFolder":null}}`)

	state := func() string {
		return f.ask(`{ libraries { id name scanMode scanInterval titles folderNames } }`)
	}
	kids, movies := f.print(t, "kids"), f.print(t, "movies")
	const stale = "00000000000000000000000000000000"
	before := state()
	for _, m := range []string{
		`updateLibrary(id: "kids", name: "Other", fingerprint: "` + stale + `") { id }`,
		`addLibraryFolder(library: "kids", volume: "archive", path: "/kids", fingerprint: "` + stale + `") { id }`,
		`removeLibraryFolder(library: "kids", folder: "` + folder.Library.Folder.ID + `", fingerprint: "` + stale + `") { id }`,
		`moveTitles(itemIds: ["m1"], library: "movies", fingerprint: "` + stale + `")`,
		`deleteLibrary(id: "kids", moveTitlesTo: "movies", fingerprint: "` + stale + `", toFingerprint: "` + movies + `", expectedTitles: 1)`,
		`deleteLibrary(id: "kids", moveTitlesTo: "movies", fingerprint: "` + kids + `", toFingerprint: "` + stale + `", expectedTitles: 1)`,
		`deleteLibrary(id: "kids", moveTitlesTo: "movies", fingerprint: "` + kids + `", toFingerprint: "` + movies + `", expectedTitles: 0)`,
		`deleteLibrary(id: "kids", moveTitlesTo: "movies", expectedTitles: 2)`,
	} {
		f.want(t, `mutation { `+m+` }`, libraryChanged)
	}
	if now := state(); now != before {
		t.Errorf("a refused change changed something:\n%s\nwas\n%s", now, before)
	}
	if want := []string{"library kids"}; len(f.sc.sources) != len(want) {
		t.Errorf("the scans started: %v, want %v", f.sc.sources, want)
	}

	// A library that is not there is said to be so, whatever was seen of it.
	f.want(t, `mutation { deleteLibrary(id: "nothing", fingerprint: "`+stale+`") }`, "NOT_FOUND unknown library: nothing")
	f.want(t, `mutation { moveTitles(itemIds: ["m1"], library: "nothing", fingerprint: "`+stale+`") }`, "NOT_FOUND unknown library: nothing")

	f.want(t, `mutation { addLibraryFolder(library: "kids", volume: "archive", path: "kids", fingerprint: "`+kids+`") { folderNames addedFolder { name } } }`,
		`{"addLibraryFolder":{"folderNames":["archive:/kids","archive:/old"],"addedFolder":{"name":"archive:/kids"}}}`)
	f.want(t, `mutation { removeLibraryFolder(library: "kids", folder: "`+folder.Library.Folder.ID+`", fingerprint: "`+f.print(t, "kids")+`") { folderNames } }`,
		`{"removeLibraryFolder":{"folderNames":["archive:/kids"]}}`)
	f.want(t, `mutation { updateLibrary(id: "kids", name: "Other", fingerprint: "`+f.print(t, "kids")+`") { name } }`,
		`{"updateLibrary":{"name":"Other"}}`)
	f.want(t, `mutation { moveTitles(itemIds: ["m1"], library: "movies", fingerprint: "`+movies+`") }`, `{"moveTitles":1}`)
	f.want(t, `mutation { deleteLibrary(id: "kids", moveTitlesTo: "movies", fingerprint: "`+f.print(t, "kids")+`", toFingerprint: "`+movies+`", expectedTitles: 0) }`,
		`{"deleteLibrary":true}`)
}

// items answers those of the ids asked for alone, and all of them.
func TestItemsOfTheseIdsAlone(t *testing.T) {
	f := newFoldersAPI(t)
	withItemView(t, f.st)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat)
		SELECT 'm' || n, 'movie', 'Film ' || n, now() FROM generate_series(1, 510) n`)
	got := f.ask(`{ items(ids: ["m1", "m7", "nothing"]) { id } }`)
	if strings.Count(got, `"id"`) != 2 || !strings.Contains(got, `"m1"`) || !strings.Contains(got, `"m7"`) {
		t.Errorf("two of three: %s", got)
	}
	f.want(t, `{ items(ids: []) { id } }`, `{"items":[]}`)
	var all struct{ Items []struct{ ID string } }
	if err := json.Unmarshal([]byte(f.ask(`{ items(search: "Film", limit: 200) { id } }`)), &all); err != nil || len(all.Items) != 200 {
		t.Fatalf("a page: %d %v", len(all.Items), err)
	}
	var ids []string
	for _, i := range all.Items {
		ids = append(ids, `"`+i.ID+`"`)
	}
	for _, id := range []string{"m1", "m2", "m3", "m259", "m260"} {
		ids = append(ids, `"`+id+`"`)
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	if err := json.Unmarshal([]byte(f.ask(`{ items(ids: [`+strings.Join(ids, ",")+`]) { id } }`)), &all); err != nil || len(all.Items) != len(want) {
		t.Errorf("%d of %d ids: %v", len(all.Items), len(want), err)
	}
	// As many as moveTitles moves at a time, and not more.
	ids = nil
	for n := 1; n <= 510; n++ {
		ids = append(ids, `"m`+strconv.Itoa(n)+`"`)
	}
	if err := json.Unmarshal([]byte(f.ask(`{ items(ids: [`+strings.Join(ids, ",")+`]) { id } }`)), &all); err != nil || len(all.Items) != 500 {
		t.Errorf("%d of 510 ids, want 500: %v", len(all.Items), err)
	}
}

// moveTitles that is given where the titles were is refused, nothing moved,
// when one of them is elsewhere by then or gone, and done when none is.
func TestAMoveIsHeldToWhereTheTitlesWere(t *testing.T) {
	f := newFoldersAPI(t)
	withItemView(t, f.st)
	for _, id := range []string{"m1", "m2", "m3"} {
		storetest.AddItem(t, f.st, id, "movie", "Film "+id, "")
	}
	for _, name := range []string{"Kids", "Old"} {
		if got := f.ask(`mutation { createLibrary(name: "` + name + `", kind: MOVIES) { id } }`); !strings.HasPrefix(got, "{") {
			t.Fatal(got)
		}
	}
	places := func(ids string) string {
		t.Helper()
		var a struct{ TitlesFingerprint string }
		if err := json.Unmarshal([]byte(f.ask(`{ titlesFingerprint(itemIds: [`+ids+`]) }`)), &a); err != nil || len(a.TitlesFingerprint) != 32 {
			t.Fatalf("where %s are: %q %v", ids, a.TitlesFingerprint, err)
		}
		return a.TitlesFingerprint
	}
	const both = `"m1", "m2"`
	was := places(both)
	if places(`"m2", "m1", "m2"`) != was {
		t.Error("the order of the ids, or one named twice, is a difference")
	}
	if places(`"m1"`) == was {
		t.Error("one title and two have one fingerprint")
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET title = 'Another', library_id = CASE id WHEN 'm3' THEN 'old' ELSE library_id END`)
	if places(both) != was {
		t.Error("a title's name, or another title moved, is a difference")
	}
	move := func(places string) string {
		return `mutation { moveTitles(itemIds: [` + both + `], library: "kids", titlesFingerprint: "` + places + `") }`
	}
	const moved = "TITLES_CHANGED These titles were moved meanwhile. Nothing was changed now. Look at them again."
	in := func(library string, want int) {
		t.Helper()
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = $1`, library); n != want {
			t.Errorf("%d titles are in %s, want %d", n, library, want)
		}
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET library_id = 'old' WHERE id = 'm2'`)
	f.want(t, move(was), moved)
	in("kids", 0)
	was = places(both)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_items WHERE id = 'm2'`)
	f.want(t, move(was), moved)
	f.want(t, move(places(both)), "NOT_FOUND unknown item: m2")
	in("kids", 0)
	f.want(t, `mutation { moveTitles(itemIds: ["m1", "m3"], library: "kids", titlesFingerprint: "`+places(`"m3", "m1"`)+`") }`, `{"moveTitles":2}`)
	in("kids", 2)
	// One that is empty is not one left out: it fits no titles.
	f.want(t, `mutation { moveTitles(itemIds: ["m1"], library: "old", titlesFingerprint: "") }`, moved)
	in("old", 0)
	f.want(t, `mutation { moveTitles(itemIds: ["m1"], library: "old", titlesFingerprint: null) }`, `{"moveTitles":1}`)
	// All of them gone.
	was = places(`"m1", "m3"`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_items`)
	f.want(t, `mutation { moveTitles(itemIds: ["m1", "m3"], library: "kids", titlesFingerprint: "`+was+`") }`, moved)
}

// A move waits for a writer of its titles that has not committed yet, and is
// refused for what that one did.
func TestAMoveWaitsForAWriterOfItsTitles(t *testing.T) {
	for _, what := range []string{
		`UPDATE com_nalet_katalog_items SET library_id = 'old' WHERE id = 'm1'`,
		`DELETE FROM com_nalet_katalog_items WHERE id = 'm1'`,
	} {
		f := newFoldersAPI(t)
		withItemView(t, f.st)
		storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
		for _, name := range []string{"Kids", "Old"} {
			if got := f.ask(`mutation { createLibrary(name: "` + name + `", kind: MOVIES) { id } }`); !strings.HasPrefix(got, "{") {
				t.Fatal(got)
			}
		}
		var a struct{ TitlesFingerprint string }
		if err := json.Unmarshal([]byte(f.ask(`{ titlesFingerprint(itemIds: ["m1"]) }`)), &a); err != nil {
			t.Fatal(err)
		}
		tx, err := f.st.Pool().Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(t.Context(), what); err != nil {
			t.Fatal(err)
		}
		done := make(chan string, 1)
		go func() {
			done <- f.ask(`mutation { moveTitles(itemIds: ["m1"], library: "kids", titlesFingerprint: "` + a.TitlesFingerprint + `") }`)
		}()
		select {
		case got := <-done:
			t.Fatalf("%s: the move did not wait: %s", what, got)
		case <-time.After(700 * time.Millisecond):
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-done; !strings.HasPrefix(got, "TITLES_CHANGED ") {
			t.Errorf("%s: the move after it: %s", what, got)
		}
	}
}

// An episode without its series is not counted as a title, and keeps its
// library from being deleted: both say so, and it moves with the deletion.
func TestALibraryOfAnEpisodeAloneIsNotEmpty(t *testing.T) {
	f := newFoldersAPI(t)
	withItemView(t, f.st)
	storetest.AddItem(t, f.st, "e1", "episode", "One", "")
	if got := f.ask(`mutation { createLibrary(name: "Kids", kind: SHOWS) { id } }`); !strings.HasPrefix(got, "{") {
		t.Fatal(got)
	}
	const loose = "This library still holds seasons or episodes without their series. Name another library of its kind that they move to."
	for _, to := range []string{`null`, `"shows"`} {
		f.want(t, `{ library(id: "shows") { titles deletion(moveTitlesTo: `+to+`) { canDelete reason } } }`,
			`{"library":{"titles":0,"deletion":{"canDelete":false,"reason":"`+loose+`"}}}`)
		f.want(t, `mutation { deleteLibrary(id: "shows", moveTitlesTo: `+to+`) }`, "LIBRARY_NOT_EMPTY "+loose)
	}
	f.want(t, `{ library(id: "shows") { deletion(moveTitlesTo: "kids") { canDelete } } }`, `{"library":{"deletion":{"canDelete":true}}}`)
	f.want(t, `mutation { deleteLibrary(id: "shows", moveTitlesTo: "kids") }`, `{"deleteLibrary":true}`)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'e1' AND library_id = 'kids'`); n != 1 {
		t.Error("the episode did not move")
	}
}

// What a library says of its deletion is what deleteLibrary does.
func TestALibrarySaysWhetherItCanBeDeleted(t *testing.T) {
	f := newFoldersAPI(t)
	withItemView(t, f.st)
	storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
	for _, name := range []string{"Kids", "Old"} {
		if got := f.ask(`mutation { createLibrary(name: "` + name + `", kind: MOVIES) { id } }`); !strings.HasPrefix(got, "{") {
			t.Fatal(got)
		}
	}
	const (
		holds  = "This library still holds titles. Move them to another library of its kind first."
		itself = "A library's titles can't move to the library itself. Choose another one of its kind."
		kind   = "Movies go into a movies library, and shows into a shows library."
	)
	state := func() string { return f.ask(`{ libraries { id titles folderNames } }`) }
	for _, c := range []struct{ id, to, code, reason string }{
		{"movies", ``, "LIBRARY_NOT_EMPTY", holds},
		{"movies", `null`, "LIBRARY_NOT_EMPTY", holds},
		{"movies", `"movies"`, "LIBRARY_NOT_EMPTY", holds},
		{"movies", `"shows"`, "LIBRARY_KIND", kind},
		{"movies", `"nothing"`, "NOT_FOUND", "unknown library: nothing"},
		{"movies", `""`, "NOT_FOUND", "unknown library: "},
		{"kids", `"kids"`, "LIBRARY_ITSELF", itself},
		{"kids", `"shows"`, "LIBRARY_KIND", kind},
		{"kids", `"nothing"`, "NOT_FOUND", "unknown library: nothing"},
	} {
		asks, does := "", ""
		if c.to != "" {
			asks, does = `(moveTitlesTo: `+c.to+`)`, `, moveTitlesTo: `+c.to
		}
		f.want(t, `{ library(id: "`+c.id+`") { deletion`+asks+` { canDelete reason freesDefaultFolder to { id } } } }`,
			`{"library":{"deletion":{"canDelete":false,"reason":"`+c.reason+`","freesDefaultFolder":false,"to":null}}}`)
		before := state()
		f.want(t, `mutation { deleteLibrary(id: "`+c.id+`"`+does+`) }`, c.code+" "+c.reason)
		if now := state(); now != before {
			t.Errorf("%s into %s was refused and changed something: %s", c.id, c.to, now)
		}
	}
	for _, c := range []struct{ id, to, says string }{
		{"old", ``, `"freesDefaultFolder":false,"to":null`},
		{"movies", `(moveTitlesTo: "kids")`, `"freesDefaultFolder":false,"to":{"id":"kids"}`},
		{"shows", ``, `"freesDefaultFolder":true,"to":null`},
	} {
		f.want(t, `{ library(id: "`+c.id+`") { deletion`+c.to+` { canDelete reason freesDefaultFolder to { id } } } }`,
			`{"library":{"deletion":{"canDelete":true,"reason":null,`+c.says+`}}}`)
		if c.to != "" {
			c.to = `, moveTitlesTo: "kids"`
		}
		f.want(t, `mutation { deleteLibrary(id: "`+c.id+`"`+c.to+`) }`, `{"deleteLibrary":true}`)
	}
}

// The catalog says how many libraries it has, and which its default folder is
// before any library has it.
func TestTheCatalogWithoutALibraryNamesItsDefaultFolder(t *testing.T) {
	f := newFoldersAPI(t)
	f.want(t, `{ libraryCount defaultFolder }`, `{"libraryCount":2,"defaultFolder":"media:/media"}`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraries`)
	f.want(t, `{ libraryCount defaultFolder libraries { id } }`, `{"libraryCount":0,"defaultFolder":"media:/media","libraries":[]}`)
}
