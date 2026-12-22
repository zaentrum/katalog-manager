package graph

import (
	"encoding/json"
	"strings"
	"testing"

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
	f.want(t, `{ library(id: "kids") { folderNames folder(folder: "`+folder.Library.Folder.ID+`") { name } none: folder(folder: "archive:/kids") { id } } }`,
		`{"library":{"folderNames":["archive:/old"],"folder":{"name":"archive:/old"},"none":null}}`)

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

	f.want(t, `mutation { addLibraryFolder(library: "kids", volume: "archive", path: "/kids", fingerprint: "`+kids+`") { folderNames } }`,
		`{"addLibraryFolder":{"folderNames":["archive:/kids","archive:/old"]}}`)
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
		SELECT 'm' || n, 'movie', 'Film ' || n, now() FROM generate_series(1, 260) n`)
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
