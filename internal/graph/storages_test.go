package graph

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/querylimit"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// storagesAPI is the API over a catalog of the layout v2, with the second
// storage fast where second says so.
type storagesAPI struct {
	st     *store.Store
	schema *graphql.Schema
	two    *storagetest.Two
	media  string
}

func newStoragesAPI(t *testing.T, second bool) *storagesAPI {
	t.Helper()
	dir := t.TempDir()
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	cfg := testConfig
	cfg.Share, cfg.LibraryRoot, cfg.WorkRoot, cfg.ArrivalsRoot, cfg.ExtrasRoot = dir+"/media", "", "", "", ""
	cfg.Storages = &storage.Set{}
	f := &storagesAPI{st: st, media: cfg.Share}
	if second {
		f.two = storagetest.New(t, st, &cfg, dir+"/fast")
	}
	f.schema = MustSchema(NewResolver(st, cfg, Services{Storages: storageops.New(st, cfg), Scanner: &fakeScanner{}}))
	return f
}

// as answers the data of a query of the caller's, or "CODE sentence".
func (f *storagesAPI) as(ctx context.Context, query string, vars map[string]any) string {
	resp := f.schema.Exec(ctx, query, "", vars)
	if len(resp.Errors) == 0 {
		return string(resp.Data)
	}
	code, _ := resp.Errors[0].Extensions["code"].(string)
	return strings.TrimSpace(code + " " + resp.Errors[0].Message)
}

func (f *storagesAPI) want(t *testing.T, query, want string) {
	t.Helper()
	if got := f.as(as(admin), query, nil); got != want {
		t.Errorf("%s\n got  %s\n want %s", query, got, want)
	}
}

const storageFields = `name newTitles leaveFree whenFull state sizeBytes freeBytes promisedBytes movies series episodes titles`

