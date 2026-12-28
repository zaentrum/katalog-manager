package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/picture"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newNaming is newKeeping whose volumes have their names: media and fast, each at
// a folder of the test.
func newNaming(t *testing.T) *keeping {
	t.Helper()
	st := storetest.Open(t)
	v2Layout(t, st)
	dir := t.TempDir()
	cfg := v2Config(dir + "/media")
	cfg.Share = dir + "/media"
	two := storagetest.New(t, st, &cfg, dir+"/fast")
	k := &kafkaRecorder{}
	h, iss := extrasServer(t, st, cfg, k, func(d *Deps) { d.Picture = picture.New(st, cfg) })
	return &keeping{two: two, ingester: &ingester{st: st, cfg: cfg, h: h, tok: iss.Addon(t),
		svc: iss.Service(t, "zaentrum-manager"), k: k, v2: true}}
}

// Two storages hold the same path. Each file is taken in by its name, and is the
// title's on its storage by its full path.
func TestL_C39_TheSamePathOnTwoStorages(t *testing.T) {
	f := newNaming(t)
	fast, media := f.arrival(t, f.two.Fast, "Same.mkv", "the one"), f.arrival(t, f.two.Media, "Same.mkv", "the other")
	for name, c := range map[string][3]string{"fast": {fast, "The One", storagetest.FastID}, "media": {media, "The Other", ""}} { // "" is the first storage
		code, answer := f.ingest(t, map[string]any{"path": name + ":/.work/incoming/Same.mkv", "type": "movie", "title": c[1]})
		if code != http.StatusOK || answer["created"] != true {
			t.Fatalf("%s: %d %v", name, code, answer)
		}
		if id := f.titleOf(t, c[0]); id != answer["itemId"] || f.text(t, `SELECT COALESCE(storage_id, '') FROM com_nalet_katalog_items WHERE id = $1`, id) != c[2] {
			t.Errorf("%s: the title of %s is %s, handed over as %v", name, c[0], id, answer["itemId"])
		}
		if code, again := f.ingest(t, map[string]any{"path": c[0], "type": "movie", "title": c[1]}); code != http.StatusOK ||
			again["itemId"] != answer["itemId"] || again["created"] != false {
			t.Errorf("%s by its full path is another: %d %v", name, code, again)
		}
	}
}

// A file named on a storage that is away is refused as one said by its path, and is
// never one that is not there.
func TestL_C39_ANameOnAnAwayStorage(t *testing.T) {
	f := newNaming(t)
	f.arrival(t, f.two.Fast, "A Film.mkv", "a film")
	body := `{"path": "fast:/.work/incoming/A Film.mkv", "type": "movie", "title": "A Film"}`
	back := f.two.Stall(f.two.Fast)
	w := do(f.h, http.MethodPost, "/api/ingest", body, f.tok)
	refusedAway(t, "a name", w.Code, w.Body.String())
	back()
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 0 {
		t.Errorf("%d titles", n)
	}
	if w := do(f.h, http.MethodPost, "/api/ingest", body, f.tok); w.Code != http.StatusOK {
		t.Errorf("with the storage back: %d %s", w.Code, w.Body)
	}
}

// everything is every row of what a report may change.
func (f *keeping) everything(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	for _, table := range []string{"items", "itemsources", "itemversions", "itemextras", "playbackassets", "itemprocessingsteps",
		"pictureareas", "chapterreads"} {
		out.WriteString(f.text(t, `SELECT COALESCE(string_agg(row_to_json(x)::text, E'\n' ORDER BY row_to_json(x)::text), '')
			FROM com_nalet_katalog_`+table+` x`) + "\n")
	}
	return out.String()
}

