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

// aTakenFilm is a film whose original lies in its version's folder, and its
// subtitle file sub among the arrivals, of which its source's record, in sdir,
// keeps the copy subtitle-1.de.srt.
func aTakenFilm(t *testing.T) (f *v2Film, sdir, sub string) {
	t.Helper()
	f = newV2Film(t)
	itemDir, vdir := f.itemDir, library.VersionDir(f.itemDir, filmVersion)
	original := vdir + "/original.mkv"
	sub = f.cfg.Roots(true).Arrivals + "/A Film (2024)/A Film (2024).de.srt"
	librarytest.Write(t, original, []byte("film"))
	librarytest.Write(t, sub, []byte("deutsch"))
	sdir = library.SourceDir(itemDir, filmSource)
	if err := os.RemoveAll(sdir); err != nil {
		t.Fatal(err)
	}
	librarytest.WriteSource(t, sdir, map[string]any{"sourceId": filmSource,
		"sidecars": []map[string]any{{"file": "sources/" + filmSource + "/subtitle-1.de.srt", "kind": "subtitle",
			"sha256": "sha256:" + library.SHA256([]byte("deutsch"))}}}, map[string]string{"subtitle-1.de.srt": "deutsch"})
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET state = 'taken', dir = $2 WHERE id = $1`, filmVersion, vdir)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $2, recordedat = now() WHERE id = $1`, filmSource, original)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'src-f1'`, original)
	// its transcode ended: the record is the packager's to read
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ('t', $1, 'transcode', 'done')`, filmItem)
	return f, sdir, sub
}

// record is the film's worker record, as it is answered.
func (f *v2Film) record() (int, string) {
	w := do(f.h, http.MethodGet, "/api/analyze/items/"+filmItem, "", f.svc)
	return w.Code, w.Body.String()
}

// packaged reports the film's package done with details, and gives those kept.
func (f *v2Film) packaged(t *testing.T, details string) string {
	t.Helper()
	if w := do(f.h, http.MethodPut, "/api/analyze/items/"+filmItem+"/steps/package", `{"status": "done", "details": "`+details+`"}`, f.svc); w.Code != http.StatusOK {
		t.Fatalf("the report: %d %s", w.Code, w.Body)
	}
	return detailsOf(t, f.st, "package")
}

