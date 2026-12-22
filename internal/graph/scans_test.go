package graph_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C6 of the specification: the API of the scans.

// asker asks the API as a caller, and answers the data, or "CODE sentence".
type asker func(who *auth.Principal, query string) string

// scansAPI is the API with the real scanner over a real media volume, whose
// folder films is the library films'.
func scansAPI(t *testing.T) (st *store.Store, ask asker, films string) {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"/share/media", "/share/films"} {
		if err := os.MkdirAll(top+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st = storetest.Open(t)
	views(t, st)
	cfg := graph.TestConfig
	cfg.Share, cfg.NFSRoot, cfg.PackagesRoot = top+"/share", top+"/share/media", top+"/share/packages"
	sc := scanner.New(st, cfg, processing.New(st.Pool()), nil)
	t.Cleanup(func() { sc.Stop(10 * time.Second) })
	schema := graph.MustSchema(graph.NewResolver(st, cfg, graph.Services{Scanner: sc}))
	for _, kind := range []string{"movies", "shows"} {
		if _, err := st.FirstLibrary(context.Background(), kind); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('films', 'Films', 'movies')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f', 'films', 'media', '/films')`)
	return st, func(who *auth.Principal, query string) string {
		t.Helper()
		resp := schema.Exec(graph.As(who), query, "", nil)
		if len(resp.Errors) == 0 {
			return string(resp.Data)
		}
		code, _ := resp.Errors[0].Extensions["code"].(string)
		return code + " " + resp.Errors[0].Message
	}, top + "/share/films"
}

var admin = graph.Admin

// views gives a test schema the views an item and its files are read by.
func views(t *testing.T, st *store.Store) {
	t.Helper()
	graph.WithItemView(t, st)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, (sizebytes / 1048576)::int AS sizemb
		FROM com_nalet_katalog_playbackassets`)
}

func put(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// quiet waits until no scan runs.
func quiet(t *testing.T, st *store.Store) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status = 'running'`) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the scans did not end")
		}
	}
}

