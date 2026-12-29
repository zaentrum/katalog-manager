package rest

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func do(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.HasPrefix(path, "/api/artwork/") && method == http.MethodPut {
		req.Header.Set("Content-Type", "image/png")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// route is one REST route, called as its caller would, and who may call it.
type route struct {
	method, path, body string
	who                string // viewer, worker or ingest
}

// extraX1 is the film's extra the worker routes are called for.
const extraX1 = "1b5c2a8e-0000-4000-8000-000000000001"

// routes is every route Register mounts.
var routes = []route{
	{http.MethodGet, "/api/artwork/m1/poster", "", "viewer"},
	{http.MethodGet, "/api/manage/artwork/m1/poster", "", "viewer"},
	{http.MethodGet, "/api/artwork/person/p1/profile", "", "viewer"},
	{http.MethodGet, "/api/manage/artwork/person/p1/profile", "", "viewer"},
	{http.MethodGet, "/api/artwork/collection/c1/poster", "", "viewer"},
	{http.MethodGet, "/api/manage/artwork/collection/c1/poster", "", "viewer"},
	{http.MethodGet, "/api/play/m1", "", "viewer"},
	{http.MethodGet, "/api/subtitles/items/m1", "", "viewer"},
	{http.MethodGet, "/api/subtitles/sub1", "", "viewer"},

	{http.MethodPut, "/api/artwork/m1/backdrop", "a keyframe", "worker"},
	{http.MethodGet, "/api/analyze/items/m1", "", "worker"},
	{http.MethodGet, "/api/analyze/items/m1/steps", "", "worker"},
	{http.MethodPost, "/api/analyze/items/m1/steps/skip", `{"steps": ["blackframe"]}`, "worker"},
	{http.MethodPut, "/api/analyze/items/m1/steps/chapter", `{"status": "done"}`, "worker"},
	{http.MethodPost, "/api/analyze/items/m1/fail", `{"reason": "a test"}`, "worker"},
	{http.MethodGet, "/api/analyze/items/m1/siblings", "", "worker"},
	{http.MethodPost, "/api/analyze/series/s1/reset", "", "worker"},
	{http.MethodPut, "/api/analyze/rules/packager", `{"version": "1.0.0", "rules": {"surroundAudio": "eac3"}}`, "worker"},
	{http.MethodPut, "/api/segments/items/m1", `{"segments": []}`, "worker"},
	{http.MethodDelete, "/api/segments/items/m1", "", "worker"},
	{http.MethodPut, "/api/chapters/items/m1", `{"chapters": []}`, "worker"},
	{http.MethodDelete, "/api/chapters/items/m1", "", "worker"},
	{http.MethodGet, "/api/chapters/items/m1", "", "worker"},
	{http.MethodPost, "/api/chapters/claim", `{"worker": "analyzer-0"}`, "worker"},
	{http.MethodPost, "/api/items/m1/packaging-complete", `{}`, "worker"},
	{http.MethodGet, "/api/settings", "", "worker"},
	{http.MethodGet, "/api/analyze/extras/" + extraX1, "", "worker"},
	{http.MethodPut, "/api/analyze/extras/" + extraX1 + "/steps/transcode", `{"status": "in_progress"}`, "worker"},
	{http.MethodPost, "/api/extras/" + extraX1 + "/packaging-complete",
		`{"type": "extra", "renditions": {"video": [{"id": "v0", "codec": "avc1.64001f", "width": 1280, "height": 720}]}}`, "worker"},
	{http.MethodPost, "/api/library/migrations/r1/adopt", "", "worker"},
	{http.MethodPost, "/api/library/migrations/r1/revert", `{"items": []}`, "worker"},
	{http.MethodPost, "/api/library/migrations/r1/names", "", "worker"},
	{http.MethodPost, "/api/library/migrations/r1/checksums", "", "worker"},
	{http.MethodPost, "/api/library/migrations/r1/subtitles", "", "worker"},
	{http.MethodPost, "/api/library/styled", `{"items": ["m1"]}`, "worker"},
	{http.MethodPost, "/api/library/projections", `{}`, "worker"},
	{http.MethodPost, "/api/library/reencode", `{"items": ["m1"]}`, "worker"},
	{http.MethodGet, "/api/library/reencode", "", "worker"},
	{http.MethodPut, "/api/picture/items/m1",
		`{"path": "/media/m1.mkv", "frame": {"width": 1920, "height": 1080}, "area": {"x": 0, "y": 138, "width": 1920, "height": 804}}`,
		"worker"},
	{http.MethodGet, "/api/picture/items/m1", "", "worker"},
	{http.MethodPut, "/api/picture/extras/" + extraX1, `{"path": "/extras/m1/teaser.mov", "frame": {"width": 1280, "height": 720},
		"reason": "too few frames show a picture"}`, "worker"},
	{http.MethodGet, "/api/picture/extras/" + extraX1, "", "worker"},
	{http.MethodPost, "/api/picture/claim", `{"worker": "analyzer-0"}`, "worker"},
	{http.MethodPost, "/api/captions/claim", `{"worker": "analyzer-0"}`, "worker"},
	{http.MethodPut, "/api/captions/sources/src-m1", `{"token": "CAPTIONTOKEN", "original": {"captionWindows": [{"at": 0,
		"start": 0, "end": 1.88, "frames": 48, "captions": false}], "sizeBytes": 6, "ffprobe": "7.1.1"}}`, "worker"},

	{http.MethodPost, "/api/ingest", `{"path": "MEDIA/new.mkv", "type": "movie", "title": "New"}`, "ingest"},
	{http.MethodPost, "/api/extras", `{"itemId": "m1", "path": "MEDIA/m1-trailer.mkv", "kind": "trailer"}`, "ingest"},
	// The instance's subtitle languages, which are no secret, and the attach
	// seam: m1 takes no subtitle (it has no version in the library), m2
	// does; its removal of one not there is done as well.
	{http.MethodGet, "/api/library/subtitles/languages", "", "viewer"},
	{http.MethodGet, "/api/library/items/m1/subtitles", "", "ingest"},
	{http.MethodPost, "/api/library/items/m2/subtitles",
		`{"language": "de", "origin": "provider", "content": "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHallo\n"}`, "ingest"},
	{http.MethodDelete, "/api/library/items/m2/subtitles/sub-gone", "", "ingest"},

	{http.MethodPut, "/api/segments/items/m1/byhand/intro", "", "admin"},
	{http.MethodDelete, "/api/segments/items/m1/byhand/intro", "", "admin"},
	{http.MethodPost, "/api/items/m1/package", "", "admin"},
	{http.MethodPost, "/api/items/m1/takein", "", "admin"},
	{http.MethodGet, "/api/manage/compliance.csv", "", "admin"},
	{http.MethodGet, "/compliance.csv", "", "admin"},
	{http.MethodGet, "/api/manage/scans/scan1/files.csv", "", "admin"},
	{http.MethodGet, "/scans/scan1/files.csv", "", "admin"},
	{http.MethodGet, "/api/manage/titles.csv", "", "admin"},
	{http.MethodGet, "/titles.csv", "", "admin"},
	{http.MethodGet, "/api/manage/gaps.csv", "", "admin"},
	{http.MethodGet, "/gaps.csv", "", "admin"},
}

// Every route answers whom it is for, and refuses everyone else before it
// does anything: a viewer reads artwork, playback and subtitles, and the
// instance's subtitle languages; the worker protocol and the library's
// migration are the service account's and the admins'; an addon only
// ingests; the packaging action, a take-in, the compliance report's CSV, the
// titles' and a scan's files as CSV are an admin's alone. A stream token reads
// artwork and nothing else, and no token gets nowhere.
func TestEveryRouteIsForWhomItIsFor(t *testing.T) {
	st := storetest.Open(t)
	dir := t.TempDir()
	cfg := testConfig(dir)
	cfg.LibraryRoot = dir // the migration run r1, staged with nothing in it
	for _, d := range []string{cfg.NFSRoot, cfg.PackagesRoot, dir + "/.work/migration/r1"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	media, sub := cfg.NFSRoot+"/m1.mkv", cfg.NFSRoot+"/m1.en.vtt"
	for f, content := range map[string]string{media: "a film", sub: "WEBVTT\n", cfg.NFSRoot + "/m1-trailer.mkv": "a trailer"} {
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The view the platform's chart makes of a title's steps, which the
	// titles' CSV reads.
	storetest.Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT id AS item_id,
		'pending'::varchar AS overallstatus FROM com_nalet_katalog_items`)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "m2", "movie", "A Packaged Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir) VALUES ('v2', 'm2', 'complete', $1)`,
		dir+"/movies/m2/versions/v2")
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a1', 'm1', $1, true)`, media)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
		VALUES ('src-m1', 'm1', 'm1.mkv', 6, 'present')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format) VALUES ('sub1', 'm1', $1, 'vtt')`, sub)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes)
		VALUES ('d1', 'm1', 'poster', 'image/jpeg', '\xffd8')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_people (id, name) VALUES ('p1', 'Ada')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_personartwork (id, person_id, kind, contenttype, bytes, sha256, isprimary)
		VALUES ('pa1', 'p1', 'profile', 'image/jpeg', '\xffd8', repeat('a', 64), true)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state)
		VALUES ($1, 'm1', 'teaser', 'Teaser', 'api', '/extras/m1/teaser.mov', 'queued')`, extraX1)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status) VALUES ('scan1', 'nfs', 'done')`)
	// A collection a person gets: two of its titles are theirs to see.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('c1', 'Two Films')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
		VALUES ('c1', 'm1', 1), ('c1', 'm2', 2)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes)
		VALUES ('c1', 'poster', 'image/jpeg', '\xffd8')`)
	h, iss := server(t, st, cfg)

	stream := streamToken("viewer-1", time.Now().Add(time.Hour))
	callers := []struct {
		name, token string
		may         map[string]bool // the routes' who it may call
	}{
		{"a viewer", iss.Viewer(t), map[string]bool{"viewer": true}},
		{"another confidential client", iss.Service(t, "zaentrum-other"), map[string]bool{"viewer": true}},
		{"an addon", iss.Addon(t), map[string]bool{"viewer": true, "ingest": true}},
		{"the service account", iss.Service(t, "zaentrum-manager"), map[string]bool{"viewer": true, "worker": true, "ingest": true}},
		{"an admin", iss.Admin(t), map[string]bool{"viewer": true, "worker": true, "ingest": true, "admin": true}},
		{"an admin through the CLI", iss.CLIAdmin(t), map[string]bool{"viewer": true, "worker": true, "ingest": true, "admin": true}},
	}

	// Those who may not call a route first: nothing they ask for may happen.
	for _, c := range callers {
		for _, rt := range routes {
			if c.may[rt.who] {
				continue
			}
			w := do(h, rt.method, rt.path, strings.ReplaceAll(rt.body, "MEDIA", cfg.NFSRoot), c.token)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "forbidden: requires the zaentrum-admin") {
				t.Errorf("%s: %s %s: %d %s, want 403 naming who may", c.name, rt.method, rt.path, w.Code, w.Body.String())
			}
		}
	}
	for _, rt := range routes {
		if w := do(h, rt.method, rt.path, strings.ReplaceAll(rt.body, "MEDIA", cfg.NFSRoot), ""); w.Code != http.StatusUnauthorized {
			t.Errorf("no token: %s %s: %d, want 401", rt.method, rt.path, w.Code)
		}
		sep := "?"
		if strings.Contains(rt.path, "?") {
			sep = "&"
		}
		w := do(h, rt.method, rt.path+sep+"stream="+stream, strings.ReplaceAll(rt.body, "MEDIA", cfg.NFSRoot), "")
		artworkRead := rt.method == http.MethodGet && strings.Contains(rt.path, "/artwork/")
		if artworkRead && w.Code != http.StatusOK || !artworkRead && w.Code != http.StatusUnauthorized {
			t.Errorf("a stream token: %s %s: %d, want %s", rt.method, rt.path, w.Code,
				map[bool]string{true: "200", false: "401"}[artworkRead])
		}
	}
	for what, n := range map[string]int{
		"the uploaded backdrop": storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemartworkdata WHERE kind = 'backdrop'`),
		"a step":                storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps`),
		"the ingested item":     storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title = 'New'`),
		"the extra taken in":    storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE kind = 'trailer'`),
		"the extra's report": storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras
			WHERE state <> 'queued' OR heartbeatat IS NOT NULL`),
		"a removed mark":                     storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_removedmarks`),
		"a title queued to be encoded again": storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_reencodequeue`),
		"a worker's rules":                   storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_workerrules`),
		"a subtitle attached": storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets
			WHERE origin IS NOT NULL`),
		"a read of closed captions": storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_sourcecaptions
			WHERE state <> 'pending'`),
	} {
		if n != 0 {
			t.Errorf("a refused caller left %s behind (%d rows)", what, n)
		}
	}

	// Then those who may: each route does what it does for them (route by
	// route, as a later route changes what an earlier one reads: the
	// packager's manifest replaces the package's subtitles).
	for _, rt := range routes {
		for i, c := range callers {
			if !c.may[rt.who] {
				continue
			}
			body := strings.ReplaceAll(rt.body, "MEDIA", cfg.NFSRoot)
			if strings.Contains(body, "CAPTIONTOKEN") {
				// a captions report names the claim it is of: the original
				// handed out again, to each caller
				token := "claim-" + strconv.Itoa(i)
				storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sourcecaptions (source_id, item_id, state, claimedat,
						claimtoken) VALUES ('src-m1', 'm1', 'pending', now(), $1)
					ON CONFLICT (source_id) DO UPDATE SET claimedat = now(), claimtoken = $1`, token)
				body = strings.ReplaceAll(body, "CAPTIONTOKEN", token)
			}
			w := do(h, rt.method, rt.path, body, c.token)
			if w.Code < 200 || w.Code > 299 {
				t.Errorf("%s: %s %s: %d %s, want it done", c.name, rt.method, rt.path, w.Code, w.Body.String())
			}
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title = 'New'`); n != 1 {
		t.Errorf("ingest by the addon, the service account and the admins: %d items, want the one", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE item_id = 'm2'
		AND origin = 'provider' AND attachedby = 'example-addon'`); n != 1 {
		t.Errorf("the subtitle the addon, the service account and the admins attached: %d rows, want the one", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemartworkdata WHERE kind = 'backdrop'`); n != 1 {
		t.Errorf("the backdrop the workers uploaded: %d rows, want 1", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE kind = 'trailer' AND item_id = 'm1'`); n != 1 {
		t.Errorf("the extras taken in by the addon, the service account and the admins: %d, want the one", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = $1 AND state = 'ready'`, extraX1); n != 1 {
		t.Error("the workers' packaging-complete did not make the extra ready")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_reencodequeue WHERE item_id = 'm1'`); n != 1 {
		t.Errorf("the film queued by the service account and the admins: %d rows, want the one", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_workerrules WHERE worker = 'packager'`); n != 1 {
		t.Errorf("the packager's rules reported by the service account and the admins: %d rows, want the one", n)
	}
}

// A worker route refused names who may call it; ingest names the addon role
// too.
func TestRefusalsNameWhoMay(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	for path, want := range map[string]string{
		"/api/analyze/items/m1/fail": `{"error":"forbidden: requires the zaentrum-admin role or the platform's service account"}`,
		"/api/ingest":                `{"error":"forbidden: requires the zaentrum-admin or the zaentrum-addon role, or the platform's service account"}`,
	} {
		w := do(h, http.MethodPost, path, `{}`, iss.Viewer(t))
		if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != want {
			t.Errorf("POST %s as a viewer: %d %s, want 403 %s", path, w.Code, w.Body.String(), want)
		}
	}
}

// A worker's report of a title that was removed meanwhile is answered 404, and
// leaves no step of it.
func TestAReportOfATitleRemovedIsNotFound(t *testing.T) {
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	for _, rt := range []route{
		{method: http.MethodPut, path: "/api/analyze/items/gone/steps/transcode", body: `{"status": "done"}`},
		{method: http.MethodPost, path: "/api/analyze/items/gone/steps/skip", body: `{"steps": ["chapter", "blackframe"]}`},
		{method: http.MethodPost, path: "/api/analyze/items/gone/fail", body: `{"reason": "no such file"}`},
	} {
		w := do(h, rt.method, rt.path, rt.body, iss.Service(t, "zaentrum-manager"))
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no such item") {
			t.Errorf("%s %s: %d %s, want 404", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps`); n != 0 {
		t.Errorf("%d steps of a title that is gone", n)
	}
}

// routes names every route Register mounts, so a route added without a place
// in the table above is caught here.
func TestRoutesNameEveryRoute(t *testing.T) {
	r := chi.NewRouter()
	New(Deps{}).Register(r)
	mounted := map[string]bool{}
	if err := chi.Walk(r, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		mounted[method+" "+pattern] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, rt := range routes {
		pattern := r.Find(chi.NewRouteContext(), rt.method, rt.path)
		if pattern == "" {
			t.Errorf("%s %s is not mounted", rt.method, rt.path)
			continue
		}
		named[rt.method+" "+pattern] = true
	}
	for route := range mounted {
		if !named[route] {
			t.Errorf("%s is mounted, and the access table does not name it", route)
		}
	}
	if len(named) != len(routes) {
		t.Errorf("the table names %d routes, %d of them distinct", len(routes), len(named))
	}
}
