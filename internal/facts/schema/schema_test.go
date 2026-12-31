package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// alone has no other document: a schema that leads to one does not compile.
type alone struct{}

func (alone) Load(url string) (any, error) {
	return nil, fmt.Errorf("another document is asked for: %s", url)
}

func compiler() *jsonschema.Compiler {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	c.UseLoader(alone{})
	return c
}

func parse(t *testing.T, b []byte) any {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("no JSON: %v: %s", err, b)
	}
	return v
}

// served is the fact's schema as it is served, compiled with no other document.
func served(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	b, ok := Whole(name)
	if !ok {
		t.Fatalf("no schema of %s", name)
	}
	c := compiler()
	url := "served:///" + name
	if err := c.AddResource(url, parse(t, b)); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(url)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// split is the fact's schema as the schemas' repository has it: in two
// documents.
func split(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	const base = "https://zaentrum.github.io/schemas/facts/v1/"
	c := compiler()
	for _, file := range []string{envelope, name + suffix} {
		b, err := Copies.ReadFile("schemas/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource(base+file, parse(t, b)); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile(base + name + suffix)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// examples are the examples' files of the fact name.
func examples(t *testing.T, name string) []string {
	t.Helper()
	all, err := fs.Glob(Copies, "examples/"+name+".*")
	if err != nil || len(all) == 0 {
		t.Fatalf("no example of %s: %v", name, err)
	}
	return all
}

func TestEachSchemaIsInOnePieceAndHoldsItsExamples(t *testing.T) {
	want := []string{"catalog.file.wrong", "catalog.item.matched", "catalog.original.settled", "catalog.scan.finished", "catalog.step.ended", "catalog.version.verified"}
	if got := Names(); !slices.Equal(got, want) {
		t.Fatalf("the facts with a schema: %v", got)
	}
	held := 0
	for _, name := range Names() {
		b, _ := Whole(name)
		if bytes.Contains(b, []byte(`"$ref"`)) {
			t.Errorf("%s refers to another place: %s", name, b)
		}
		var doc struct{ Examples []any }
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		schema := served(t, name)
		var copied []any
		for _, file := range examples(t, name) {
			raw, err := Copies.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(parse(t, raw)); err != nil {
				t.Errorf("%s does not fit the served schema: %v", file, err)
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			copied = append(copied, v)
			held++
		}
		if len(doc.Examples) != len(copied) {
			t.Fatalf("%s: %d examples served of %d", name, len(doc.Examples), len(copied))
		}
		for _, e := range copied {
			if !slices.ContainsFunc(doc.Examples, func(s any) bool { return reflect.DeepEqual(s, e) }) {
				t.Errorf("%s: an example is not served as it is: %v", name, e)
			}
		}
		// <name>.json comes first.
		var first any
		raw, _ := Copies.ReadFile("examples/" + name + ".json")
		if err := json.Unmarshal(raw, &first); err != nil || !reflect.DeepEqual(doc.Examples[0], first) {
			t.Errorf("%s: the first example is %v", name, doc.Examples[0])
		}
	}
	all, err := fs.Glob(Copies, "examples/*.json")
	if err != nil || held != len(all) {
		t.Errorf("%d examples held of %d copied: %v", held, len(all), err)
	}
}

// fields are the names a message is changed at, and one nobody has.
var fields = []string{"eventId", "itemId", "extraId", "parentId", "type", "occurredAt", "source", "externalIds",
	"seriesExternalIds", "seasonNumber", "episodeNumber", "step", "outcome", "reason", "attempt", "runId", "profile",
	"versionId", "sourceId", "reasons", "by", "scanId", "added", "known", "before", "after", "unknown"}

// values are what a field is set to: the words the schemas name, and what no
// field takes.
var values = []any{nil, true, "", "x", 0, 1, -1, 1.5, []any{}, []any{""}, []any{"hdr"}, []any{1},
	map[string]any{}, map[string]any{"tmdb": "1"}, map[string]any{"tmdb": 1}, "2027-01-05T11:30:00.123456Z",
	"2027-13-05T11:30:00Z", "yesterday", "done", "skipped", "failed", "retired", "held", "released", "kept", "whole",
	"broken", "complete", "copied", "other", "no-match", "not-video", "file-missing", "timed-out", "scan", "package",
	"retire", "policy", "admin", "automation", "enrichment", "matched", "changed", map[string]any{"tmdb": ""}}

// The served schema says of a message what the split one says.
func TestTheServedSchemaMeansWhatTheSplitOneMeans(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, name := range Names() {
		one, two := served(t, name), split(t, name)
		files := examples(t, name)
		right, wrong := 0, 0
		for range 200 {
			raw, err := Copies.ReadFile(files[random.IntN(len(files))])
			if err != nil {
				t.Fatal(err)
			}
			var message map[string]any
			if err := json.Unmarshal(raw, &message); err != nil {
				t.Fatal(err)
			}
			for range random.IntN(4) {
				field := fields[random.IntN(len(fields))]
				if random.IntN(2) == 0 {
					// a field the message has
					has := slices.Sorted(maps.Keys(message))
					field = has[random.IntN(len(has))]
				}
				if random.IntN(3) == 0 && len(message) > 1 {
					delete(message, field)
				} else {
					message[field] = values[random.IntN(len(values))]
				}
			}
			changed, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			split, whole := two.Validate(parse(t, changed)), one.Validate(parse(t, changed))
			if (split == nil) != (whole == nil) {
				t.Errorf("%s: %s\nsplit: %v\nserved: %v", name, changed, split, whole)
			}
			if split == nil {
				right++
			} else {
				wrong++
			}
		}
		if right < 40 || wrong < 40 {
			t.Errorf("%s: %d messages right and %d wrong: too few of one to say much", name, right, wrong)
		}
	}
}

// A description beside a reference is the place's own; the target keeps its own
// elsewhere.
func TestADescriptionBesideAReference(t *testing.T) {
	refs := map[string]any{"#/$defs/ids": map[string]any{"type": "object", "description": "ids"}}
	got, err := inline([]any{map[string]any{"$ref": "#/$defs/ids", "description": "before"},
		map[string]any{"$ref": "#/$defs/ids"}}, refs)
	want := []any{map[string]any{"type": "object", "description": "before"},
		map[string]any{"type": "object", "description": "ids"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, %v", got, err)
	}
}

// A reference that cannot be put in its place is not left out.
func TestAnUnknownReferenceIsRefused(t *testing.T) {
	for _, doc := range []string{`{"allOf": [{"$ref": "other.schema.json"}]}`,
		`{"$ref": "envelope.schema.json", "required": ["x"]}`} {
		var v any
		if err := json.NewDecoder(strings.NewReader(doc)).Decode(&v); err != nil {
			t.Fatal(err)
		}
		if got, err := inline(v, map[string]any{envelope: map[string]any{}}); err == nil {
			t.Errorf("%s was answered with %v", doc, got)
		}
	}
}
