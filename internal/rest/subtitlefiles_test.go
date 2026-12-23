package rest

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// looksFail has every look at the subtitle file at path answer err, until the
// test ends.
func looksFail(t *testing.T, path string, err error) (mended func()) {
	t.Helper()
	was := statSubtitle
	mended = func() { statSubtitle = was }
	t.Cleanup(mended)
	statSubtitle = func(p string) (os.FileInfo, error) {
		if p == path {
			return nil, &fs.PathError{Op: "stat", Path: p, Err: err}
		}
		return was(p)
	}
	return mended
}

func detailsOf(t *testing.T, st *store.Store, step string) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(details, '-') FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND step = $2`, filmItem, step).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A subtitle file beside the source that the catalog has a row for is told to
// the packager when it is there, when it is not, and when it cannot be looked
// at. One that is no regular file, too large, of another kind or elsewhere is not
// told, and the step that ends without it names it, whatever the packager says.
func TestASubtitleFileIsToldOrNamed(t *testing.T) {
	const name = "A Film (2024).de.srt"
	for what, c := range map[string]struct {
		path string // "" for name in the source's folder
		make func(t *testing.T, path string)
		look error
		told bool
	}{
		"there":              {told: true},
		"not there":          {look: syscall.ENOENT, told: true},
		"its folder is none": {look: syscall.ENOTDIR, told: true},
		"a stale handle":     {look: syscall.ESTALE, told: true},
		"no answer":          {look: syscall.ETIMEDOUT, told: true},
		"an I/O error":       {look: syscall.EIO, told: true},
		"denied":             {look: syscall.EACCES, told: true},
		"links in a circle":  {look: syscall.ELOOP},
		"a folder": {make: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		"too large": {make: func(t *testing.T, path string) {
			if err := os.Truncate(path, maxSubtitleFileBytes+1); err != nil {
				t.Fatal(err)
			}
		}},
		"elsewhere":       {path: "/Another Film/A Film (2024).de.srt"},
		"of another kind": {path: "/A Film (2024)/A Film (2024).de.sup"},
	} {
		t.Run(what, func(t *testing.T) {
			st := storetest.Open(t)
			cfg := testConfig(t.TempDir())
			aFilm(t, st, cfg.NFSRoot)
			h, iss := server(t, st, cfg)
			svc := iss.Service(t, "zaentrum-manager")
			if c.path == "" {
				c.path = "/A Film (2024)/" + name
			}
			path := cfg.NFSRoot + c.path
			files(t, cfg.NFSRoot, map[string]int64{c.path: 0})
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s', $1, $2, 'srt', 'de')`,
				filmItem, path)
			if c.make != nil {
				c.make(t, path)
			}
			if c.look != nil {
				looksFail(t, path, c.look)
			}
			s, _ := recordOf(t, h, svc, "/api/analyze/items/"+filmItem)["subtitleFiles"].([]any)
			if (len(s) == 1) != c.told || c.told && s[0].(map[string]any)["path"] != path {
				t.Errorf("told %v, want it told: %v", s, c.told)
			}
			report := func(step, body string) string {
				t.Helper()
				if w := do(h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/"+step, body, svc); w.Code != http.StatusOK {
					t.Fatalf("the report: %d %s", w.Code, w.Body)
				}
				return detailsOf(t, st, step)
			}
			base := filepath.Base(path)
			named := " subs_left_out=" + base
			if c.told {
				named = ""
			}
			for _, r := range []struct{ step, status, says, want string }{
				{"package", "in_progress", "size=1", "size=1"},
				{"package", "done", "size=1 subs=0", "size=1 subs=0" + named},
				{"package", "done", "size=1 subs_missing=x, y.srt", "size=1" + named + " subs_missing=x, y.srt"},
				{"package", "done", "size=1 subs_missing=x.srt," + base, "size=1 subs_missing=x.srt," + base},
				{"takein", "done", "original=o.mkv", "original=o.mkv" + named},
				{"transcode", "done", "codec=hevc", "codec=hevc"},
			} {
				if got := report(r.step, `{"status": "`+r.status+`", "details": "`+r.says+`"}`); got != r.want {
					t.Errorf("%s %s of %q: the details are %q, want %q", r.step, r.status, r.says, got, r.want)
				}
			}
			want := strings.TrimSpace(named)
			if want == "" {
				want = "-"
			}
			if got := report("package", `{"status": "done"}`); got != want {
				t.Errorf("a report without details: %q, want %q", got, want)
			}
		})
	}
}