func TestL_C20_TheStoragesAreAnswered(t *testing.T) {
	f := newStoragesAPI(t, true)
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	storetest.AddItem(t, f.st, "s1", "series", "Pioneer One", "")
	storetest.AddItem(t, f.st, "e1", "episode", "Earthfall", "s1")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = 'e1'`, storagetest.FastID)
	f.two.Room(f.two.Fast, 1000, 80)
	f.want(t, `{ storages { `+storageFields+` } }`,
		`{"storages":[{"name":"media","newTitles":true,"leaveFree":1,"whenFull":"wait","state":"CONNECTED","sizeBytes":1073741824000,`+
			`"freeBytes":536870912000,"promisedBytes":0,"movies":1,"series":1,"episodes":0,"titles":2},`+
			`{"name":"fast","newTitles":false,"leaveFree":5,"whenFull":"wait","state":"NEARLY_FULL","sizeBytes":1000,"freeBytes":80,`+
			`"promisedBytes":0,"movies":0,"series":0,"episodes":1,"titles":1}]}`)
	for id, on := range map[string]string{"m1": "media", "s1": "media", "e1": "fast"} {
		f.want(t, `{ items(ids: ["`+id+`"]) { id storage } }`, `{"items":[{"id":"`+id+`","storage":"`+on+`"}]}`)
	}
	defer f.two.Stall(f.two.Fast)()
	f.want(t, `{ storage(name: "fast") { state freeBytes } }`, `{"storage":{"state":"AWAY","freeBytes":80}}`)
	f.want(t, `{ storage(name: "none") { state } }`, `{"storage":null}`)
}

// With one storage the catalog says its room and its titles, and nothing of
// storages.
func TestL_C20_OneStorageIsAnsweredWithoutFields(t *testing.T) {
	f := newStoragesAPI(t, false)
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	f.want(t, `{ storages { name newTitles leaveFree whenFull state since promisedBytes titles } item(id: "m1") { storage } }`,
		`{"storages":[{"name":"media","newTitles":null,"leaveFree":null,"whenFull":null,"state":null,"since":null,"promisedBytes":null,`+
			`"titles":1}],"item":{"storage":null}}`)
	f.want(t, `mutation { updateStorage(name: "media", leaveFree: 3) { name } }`, "NOT_FOUND unknown storage: media")
	f.want(t, `mutation { addStorage(volume: "none") { name } }`,
		"VOLUME_UNKNOWN No volume with this name is mounted.")
}

// The titles of a further storage are kept by the layout v2 alone: it stays
// while there is one.
func TestL_C20_TheLayoutStaysWhileThereAreSeveralStorages(t *testing.T) {
	f := newStoragesAPI(t, true)
	legacy := `mutation { updateSetting(id: "l", valueText: "legacy") { valueText } }`
	f.want(t, legacy, "LAYOUT_LEGACY Storages need the library layout v2.")
	f.want(t, `mutation { removeStorage(name: "fast") }`, `{"removeStorage":true}`)
	f.want(t, legacy, `{"updateSetting":{"valueText":"legacy"}}`)
}

func TestL_C20_AStorageIsChangedAndTakenOut(t *testing.T) {
	f := newStoragesAPI(t, true)
	f.want(t, `mutation { updateStorage(name: "fast", newTitles: true, leaveFree: 7, whenFull: "media") { newTitles leaveFree whenFull } }`,
		`{"updateStorage":{"newTitles":true,"leaveFree":7,"whenFull":"media"}}`)
	f.want(t, `mutation { updateStorage(name: "fast", newTitles: false) { name } }`,
		"BAD_INPUT newTitles is true alone: give the new titles to another storage.")
	f.want(t, `mutation { updateStorage(name: "fast", leaveFree: 51) { name } }`, "BAD_INPUT leaveFree is a number from 1 to 50, in per cent.")
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, storagetest.FastID)
	f.want(t, `mutation { removeStorage(name: "fast") }`, "STORAGE_HOLDS_TITLES 1 title lies on this storage.")
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_items`)
	back := f.two.Stall(f.two.Fast)
	f.want(t, `mutation { removeStorage(name: "fast") }`, "STORAGE_AWAY The storage “fast” is away. Nothing was changed.")
	back()
	f.two.Ask(t)
	f.want(t, `mutation { removeStorage(name: "fast") }`, `{"removeStorage":true}`)
}