// An admin scans a library and reads the scan, its files and what it means for
// the library and its titles; a title whose file is gone says since when.
func TestLC6AnAdminReadsAScan(t *testing.T) {
	st, ask, films := scansAPI(t)
	want := func(query, want string) {
		t.Helper()
		if got := ask(admin, query); got != want {
			t.Errorf("%s\n got  %s\n want %s", query, got, want)
		}
	}
	put(t, films+"/Sintel (2010).mkv")
	put(t, films+"/Big Buck Bunny (2008).mkv")
	put(t, films+"/Tears of Steel (2012).iso")
	anna := *admin
	anna.Claims = map[string]any{"realm_access": admin.Claims["realm_access"], "name": " Anna Example ", "preferred_username": "anna"}
	if got := ask(&anna, `mutation { scanLibrary(id: "films") { status scope trigger startedBy library { id name } } }`); got !=
		`{"scanLibrary":{"status":"running","scope":"FULL","trigger":"ADMIN","startedBy":"Anna Example","library":{"id":"films","name":"Films"}}}` {
		t.Errorf("scanLibrary: %s", got)
	}
	quiet(t, st)
	want(`{ scans { total nextCursor rows { status filesSeen added changed gone passedOver unlisted } } }`,
		`{"scans":{"total":1,"nextCursor":null,"rows":[{"status":"done","filesSeen":2,"added":2,"changed":0,"gone":0,"passedOver":1,"unlisted":0}]}}`)
	if err := os.Remove(films + "/Sintel (2010).mkv"); err != nil {
		t.Fatal(err)
	}
	want(`mutation { scanLibraries(ids: ["films", "films"]) { startedBy } }`, `{"scanLibraries":[{"startedBy":"admin-1"}]}`)
	quiet(t, st)
	want(`{ library(id: "films") { titles missing runningScan { id } lastScan { gone library { name } } } shows: library(id: "shows") { missing lastScan { id } } }`,
		`{"library":{"titles":2,"missing":1,"runningScan":null,"lastScan":{"gone":1,"library":{"name":"Films"}}},"shows":{"missing":0,"lastScan":null}}`)
	want(`{ items(missing: true) { title } others: items(missing: false) { title assets { missingSince } } }`,
		`{"items":[{"title":"Sintel"}],"others":[{"title":"Big Buck Bunny","assets":[{"missingSince":null}]}]}`)
	var since string
	if err := st.Pool().QueryRow(context.Background(), `SELECT to_char(missingsince AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS')
		FROM com_nalet_katalog_playbackassets WHERE missingsince IS NOT NULL`).Scan(&since); err != nil {
		t.Fatal(err)
	}
	if got := ask(admin, `{ items(missing: true) { assets { missingSince } } }`); !strings.HasPrefix(got, `{"items":[{"assets":[{"missingSince":"`+since) ||
		!strings.HasSuffix(got, `Z"}]}]}`) {
		t.Errorf("since when: %s, want %s in UTC", got, since)
	}
	if at, err := time.Parse("2006-01-02T15:04:05", since); err != nil || time.Since(at).Abs() > time.Minute {
		t.Errorf("it is gone since %s: %v", since, err)
	}

	var first, last string
	if err := st.Pool().QueryRow(context.Background(), `SELECT min(id) FILTER (WHERE added = 2), min(id) FILTER (WHERE gone = 1)
		FROM com_nalet_katalog_scanjobs`).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	want(`{ scanFiles(scan: "`+last+`") { total rows { folder path what kind reason title } } }`,
		`{"scanFiles":{"total":2,"rows":[{"folder":"media:/films","path":"Sintel (2010).mkv","what":"GONE","kind":"gone",`+
			`"reason":"The file is no longer in its folder. The title stays in the catalog.","title":"Sintel"},`+
			`{"folder":"media:/films","path":"Tears of Steel (2012).iso","what":"PASSED","kind":"unsupported","reason":"This is a disc image. Convert it to a single video file.","title":null}]}}`)
	want(`{ scanFiles(scan: "`+first+`", show: ADDED, search: "bunny") { total nextCursor rows { path reason } } }`,
		`{"scanFiles":{"total":1,"nextCursor":null,"rows":[{"path":"Big Buck Bunny (2008).mkv","reason":"Taken in as “Big Buck Bunny”."}]}}`)
	want(`{ scans(library: "films", by: ADMIN, state: DONE, changes: true, sort: GONE, descending: true, first: 1) { total rows { id } } }`,
		`{"scans":{"total":2,"rows":[{"id":"`+last+`"}]}}`)
	want(`{ scans(library: "films", by: WATCH) { total } }`, `{"scans":{"total":0}}`)
	want(`{ scans(after: "x") { total } }`, "BAD_CURSOR after is no cursor of this list and order: pass a page's nextCursor")
	want(`{ scanFiles(scan: "`+first+`", after: "x") { total } }`, "BAD_CURSOR after is no cursor of this list and order: pass a page's nextCursor")
	want(`{ scanFiles(scan: "nothing") { total } }`, "NOT_FOUND unknown scan: nothing")
	want(`mutation { scanLibrary(id: "nothing") { id } }`, "NOT_FOUND unknown library: nothing")
	want(`mutation { scanLibraries(ids: ["films", "nothing"]) { id } }`, "NOT_FOUND unknown library: nothing")
	want(`{ scans { total } }`, `{"scans":{"total":2}}`)

	// A deleted library's scans keep its name.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'films'`)
	want(`{ scan: scanJob(id: "`+last+`") { library { id name } } }`, `{"scan":{"library":{"id":"films","name":"Films"}}}`)
}

// triggerScan answers its older callers, by the service account, as it did: a
// scan that runs, with no errors, which is the newest of the list; and the scans
// are read and started by an admin alone.
func TestLC6TriggerScanAnswersAsBefore(t *testing.T) {
	st, ask, _ := scansAPI(t)
	fields := `id status source startedAt finishedAt errorMessage filesSeen itemsInserted itemsUpdated`
	got := ask(graph.Service, `mutation { triggerScan(source: "nfs") { `+fields+` } }`)
	if !strings.HasPrefix(got, `{"triggerScan":{"id":"`) || !strings.Contains(got, `","status":"running","source":"nfs","startedAt":"`) ||
		!strings.HasSuffix(got, `"finishedAt":null,"errorMessage":null,"filesSeen":0,"itemsInserted":0,"itemsUpdated":0}}`) {
		t.Errorf("triggerScan: %s", got)
	}
	quiet(t, st)
	id := strings.SplitN(got, `"`, 7)[5]
	if last := ask(admin, `{ scanJobs(limit: 1) { id library { id } trigger startedBy } }`); last !=
		`{"scanJobs":[{"id":"`+id+`","library":{"id":"films"},"trigger":"SERVICE","startedBy":"the platform"}]}` {
		t.Errorf("the last scan: %s, want %s", last, id)
	}
	if got := ask(admin, `mutation { scanLibraries { library { id } } }`); got !=
		`{"scanLibraries":[{"library":{"id":"films"}},{"library":{"id":"movies"}},{"library":{"id":"shows"}}]}` {
		t.Errorf("scanLibraries: %s", got)
	}
	for _, who := range []*auth.Principal{graph.Viewer, graph.Service, graph.Addon} {
		for _, q := range []string{`{ scans { total } }`, `{ scanFiles(scan: "` + id + `") { total } }`, `mutation { scanLibrary(id: "films") { id } }`,
			`mutation { scanLibraries { id } }`} {
			if got := ask(who, q); !strings.HasPrefix(got, "FORBIDDEN ") {
				t.Errorf("%s asks %s: %s", who.Subject, q, got)
			}
		}
	}
}

