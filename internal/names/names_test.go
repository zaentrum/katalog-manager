// Copied from zaentrum/schemas, files/v1/go/names_test.go, at commit 61af528; it
// reads names.json beside it, which is files/v1/names.json of the same commit.

package names

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The rule and its examples are those of the commit names.go names, to the byte.
func TestTheRuleIsTheCopyItSays(t *testing.T) {
	const says = "// Copied as it is from zaentrum/schemas, files/v1/go/names.go, at commit 61af528.\n\n"
	rule, err := os.ReadFile("names.go")
	if err != nil {
		t.Fatal(err)
	}
	copied, named := strings.CutPrefix(string(rule), says)
	if !named {
		t.Error("names.go does not name the commit it was copied from")
	}
	examples, err := os.ReadFile("names.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, content, want string }{
		{"names.go", copied, "27980d38583783fb7770dcb5119ef40889e3ad5f16f630397e1912b2a726be59"},
		{"names.json", string(examples), "153614fd88ea1b40698b93dd918c2b265cbf8fc7390ec5791f2e90e56aa9fdab"},
	} {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(c.content))); got != c.want {
			t.Errorf("%s is not the copy of commit 61af528: %s, want %s", c.name, got, c.want)
		}
	}
}

type example struct {
	Case     string
	Op       string
	Table    any
	Value    string
	ValueHex string
	Roots    []string
	Storages map[string]string
	Disk     []struct{ Dir, File, Text, Link, To string }
	Expect   map[string]any
}

// load reads the examples with disk in the place of {disk}.
func load(t *testing.T, disk string) []example {
	raw, err := os.ReadFile("names.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Cases []example }
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), "{disk}", disk)), &file); err != nil {
		t.Fatal(err)
	}
	return file.Cases
}

func table(of any) (Table, error) {
	switch of := of.(type) {
	case string:
		return ParseTable(of)
	case map[string]any:
		places := map[string]string{}
		for volume, place := range of {
			places[volume] = place.(string)
		}
		return NewTable(places)
	}
	return DefaultTable(), nil
}

func TestExamples(t *testing.T) {
	cases := load(t, "{disk}")
	if len(cases) == 0 {
		t.Fatal("no examples")
	}
	for i, c := range cases {
		t.Run(c.Case, func(t *testing.T) {
			var disk string
			if c.Op == "check" {
				var err error
				if disk, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
					t.Fatal(err)
				}
				c = load(t, disk)[i]
			}
			if got := run(t, c, disk); !reflect.DeepEqual(got, c.Expect) {
				t.Errorf("got %v, expected %v", got, c.Expect)
			}
		})
	}
}

func run(t *testing.T, c example, disk string) map[string]any {
	value := c.Value
	if c.ValueHex != "" {
		raw, err := hex.DecodeString(c.ValueHex)
		if err != nil {
			t.Fatal(err)
		}
		value = string(raw)
	}
	if c.Op == "kind" {
		isName, err := IsName(value)
		if err != nil {
			return answer(t, err)
		}
		return map[string]any{"is": map[bool]string{true: "name", false: "path"}[isName]}
	}
	tab, err := table(c.Table)
	if c.Op == "table" {
		if err != nil {
			return map[string]any{"refused": true}
		}
		places := map[string]any{}
		for volume, place := range tab.Places() {
			places[volume] = place
		}
		return map[string]any{"places": places}
	}
	if err != nil {
		t.Fatal(err)
	}
	var result string
	key := "path"
	switch c.Op {
	case "path":
		result, err = tab.Path(value)
	case "name":
		key = "name"
		result, err = tab.Name(value)
	case "check":
		if c.Table == nil { // the default table's two places, below the disk
			tab.places = map[string]string{Media: disk + tab.places[Media]}
			tab.others = disk + tab.others
		}
		build(t, c)
		result, err = tab.Check(value, c.Roots, mark(c.Storages))
	default:
		t.Fatalf("no such op: %q", c.Op)
	}
	if err != nil {
		return answer(t, err)
	}
	return map[string]any{key: result}
}

func answer(t *testing.T, err error) map[string]any {
	var fault *Error
	if !errors.As(err, &fault) {
		t.Fatalf("the system's error: %v", err)
	}
	got := map[string]any{"answer": string(fault.Answer)}
	if fault.Volume != "" {
		got["volume"] = fault.Volume
	}
	return got
}

func build(t *testing.T, c example) {
	for _, e := range c.Disk {
		var err error
		switch {
		case e.Dir != "":
			err = os.MkdirAll(e.Dir, 0o755)
		case e.File != "":
			if err = os.MkdirAll(filepath.Dir(e.File), 0o755); err == nil {
				err = os.WriteFile(e.File, []byte(e.Text), 0o644)
			}
		default:
			if err = os.MkdirAll(filepath.Dir(e.Link), 0o755); err == nil {
				err = os.Symlink(e.To, e.Link)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// mark is the examples' own reading of a mark; a service brings its own.
func mark(storages map[string]string) Mark {
	if storages == nil {
		return nil
	}
	return func(volume, place string) error {
		id, storage := storages[volume]
		if !storage {
			return nil
		}
		raw, err := os.ReadFile(filepath.Join(place, ".storage.json"))
		if err != nil {
			return err
		}
		var said struct{ Storage string }
		if err := json.Unmarshal(raw, &said); err != nil {
			return err
		}
		if said.Storage != id {
			return fmt.Errorf("the mark is of storage %q", said.Storage)
		}
		return nil
	}
}
