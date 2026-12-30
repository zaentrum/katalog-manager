// Package schema holds the schemas of the facts and serves each in one piece.
//
// schemas and examples are copies of facts/v1 of zaentrum/schemas, as they are
// at commit 3b8e9f8: of the envelope and of each fact this service sends. They
// are kept by hand: a change there is copied here.
package schema

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

// Copies are the files as the schemas' repository has them, under schemas/ and
// examples/.
//
//go:embed schemas/*.json examples/*.json
var Copies embed.FS

// suffix is how the file of a fact's schema ends.
const suffix = ".schema.json"

// envelope is the schema every fact's schema refers to.
const envelope = "envelope" + suffix

// whole are the schemas in one piece, by the fact's name. The files are part of
// the binary, so one that cannot be put together stops the service at its start.
var whole = func() map[string][]byte {
	all, err := build(Copies)
	if err != nil {
		panic("the schemas of the facts: " + err.Error())
	}
	return all
}()

// Whole answers the JSON Schema of the fact name in one piece: what the
// envelope's schema says stands where it was referred to, and examples holds
// the examples of the fact. false where there is no such fact.
func Whole(name string) ([]byte, bool) {
	b, ok := whole[name]
	return b, ok
}

// Names are the facts that have a schema, sorted.
func Names() []string {
	names := make([]string, 0, len(whole))
	for name := range whole {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func build(files fs.FS) (map[string][]byte, error) {
	shared, err := read(files, "schemas/"+envelope)
	if err != nil {
		return nil, err
	}
	defs, _ := shared["$defs"].(map[string]any)
	// The envelope as part of another schema: not a document of its own.
	for _, key := range []string{"$schema", "$id", "$defs"} {
		delete(shared, key)
	}
	refs := map[string]any{envelope: shared}
	for name, def := range defs {
		refs[envelope+"#/$defs/"+name] = def
	}
	paths, err := fs.Glob(files, "schemas/*"+suffix)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, path := range paths {
		name := strings.TrimSuffix(strings.TrimPrefix(path, "schemas/"), suffix)
		if name+suffix == envelope {
			continue
		}
		doc, err := read(files, path)
		if err != nil {
			return nil, err
		}
		own := maps.Clone(refs)
		defs, _ := doc["$defs"].(map[string]any)
		for name, def := range defs {
			own["#/$defs/"+name] = def
		}
		delete(doc, "$defs")
		joined, err := inline(doc, own)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		examples, err := examplesOf(files, name)
		if err != nil {
			return nil, err
		}
		joined.(map[string]any)["examples"] = examples
		if out[name], err = json.Marshal(joined); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// inline answers v with each reference replaced by what refs holds for it. A
// reference it does not know, or one with words beside it, is an error: the
// answer would not mean what v means. A description beside it says nothing of
// what is right: it stands in the place of the target's own.
func inline(v any, refs map[string]any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"]; ok {
			name, _ := ref.(string)
			target, known := refs[name]
			about, described := x["description"]
			if !known || len(x) != 1 && !(described && len(x) == 2) {
				return nil, fmt.Errorf("a reference that cannot be put in its place: %v", x)
			}
			joined, err := inline(target, refs)
			if err != nil || !described {
				return joined, err
			}
			into, ok := joined.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("a description of what is no object: %v", x)
			}
			into["description"] = about
			return into, nil
		}
		out := make(map[string]any, len(x))
		for key, value := range x {
			joined, err := inline(value, refs)
			if err != nil {
				return nil, err
			}
			out[key] = joined
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, value := range x {
			joined, err := inline(value, refs)
			if err != nil {
				return nil, err
			}
			out[i] = joined
		}
		return out, nil
	}
	return v, nil
}

// examplesOf are the examples of the fact name: <name>.json first, then
// <name>.<case>.json by their names.
func examplesOf(files fs.FS, name string) ([]json.RawMessage, error) {
	more, err := fs.Glob(files, "examples/"+name+".*.json")
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	for _, path := range append([]string{"examples/" + name + ".json"}, more...) {
		b, err := fs.ReadFile(files, path)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// read is the JSON object of the file path, its numbers as they are written.
func read(files fs.FS, path string) (map[string]any, error) {
	b, err := fs.ReadFile(files, path)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var doc map[string]any
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}