// The arrivals of a further storage are a part of the default folder: a folder
// inside them can be a library's, themselves can't, and neither can while the
// storage is away.
func TestL_C20_AFoldersPlaceOnAFurtherStorage(t *testing.T) {
	f := newStoragesAPI(t, true)
	if err := os.MkdirAll(f.two.Fast+"/.work/incoming/kids", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	choice := func(path string) string {
		return f.as(as(admin), `mutation { addLibraryFolder(library: "movies", volume: "fast", path: "`+path+`") { id } }`, nil)
	}
	back := f.two.Stall(f.two.Fast)
	if got := choice("/.work/incoming/kids"); !strings.HasPrefix(got, "FOLDER_NOT_FOUND ") {
		t.Errorf("a folder of a storage that is away: %s", got)
	}
	back()
	f.two.Ask(t)
	for path, want := range map[string]string{"/.work/incoming": "FOLDER_RESERVED ", "/movies": "FOLDER_ARRIVALS ",
		"/.work/incoming/kids": `{"addLibraryFolder":{"id":"movies"}}`} {
		if got := choice(path); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}

// Whoever hands files over asks where they go, with the values written into the
// query or as variables: neither names a type of the schema's.
func TestL_C21_AnAddonAsksForAPlace(t *testing.T) {
	f := newStoragesAPI(t, true)
	f.want(t, `mutation { updateStorage(name: "fast", newTitles: true) { name } }`, `{"updateStorage":{"name":"fast"}}`)
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	hands := as(addon)
	place := func(query string, vars map[string]any) (p struct{ ID, Storage, Folder, Waits *string }) {
		t.Helper()
		got := f.as(hands, query, vars)
		var a struct {
			TakePlace struct{ ID, Storage, Folder, Waits *string } `json:"takePlace"`
		}
		if err := json.Unmarshal([]byte(got), &a); err != nil {
			t.Fatalf("%s: %s", query, got)
		}
		return a.TakePlace
	}
	p := place(`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 123) { id storage folder waits } }`, nil)
	if p.ID == nil || p.Waits != nil || *p.Storage != "fast" || *p.Folder != f.two.Fast+"/.work/incoming" {
		t.Errorf("a new film goes to %+v", p)
	}
	again := place(`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 123, renew: "`+*p.ID+`") { id } }`, nil)
	if again.ID == nil || *again.ID != *p.ID {
		t.Errorf("the place renewed is %v", again.ID)
	}
	p = place(`mutation { takePlace(itemId: "m1", use: REPLACE, bytes: 8589934592.0) { id storage folder waits } }`, nil)
	if p.ID == nil || *p.Storage != "media" || *p.Folder != f.media+"/.work/replace" {
		t.Errorf("a file for a title goes to %+v", p)
	}
	// More than 2 GiB, as the endpoint takes it: written into the query as a whole
	// number, and in a variable.
	for name, body := range map[string]string{
		"written in": `{"query": "mutation { takePlace(kind: MOVIE, use: NEW, bytes: 3221225472) { storage waits } }"}`,
		"a variable": `{"query": "mutation P($n: Float!) { takePlace(kind: MOVIE, use: NEW, bytes: $n) { storage waits } }", "variables": {"n": 3221225472}}`,
	} {
		w := httptest.NewRecorder()
		h := &querylimit.Handler{Schema: f.schema, Limits: querylimit.Default}
		h.ServeHTTP(w, httptest.NewRequestWithContext(hands, http.MethodPost, "/query", strings.NewReader(body)))
		if got := strings.TrimSpace(w.Body.String()); got != `{"data":{"takePlace":{"storage":"fast","waits":null}}}` {
			t.Errorf("3 GiB, %s: %s", name, got)
		}
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_storageplaces WHERE bytes = 3 * 3221225472`); n != 1 {
		t.Errorf("3 GiB asked for twice are promised %d times", n)
	}
	for _, n := range []float64{-1, 1 << 61, 1e40} {
		if got := f.as(hands, `mutation P($n: Float!) { takePlace(kind: MOVIE, use: NEW, bytes: $n) { id } }`,
			map[string]any{"n": n}); !strings.HasPrefix(got, "BAD_INPUT") {
			t.Errorf("%g bytes: %s", n, got)
		}
	}
	p = place(`mutation Place($n: Float!) { takePlace(kind: EPISODE, use: NEW, bytes: $n) { id storage folder waits } }`,
		map[string]any{"n": float64(900 * storagetest.GB)})
	if p.ID != nil || p.Folder != nil || p.Waits == nil || *p.Waits != "NO_ROOM" || *p.Storage != "fast" {
		t.Errorf("more than there is room for is %+v", p)
	}
	back := f.two.Stall(f.two.Fast)
	p = place(`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 1) { storage folder waits } }`, nil)
	if p.Waits == nil || *p.Waits != "STORAGE_AWAY" || p.Folder != nil {
		t.Errorf("while it does not answer it is %+v", p)
	}
	back()
	if got := f.as(hands, `mutation { takePlace(itemId: "none", use: NEW, bytes: 1) { id } }`, nil); got != "NOT_FOUND unknown item: none" {
		t.Errorf("a title there is not: %s", got)
	}
	// Changing storages is an admin's.
	for _, q := range []string{`{ storages { name } }`, `{ storage(name: "fast") { name } }`,
		`mutation { addStorage(volume: "x") { name } }`, `mutation { updateStorage(name: "fast", leaveFree: 3) { name } }`,
		`mutation { removeStorage(name: "fast") }`} {
		if got := f.as(hands, q, nil); !strings.HasPrefix(got, "FORBIDDEN") {
			t.Errorf("an addon asks %s: %s", q, got)
		}
	}
	one := newStoragesAPI(t, false)
	if got := one.as(hands, `mutation { takePlace(kind: MOVIE, use: NEW, bytes: 1) { id storage folder waits } }`, nil); got !=
		`{"takePlace":{"id":null,"storage":null,"folder":"`+one.media+`/.work/incoming","waits":null}}` {
		t.Errorf("with one storage: %s", got)
	}
}

// takePlace says the folder by its name too, whoever asks, so that who mounts
// the storages elsewhere finds its own place of it; asked for names, folder is
// that name. While a file waits, and where the volumes give no names, there is
// none.
func TestL_C41_APlaceSaysItsFolderByName(t *testing.T) {
	f := newStoragesAPI(t, true)
	storetest.AddItem(t, f.st, "m2", "movie", "Sintel", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = 'm2'`, storagetest.FastID)
	hands := as(addon)
	cfg := testConfig
	cfg.Share, cfg.LibraryVolumes = f.media, map[string]string{"fast": f.two.Fast}
	named, err := filenames.Asked(hands, cfg)
	if err != nil {
		t.Fatal(err)
	}
	const fields = `{ storage folder folderName waits }`
	for _, c := range []struct{ asks, storage, folder, name string }{
		{`kind: MOVIE, use: NEW`, "media", f.media + "/.work/incoming", "media:/.work/incoming"},
		{`itemId: "m2", use: NEW`, "fast", f.two.Fast + "/.work/incoming", "fast:/.work/incoming"},
		{`itemId: "m2", use: REPLACE`, "fast", f.two.Fast + "/.work/replace", "fast:/.work/replace"},
		{`itemId: "m2", use: EXTRA`, "fast", f.two.Fast + "/.work/extras", "fast:/.work/extras"},
	} {
		q := `mutation { takePlace(` + c.asks + `, bytes: 1) ` + fields + ` }`
		said := `{"takePlace":{"storage":"` + c.storage + `","folder":"` + c.folder + `","folderName":"` + c.name + `","waits":null}}`
		if got := f.as(hands, q, nil); got != said {
			t.Errorf("%s\n got  %s\n want %s", c.asks, got, said)
		}
		said = strings.Replace(said, c.folder, c.name, 1)
		if got := f.as(named, q, nil); got != said {
			t.Errorf("%s, asked for names\n got  %s\n want %s", c.asks, got, said)
		}
	}
	if got, want := f.as(hands, `mutation { takePlace(itemId: "m2", use: NEW, bytes: `+
		strconv.FormatInt(900*storagetest.GB, 10)+`.0) `+fields+` }`, nil),
		`{"takePlace":{"storage":"fast","folder":null,"folderName":null,"waits":"NO_ROOM"}}`; got != want {
		t.Errorf("a file that waits\n got  %s\n want %s", got, want)
	}
	one := newStoragesAPI(t, false)
	if got, want := one.as(hands, `mutation { takePlace(kind: MOVIE, use: NEW, bytes: 1) `+fields+` }`, nil),
		`{"takePlace":{"storage":null,"folder":"`+one.media+`/.work/incoming","folderName":"media:/.work/incoming","waits":null}}`; got != want {
		t.Errorf("with one storage\n got  %s\n want %s", got, want)
	}
	// A root outside every volume leaves the files without names, and a folder on
	// no volume has none.
	outside := cfg
	outside.ArrivalsRoot = "/elsewhere/incoming"
	for folder, of := range map[string]config.Config{f.media + "/.work/incoming": outside, "/elsewhere/incoming": cfg} {
		p := &storagePlaceResolver{&storageops.Place{Folder: folder}, of}
		if name := p.FolderName(); name != nil {
			t.Errorf("%s: a name %q", folder, *name)
		}
	}
}
