package library

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What says that a title of 1000 seconds is one of 500: the probe and the
// record of its original, its package, the scan of its packets, and the
// read-through of its frames.
const (
	halfProbed = `probe/format/duration = "500.000000"` + "\nsource/container/durationMs = 500000\n" + picture + "/captionSpan/end = 500.0\n" +
		picture + "/captionWindows/1/start = 50.0\n" + picture + "/captionWindows/1/end = 51.92\n" +
		picture + "/captionWindows/2/start = 150.0\n" + picture + "/captionWindows/2/end = 151.92\n" +
		picture + "/captionWindows/3/start = 250.0\n" + picture + "/captionWindows/3/end = 251.92\n" +
		picture + "/captionWindows/4/start = 350.0\n" + picture + "/captionWindows/4/end = 351.92\n" +
		picture + "/captionWindows/5/start = 450.0\n" + picture + "/captionWindows/5/end = 451.92\n"
	halfPackaged = "package/durationMs = 500000\n" + top + "/durationMs = 500000\n" + top + "/pictures = 12500\n" + heard + "/durationMs = 500000\n"
	halfScanned  = scanned + "/span/end = 500.0\n" + scanned + "/packets = 12500\n"
	halfRead     = readThru + "/packets = 12500\n" + readThru + "/frames = 12500\n" + readThru + "/determined = 11250\n" + readThru +
		"/offCadence = 2500\n"
)

// lengthRows are the lengths of a package beside those of its original: 1000
// seconds of 25 frames each, so that 540 ms (half a second and a frame) are
// between them at most.
var lengthRows = []contractRow{
	{"as long as its original", "", ""},

	// half as long
	{"a package half a film long", halfPackaged, "duration"},
	{"a package that says half a film, its renditions the whole", "package/durationMs = 500000", "duration"},
	{"a picture half a film long", top + "/durationMs = 500000", "duration"},
	{"a sound half a film long", heard + "/durationMs = 500000", "duration"},

	// at the edges of the tolerance
	{"a package shorter by 540 ms", "package/durationMs = 999460", ""},
	{"a package shorter by 541 ms", "package/durationMs = 999459", "duration"},
	{"a picture shorter by 540 ms", top + "/durationMs = 999460", ""},
	{"a picture shorter by 541 ms", top + "/durationMs = 999459", "duration"},
	{"a sound shorter by 540 ms", heard + "/durationMs = 999460", ""},
	{"a sound shorter by 541 ms", heard + "/durationMs = 999459", "duration"},
	{"a package longer by 540 ms", "package/durationMs = 1000540", ""},
	{"a package longer by 541 ms", "package/durationMs = 1000541", "duration"},
	{"a picture longer by 541 ms", top + "/durationMs = 1000541", "duration"},

	// a length the package doesn't say
	{"a package that says no length", "- package/durationMs", "duration"},
	{"a package whose length is null", "package/durationMs = null", "duration"},
	{"a package whose length is 0", "package/durationMs = 0", "duration"},
	{"a package whose length is below 0", "package/durationMs = -1000000", "duration"},
	{"a picture whose length is null", top + "/durationMs = null", "duration"},
	{"a sound whose length is null", heard + "/durationMs = null", "duration"},
	{"a sound that says no length", "- " + heard + "/durationMs", "duration"},
	{"a sound of no segments", heard + "/segments = 0", "duration"},
	{"a package without a picture", "package/renditions/video = []", "duration"},

	// a length the original's records don't say
	{"an original neither its record nor its probe times", "- probe/format/duration\n- source/container/durationMs", bothKeys + " duration"},
	{"an original both time at 0", `probe/format/duration = "0.000000"` + "\nsource/container/durationMs = 0", bothKeys + " duration"},
	{"an original its record alone times", "- probe/format/duration", ""},
	{"an original its probe alone times", "source/container/durationMs = null", ""},
	{"an original whose picture says no start", "- " + atFilm + "/start_time\n- probe/format/start_time", bothKeys + " duration"},
	{"an original without its probe", "probe = null", bothKeys + " duration"},

	// a length that is said twice, and not alike
	{"a record of half the film, its probe of the whole, a half package", "source/container/durationMs = 500000\n" + halfPackaged,
		"closedCaptions duration"},
	{"a probe of half the film, its record of the whole, a half package", `probe/format/duration = "500.000000"` + "\n" + halfPackaged, "duration"},
	{"a probe of half the film whose sound lasts to the end, a half package", halfProbed + halfPackaged + halfRead + halfScanned +
		`probe/streams/1/tags/DURATION = "00:16:40.000000000"`, "duration"},

	// a probe that is itself short, and a package just as short: no length
	// tells, and what else was read of the file has to
	{"a probe of a part of the file", halfProbed + halfPackaged + halfRead + halfScanned + `probe/format/size = "2147483648"`, bothKeys},
	{"a probe of half the film, every packet scanned", halfProbed + halfPackaged + halfRead, "closedCaptions"},
	{"a probe of half the film that counts the frames of the whole", halfProbed + halfPackaged + halfRead + halfScanned +
		atFilm + `/tags/NUMBER_OF_FRAMES = "25000"`, bothKeys},
	{"a file that breaks off, its header of the whole film, a half package", halfPackaged + halfRead + halfScanned, bothKeys + " duration"},
	{"a file that breaks off, its header of the whole film, a package that says it is whole", halfRead + halfScanned, bothKeys},
	// every record is of the half that was there when it was read: nothing of
	// the records tells that from a film of 500 seconds. The file does, right
	// before it goes (TestAnOriginalRecordedWhileHalfOfItWasThereIsKept)
	{"every record of half the film", halfProbed + halfPackaged + halfRead + halfScanned, ""},
}

