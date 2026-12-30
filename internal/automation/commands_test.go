package automation

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/capability"
)

// The commands an automation may call. A command opens only by being written
// here too, with what its declaration says: what it changes is held to the
// table of the specification, "never open are", which is law.
var openCommands = map[string]declaration{
	// Read.
	"titles":         {data: "title file"},
	"checks":         {data: "title file"},
	"series":         {data: "title file"},
	"episodes":       {data: "title"},
	"title":          {data: "title file"},
	"find":           {data: "title"},
	"failed":         {data: "title log"},
	"processing":     {data: ""},
	"activity":       {data: "title log"},
	"reencode-queue": {data: ""},
	"rules":          {data: "title file"},
	"libraries":      {data: "file"},
	"scans":          {data: ""},
	"scans files":    {data: "title file log"},
	"collections":    {data: "title"},
	"collection":     {data: "title"},
	"storages":       {data: ""},
	"storages moves": {data: "title"},
	"files":          {data: "file log"},
	"extras":         {data: "title log"},
	"leftovers":      {data: "title file log"},
	// Change something, each with a key.
	"retry":           {data: "title log", key: true},
	"retry all":       {data: "title log", key: true},
	"reencode":        {data: "title", key: true},
	"rework":          {data: "title file", key: true},
	"rework matching": {data: "title file", key: true},
	"hold":            {data: "", key: true},
	"unhold":          {data: "title", key: true, letsGo: true},
	"storages move":   {data: "title", key: true, letsGo: true},
}

type declaration struct {
	data        string
	key, letsGo bool
}