// must fails the test on any of errs.
func must(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// The subtitle files of an original in its version's folder are told by the
// copies its record keeps of them. One that cannot be read, or a record that
// cannot, has the run wait (503), or fail where no wait mends it (500), and is
// told once it can; one that is gone, or that the record keeps no copy of, is
// named in the step. The answer names the file, and not where it lies.
func TestTheCopyOfASubtitleFileIsToldOrTheRunWaits(t *testing.T) {
	f, sdir, sub := aTakenFilm(t)
	other := filepath.Dir(sub) + "/A Film (2024).fr.srt"
	librarytest.Write(t, other, []byte("français"))
	get := f.record
	names := func(body, file string) bool {
		return strings.Contains(body, " "+filepath.Base(file)+" ") && !strings.Contains(body, f.cfg.LibraryRoot)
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
		if code, body := get(); code != c.code || !names(body, sub) {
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
		if code, body := get(); code != http.StatusInternalServerError || !names(body, sub) {
			t.Errorf("a file that may not be read: %d %s, want 500 and the file named", code, body)
		}
		if err := os.Chmod(sub, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	record, err := os.ReadFile(sdir + "/source.json")
	if err != nil {
		t.Fatal(err)
	}
	must(t, os.Remove(sdir+"/source.json"), os.Mkdir(sdir+"/source.json", 0o755))
	if code, body := get(); code != http.StatusServiceUnavailable || !names(body, "source.json") {
		t.Errorf("a record that cannot be read: %d %s, want 503", code, body)
	}
	for says, want := range map[string]string{"subs=1": "subs=1 subs_left_out=unknown",
		"subs=1 subs_missing=x.srt": "subs=1 subs_left_out=unknown subs_missing=x.srt"} {
		if got := f.packaged(t, says); got != want {
			t.Errorf("the names cannot be told: the details are %q, want %q", got, want)
		}
	}
	// Without a subtitle file nobody needs the record.
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET item_id = 'another' WHERE id = 's-de'`)
	if code, body := get(); code != http.StatusOK {
		t.Errorf("a film without subtitle files, its record not to be read: %d %s", code, body)
	}
	if got := f.packaged(t, "subs=0"); got != "subs=0" {
		t.Errorf("a film without subtitle files: the details are %q", got)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET item_id = $1 WHERE id = 's-de'`, filmItem)
	must(t, os.Remove(sdir+"/source.json"), os.WriteFile(sdir+"/source.json", record, 0o644))
	told("the record can be read again")

	// A row that points at the copy, or elsewhere into the library's record, is
	// no other subtitle file, and is not named.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-copy', $1, $2, 'srt', 'de')`,
		filmItem, sdir+"/subtitle-1.de.srt")
	told("a row points at the copy")
	if got := f.packaged(t, "subs=1"); got != "subs=1" {
		t.Errorf("a row points at the copy: the details are %q", got)
	}

	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-fr', $1, $2, 'srt', 'fr')`,
		filmItem, other)
	named := func(want string) {
		t.Helper()
		if got := f.packaged(t, "subs=1"); got != "subs=1 subs_left_out="+want {
			t.Errorf("the details are %q, want %s named", got, want)
		}
	}
	named("A Film (2024).fr.srt")
	must(t, os.Remove(sub))
	named("A Film (2024).de.srt,A Film (2024).fr.srt")
	// By name, in whichever order they are found out.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-zh', $1, $2, 'sup', 'zh')`,
		filmItem, filepath.Dir(sub)+"/A Film (2024).zh.sup")
	named("A Film (2024).de.srt,A Film (2024).fr.srt,A Film (2024).zh.sup")
}

// A subtitle file that a copy tells and that is not there has the run wait while
// its disk may be away, and is told once that is back. One that a person removed
// holds nothing, though it was the last of its folder, or its folder went too.
func TestASubtitleFileWhoseDiskIsAwayIsWaitedForAndOneRemovedIsNot(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, f *v2Film, arrivals, sub string)
		waits  bool
	}{
		"the arrivals' disk is away": {func(t *testing.T, _ *v2Film, arrivals, _ string) {
			must(t, os.Rename(arrivals, arrivals+".away"), os.Mkdir(arrivals, 0o755))
		}, true},
		"the arrivals' folder is missing, and the one around it empty": {func(t *testing.T, _ *v2Film, arrivals, _ string) {
			must(t, os.Rename(arrivals, filepath.Dir(filepath.Dir(arrivals))+"/away"), os.RemoveAll(filepath.Dir(arrivals)), os.Mkdir(filepath.Dir(arrivals), 0o755))
		}, true},
		"it lay in the arrivals themselves, which are empty": {func(t *testing.T, f *v2Film, arrivals, sub string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET path = $1 WHERE id = 's-de'`, arrivals+"/"+filepath.Base(sub))
			must(t, os.RemoveAll(filepath.Dir(sub)))
		}, true},
		"a link to its folder leads nowhere": {func(t *testing.T, _ *v2Film, arrivals, sub string) {
			must(t, os.RemoveAll(filepath.Dir(sub)), os.Symlink(arrivals+"/none", filepath.Dir(sub)))
		}, true},
		"it lay in a library's folder whose volume is not mounted": {func(t *testing.T, f *v2Film, _, sub string) {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f-kids', 'kids', 'archive', '/kids')`)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET path = $1 WHERE id = 's-de'`, filepath.Dir(f.cfg.Roots(true).Arrivals)+"/kids/"+filepath.Base(sub))
		}, true},
		"it was removed, the last of its folder": {func(t *testing.T, _ *v2Film, _, sub string) {
			must(t, os.Remove(sub))
		}, false},
		"its own folder was removed, the last of the film's": {func(t *testing.T, f *v2Film, _, sub string) {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET path = $1 WHERE id = 's-de'`, filepath.Dir(sub)+"/Subs/"+filepath.Base(sub))
			must(t, os.Remove(sub))
		}, false},
		"the film's folder was removed": {func(t *testing.T, _ *v2Film, arrivals, sub string) {
			must(t, os.RemoveAll(filepath.Dir(sub)), os.Mkdir(arrivals+"/Another Film", 0o755))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, sub := aTakenFilm(t)
			arrivals := f.cfg.Roots(true).Arrivals
			c.change(t, f, arrivals, sub)
			code, body := f.record()
			details, want := f.packaged(t, "subs=0"), "subs=0 subs_left_out="+filepath.Base(sub)
			if c.waits {
				want = "subs=0 subs_left_out=unknown"
				if code != http.StatusServiceUnavailable || !strings.Contains(body, " "+filepath.Base(sub)+" ") || strings.Contains(body, f.cfg.LibraryRoot) {
					t.Errorf("%d %s, want 503 and the file named", code, body)
				}
			} else if code != http.StatusOK || strings.Contains(body, "subtitleFiles") {
				t.Errorf("%d %s, want it not told", code, body)
			}
			if details != want {
				t.Errorf("the details are %q, want %q", details, want)
			}
		})
	}
	t.Run("the disk is back", func(t *testing.T) {
		f, sdir, _ := aTakenFilm(t)
		arrivals := f.cfg.Roots(true).Arrivals
		must(t, os.Rename(arrivals, arrivals+".away"), os.Mkdir(arrivals, 0o755))
		if code, body := f.record(); code != http.StatusServiceUnavailable {
			t.Errorf("away: %d %s", code, body)
		}
		must(t, os.Remove(arrivals), os.Rename(arrivals+".away", arrivals))
		if code, body := f.record(); code != http.StatusOK || !strings.Contains(body, sdir+"/subtitle-1.de.srt") {
			t.Errorf("back: %d %s, want the copy", code, body)
		}
	})
}

