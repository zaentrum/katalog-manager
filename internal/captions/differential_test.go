package captions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// The record logic the differential holds the gate to is the schemas'
// tools/libv2_records.py, vendored with the contract's other files in
// internal/library/testdata/contract and pinned by its sha256.
const (
	differentialDir      = "testdata/differential"
	recordLogicFile      = "../library/testdata/contract/tools/libv2_records.py"
	recordLogicSHA256    = "249ab1530fd80f3c71c7e517a1811618d4650dd6c9584adb2d7d1a35efa98199"
	differentialMaxShown = 40
	// differentialSource is the source the inputs are of (differential.py's
	// SOURCE), its records in the folder its id names
	differentialSource = "a0a0a0a0-0000-4000-8000-0000000000a0"
)

// The generator, pinned by its sha256 as the record logic is (a change to
// it is one made on purpose, its pin with it), and the least it must make:
// of every input, and of each family (the part of an id before its first
// /), so that a generator that makes fewer compares fewer and fails.
const generatorSHA256 = "9c86f3543873a4a4d1b63b34cf779b82485c07f96ae5bed1078410432b2eaad3"

var differentialFloor = map[string]int{"": 64780, "C": 3426, "E": 227, "J": 168, "L": 481, "P": 594, "R": 58243, "S": 247, "W": 1018, "X": 375}

// differentialCase is one input of the differential: the files of an item
// folder as text, and a read's report (its "original") as text; nil: none.
type differentialCase struct {
	ID      string  `json:"id"`
	Source  *string `json:"source"`
	Probe   *string `json:"probe"`
	Package *string `json:"package"`
	Version *string `json:"version"`
	Others  []struct {
		ID      string  `json:"id"`
		Package *string `json:"package"`
		Version *string `json:"version"`
	} `json:"others"`
	Read *string `json:"read"`
}

func putText(t *testing.T, path string, text *string) {
	t.Helper()
	if text == nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(*text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The gate keeps what the record logic keeps, asked as the service asks it:
// of the files of an item folder, and of a read taken the way the PUT takes
// one and kept the way the catalog keeps one. differential.py makes the
// inputs (a whole title's records, its stored probe, its packages, and a
// read's report with its scan, each varied at every edge the contract draws,
// and as a text no loader reads), the gate says what it does with each and
// what the port of the contract's check in it answered, and the vendored
// record logic what the contract says. Where the record logic keeps an
// original the gate lets none go, and the port names each key it names, with
// its reason, word for word: any other input fails the test, but for the
// times only Python's float() reads (portHoldsAlone), which the port keeps. Of
// a read the PUT refused, a scan of no stream it names, or a probe or a
// version's record the catalog's loader takes for none, the port is held to
// what the record logic says without it (asked_with there).
// The inputs the gate keeps and the record logic lets go are counted by their
// kind. The generator is pinned, and it must have made at least the inputs it
// makes now (differentialFloor), of every family. It needs python3 (3.11 or
// later); CI has it, and fails without it; CI runs it once more where the
// compiler fuses (TestTheBuildFusesAMultiplyAndAnAdd). The port alone, of more
// records and of two changes at a time: TestThePortAnswersAsTheContract of
// internal/library.
func TestTheGateHoldsWhatTheRecordLogicHolds(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("the differential needs python3, which CI has: none is on the PATH")
		}
		t.Skip("no python3 on the PATH: the differential is not run")
	}
	b, err := os.ReadFile(recordLogicFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := library.SHA256(b); got != recordLogicSHA256 {
		t.Fatalf("libv2_records.py: sha256 %s; want %s, the record logic as vendored", got, recordLogicSHA256)
	}
	if b, err := os.ReadFile(filepath.Join(differentialDir, "differential.py")); err != nil {
		t.Fatal(err)
	} else if got := library.SHA256(b); got != generatorSHA256 {
		t.Fatalf("differential.py: sha256 %s; want %s, the generator as pinned", got, generatorSHA256)
	}
	tmp := t.TempDir()
	cases, goOut, summary := filepath.Join(tmp, "cases.jsonl"), filepath.Join(tmp, "go.out"), filepath.Join(tmp, "summary.json")
	script := filepath.Join(differentialDir, "differential.py")
	if out, err := exec.Command(py, "-I", "-B", script, "gen", cases).CombinedOutput(); err != nil {
		t.Fatalf("differential.py gen: %v\n%s", err, out)
	}
	f, err := os.Open(cases)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out, err := os.Create(goOut)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	base := t.TempDir()
	n := 0
	families := map[string]int{}
	for sc.Scan() {
		var c differentialCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("case %d: %v", n, err)
		}
		n++
		family, _, _ := strings.Cut(c.ID, "/")
		families[family]++
		dir := filepath.Join(base, fmt.Sprint(n))
		verdict, note, why, held := gateVerdict(t, dir, c)
		port, err := json.Marshal(held)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", c.ID, verdict, clean(note), clean(why), port)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	cmp, err := exec.Command(py, "-I", "-B", script, "cmp", cases, goOut, summary).CombinedOutput()
	if err != nil {
		t.Fatalf("differential.py cmp: %v\n%s", err, cmp)
	}
	var s struct {
		Cases     int            `json:"cases"`
		Asked     int            `json:"asked"`
		Agree     map[string]int `json:"agree"`
		Must      [][]string     `json:"must"`
		Lesser    map[string]int `json:"lesser"`
		PortLoose [][]string     `json:"port_loose"`
		PortOther [][]string     `json:"port_other"`
	}
	sb, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sb, &s); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", strings.TrimSpace(string(cmp)))
	if keep := os.Getenv("DIFFERENTIAL_KEEP"); keep != "" {
		// the inputs, the gate's verdicts and the comparison, kept to read
		for _, name := range []string{"cases.jsonl", "go.out", "summary.json"} {
			if b, err := os.ReadFile(filepath.Join(tmp, name)); err == nil {
				_ = os.WriteFile(filepath.Join(keep, name), b, 0o644)
			}
		}
	}
	t.Logf("agree %v; the gate keeps and the record logic lets go, by kind: %v", s.Agree, s.Lesser)
	if s.Cases != n || n < differentialFloor[""] {
		t.Fatalf("the comparison read %d cases of %d; want at least %d", s.Cases, n, differentialFloor[""])
	}
	for family, least := range differentialFloor {
		if family != "" && families[family] < least {
			t.Errorf("the generator made %d inputs of %s; want at least %d", families[family], family, least)
		}
	}
	for i, m := range s.Must {
		if i == differentialMaxShown {
			break
		}
		t.Errorf("the gate lets go where the record logic holds: %v", m)
	}
	for i, m := range s.PortLoose {
		if i == differentialMaxShown {
			break
		}
		t.Errorf("the port lets go what the record logic holds: %v", m)
	}
	if len(s.Must) > 0 || len(s.PortLoose) > 0 {
		t.Errorf("%d inputs the gate lets go where the record logic holds, %d the port lets go a key of", len(s.Must),
			len(s.PortLoose))
	}
	// the port was asked of nearly all: of the others a record can't be read
	// at all, which keeps them before it is asked
	if s.Asked < n*9/10 {
		t.Errorf("the port was asked of %d inputs of %d", s.Asked, n)
	}
	other := 0
	for _, m := range s.PortOther {
		if portHoldsAlone(m[0]) {
			continue
		}
		if other++; other <= differentialMaxShown {
			t.Errorf("the port says something else than the record logic: %v", m)
		}
	}
	if other > 0 {
		t.Errorf("%d inputs the port says something else of", other)
	}
}

