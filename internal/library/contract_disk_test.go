package library

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// diskVectors are the questions the schemas' own tests ask of what is asked
// right before a deletion, with the files they ask it of (gate-vectors.py).
const diskVectors = contractDir + "/disk-vectors.jsonl.gz"

// diskVectorsLeast is how many of them there are at least.
const diskVectorsLeast = 140

// Right before a deletion the port finds a problem wherever the record logic
// does, and none where it finds none: of the files of every question the
// schemas' tests ask of it.
func TestThePortAnswersTheContractsDiskVectors(t *testing.T) {
	contractFiles(t)
	f, err := os.Open(diskVectors)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var blobs [][]byte
	asked, goes, stricter := 0, 0, 0
	for _, line := range jsonLines(t, z) {
		if b, ok := pyGet(line, "blob").(string); ok {
			body, err := base64.StdEncoding.DecodeString(b)
			if err != nil {
				t.Fatal(err)
			}
			blobs = append(blobs, body)
			continue
		}
		q := pyDict(pyGet(line, "disk"))
		top := t.TempDir()
		for _, e := range pyList(pyGet(q, "tree")) {
			of := pyList(e)
			path := filepath.Join(top, of[0].(string))
			var err error
			switch of[1] {
			case "folder":
				err = os.Mkdir(path, 0o755)
			case "link":
				to := of[2].(string)
				if strings.HasPrefix(to, "@") {
					to = top + to[1:]
				}
				err = os.Symlink(to, path)
			case "same":
				err = os.Link(filepath.Join(top, of[2].(string)), path)
			case "file":
				n, _ := contractCount(of[2])
				err = os.WriteFile(path, blobs[n], 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		says := pyList(pyGet(line, "says"))
		original, _ := contractCount(says[0])
		pkg, _ := contractCount(says[1])
		name, _ := pyGet(q, "original").(string)
		folder, _ := pyGet(q, "folder").(string)
		sha, _ := pyGet(q, "sha256").(string)
		record, _ := pyGet(q, "package").(Doc)
		asked++
		got := contractDeletionProblems(context.Background(), top+"/"+name, sha, top+"/"+folder, record)
		if want := original+pkg == 0; want && len(got.original) == 0 && len(got.pkg) == 1 &&
			strings.Contains(got.pkg[0], name+": "+SumsFile+" lists it") {
			// an original the version keeps in its folder and its checksums
			// list: the catalog's own check of a version takes it for a file of
			// the package, whose checksums fail once it is gone, and keeps it
			stricter++
		} else if got.none() != want {
			t.Errorf("question %d, of %s and %s: %q; the record logic finds %d problems of the original and %d of the package", asked, name,
				folder, got.all(), original, pkg)
		} else if want {
			goes++
		}
	}
	if asked < diskVectorsLeast || goes < 10 {
		t.Errorf("%d questions, %d without a problem; want %d and 10 at least", asked, goes, diskVectorsLeast)
	}
	if stricter > 1 {
		t.Errorf("%d originals are kept for lying among the checksums' files; the contract's tests ask of one", stricter)
	}
	t.Logf("%d questions of files, %d without a problem, %d the catalog alone keeps", asked, goes, stricter)
}

// wholeOnDisk is a whole title's version on the disk, its original beside it.
func wholeOnDisk(t *testing.T, change func(w *wholeTitle)) (ask func() diskProblems, w *wholeTitle) {
	t.Helper()
	w = wholeTitleIn(t, t.TempDir(), change)
	original := filepath.Join(t.TempDir(), "original.mkv")
	if err := os.WriteFile(original, []byte("the original"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := VersionDir(w.ItemDir, w.VersionID)
	return func() diskProblems {
		pkg, err := readWritten(filepath.Join(dir, PackageFile), true)
		if err != nil {
			t.Fatal(err)
		}
		return contractDeletionProblems(context.Background(), original, "sha256:"+SHA256([]byte("the original")), dir, pkg)
	}, w
}

// A package of half a film whose record says it is whole, by the lengths and by
// the count of what is there, passes the check of the records, the contract's
// and the port's. What its playlists last keeps the original.
func TestAPackageOfHalfAFilmCalledWholeKeepsItsOriginal(t *testing.T) {
	ask, w := wholeOnDisk(t, halfAFilm(t, false))
	if mine, theirs := w.askedOfBoth(t); len(mine)+len(theirs) > 0 {
		t.Errorf("the port holds it by its records (%v), or the record logic does (%v): what its playlists last is no longer what keeps it", mine, theirs)
	}
	if got := ask(); got.none() || len(got.pkg) != 2 || !strings.Contains(got.all(), "lasts 504.000 s, and package.json says 1000000 ms") {
		t.Errorf("a package of half a film whose record says it is whole: %q; want it kept for each rendition", got.all())
	}
	if ask, _ := wholeOnDisk(t, nil); !ask().none() {
		t.Errorf("a whole one: %q; want no problem", ask().all())
	}
}

// A picture or a sound of which the package record says no length, or none a
// playlist can come to, keeps the original whatever its playlist lasts. So does
// one longer than its playlist by more than half a second and half a
// millisecond for each of its 167 segments of 6 s; a shorter one goes.
func TestAPlaylistIsHeldToTheLengthItsRecordSays(t *testing.T) {
	for _, kind := range []string{"video", "audio"} {
		for _, c := range []struct {
			name string
			says any
			want string
		}{
			{"nothing", nil, "has no length: package.json says None ms"},
			{"a text", "1000000", "has no length: package.json says '1000000' ms"},
			{"a truth value", true, "has no length: package.json says True ms"},
			{"a list", []any{json.Number("1000000")}, "has no length: package.json says [1000000] ms"},
			{"0", json.Number("0"), "has no length: package.json says 0 ms"},
			{"below 0", json.Number("-1"), "has no length: package.json says -1 ms"},
			{"less than its playlist", json.Number("1"), ""},
			{"as long as its playlist", json.Number("1002000"), ""},
			{"longer by 583 ms", json.Number("1002583"), ""},
			{"longer by 584 ms", json.Number("1002584"), "lasts 1002.000 s, and package.json says 1002584 ms"},
		} {
			ask, _ := wholeOnDisk(t, func(w *wholeTitle) {
				r := obj(t, w.Package, "renditions", kind, 0)
				if r["durationMs"] = c.says; c.says == nil {
					delete(r, "durationMs")
				}
			})
			got := ask()
			if c.want == "" {
				if !got.none() {
					t.Errorf("%s, its record saying %s: %q; want no problem", kind, c.name, got.all())
				}
				continue
			}
			if len(got.original) != 0 || len(got.pkg) != 1 || !strings.HasPrefix(got.pkg[0], "renditions."+kind+"[0] "+c.want) {
				t.Errorf("%s, its record saying %s: %q; want %q alone", kind, c.name, got.all(), c.want)
			}
		}
	}
}

// A folder of the version that can't be listed keeps the original: it may hold
// a link to it.
func TestAFolderThatCannotBeListedKeepsTheOriginal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every folder")
	}
	ask, w := wholeOnDisk(t, nil)
	shut := filepath.Join(VersionDir(w.ItemDir, w.VersionID), "notes")
	if err := os.Mkdir(shut, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
	if got := ask(); got.none() {
		t.Error("a folder that can't be listed is no problem")
	}
}

// A segment is a whole part of a movie where every box of it has a name that can
// be printed, or begins with the copyright sign, and what follows one that has
// none is no box.
func TestABoxWithoutANameIsNoPartOfAMovie(t *testing.T) {
	box := func(name, body string) string { return "\x00\x00\x00" + string(rune(8+len(body))) + name + body }
	parts := box("moof", "of what") + box("mdat", "a picture")
	for name, whole := range map[string]bool{"free": true, "a  ~": true, "\xa9nam": true,
		"\x1free": false, "fre\x7f": false, "\x00\x00\x00\x00": false, "fr\x80e": false, "\xffree": false, "\xaanam": false} {
		path := filepath.Join(t.TempDir(), "seg.m4s")
		if err := os.WriteFile(path, []byte(parts+box(name, "more")), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := moviePart(path, "moof", "mdat"); err != nil || got != whole {
			t.Errorf("a segment with a box named %q: whole %v, %v; want %v", name, got, err, whole)
		}
	}
}

// jsonLines are the objects of the lines r reads.
func jsonLines(t *testing.T, r io.Reader) []Doc {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	var out []Doc
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		d, err := DecodeDoc([]byte(l))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}
