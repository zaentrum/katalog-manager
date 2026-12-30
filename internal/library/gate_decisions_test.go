package library

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// gateDecisions holds what the gate decided of each title of askedOnDisk
// before an original's kept reasons had codes: goes or kept, what it lacks and
// a hash of every word it says of it.
const gateDecisions = "testdata/gate/decisions.json"

// askedOnDisk asks the gate, with the contract's check, of the whole title and
// of each change of it the check's own tests make, as the title lies in the
// library, and gives do the row's name, the title's folder and the answer.
func askedOnDisk(t *testing.T, do func(name, dir string, g Gate)) {
	t.Helper()
	withTheContract(t)
	keep := sourceRecordCheck
	sourceRecordCheck = sourceRecordRefused
	t.Cleanup(func() { sourceRecordCheck = keep })
	root := t.TempDir()
	for n, r := range slices.Concat(contractRows, countRows, lengthRows) {
		docs := r.changed(t)
		w := wholeRecords(t, wholeSource, 0, "", "")
		// what is no object is written over the file it stands in
		raw := map[string]any{}
		take := func(name, file string, into *map[string]any) {
			if m, ok := docs[name].(map[string]any); ok {
				*into = m
			} else {
				raw[file] = docs[name]
			}
		}
		take("source", "sources/"+w.SourceID+"/source.json", &w.Source)
		take("probe", "sources/"+w.SourceID+"/"+ProbeFile, &w.Probe)
		take("package", "versions/"+w.VersionID+"/"+PackageFile, &w.Package)
		take("version", "versions/"+w.VersionID+"/"+VersionFile, &w.Version)
		if read, ok := docs["read"].(map[string]any); ok {
			w.Read = map[string]any{"captionWindows": read["windows"]}
			for k, v := range read {
				if k != "windows" {
					w.Read[k] = v
				}
			}
		}
		dir := filepath.Join(root, fmt.Sprint(n))
		w.Write(t, dir, librarytest.WholePackage, nil)
		for file, v := range raw {
			if err := os.WriteFile(filepath.Join(dir, file), librarytest.JSON(t, v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		do(fmt.Sprintf("%03d %s", n, r.is), dir, w.gate(t))
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}

// decided is what the gate decided of the title in dir, as gateDecisions keeps
// it.
func decided(dir string, g Gate) string {
	out := "goes"
	if g.Keeps() != "" {
		out = "kept"
	}
	said := fmt.Sprintf("%q", []any{g.Keeps(), g.Unknown, g.Scan, g.Captions, g.Labels, g.Beyond(), g.Accepts(),
		g.OnlyCaptionsUnknown(), g.Reasons()})
	words := sha256.Sum256([]byte(strings.ReplaceAll(said, dir, "")))
	return fmt.Sprintf("%s [%s] %x", out, strings.Join(g.Lost, " "), words[:6])
}

// That a kept original's reasons have codes changes no decision of the gate and
// no word it says: of every title the check's tests make, it answers what it
// answered before.
func TestTheGateDecidesAsBeforeItsReasonsHadCodes(t *testing.T) {
	got := map[string]string{}
	askedOnDisk(t, func(name, dir string, g Gate) { got[name] = decided(dir, g) })
	if to := os.Getenv("KATALOG_WRITE_GATE_DECISIONS"); to != "" {
		b, err := json.MarshalIndent(got, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(gateDecisions)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&want); err != nil {
		t.Fatal(err)
	}
	for name, w := range want {
		is := got[name]
		if strings.HasSuffix(name, " windows whose file is null") {
			// two whys of this one take turns, from one run to the next, as
			// they did before: what is decided is held to, not its words
			is, w = is[:strings.LastIndex(is, " ")+1], w[:strings.LastIndex(w, " ")+1]
		}
		if is != w {
			t.Errorf("%s: %s; before: %s", name, is, w)
		}
	}
	if len(want) < 300 || len(got) < len(want) {
		t.Errorf("%d titles held to %d answers from before", len(got), len(want))
	}
}