func declared(t *testing.T) *Commands {
	t.Helper()
	c, err := Load(capability.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTheOpenCommandsAreTheseAndNoOther(t *testing.T) {
	c := declared(t)
	for name, why := range c.Refused {
		t.Errorf("%q says automation and stays closed: %s", name, why)
	}
	var d struct {
		Commands []map[string]json.RawMessage `json:"commands"`
	}
	if err := json.Unmarshal(capability.Descriptor(), &d); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, cmd := range d.Commands {
		var name string
		_ = json.Unmarshal(cmd["name"], &name)
		want, open := openCommands[name]
		if !open {
			for _, field := range []string{"automation", "key", "data", "letsGo", "secrets"} {
				if _, ok := cmd[field]; ok {
					t.Errorf("%q declares %s and is not written down as open", name, field)
				}
			}
			continue
		}
		seen++
		var (
			automation, key, letsGo bool
			data, secrets           []string
		)
		for field, into := range map[string]any{"automation": &automation, "key": &key, "letsGo": &letsGo, "data": &data, "secrets": &secrets} {
			raw, ok := cmd[field]
			if !ok {
				if field != "key" {
					t.Errorf("%q does not declare %s", name, field)
				}
				continue
			}
			if err := json.Unmarshal(raw, into); err != nil {
				t.Errorf("%q %s: %v", name, field, err)
			}
		}
		got := declaration{data: strings.Join(data, " "), key: key, letsGo: letsGo}
		if !automation || got != want || secrets == nil || len(secrets) != 0 {
			t.Errorf("%q declares %+v (automation %v, secrets %v), want %+v", name, got, automation, secrets, want)
		}
		// Whether it changes something is the call's to say.
		o := c.open[name]
		if o == nil {
			t.Errorf("%q is not open", name)
			continue
		}
		if o.call.reads == want.key {
			t.Errorf("%q: its call reads %v and it declares key %v", name, o.call.reads, want.key)
		}
	}
	if seen != len(openCommands) || len(c.Open()) != len(openCommands) {
		t.Errorf("%d open commands declared, %d open, %d written down", seen, len(c.Open()), len(openCommands))
	}
	// Only a command that changes something has a key kept.
	if len(c.keyed) != 8 {
		t.Errorf("%d calls keep a key, want the 8 that change something", len(c.keyed))
	}
}

// L.C27: an automation that waits for a move reads where it stands with the
// command's own read, and with no other.
func TestL_C27_AWaitReadsWhatItsCommandDeclares(t *testing.T) {
	c := declared(t)
	o := c.open["storages move"]
	if o == nil || len(o.reads) != 2 {
		t.Fatalf("storages move: %+v", o)
	}
	inputs := map[string]any{"id": "m1", "storage": "large"}
	for _, read := range o.reads {
		if _, err := c.match("storages move", "POST", endpoints[0], request{document: read.document, variables: inputs}); err != nil {
			t.Errorf("%s: %v", read.document, err)
		}
	}
	wait := o.reads[1]
	if _, err := c.match("storages move", "POST", endpoints[0], request{document: wait.document, variables: map[string]any{"id": "m1", "storage": "large", "state": "MOVED"}}); err == nil {
		t.Error("a variable the read does not have is taken")
	}
	if _, err := c.match("storages moves", "POST", endpoints[0], request{document: wait.document, variables: inputs}); err == nil {
		t.Error("another command's read is taken")
	}
}

func TestADeclarationAloneOpensNothing(t *testing.T) {
	const query = `"method": "POST", "path": "/query"`
	for name, cmd := range map[string]string{
		"a change without a key":  `{"automation": true, ` + query + `, "body": {"query": "mutation { a }"}}`,
		"a file by GET":           `{"automation": true, "key": true, "method": "GET", "path": "/x.csv"}`,
		"a route":                 `{"automation": true, "key": true, "method": "POST", "path": "/items"}`,
		"two operations":          `{"automation": true, "key": true, ` + query + `, "body": {"query": "query A { a } mutation B { b }"}}`,
		"a subscription":          `{"automation": true, "key": true, ` + query + `, "body": {"query": "subscription { a }"}}`,
		"a fragment at the root":  `{"automation": true, "key": true, ` + query + `, "body": {"query": "query { ...F } fragment F on Query { a }"}}`,
		"an operationName":        `{"automation": true, "key": true, ` + query + `, "body": {"query": "query A { a }", "operationName": "A"}}`,
		"a wait for nothing":      `{"automation": true, "key": true, ` + query + `, "wait": {}, "body": {"query": "mutation { a }"}}`,
		"a wait that changes":     `{"automation": true, "key": true, ` + query + `, "wait": {"read": {"body": {"query": "mutation { b }"}}}, "body": {"query": "mutation { a }"}}`,
		"a wait on a route":       `{"automation": true, "key": true, ` + query + `, "wait": {"read": {"method": "GET", "path": "/x"}}, "body": {"query": "mutation { a }"}}`,
		"a plan, and a bad wait":  `{"automation": true, "key": true, ` + query + `, "confirm": {"plan": {"body": {"query": "{ b }"}}}, "wait": {}, "body": {"query": "mutation { a }"}}`,
		"a plan that changes":     `{"automation": true, "key": true, ` + query + `, "body": {"query": "mutation { a }"}, "confirm": {"plan": {"body": {"query": "mutation { b }"}}}}`,
		"a plan that is a file":   `{"automation": true, "key": true, ` + query + `, "body": {"query": "mutation { a }"}, "confirm": {"plan": {"as": "file", "body": {"query": "{ b }"}}}}`,
		"a plan that is no query": `{"automation": true, "key": true, ` + query + `, "body": {"query": "mutation { a }"}, "confirm": {"plan": {"method": "GET", "path": "/x"}}}`,
	} {
		named := strings.Replace(cmd, "{", `{"name": "x", `, 1)
		c, err := Load([]byte(`{"service": "catalog", "commands": [` + named + `]}`))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(c.Open()) != 0 || c.Refused["x"] == "" {
			t.Errorf("%s: open %v, refused %v", name, c.Open(), c.Refused)
		}
	}
}

func TestWhatReadsIsToldByTheCall(t *testing.T) {
	for _, c := range []struct {
		method, document string
		reads            bool
	}{
		{"GET", "", true},
		{"POST", "query { a }", true},
		{"POST", "{ a }", true},
		{"POST", "query A($x: ID) { a(x: $x) { b } c }", true},
		{"GET", "mutation { a }", false},
		{"POST", "mutation { a }", false},
		{"POST", "  # query\n mutation { a }", false},
		{"POST", `mutation Query($q: String = "query { a }") { a(q: $q) }`, false},
		{"POST", "query { a } mutation { b }", false},
		{"POST", "query A { a } query B { b }", false},
		{"POST", "subscription { a }", false},
		{"POST", "", false},
		{"POST", "query {", false},
		{"DELETE", "", false},
		{"PUT", "", false},
	} {
		if got := Reads(c.method, c.document); got != c.reads {
			t.Errorf("Reads(%s, %q) = %v", c.method, c.document, got)
		}
	}
}