// portHoldsAlone reports whether the case id is of a kind the port holds and
// the record logic reads: a time of the plan written as Python's float()
// alone reads it (its digits split by underscores, or of another width), which
// is no plan here, and holds.
func portHoldsAlone(id string) bool {
	return strings.HasPrefix(id, "P/") && (strings.HasSuffix(id, "/underscore") || strings.HasSuffix(id, "/fullwidth"))
}

func clean(s string) string {
	s = strings.NewReplacer("\n", " ", "\t", " ").Replace(s)
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// gateVerdict is what the gate does with the case c, its files written in
// the item folder dir: GOES, KEPT or ERR, how the PUT took its read, why, and
// what the contract's check in it named (nil: kept before it was asked).
func gateVerdict(t *testing.T, dir string, c differentialCase) (verdict, note, why string, held map[string]string) {
	t.Helper()
	// the checksums and the marker beside the package, which stand for it
	// (differential.py's SUMS_TEXT)
	sums := strings.Repeat("0", 64) + "  version.json\n"
	putText(t, filepath.Join(dir, "versions", "v-a", "checksums.sha256"), &sums)
	if c.Package != nil {
		marker := "sha256:" + library.SHA256([]byte(*c.Package)) + "\n"
		putText(t, filepath.Join(dir, "versions", "v-a", ".complete"), &marker)
	}
	putText(t, filepath.Join(dir, "sources", differentialSource, "source.json"), c.Source)
	putText(t, filepath.Join(dir, "sources", differentialSource, "ffprobe.json"), c.Probe)
	putText(t, filepath.Join(dir, "versions", "v-a", "package.json"), c.Package)
	putText(t, filepath.Join(dir, "versions", "v-a", "version.json"), c.Version)
	for _, o := range c.Others {
		putText(t, filepath.Join(dir, "versions", o.ID, "package.json"), o.Package)
		putText(t, filepath.Join(dir, "versions", o.ID, "version.json"), o.Version)
		if o.Package == nil && o.Version == nil {
			_ = os.MkdirAll(filepath.Join(dir, "versions", o.ID), 0o775)
		}
	}
	facts := library.GateFacts{}
	note = "no read"
	if c.Read != nil {
		body := `{"token": "t", "original": ` + *c.Read + `}`
		var rep Report
		switch k := RepeatedKey([]byte(body)); {
		case k != "":
			note = "PUT 400: key twice " + k
		default:
			if err := json.Unmarshal([]byte(body), &rep); err != nil || rep.Original == nil {
				note = fmt.Sprintf("PUT 400: %v", err)
				break
			}
			o, err := rep.Original.check()
			switch {
			case err != nil:
				note = "PUT 400: " + err.Error()
			case !o.read && !o.found:
				note = "PUT kept as failed: " + o.why
				facts.CaptionsFailed = o.why
			default:
				var ws []library.CaptionWindow
				if err := json.Unmarshal(o.windows, &ws); err != nil {
					t.Fatalf("case %s: stored windows: %v", c.ID, err)
				}
				facts.Captions = &library.CaptionsRead{Windows: ws, Duration: o.duration, Span: o.span, Gop: o.gop,
					CaptionStreams: o.streams, OffList: rep.Original.OffList, Report: o.report}
				note = "read"
			}
		}
	}
	g, err := library.ReadGateWith(dir, "v-a", facts, differentialSource)
	switch {
	case err != nil:
		return "ERR", note, err.Error(), nil
	case g.Unknown != "":
		return "KEPT", note, "unknown: " + g.Unknown, g.Contract()
	case len(g.Beyond()) > 0:
		return "KEPT", note, "beyond: " + strings.Join(g.Beyond(), ",") + " | " + g.Scan + " | " + g.Captions,
			g.Contract()
	}
	return "GOES", note, "", g.Contract()
}