// No package shorter than its original lets it go, and none whose length, or
// the original's, isn't told; the record logic says the same of each.
func TestNoPackageShorterThanItsOriginalLetsItGo(t *testing.T) { askRows(t, lengthRows) }

// An original that was recorded, probed and packaged while only half of it was
// there passes every rule of the records. It is another file by the time it
// goes, and stays.
func TestAnOriginalRecordedWhileHalfOfItWasThereIsKept(t *testing.T) {
	original := filepath.Join(t.TempDir(), "original.mkv")
	half := strings.Repeat("the first half of the film. ", 10000)
	if err := os.WriteFile(original, []byte(half), 0o644); err != nil {
		t.Fatal(err)
	}
	size, qh1, err := QH1(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := isRecordedOriginal(original, size, &qh1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte(half+"the other half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if isRecordedOriginal(original, size, &qh1) == nil {
		t.Error("a file that grew since it was recorded passes for the one recorded")
	}
}

// halfAFilm has the package of a whole title hold 504 of its 1000 seconds: half
// of its segments, and lengths that say so where told.
func halfAFilm(t *testing.T, told bool) func(w *wholeTitle) {
	return func(w *wholeTitle) {
		for _, kind := range []string{"video", "audio"} {
			r := obj(t, w.Package, "renditions", kind, 0)
			r["segments"] = 84
			if told {
				r["durationMs"] = 504000
			}
		}
	}
}

// A package that holds half a film never lets its original go where its record
// says how long it is, as a whole, in its picture or in a sound: the port and
// the record logic both keep the original for the length.
func TestAPackageOfHalfAFilmKeepsItsOriginal(t *testing.T) {
	for name, change := range map[string]func(w *wholeTitle){
		"its renditions say so": halfAFilm(t, true),
		"it says so itself": func(w *wholeTitle) {
			halfAFilm(t, true)(w)
			w.Package["durationMs"] = 504000
		},
		"its sound alone is short": func(w *wholeTitle) {
			obj(t, w.Package, "renditions", "audio", 0)["durationMs"] = 504000
		},
	} {
		w := wholeTitleIn(t, t.TempDir(), change)
		mine, theirs := w.askedOfBoth(t)
		if mine["duration"] == "" || theirs["duration"] != mine["duration"] {
			t.Errorf("%s: the port says %q of its length, the record logic %q; want both to keep it for it", name, mine["duration"], theirs["duration"])
		}
	}
}

// askedOfBoth is what the port and the vendored record logic say of the title
// as its records lie on the disk, its version's package the only one.
func (w *wholeTitle) askedOfBoth(t *testing.T) (mine, theirs map[string]string) {
	t.Helper()
	version, pkg := readDoc(t, VersionDir(w.ItemDir, w.VersionID), VersionFile), readDoc(t, VersionDir(w.ItemDir, w.VersionID), PackageFile)
	src, probe := readDoc(t, SourceDir(w.ItemDir, w.SourceID), "source.json"), readDoc(t, SourceDir(w.ItemDir, w.SourceID), ProbeFile)
	mine = VersionGate(VersionGateOf{Version: version, Sources: []any{src}, Package: pkg, Packages: []any{pkg}, Probes: []any{probe}})
	return mine, askRecordLogic(t, version, src, pkg, probe)
}

// readDoc is the record name of the folder dir.
func readDoc(t *testing.T, dir, name string) Doc {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	d, err := DecodeDoc(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// askRecordLogic is what the vendored record logic's version_gate says of a
// title of one original, its version's package the only one.
func askRecordLogic(t *testing.T, version, source, pkg, probe Doc) map[string]string {
	t.Helper()
	contractFiles(t)
	in, err := json.Marshal([]any{version, source, pkg, probe})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(contractPython(t), "-I", "-B", "-c", `import importlib.util, json, sys
s = importlib.util.spec_from_file_location("rec", sys.argv[1]); m = importlib.util.module_from_spec(s); s.loader.exec_module(m)
version, source, package, probe = json.load(sys.stdin)
print(json.dumps(m.version_gate(version, [source], package, None, [package], [probe], [[]])))`, recordLogicFile)
	cmd.Stdin = strings.NewReader(string(in))
	said, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var held map[string]*string
	if err := json.Unmarshal(said, &held); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	out := map[string]string{}
	for k, why := range held {
		out[k] = deref(why)
	}
	return out
}
