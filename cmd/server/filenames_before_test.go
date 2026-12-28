package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A title's way from its arrival to its package, with an extra and another file
// in its place, asked and reported by whoever speaks to the catalog: every
// answer that names a file, and what refuses one. The answers to who doesn't ask
// for names lie in testdata/filenames-before.txt. They were made with the code of
// before the catalog knew names (656bcef), by this file in that tree:
//
//	KATALOG_WRITE_ANSWERS=<file> go test -run TestL_C38_AnswersWithoutTheHeader ./cmd/server/

const answersBefore = "testdata/filenames-before.txt"

// speaker asks the service, and keeps every answer.
type speaker struct {
	t       *testing.T
	st      *store.Store
	cfg     config.Config
	dir     string // the folder of the volume media
	handler http.Handler
	header  http.Header              // what each request carries besides
	say     func(path string) string // a path as this speaker says it
	answers []anAnswer
	ids     []string // the ids made as it went, in the order they were seen
}

type anAnswer struct {
	what   string
	status int
	header http.Header
	body   string
}

// newSpeaker is the service of the v2 layout with one storage at a folder of the
// test, wired as run wires it and not started: nothing goes on beside.
func newSpeaker(t *testing.T) *speaker {
	t.Helper()
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "TMDB_API_KEY": "", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
		"SCANNER_NFS_ROOT": dir + "/media", "PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir, "EXTRAS_ROOT": "",
		"WORK_ROOT": "", "ARRIVALS_ROOT": "", "LIBRARY_VOLUMES": "",
	} {
		t.Setenv(k, v)
	}
	st := storetest.Open(t)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_items AS SELECT id, createdat, createdby, modifiedat, modifiedby,
		type, title, sorttitle, year, description, rating, durationms, parent_id, seasonnumber, episodenumber, tagline,
		NULL::varchar AS posterurl, NULL::varchar AS backdropurl, NULL::bigint AS runtimemin, NULL::varchar AS yeartext
		FROM com_nalet_katalog_items`)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, NULL::int AS sizemb FROM com_nalet_katalog_playbackassets`)
	for i, kv := range [][2]string{{"library.layout", "v2"}, {"picture.backfill", "on"}, {"chapters.backfill", "on"},
		{"chapters.backfill.window", ""}} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ($1, $2, $3)`,
			fmt.Sprintf("set-%d", i), kv[0], kv[1])
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Share = dir
	svc, err := wire(context.Background(), cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	return &speaker{t: t, st: st, cfg: cfg, dir: dir, handler: svc.handler, say: func(path string) string { return path }}
}

func (s *speaker) ask(method, path string, body any) string {
	s.t.Helper()
	sent := ""
	switch b := body.(type) {
	case nil:
	case string:
		sent = b
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			s.t.Fatal(err)
		}
		sent = string(raw)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(sent))
	if sent != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range s.header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	s.answers = append(s.answers, anAnswer{what: method + " " + path + " " + sent, status: w.Code, header: w.Header(), body: w.Body.String()})
	return w.Body.String()
}

// graph asks the GraphQL endpoint.
func (s *speaker) graph(doc string, vars map[string]any) string {
	s.t.Helper()
	return s.ask(http.MethodPost, "/query", map[string]any{"query": doc, "variables": vars})
}

// in is the value at the dotted path of the JSON object body, "" for none.
func (s *speaker) in(body, path string) string {
	s.t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		s.t.Fatalf("%s: %v", body, err)
	}
	for _, key := range strings.Split(path, ".") {
		m, _ := v.(map[string]any)
		v = m[key]
	}
	text, _ := v.(string)
	return text
}

func (s *speaker) write(path, content string) string {
	s.t.Helper()
	librarytest.Write(s.t, path, []byte(content))
	return path
}

const everyPath = `query ($id: ID!) {
  item(id: $id) {
    id title storage
    assets { kind path storage storagePath }
    subtitles { path }
    pictureArea { state path }
    sidecarFiles { path }
    trailerLinks { localPath }
    diagnostics { sourcePath sourceStorage sourceStoragePath folderListing notes ffprobeData }
    processingSteps { step status error details }
    extras { id sourcePath recordPath packagePath error }
    library { dir versions { state dir } sources { state filename arrivalPath libraryPath error } }
  }
  defaultFolder
  libraries { name folders { name volume path } folderNames }
  leftovers { total unread unreadFolders rows { path storage storagePath detail } }
  scanJobs { errorMessage report { path reason } }
}`

// goes takes a title through, and an extra of it. It is the same calls whoever
// speaks; the files are moved by the test, as the workers move them.
func (s *speaker) goes() {
	t := s.t
	t.Helper()
	arrivals := library.PathsOf(s.cfg).Arrivals
	film := s.write(arrivals+"/A Film (2010)/A Film (2010).mkv", strings.Repeat("the picture and the sound ", 4000))
	s.write(arrivals+"/A Film (2010)/A Film (2010).en.srt", "1\n00:00:01,000 --> 00:00:02,000\nHello\n")
	other := s.write(arrivals+"/Another Film (2012).mkv", strings.Repeat("another picture ", 4000))
	better := s.write(arrivals+"/A Film (2010) better.mkv", strings.Repeat("a better picture ", 4000))
	trailer := s.write(library.PathsOf(s.cfg).Extras+"/a-film/trailer.mov", strings.Repeat("a trailer ", 4000))
	outside := s.write(s.dir+"/media/Elsewhere.mkv", "elsewhere")

	// it arrives
	hand := func(path, title string, year int) string {
		return s.ask(http.MethodPost, "/api/ingest", map[string]any{"path": s.say(path), "type": "movie", "title": title, "year": year})
	}
	item := s.in(hand(film, "A Film", 2010), "itemId")
	if item == "" {
		t.Fatalf("the film was not taken in: %+v", s.answers)
	}
	hand(film, "A Film", 2010)
	hand(outside, "Elsewhere", 2011)
	hand(arrivals+"/Nothing.mkv", "Nothing", 2011)
	hand(arrivals+"/Disc.iso", "Disc", 2011)
	second := s.in(hand(other, "Another Film", 2012), "itemId")
	storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang, label)
		VALUES ('s-en', $1, $2, 'srt', 'en', 'English')`, item, arrivals+"/A Film (2010)/A Film (2010).en.srt")
	storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_sidecarfiles (item_id, role, path, readat, readable)
		VALUES ($1, 'details', $2, now(), false)`, item, arrivals+"/A Film (2010)/movie.nfo")
	storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_itemdiagnostics (id, item_id, sourcepath, folderlisting, notes, ffprobedata)
		VALUES ('diag', $1, $2, $3, 'read', $4)`, item, film, film+" 104000\n", `{"format": {"filename": "`+film+`", "nb_streams": 2}}`)
	storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_itemtrailerlinks (id, item_id, source, url, localpath)
		VALUES ('tl', $1, 'hand', 'https://example.org/t', $2)`, item, s.dir+"/packages/trailers/t.mp4")

	storetest.Exec(t, s.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, report)
		VALUES ('j', 'nfs', 'done', '2026-10-06 08:00:00', '2026-10-06 08:01:00', jsonb_build_array(jsonb_build_object(
			'kind', 'unsupported', 'path', $1::text, 'itemId', NULL, 'reason', 'no file of ' || $1::text || ' is read')))`, arrivals+"/Disc.iso")

	// it is analysed
	s.ask(http.MethodGet, "/api/analyze/items/"+item, nil)
	s.ask(http.MethodGet, "/api/analyze/items/"+item+"/steps", nil)
	s.ask(http.MethodPut, "/api/analyze/items/"+item+"/steps/chapter", map[string]any{"status": "in_progress"})
	s.ask(http.MethodPut, "/api/analyze/items/"+item+"/steps/chapter", map[string]any{"status": "done", "details": "read"})
	storetest.Exec(t, s.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = 'read ' || $2::text WHERE item_id = $1 AND step = 'chapter'`,
		item, film)
	picture := map[string]any{"path": s.say(film), "method": "picture/1", "frame": map[string]any{"width": 1920, "height": 1080},
		"area": map[string]any{"x": 0, "y": 138, "width": 1920, "height": 804}, "samples": 300, "informative": 288}
	s.ask(http.MethodPut, "/api/picture/items/"+item, picture)
	s.ask(http.MethodGet, "/api/picture/items/"+item, nil)
	s.ask(http.MethodPost, "/api/picture/claim", map[string]any{"worker": "a", "limit": 1})
	s.ask(http.MethodPut, "/api/chapters/items/"+item, map[string]any{
		"chapters": []any{map[string]any{"startMs": 0, "endMs": 60000, "title": "The Start"}},
		"read":     map[string]any{"path": s.say(film), "found": 1, "probe": "a probe", "seconds": 0.5}})
	s.ask(http.MethodGet, "/api/chapters/items/"+item, nil)
	s.ask(http.MethodPost, "/api/chapters/claim", map[string]any{"worker": "a", "limit": 5})
	s.graph(everyPath, map[string]any{"id": item})

	// it is encoded and packaged
	s.ask(http.MethodPut, "/api/analyze/items/"+item+"/steps/transcode", map[string]any{"status": "in_progress"})
	s.ask(http.MethodPut, "/api/analyze/items/"+item+"/steps/transcode", map[string]any{"status": "done"})
	record := s.ask(http.MethodGet, "/api/analyze/items/"+item, nil)
	version, source := s.in(record, "library.build.versionId"), s.in(record, "library.source.sourceId")
	if version == "" || source == "" {
		t.Fatalf("the record gives no version to build: %s", record)
	}
	itemDir := s.dir + "/movies/" + item[:2] + "/" + item
	versionDir := library.VersionDir(itemDir, version)
	const pkg = "4f1d0000-0000-4000-8000-000000000005"
	librarytest.WriteSource(t, library.SourceDir(itemDir, source), map[string]any{"sourceId": source,
		"streams": []map[string]any{{"index": 0, "type": "video"}, {"index": 1, "type": "audio"}}}, nil)
	complete := librarytest.WriteVersion(t, versionDir, librarytest.Version{VersionID: version, PackageID: pkg, SourceIDs: []string{source},
		CreatedAt: "2026-10-06T09:00:00Z", Version: map[string]any{"originalFiles": []string{"original.mkv"}},
		Package: map[string]any{"durationMs": 600000, "peakBandwidthBps": 4200000,
			"renditions": map[string]any{"video": []map[string]any{{"id": "v0", "dir": "hls/v0", "codec": "hvc1.1.6.L120.90",
				"width": 1920, "height": 800, "bitrateBps": 4000000}}},
			"subtitles": []map[string]any{{"id": "sub0", "path": "subs/0.vtt", "language": "eng", "format": "webvtt",
				"fromSidecar": "sources/" + source + "/subtitle-1.en.srt"}}}})
	original := filepath.Join(versionDir, "original.mkv")
	if err := os.Rename(film, original); err != nil {
		t.Fatal(err)
	}
	done := map[string]any{"layout": "v2", "versionId": version, "packageId": pkg, "versionDir": s.say(versionDir), "complete": complete,
		"sourceId": source, "sourceRecorded": true, "package": map[string]any{},
		"sidecars": []any{map[string]any{"subtitleAssetId": "s-en", "rendition": "sub0", "path": "subs/0.vtt"}},
		"source":   map[string]any{"codec": "h264", "width": 1920, "height": 818, "durationMs": 600100, "bitRate": 5000000},
		"original": map[string]any{"path": s.say(original), "name": "original.mkv"}}
	elsewhere := map[string]any{}
	for k, v := range done {
		elsewhere[k] = v
	}
	elsewhere["versionDir"] = s.say(versionDir + "-elsewhere")
	s.ask(http.MethodPost, "/api/items/"+item+"/packaging-complete", done)
	s.ask(http.MethodPost, "/api/items/"+item+"/packaging-complete", done)
	s.ask(http.MethodPut, "/api/analyze/items/"+item+"/steps/package", map[string]any{"status": "done"})
	s.ask(http.MethodGet, "/api/analyze/items/"+item, nil)
	s.ask(http.MethodGet, "/api/library/items/"+item+"/subtitles", nil)
	s.graph(`mutation ($id: ID!) { validateItem(id: $id) { code message sourcePath packagePath sourceStorage packageStorage findings { code message } } }`,
		map[string]any{"id": item})

	// an extra of it, named by its title's file
	extra := s.in(s.ask(http.MethodPost, "/api/extras", map[string]any{"itemPath": s.say(original), "path": s.say(trailer), "kind": "trailer"}), "extraId")
	if extra == "" {
		t.Fatalf("the extra was not taken in: %+v", s.answers[len(s.answers)-1])
	}
	s.ask(http.MethodPost, "/api/extras", map[string]any{"itemId": second, "path": s.say(trailer), "kind": "trailer"})
	s.ask(http.MethodPost, "/api/extras", map[string]any{"itemPath": s.say(trailer), "path": s.say(trailer), "kind": "trailer"})
	s.ask(http.MethodPost, "/api/extras", map[string]any{"itemId": second, "path": s.say(outside + ".gone"), "kind": "trailer"})
	s.ask(http.MethodGet, "/api/analyze/extras/"+extra, nil)
	storetest.Exec(t, s.st, `UPDATE com_nalet_katalog_itemextras SET state = 'packaging' WHERE id = $1`, extra)
	extraDir := library.ExtraDir(itemDir, extra)
	const extraPkg = "5e1d0000-0000-4000-8000-000000000001"
	complete = librarytest.WriteExtra(t, extraDir, librarytest.Extra{ExtraID: extra, PackageID: extraPkg, CreatedAt: "2026-10-06T09:00:00Z",
		Package: map[string]any{"durationMs": 52000, "peakBandwidthBps": 2500000, "renditions": map[string]any{
			"video": []map[string]any{{"id": "v0", "codec": "hvc1.1.6.L93.90", "width": 1280, "height": 720}}}}})
	for _, dir := range []string{extraDir, extraDir + "x"} {
		s.ask(http.MethodPost, "/api/extras/"+extra+"/packaging-complete", map[string]any{"layout": "v2", "extraId": extra,
			"extraDir": s.say(dir), "packageId": extraPkg, "complete": complete, "package": map[string]any{}, "source": map[string]any{}})
	}
	s.ask(http.MethodPut, "/api/picture/extras/"+extra, map[string]any{"path": s.say(trailer), "method": "picture/1",
		"frame": map[string]any{"width": 1280, "height": 720}, "area": map[string]any{"x": 0, "y": 0, "width": 1280, "height": 720}})
	s.ask(http.MethodGet, "/api/picture/extras/"+extra, nil)

	// and another file in its place
	replace := `mutation ($at: String!, $path: String!) { replaceSource(itemPath: $at, path: $path, key: "k1", deleteOldFile: true) {
		oldPath path replaced oldFileSuperseded message } }`
	s.graph(replace, map[string]any{"at": s.say(original), "path": s.say(outside)})
	s.graph(replace, map[string]any{"at": s.say(original), "path": s.say(other)})
	s.graph(replace, map[string]any{"at": s.say(original), "path": s.say(better)})
	s.graph(`query ($id: ID!) { replaceSourceDone(itemId: $id, key: "k1") { oldPath path fileState message } }`, map[string]any{"id": item})
	s.graph(`mutation ($at: String!, $path: String!) { addExtra(itemPath: $at, path: $path, kind: "featurette") {
		created extra { sourcePath recordPath packagePath } } }`, map[string]any{"at": s.say(better), "path": s.say(trailer)})
	s.ask(http.MethodGet, "/api/analyze/items/"+item, nil)
	s.graph(everyPath, map[string]any{"id": item})

	// what is refused of a package, which moves its folder
	s.ask(http.MethodPost, "/api/items/"+item+"/packaging-complete", elsewhere)
	s.graph(everyPath, map[string]any{"id": item})

	// and what a worker leaves of a title that is removed
	s.graph(`mutation ($id: ID!) { deleteItem(id: $id, deleteFiles: false, deletePackages: true) { deleted } }`, map[string]any{"id": second})
	s.write(filepath.Join(library.PathsOf(s.cfg).Work, library.WorkInbox, second, "v1.mkv"), "half an encode")
	s.graph(everyPath, map[string]any{"id": item})

	// where the next one goes
	s.graph(`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 1000) { storage folder waits } }`, nil)

	// and a run of the library's migration, whose plan has a subtitle in no version's
	// folder and one outside the library
	s.write(library.PathsOf(s.cfg).MigrationDir("r1")+"/subtitles-plan.json", `{"rows": [{"itemId": "`+item+`", "path": "`+itemDir+`/x.vtt"},
		{"itemId": "`+item+`", "path": "/elsewhere/y.vtt"}]}`)
	for _, run := range []string{"gone", "r1"} {
		for _, act := range []string{"subtitles", "names", "checksums", "adopt", "revert"} {
			s.ask(http.MethodPost, "/api/library/migrations/"+run+"/"+act, map[string]any{"items": []string{item}})
		}
	}
	s.ask(http.MethodPost, "/api/library/styled", map[string]any{"items": []string{item}})
	s.ask(http.MethodPost, "/api/library/projections", map[string]any{"items": []string{item}})
}

var (
	anID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	aTime  = regexp.MustCompile(`20\d\d-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:?\d\d)?)?`)
	folder = regexp.MustCompile(`(movies)/[0-9a-f]{2}/`)
	hash   = regexp.MustCompile(`[0-9a-f]{64}`) // of a record that holds such an id

	aRefused = regexp.MustCompile(`/legacy/\d{8}/refused/([0-9a-f-]{73})-[0-9a-f]{8}`)
)

// steady is text without what differs from one run to the next: the test's
// folder, the ids made in it, the first letters of one a title's folder is found
// by, and the times but those the test gives.
func (s *speaker) steady(text string) string {
	text = strings.ReplaceAll(text, s.dir, "{media}")
	text = aTime.ReplaceAllStringFunc(text, func(at string) string {
		if strings.HasPrefix(at, "2026-10-06") {
			return at
		}
		return "{time}"
	})
	text = hash.ReplaceAllString(folder.ReplaceAllString(text, "$1/{aa}/"), "{hash}")
	text = aRefused.ReplaceAllString(text, "/legacy/{day}/refused/$1-{some}")
	return anID.ReplaceAllStringFunc(text, func(id string) string {
		if strings.HasSuffix(id, "-0000-4000-8000-000000000005") || strings.HasSuffix(id, "-0000-4000-8000-000000000001") {
			return id
		}
		for n, known := range s.ids {
			if known == id {
				return fmt.Sprintf("{id%d}", n+1)
			}
		}
		s.ids = append(s.ids, id)
		return fmt.Sprintf("{id%d}", len(s.ids))
	})
}

// told is every answer as testdata keeps it: what was asked, the status, the
// headers and the body as it is.
func (s *speaker) told() string {
	var out strings.Builder
	for _, a := range s.answers {
		fmt.Fprintf(&out, "> %s\n< %d", s.steady(a.what), a.status)
		for _, k := range sorted(a.header) {
			fmt.Fprintf(&out, " %s=%s", k, strings.Join(a.header[k], ","))
		}
		out.WriteString("\n" + s.steady(strings.TrimSuffix(a.body, "\n")) + "\n\n")
	}
	return out.String()
}

func sorted(h http.Header) []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

// Who does not ask for names is answered as before the catalog knew them, byte
// for byte.
func TestL_C38_AnswersWithoutTheHeaderAreAsBefore(t *testing.T) {
	s := newSpeaker(t)
	s.goes()
	got := s.told()
	if to := os.Getenv("KATALOG_WRITE_ANSWERS"); to != "" {
		librarytest.Write(t, to, []byte(got))
		return
	}
	want, err := os.ReadFile(answersBefore)
	if err != nil {
		t.Fatal(err)
	}
	if got == string(want) {
		return
	}
	g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := range g {
		if i >= len(w) || g[i] != w[i] {
			before := "nothing"
			if i < len(w) {
				before = w[i]
			}
			t.Fatalf("line %d:\n%s\nbefore:\n%s", i+1, g[i], before)
		}
	}
	t.Fatalf("%d lines, before %d", len(g), len(w))
}