// The packager alone waits for a subtitle file: the analyzer and the
// transcoder, which ask while the transcode has not ended or the package is
// done, get the record without the subtitle files.
func TestOnlyThePackagerWaitsForASubtitleFile(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	looksFail(t, sub, syscall.ESTALE)
	for steps, waits := range map[string]bool{
		"":                                     false,
		"transcode pending":                    false,
		"transcode in_progress, package done":  false,
		"transcode failed":                     false,
		"transcode done, package pending":      true,
		"transcode done, package in_progress":  true,
		"transcode done, package failed":       true,
		"transcode skipped":                    true,
		"transcode not_applicable":             true,
		"transcode done, package done":         false,
		"package pending":                      true,
		"chapter pending, package done":        false,
		"transcode failed, takein pending":     true,
		"transcode failed, takein in_progress": true,
		"transcode failed, takein done":        false,
		"package failed, takein failed":        true,
	} {
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
		for _, s := range strings.Split(steps, ", ") {
			if step, status, ok := strings.Cut(s, " "); ok {
				storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ($1, $2, $1, $3)`,
					step, filmItem, status)
			}
		}
		code, body := f.record()
		if waits != (code == http.StatusServiceUnavailable) || !waits && (code != http.StatusOK || strings.Contains(body, `"subtitleFiles":`)) {
			t.Errorf("%q: %d %s, want that it waits: %v", steps, code, body, waits)
		}
	}
}

// A path that is not absolute is no file's: it is named, and not looked for
// where the service happens to run.
func TestASubtitleFileOfNoAbsolutePathIsNamed(t *testing.T) {
	f, _, sub := aTakenFilm(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET path = $1 WHERE id = 's-de'`, filepath.Base(sub))
	t.Chdir(filepath.Dir(sub))
	if code, body := f.record(); code != http.StatusOK || strings.Contains(body, "subtitleFiles") {
		t.Errorf("%d %s, want it not told", code, body)
	}
	if got := f.packaged(t, "subs=0"); got != "subs=0 subs_left_out="+filepath.Base(sub) {
		t.Errorf("the details are %q", got)
	}
}