// What names no file is refused wherever a file is said, with the code of why, and
// changes nothing of a title. A worker whose volume the catalog lacks is told to
// ask again; a hand-over is refused.
func TestL_C39_WhatNamesNoFileIsRefused(t *testing.T) {
	f := newNaming(t)
	fast, _ := f.twoFilms(t)
	f.sent(t, fast, "package", "in_progress", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, attempts)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'packaging', 1)`, extraX1, fast)
	complete := "sha256:" + strings.Repeat("a", 64)
	area := `{"path": %q, "method": "picture/1", "frame": {"width": 1920, "height": 1080}, "area": {"x": 0, "y": 0, "width": 1920, "height": 1080}}`
	item := `{"layout": "v2", "versionId": "` + filmVersion + `", "packageId": "` + filmPackage + `", "versionDir": %q, "complete": "` + complete +
		`", "sourceId": "` + filmSource + `", "sourceRecorded": true, "package": {}, "source": {}`
	for _, c := range []struct {
		name, method, path, body string
		away                     int // what a volume that is not here is answered
	}{
		{"a hand-over", http.MethodPost, "/api/ingest", `{"path": %q, "type": "movie", "title": "X"}`, 400},
		{"an extra", http.MethodPost, "/api/extras", `{"itemId": "` + fast + `", "path": %q, "kind": "trailer"}`, 400},
		{"an extra's title", http.MethodPost, "/api/extras", `{"itemPath": %q, "path": "` + f.arrival(t, f.two.Media, "A trailer.mkv", "a trailer") + `", "kind": "trailer"}`, 400},
		{"a picture", http.MethodPut, "/api/picture/items/" + fast, area, 503},
		{"an extra's picture", http.MethodPut, "/api/picture/extras/" + extraX1, area, 503},
		{"chapters", http.MethodPut, "/api/chapters/items/" + fast, `{"chapters": [], "read": {"path": %q, "found": 0}}`, 503},
		{"a version", http.MethodPost, "/api/items/" + fast + "/packaging-complete", item + `}`, 503},
		{"a version's original", http.MethodPost, "/api/items/" + fast + "/packaging-complete",
			strings.Replace(item, "%q", `"/x"`, 1) + `, "original": {"path": %q, "name": "original.mkv"}}`, 503},
		{"an extra's package", http.MethodPost, "/api/extras/" + extraX1 + "/packaging-complete",
			`{"layout": "v2", "extraId": "` + extraX1 + `", "extraDir": %q, "packageId": "` + filmPackage + `", "complete": "` + complete +
				`", "package": {}, "source": {}}`, 503},
	} {
		before := f.everything(t)
		for value, want := range map[string]struct {
			status int
			code   string
		}{
			"slow:/movies/x": {c.away, "VOLUME_UNKNOWN"}, "movies/x": {400, "FILE_NAME"}, "fast:movies/x": {400, "FILE_NAME"},
			"fast:/../x": {400, "FILE_NAME"}, " fast:/x": {400, "FILE_NAME"},
		} {
			tok := f.svc
			if c.path == "/api/ingest" || c.path == "/api/extras" {
				tok = f.tok
			}
			w := do(f.h, c.method, c.path, fmt.Sprintf(c.body, value), tok)
			var says struct{ Error, Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &says)
			if w.Code != want.status || says.Code != want.code || says.Error == "" || strings.Contains(says.Error, f.two.Fast) {
				t.Errorf("%s of %q: %d %s, want %d %s", c.name, value, w.Code, w.Body, want.status, want.code)
			}
		}
		if now := f.everything(t); now != before {
			t.Errorf("%s: a refused report left\n%s\nwas\n%s", c.name, now, before)
		}
	}
}

