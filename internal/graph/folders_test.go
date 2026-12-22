package graph

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: the API of the folders of a library.

// foldersAPI is the API of an admin over a catalog that has its first
// libraries, with a real media volume and the further volume archive. ask
// answers the data of a query, or "CODE sentence".
type foldersAPI struct {
	st  *store.Store
	sc  *fakeScanner
	top string
	ask func(query string) string
}

func newFoldersAPI(t *testing.T, dirs ...string) *foldersAPI {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range append([]string{"share/media", "share/packages"}, dirs...) {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := &foldersAPI{st: storetest.Open(t), sc: &fakeScanner{}, top: top}
	cfg := testConfig
	cfg.Share, cfg.NFSRoot, cfg.PackagesRoot = top+"/share", top+"/share/media", top+"/share/packages"
	cfg.LibraryVolumes = map[string]string{"archive": top + "/archive"}
	schema := MustSchema(NewResolver(f.st, cfg, Services{Scanner: f.sc}))
	f.ask = func(query string) string {
		resp := schema.Exec(as(admin), query, "", nil)
		if len(resp.Errors) == 0 {
			return string(resp.Data)
		}
		code, _ := resp.Errors[0].Extensions["code"].(string)
		return code + " " + resp.Errors[0].Message
	}
	for _, kind := range []string{"movies", "shows"} {
		if _, err := f.st.FirstLibrary(context.Background(), kind); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *foldersAPI) want(t *testing.T, query, want string) {
	t.Helper()
	if got := f.ask(query); got != want {
		t.Errorf("%s\n got  %s\n want %s", query, got, want)
	}
}

// tree is every path under the volumes.
func (f *foldersAPI) tree(t *testing.T) string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(f.top, func(path string, _ fs.DirEntry, err error) error {
		out = append(out, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// An admin chooses a folder, adds it and takes it out: a scan of the library
// starts each time one is added, and nothing on the volumes changes.
func TestLC5AnAdminAddsAFolderAndTakesItOut(t *testing.T) {
	f := newFoldersAPI(t, "archive/films/new", "archive/kids")
	storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
		VALUES ('a-m1', 'm1', $1, true, 'primary')`, f.top+"/archive/films/A Film.mkv")
	if err := os.WriteFile(f.top+"/archive/films/A Film.mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	disk := f.tree(t)

	f.want(t, `mutation { createLibrary(name: "Old films", kind: MOVIES, volume: "archive", path: "/films") {
			id titles folders { name volume path isDefault titles reachable unreachableSince unreachableReason } } }`,
		`{"createLibrary":{"id":"old-films","titles":0,"folders":[{"name":"archive:/films","volume":"archive","path":"/films",`+
			`"isDefault":false,"titles":0,"reachable":null,"unreachableSince":null,"unreachableReason":null}]}}`)
	f.want(t, `{ folderChoices(volume: "archive", forLibrary: "movies") { folders { name volume path canAdd code reason } more above { name } } }`,
		`{"folderChoices":{"folders":[{"name":"films","volume":"archive","path":"/films","canAdd":false,"code":"FOLDER_TAKEN",`+
			`"reason":"This folder is already in a library."},{"name":"kids","volume":"archive","path":"/kids","canAdd":true,"code":null,"reason":null}],`+
			`"more":0,"above":[]}}`)
	f.want(t, `{ folderChoices(volume: "archive", path: "/films") { folders { name reason } above { name path canAdd } } }`,
		`{"folderChoices":{"folders":[{"name":"new","reason":"This folder holds, or lies inside, a folder of the library “Old films”. Choose a folder beside it."}],`+
			`"above":[{"name":"archive","path":"/","canAdd":false}]}}`)
	f.want(t, `{ folderChoices { folders { name path canAdd } } }`,
		`{"folderChoices":{"folders":[{"name":"archive","path":"/","canAdd":false},{"name":"media","path":"/","canAdd":false}]}}`)

	f.want(t, `mutation { addLibraryFolder(library: "old-films", volume: "archive", path: "/kids") { folders { name } } }`,
		`{"addLibraryFolder":{"folders":[{"name":"archive:/films"},{"name":"archive:/kids"}]}}`)
	if want := []string{"library old-films", "library old-films"}; !slices.Equal(f.sc.sources, want) {
		t.Errorf("the scans started: %v, want %v", f.sc.sources, want)
	}

	var id string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_libraryfolders WHERE path = '/films'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.want(t, `mutation { removeLibraryFolder(library: "old-films", folder: "`+id+`") { folders { name } } }`,
		`{"removeLibraryFolder":{"folders":[{"name":"archive:/kids"}]}}`)
	f.want(t, `mutation { addLibraryFolder(library: "old-films", volume: "archive", path: "/films", moveTitles: true) { titles } }`,
		`{"addLibraryFolder":{"titles":1}}`)
	if f.tree(t) != disk {
		t.Errorf("the volumes changed:\n%s\nwere\n%s", f.tree(t), disk)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders WHERE createdby = 'admin-1'`); n != 2 {
		t.Errorf("%d folders say who added them, want 2", n)
	}
}

// A folder inside the default folder says so before it is taken out: a scan of
// the first libraries takes its files then. It says it by where it lies, also
// where the default folder is reached by a link, and is named by the default
// folder's path.
func TestLC5AFolderInsideTheDefaultFolderSaysSo(t *testing.T) {
	f := newFoldersAPI(t, "share/disk1/media/kids", "share/disk1/media/old", "archive/films")
	if err := os.Symlink(f.top+"/share/disk1", f.top+"/share/data"); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig
	cfg.Share, cfg.NFSRoot, cfg.PackagesRoot = f.top+"/share", f.top+"/share/data/media", f.top+"/share/packages"
	cfg.LibraryVolumes = map[string]string{"archive": f.top + "/archive"}
	schema := MustSchema(NewResolver(f.st, cfg, Services{Scanner: f.sc}))
	f.ask = func(query string) string {
		resp := schema.Exec(as(admin), query, "", nil)
		if len(resp.Errors) > 0 {
			t.Fatal(resp.Errors)
		}
		return string(resp.Data)
	}
	f.want(t, `mutation { createLibrary(name: "Kids", kind: MOVIES, volume: "media", path: "/disk1/media/kids") { id } }`,
		`{"createLibrary":{"id":"kids"}}`)
	f.want(t, `mutation { addLibraryFolder(library: "kids", volume: "archive", path: "/films") { id } }`, `{"addLibraryFolder":{"id":"kids"}}`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('old', 'kids', 'media', '/disk1/media/old')`)
	storetest.AddItem(t, f.st, "m1", "movie", "A Film", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 'm1'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
		VALUES ('a-m1', 'm1', $1, true, 'primary')`, f.top+"/share/data/media/old/A Film.mkv")
	f.want(t, `{ library(id: "kids") { folders { name insideDefault titles } } }`,
		`{"library":{"folders":[{"name":"archive:/films","insideDefault":false,"titles":0},{"name":"media:/data/media/kids","insideDefault":true,"titles":0},`+
			`{"name":"media:/disk1/media/old","insideDefault":true,"titles":1}]}}`)
	f.want(t, `{ library(id: "movies") { folders { isDefault insideDefault } } }`,
		`{"library":{"folders":[{"isDefault":true,"insideDefault":false}]}}`)

	// Another volume leads to the default folder too: a link does, and where
	// this machine has the disk mounted twice a path no link joins to it. The
	// folder is kept by the default folder's volume, and one kept by the other
	// says that it lies inside all the same.
	if err := os.Symlink(f.top+"/share", f.top+"/again"); err != nil {
		t.Fatal(err)
	}
	again := []string{f.top + "/again"}
	if twice := storetest.MountedTwice(t, f.top+"/share"); twice != "" {
		again = append(again, twice)
	}
	for _, at := range again {
		cfg.LibraryVolumes = map[string]string{"again": at}
		schema = MustSchema(NewResolver(f.st, cfg, Services{Scanner: f.sc}))
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE library_id = 'kids'`)
		f.want(t, `mutation { addLibraryFolder(library: "kids", volume: "again", path: "/disk1/media/kids") { folders { name insideDefault } } }`,
			`{"addLibraryFolder":{"folders":[{"name":"media:/data/media/kids","insideDefault":true}]}}`)
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_libraryfolders SET volume = 'again', path = '/disk1/media/kids' WHERE library_id = 'kids'`)
		f.want(t, `{ library(id: "kids") { folders { name insideDefault } } }`,
			`{"library":{"folders":[{"name":"again:/disk1/media/kids","insideDefault":true}]}}`)
	}
}

// Where another library's folder can't be read the sentence says that, and not
// that one lies inside the other, which nobody knows.
func TestLC5AFolderIsRefusedAsAnotherCantBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	f := newFoldersAPI(t, "archive/shut/films", "archive/free")
	f.want(t, `mutation { createLibrary(name: "Kids", kind: MOVIES, volume: "archive", path: "/shut/films") { id } }`, `{"createLibrary":{"id":"kids"}}`)
	shut := f.top + "/archive/shut"
	t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	const says = "A folder of the library “Kids” can't be read, so this folder can't be compared with it. Try again once that folder can be read."
	f.want(t, `mutation { addLibraryFolder(library: "movies", volume: "archive", path: "/free") { id } }`, "FOLDER_NESTED "+says)
	f.want(t, `{ folderChoices(volume: "archive", path: "/free") { above { name reason } } }`,
		`{"folderChoices":{"above":[{"name":"archive","reason":"This folder holds, or lies inside, a folder of the library “Kids”. Choose a folder beside it."}]}}`)
	f.want(t, `{ folderChoices(volume: "archive", forLibrary: "movies") { folders { name code reason } } }`,
		`{"folderChoices":{"folders":[{"name":"free","code":"FOLDER_NESTED","reason":"`+says+`"},`+
			`{"name":"shut","code":"FOLDER_NOT_FOUND","reason":"This folder isn't there. Choose another one."}]}}`)
}

// Each refusal has its code and its sentence, starts no scan and makes no
// library.
func TestLC5AFolderIsRefusedWithASentence(t *testing.T) {
	f := newFoldersAPI(t, "archive/films/new", "share/more")
	if err := os.Symlink(f.top, f.top+"/archive/out"); err != nil {
		t.Fatal(err)
	}
	f.want(t, `mutation { createLibrary(name: "Kids", kind: MOVIES, volume: "archive", path: "/films") { id } }`, `{"createLibrary":{"id":"kids"}}`)
	f.sc.sources = nil
	add := func(volume, path string) string {
		return `addLibraryFolder(library: "movies", volume: "` + volume + `", path: "` + path + `") { id }`
	}
	var first string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_libraryfolders WHERE library_id = 'movies'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{`addLibraryFolder(library: "none", volume: "archive", path: "/films") { id }`, "NOT_FOUND unknown library: none"},
		{add("tapes", "/films"), "VOLUME_UNKNOWN No volume with this name is mounted."},
		{add("archive", "/none"), "FOLDER_NOT_FOUND This folder isn't there. Choose another one."},
		{add("archive", "/films"), "FOLDER_TAKEN This folder is already in a library."},
		{add("archive", "/films/new"), "FOLDER_NESTED This folder holds, or lies inside, a folder of the library “Kids”. Choose a folder beside it."},
		{add("media", "/packages"), "FOLDER_RESERVED The platform keeps its own files here. Choose a folder that holds only movies or shows."},
		{add("archive", "/out"), "FOLDER_OUTSIDE This folder leads out of its volume. Choose a folder inside the volume."},
		{`createLibrary(name: "New", kind: MOVIES, volume: "archive", path: "/none") { id }`, "FOLDER_NOT_FOUND This folder isn't there. Choose another one."},
		{`createLibrary(name: "New", kind: MOVIES, path: "/films") { id }`, "VOLUME_UNKNOWN No volume with this name is mounted."},
		{`createLibrary(name: "New", kind: MOVIES, volume: "media") { id }`, "FOLDER_RESERVED The platform keeps its own files here. Choose a folder that holds only movies or shows."},
		{`createLibrary(name: "kids", kind: MOVIES, volume: "tapes", path: "/") { id }`, "LIBRARY_NAME_TAKEN A library with this name already exists. Choose another name."},
		{`removeLibraryFolder(library: "movies", folder: "` + first + `") { id }`,
			"FOLDER_DEFAULT A first library keeps the default folder. Delete the library instead, once it is empty."},
		{`removeLibraryFolder(library: "movies", folder: "none") { id }`, "NOT_FOUND unknown folder of the library movies: none"},
	} {
		f.want(t, `mutation { `+c[0]+` }`, c[1])
	}
	for _, c := range [][2]string{
		{`folderChoices(forLibrary: "none")`, "NOT_FOUND unknown library: none"},
		{`folderChoices(volume: "tapes")`, "VOLUME_UNKNOWN No volume with this name is mounted."},
		{`folderChoices(volume: "archive", path: "/out")`, "FOLDER_NOT_FOUND This folder isn't there. Choose another one."},
	} {
		f.want(t, `{ `+c[0]+` { more } }`, c[1])
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		SELECT 'f' || n, 'movies', 'gone', '/f' || n FROM generate_series(1, 19) n`)
	f.want(t, `mutation { `+add("media", "/more")+` }`, "FOLDER_LIMIT A library has 20 folders at most.")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	f.want(t, `mutation { `+add("media", "/more")+` }`,
		"FOLDER_ARRIVALS With the library layout, files arrive in one folder. Choose a folder inside it.")
	if len(f.sc.sources) != 0 {
		t.Errorf("a refusal started a scan: %v", f.sc.sources)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraries`); n != 3 {
		t.Errorf("%d libraries, want 3", n)
	}
}

// The layout does not change to v2 while a library has a folder outside the
// default folder. When it changes, either way and however the setting is
// written, the folders inside the default folder are those of the same paths
// inside the other one.
func TestLC5TheFoldersGoWithTheLayout(t *testing.T) {
	f := newFoldersAPI(t, "archive/films", "share/media/kids/new", "share/media/tv")
	for _, folder := range [][3]string{{"f-kids", "media", "/media/kids/new"}, {"f-tv", "media", "/media/tv"}, {"f-films", "archive", "/films"},
		{"f-gone", "gone", "/old"}} {
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path, reachable) VALUES ($1, 'movies', $2, $3, true)`,
			folder[0], folder[1], folder[2])
	}
	folders := func() string {
		var out string
		if err := f.st.Pool().QueryRow(context.Background(), `SELECT string_agg(concat_ws(' ', id, volume || ':' || path, reachable), ', ' ORDER BY id)
			FROM com_nalet_katalog_libraryfolders WHERE NOT isdefault`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := folders()
	create := `mutation { createSetting(key: "library.layout", valueText: "v2") { valueText } }`
	f.want(t, create, "LAYOUT_FOLDERS The library layout takes files from the arrivals folder alone. "+
		"Take these folders out of their libraries first: “archive:/films”, “gone:/old”.")
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_settings WHERE key = 'library.layout'`); n != 0 || folders() != before {
		t.Fatalf("a refused change wrote %d settings; the folders: %s", n, folders())
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE id IN ('f-films', 'f-gone')`)
	legacy, v2 := "f-kids media:/media/kids/new, f-tv media:/media/tv", "f-kids media:/.work/incoming/kids/new, f-tv media:/.work/incoming/tv"
	f.want(t, create, `{"createSetting":{"valueText":"v2"}}`)
	if got := folders(); got != v2 {
		t.Errorf("with v2: %s", got)
	}
	f.want(t, `{ library(id: "movies") { folders { name } } }`, `{"library":{"folders":[{"name":"media:/.work/incoming"},`+
		`{"name":"media:/.work/incoming/kids/new"},{"name":"media:/.work/incoming/tv"}]}}`)
	var id string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_settings WHERE key = 'library.layout'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(id)
	for _, c := range [][2]string{
		{`updateSetting(id: ` + string(raw) + `, description: "the layout") { valueText }`, v2},
		{`updateSetting(id: ` + string(raw) + `, valueText: "V2") { valueText }`, v2},
		{`updateSetting(id: ` + string(raw) + `, valueText: "legacy") { valueText }`, legacy},
		{`updateSetting(id: ` + string(raw) + `, valueText: "v2") { valueText }`, v2},
		{`deleteSetting(id: ` + string(raw) + `)`, legacy},
	} {
		if got := f.ask(`mutation { ` + c[0] + ` }`); !strings.HasPrefix(got, "{") {
			t.Fatalf("%s: %s", c[0], got)
		}
		if got := folders(); got != c[1] {
			t.Errorf("%s: %s, want %s", c[0], got, c[1])
		}
	}
}