// The subtitle files of an original in its version's folder are told by the
// copies its record keeps of them. One that cannot be read, or a record that
// cannot, has the run wait (503), or fail where no wait mends it (500), and is
// told once it can; one that is not there, or that the record keeps no copy of,
// is named in the step.
func TestTheCopyOfASubtitleFileIsToldOrTheRunWaits(t *testing.T) {
	f := newV2Film(t)
	itemDir, vdir := f.itemDir, library.VersionDir(f.itemDir, filmVersion)
	original := vdir + "/original.mkv"
	sub := f.cfg.Roots(true).Arrivals + "/A Film (2024)/A Film (2024).de.srt"
	other := filepath.Dir(sub) + "/A Film (2024).fr.srt"
	librarytest.Write(t, original, []byte("film"))
	librarytest.Write(t, sub, []byte("deutsch"))
	librarytest.Write(t, other, []byte("français"))
	sdir := library.SourceDir(itemDir, filmSource)
	if err := os.RemoveAll(sdir); err != nil {
		t.Fatal(err)
	}
	librarytest.WriteSource(t, sdir, map[string]any{"sourceId": filmSource,
		"sidecars": []map[string]any{{"file": "sources/" + filmSource + "/subtitle-1.de.srt", "kind": "subtitle",
			"sha256": "sha256:" + library.SHA256([]byte("deutsch"))}}}, map[string]string{"subtitle-1.de.srt": "deutsch"})
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET state = 'taken', dir = $2 WHERE id = $1`, filmVersion, vdir)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, recordedat = now() WHERE id = $1`, filmSource, original)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'src-f1'`, original)
	get := func() (int, string) {
		w := do(f.h, http.MethodGet, "/api/analyze/items/"+filmItem, "", f.svc)
		return w.Code, w.Body.String()
	}
	told := func(when string) {
		t.Helper()
		if code, body := get(); code != http.StatusOK || !strings.Contains(body, `"path":"`+sdir+`/subtitle-1.de.srt"`) {
			t.Errorf("%s: %d %s, want the copy", when, code, body)
		}
	}
	told("the file is there")
	for _, c := range []struct {
		err  error
		code int
	}{{syscall.ESTALE, http.StatusServiceUnavailable}, {syscall.EIO, http.StatusServiceUnavailable}, {syscall.EACCES, http.StatusInternalServerError}} {
		mended := looksFail(t, sub, c.err)
		if code, body := get(); code != c.code || !strings.Contains(body, sub) {
			t.Errorf("%v: %d %s, want %d and the file named", c.err, code, body, c.code)
		}
		mended()
	}
	told("the file can be read again")

	// Seen, and not read: a file of no reading rights, a record that is a folder.
	if os.Getuid() != 0 {
		if err := os.Chmod(sub, 0); err != nil {
			t.Fatal(err)
		}
		if code, _ := get(); code != http.StatusInternalServerError {
			t.Errorf("a file that may not be read: %d, want 500", code)
		}
		if err := os.Chmod(sub, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record, err := os.ReadFile(sdir + "/source.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(sdir+"/source.json"), os.Mkdir(sdir+"/source.json", 0o755)); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, "source.json") {
		t.Errorf("a record that cannot be read: %d %s, want 503", code, body)
	}
	if err := errors.Join(os.Remove(sdir+"/source.json"), os.WriteFile(sdir+"/source.json", record, 0o644)); err != nil {
		t.Fatal(err)
	}
	told("the record can be read again")

	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-fr', $1, $2, 'srt', 'fr')`,
		filmItem, other)
	named := func(want string) {
		t.Helper()
		if w := do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/package", `{"status": "done", "details": "subs=1"}`, f.svc); w.Code != http.StatusOK {
			t.Fatalf("the report: %d %s", w.Code, w.Body)
		}
		if got := detailsOf(t, f.st, "package"); got != "subs=1 subs_left_out="+want {
			t.Errorf("the details are %q, want %s named", got, want)
		}
	}
	named("A Film (2024).fr.srt")
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	named("A Film (2024).de.srt,A Film (2024).fr.srt")
}
