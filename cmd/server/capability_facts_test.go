package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/facts"
)

// open asks for path without a sign-in, as portal-api asks in the cluster.
func (in *instance) open(t *testing.T, path string) (int, string, []byte) {
	t.Helper()
	resp, err := http.Get(in.url + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

// The descriptor says which facts the service sends, what each is called and
// what it holds, and where its schema is served, as open as the descriptor.
func TestTheCatalogDeclaresItsFacts_R_C47(t *testing.T) {
	in := newInstance(t)
	code, _, raw := in.open(t, capability.Path)
	var d struct {
		Facts []struct {
			Name, Label, Schema string
			Data                []string
			Labels              map[string]string
		}
	}
	if code != http.StatusOK || json.Unmarshal(raw, &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	want := [][2]string{
		{"catalog.step.ended", "step ended"},
		{"catalog.original.settled", "original deleted or kept"},
		{"catalog.version.verified", "version checked"},
		{"catalog.scan.finished", "scan ended"},
		{"catalog.item.matched", "title matched"},
		{"catalog.file.wrong", "file is not its match"},
	}
	var names []string
	var said [][2]string
	for _, f := range d.Facts {
		names = append(names, f.Name)
		said = append(said, [2]string{f.Name, f.Label})
		if !slices.Equal(f.Data, []string{"title", "file"}) || f.Labels != nil {
			t.Errorf("%s holds %v, with labels %v", f.Name, f.Data, f.Labels)
		}
		if f.Schema != "/.well-known/zaentrum-facts/"+f.Name+".json" {
			t.Errorf("%s: its schema is at %q", f.Name, f.Schema)
		}
		code, kind, body := in.open(t, f.Schema)
		var schema struct {
			Title    string
			Examples []any
		}
		if code != http.StatusOK || kind != "application/json" || json.Unmarshal(body, &schema) != nil ||
			schema.Title != f.Name || len(schema.Examples) == 0 {
			t.Errorf("%s: %d %q %s", f.Schema, code, kind, body)
		}
	}
	if !slices.Equal(said, want) {
		t.Errorf("the facts declared: %v", said)
	}

	// What is declared is what is sent, and all of it.
	sent := facts.Names()
	slices.Sort(sent)
	slices.Sort(names)
	if !slices.Equal(names, sent) {
		t.Errorf("declared %v, sent %v", names, sent)
	}

	for _, unknown := range []string{"catalog.item.discovered.json", "envelope.json", "catalog.step.ended",
		"catalog.step.ended.schema.json", "nothing.json", ".json"} {
		if code, _, body := in.open(t, "/.well-known/zaentrum-facts/"+unknown); code != http.StatusNotFound {
			t.Errorf("%s: %d %s", unknown, code, body)
		}
	}
}