// A worker that lacks the title's volume says so: the step waits and names the
// volume, with one storage as with two, and nothing counts as an attempt or a
// failure. A report that says something else is a report like any.
func TestL_C39_AStepWaitsForAWorkerWithTheVolume(t *testing.T) {
	report := func(f *keeping, id, step, details string) string {
		t.Helper()
		w := do(f.h, http.MethodPut, "/api/analyze/items/"+id+"/steps/"+step, `{"status": "pending", "details": "`+details+`"}`, f.svc)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step, w.Code, w.Body)
		}
		reason, _ := decode(t, w.Body.String())["reason"].(string)
		return reason
	}
	two := newNaming(t)
	fast, _ := two.twoFilms(t)
	one := &keeping{ingester: newIngester(t, true)}
	path := one.file(t, "A Film.mkv")
	if code, answer := one.ingest(t, map[string]any{"path": path, "type": "movie", "title": "A Film"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	storetest.Exec(t, one.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	for name, c := range map[string]struct {
		f  *keeping
		id string
	}{"two storages": {two, fast}, "one": {one, one.titleOf(t, path)}} {
		for _, step := range []string{"transcode", "package", "chapter", "takein"} {
			c.f.sent(t, c.id, step, "in_progress", "")
			if got := report(c.f, c.id, step, "waits_for=not-mounted:fast"); got != "not-mounted:fast" {
				t.Errorf("%s, %s: the answer says %q", name, step, got)
			}
			if got := c.f.stepOf(t, c.id, step); got != "pending 0 0 unsent - waits_for=not-mounted:fast" {
				t.Errorf("%s, %s is %q", name, step, got)
			}
		}
		// the title's record is asked for again, by a worker that has the volume, say
		do(c.f.h, http.MethodGet, "/api/analyze/items/"+c.id, "", c.f.svc)
		if got := c.f.stepOf(t, c.id, "package"); got != "pending 0 0 unsent - waits_for=not-mounted:fast" {
			t.Errorf("%s: asked for its record, the step says %q", name, got)
		}
		c.f.sent(t, c.id, "package", "in_progress", "")
		if got := report(c.f, c.id, "package", "waits_for=not-mounted:Fast/x"); got != "" {
			t.Errorf("%s: no volume's name is waited for: %q", name, got)
		}
	}

	storetest.Exec(t, one.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, attempts)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', 'transcoding', 1)`, extraX1, one.titleOf(t, path))
	w := do(one.h, http.MethodPut, "/api/analyze/extras/"+extraX1+"/steps/transcode", `{"status": "pending", "details": "waits_for=not-mounted:fast"}`, one.svc)
	if got := one.text(t, `SELECT concat_ws(' ', state, attempts, failures, nextretryat > now(), dispatchedat IS NULL) FROM com_nalet_katalog_itemextras`); w.Code != http.StatusOK ||
		got != "pending 0 0 t t" {
		t.Errorf("an extra: %d %s, %q", w.Code, w.Body, got)
	}
}

// An extra that is encoded stays so when its packager can't run: one that lacks the
// volume, or one that failed while the storage was away. It is due to be announced
// to it again, and counts no attempt and no failure.
func TestL_C39_AnEncodedExtraIsNotEncodedAgain(t *testing.T) {
	f := newNaming(t)
	fast, _ := f.twoFilms(t)
	for name, c := range map[string]struct {
		body string
		away bool
	}{
		"not mounted": {`{"status": "pending", "details": "waits_for=not-mounted:fast"}`, false},
		"failed":      {`{"status": "failed", "error": "it can't be read"}`, true},
	} {
		for _, state := range []string{"transcoded", "packaging"} {
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemextras`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, attempts)
				VALUES ($1, $2, 'trailer', 'Trailer', 'api', '/extras/trailer.mov', $3, 2)`, extraX1, fast, state)
			back := func() {}
			if c.away {
				back = f.two.Stall(f.two.Fast)
			}
			w := do(f.h, http.MethodPut, "/api/analyze/extras/"+extraX1+"/steps/package", c.body, f.svc)
			back()
			if says := decode(t, w.Body.String()); w.Code != http.StatusOK || says["status"] != "pending" || says["state"] != "transcoded" {
				t.Errorf("%s, %s: %d %s", name, state, w.Code, w.Body)
			}
			if got := f.text(t, `SELECT concat_ws(' ', state, attempts, failures, nextretryat > now(), dispatchedat IS NULL)
				FROM com_nalet_katalog_itemextras`); got != "transcoded 2 0 t t" {
				t.Errorf("%s, %s: the extra is %q", name, state, got)
			}
		}
	}
}

// The path of a file with a name is made once, where the report comes in: what
// lies there is opened at the catalog's own place.
func TestL_C39_ANameIsReadAtTheCatalogsPlace(t *testing.T) {
	f := newNaming(t)
	path := f.arrival(t, f.two.Fast, "A Film: it's (2010).mkv", "a film")
	code, answer := f.ingest(t, map[string]any{"path": "fast:/.work/incoming/A Film: it's (2010).mkv", "type": "movie", "title": "A Film"})
	if code != http.StatusOK || f.titleOf(t, path) != answer["itemId"] {
		t.Fatalf("%d %v", code, answer)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1 AND sizebytes = $2`, path, info.Size()); n != 1 {
		t.Errorf("%d sources of the file, read where it lies", n)
	}
}