// The service account is answered the scan that runs, also one an admin started,
// and not who that is.
func TestLC6TheServiceAccountReadsNoAdminsName(t *testing.T) {
	st, ask, _ := scansAPI(t)
	for _, id := range []string{"films", "movies", "shows"} {
		if _, _, err := st.StartLibraryScan(context.Background(), id, model.ScanByAdmin("Anna Example"), "elsewhere/1"); err != nil {
			t.Fatal(err)
		}
	}
	const q = `mutation { triggerScan(source: "nfs") { trigger startedBy } }`
	if got := ask(graph.Service, q); got != `{"triggerScan":{"trigger":"ADMIN","startedBy":null}}` {
		t.Errorf("the service account: %s", got)
	}
	if got := ask(admin, q); got != `{"triggerScan":{"trigger":"ADMIN","startedBy":"Anna Example"}}` {
		t.Errorf("an admin: %s", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_scanjobs`)
	if got := ask(graph.Service, q); got != `{"triggerScan":{"trigger":"SERVICE","startedBy":"the platform"}}` {
		t.Errorf("the service account's own: %s", got)
	}
}

// A first library is given a folder inside the default folder, and the folder's
// disk goes away with its folder: no title in it is gone.
func TestLC6AFolderOfTheFirstLibraryThatIsAway(t *testing.T) {
	st, ask, films := scansAPI(t)
	share := filepath.Dir(films)
	put(t, share+"/media/Sintel (2010).mkv")
	put(t, share+"/media/disk2/Big Buck Bunny (2008).mkv")
	if got := ask(admin, `mutation { addLibraryFolder(library: "movies", volume: "media", path: "/media/disk2") { id folders { name } } }`); !strings.Contains(got, "disk2") {
		t.Fatalf("addLibraryFolder: %s", got)
	}
	quiet(t, st)
	scan := func() string {
		ask(admin, `mutation { scanLibrary(id: "movies") { id } }`)
		quiet(t, st)
		return ask(admin, `{ library(id: "movies") { titles missing lastScan { gone passedOver changed } } }`)
	}
	scan()
	if err := os.Rename(share+"/media/disk2", share+"/elsewhere"); err != nil {
		t.Fatal(err)
	}
	if got := scan(); got != `{"library":{"titles":2,"missing":0,"lastScan":{"gone":0,"passedOver":1,"changed":0}}}` {
		t.Errorf("with the folder away: %s", got)
	}
	if err := os.Rename(share+"/elsewhere", share+"/media/disk2"); err != nil {
		t.Fatal(err)
	}
	if got := scan(); got != `{"library":{"titles":2,"missing":0,"lastScan":{"gone":0,"passedOver":0,"changed":0}}}` {
		t.Errorf("with the folder back: %s", got)
	}
}

// Without migration 066 the scans' list is refused, and what else reads them
// answers nothing.
func TestLC6TheAPIWithoutTheMigration(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	views(t, st)
	if err := st.EnsureLibraries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a', 'm1', '/a', true)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat) VALUES ('j', 'nfs', 'done', localtimestamp)`)
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{}))
	for _, c := range [][2]string{
		{`{ scans { total } }`, "UNAVAILABLE"},
		{`{ scanFiles(scan: "j") { total rows { path } } }`, `{"scanFiles":{"total":0,"rows":[]}}`},
		{`{ scanJobs { id trigger added library { id } } }`, `{"scanJobs":[{"id":"j","trigger":null,"added":null,"library":null}]}`},
		{`{ library(id: "movies") { missing runningScan { id } lastScan { id } } }`, `{"library":{"missing":0,"runningScan":null,"lastScan":null}}`},
		{`{ items { id assets { missingSince } } }`, `{"items":[{"id":"m1","assets":[{"missingSince":null}]}]}`},
		{`{ items(missing: false) { id } gone: items(missing: true) { id } }`, `{"items":[{"id":"m1"}],"gone":[]}`},
	} {
		query, want := c[0], c[1]
		resp := schema.Exec(graph.As(admin), query, "", nil)
		got := string(resp.Data)
		if len(resp.Errors) > 0 {
			got, _ = resp.Errors[0].Extensions["code"].(string)
			if got == "" {
				got = resp.Errors[0].Message
			}
		}
		if got != want {
			t.Errorf("%s\n got  %s\n want %s", query, got, want)
		}
	}
}
