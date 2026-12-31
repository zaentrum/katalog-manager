// Package factstest holds the facts a test's catalog wrote to the schemas of
// the facts (facts/v1 of zaentrum/schemas, copied in package facts/schema),
// through the sender and a bus that stands in.
package factstest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/facts"
	"github.com/zaentrum/katalog-manager/internal/facts/schema"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const base = "https://zaentrum.github.io/schemas/facts/v1/"

// The topics' names, as a Fact says its own.
const (
	StepEnded       = "catalog.step.ended"
	OriginalSettled = "catalog.original.settled"
	VersionVerified = "catalog.version.verified"
	ScanFinished    = "catalog.scan.finished"
	ItemMatched     = "catalog.item.matched"
	FileWrong       = "catalog.file.wrong"
)

// nameOf is the name of a topic of the facts.
func nameOf(topic string) string {
	return map[string]string{events.TopicStepEnded: StepEnded, events.TopicOriginalSettled: OriginalSettled,
		events.TopicVersionVerified: VersionVerified, events.TopicScanFinished: ScanFinished,
		events.TopicItemMatched: ItemMatched, events.TopicFileWrong: FileWrong}[topic]
}

// compiled are the two schemas of each topic, by name: as the schemas'
// repository has it, and in one piece, as the service serves it.
var compiled = sync.OnceValues(func() (map[string][]*jsonschema.Schema, error) {
	compiler := func() *jsonschema.Compiler {
		c := jsonschema.NewCompiler()
		c.DefaultDraft(jsonschema.Draft2020)
		c.AssertFormat()
		return c
	}
	add := func(c *jsonschema.Compiler, url string, b []byte) error {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			return err
		}
		return c.AddResource(url, doc)
	}
	split := compiler()
	topics := []string{StepEnded, OriginalSettled, VersionVerified, ScanFinished, ItemMatched, FileWrong}
	for _, topic := range append([]string{"envelope"}, topics...) {
		name := topic + ".schema.json"
		b, err := schema.Copies.ReadFile("schemas/" + name)
		if err != nil {
			return nil, err
		}
		if err := add(split, base+name, b); err != nil {
			return nil, err
		}
	}
	out := map[string][]*jsonschema.Schema{}
	for _, topic := range topics {
		served, ok := schema.Whole(topic)
		if !ok {
			return nil, fmt.Errorf("no schema of %s is served", topic)
		}
		whole := compiler()
		if err := add(whole, "served:///"+topic, served); err != nil {
			return nil, err
		}
		for _, of := range []struct {
			c   *jsonschema.Compiler
			url string
		}{{split, base + topic + ".schema.json"}, {whole, "served:///" + topic}} {
			s, err := of.c.Compile(of.url)
			if err != nil {
				return nil, err
			}
			out[topic] = append(out[topic], s)
		}
	}
	return out, nil
})

// Check fails t unless message is a fact of the topic name, by its schema and by
// the one served in its place.
func Check(t testing.TB, name string, message []byte) {
	t.Helper()
	all, err := compiled()
	if err != nil {
		t.Fatalf("the schemas of the facts: %v", err)
	}
	schemas := all[name]
	if schemas == nil {
		t.Fatalf("no schema of a topic %q: %s", name, message)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(message))
	if err != nil {
		t.Fatalf("a fact that is no JSON: %v: %s", err, message)
	}
	for _, s := range schemas {
		if err := s.Validate(doc); err != nil {
			t.Errorf("a fact that does not fit its schema: %s\n%v", message, err)
		}
	}
}

// Sent is a message the bus took.
type Sent struct {
	Topic, Key string
	Value      []byte
}

// Bus stands in for the event bus: it takes what is written, but for what Fail
// answers an error for.
type Bus struct {
	mu   sync.Mutex
	sent []Sent
	// Off is a service without a bus.
	Off bool
	// Fail says what a write of the record to topic answers; nil takes it.
	Fail func(topic, key string) error
}

// Enabled reports whether there is a bus.
func (b *Bus) Enabled() bool { return !b.Off }

// Write takes the records, each as the producer marshals it.
func (b *Bus) Write(_ context.Context, topic string, records []events.Record) []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	errs := make([]error, len(records))
	for i, r := range records {
		if b.Fail != nil {
			if errs[i] = b.Fail(topic, r.Key); errs[i] != nil {
				continue
			}
		}
		value, err := json.Marshal(r.Value)
		if err != nil {
			errs[i] = err
			continue
		}
		b.sent = append(b.sent, Sent{Topic: topic, Key: r.Key, Value: value})
	}
	return errs
}

// Take answers what was written since it was last asked.
func (b *Bus) Take() []Sent {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := b.sent
	b.sent = nil
	return sent
}

// Fact is a fact's message.
type Fact struct {
	EventID           string            `json:"eventId"`
	ItemID            string            `json:"itemId"`
	ExtraID           string            `json:"extraId"`
	ParentID          string            `json:"parentId"`
	Type              string            `json:"type"`
	ExternalIDs       map[string]string `json:"externalIds"`
	SeriesExternalIDs map[string]string `json:"seriesExternalIds"`
	SeasonNumber      *int              `json:"seasonNumber"`
	EpisodeNumber     *int              `json:"episodeNumber"`
	OccurredAt        string            `json:"occurredAt"`
	Source            string            `json:"source"`
	Step              string            `json:"step"`
	Outcome           string            `json:"outcome"`
	Reason            string            `json:"reason"`
	Attempt           int               `json:"attempt"`
	RunID             string            `json:"runId"`
	VersionID         string            `json:"versionId"`
	SourceID          string            `json:"sourceId"`
	Reasons           []string          `json:"reasons"`
	By                string            `json:"by"`
	ScanID            string            `json:"scanId"`
	Added             int               `json:"added"`
	Known             int               `json:"known"`
	Before            map[string]string `json:"before"`
	After             map[string]string `json:"after"`
	Missing           map[string]any    `json:"missing"`
	Kept              bool              `json:"kept"`
	// Topic is the name of the topic it went to, without its prefix.
	Topic string `json:"-"`
	// Fields are the message's own fields, by name.
	Fields map[string]any `json:"-"`
}

// Settled is what the fact says of an original, a version or a scan, in one
// line: its outcome, of what, and with what.
func (f Fact) Settled() string {
	out := []string{strings.TrimPrefix(f.Topic, "catalog."), f.Outcome}
	for _, v := range [][2]string{{"item", f.ItemID}, {"extra", f.ExtraID}, {"parent", f.ParentID}, {"source", f.SourceID},
		{"version", f.VersionID}, {"scan", f.ScanID}, {"by", f.By}, {"for", strings.Join(f.Reasons, ",")}} {
		if v[1] != "" {
			out = append(out, v[0]+"="+v[1])
		}
	}
	if f.Topic == ScanFinished {
		out = append(out, fmt.Sprintf("added=%d known=%d", f.Added, f.Known))
	}
	return strings.Join(out, " ")
}

// Of are the facts of all that are of the topic name.
func Of(name string, all []Fact) []Fact {
	var out []Fact
	for _, f := range all {
		if f.Topic == name {
			out = append(out, f)
		}
	}
	return out
}

// Same holds the fact got to the example of facts/v1 in the file example: its
// fields, and the values of those that do not differ from one catalog to
// another. The profile is none yet: the pipeline does not have it.
func Same(t testing.TB, example string, got Fact) {
	t.Helper()
	want := Example(t, example)
	delete(want, "profile")
	own := []string{"eventId", "itemId", "extraId", "parentId", "sourceId", "versionId", "scanId", "occurredAt"}
	for name, value := range want {
		have, ok := got.Fields[name]
		switch {
		case !ok:
			t.Errorf("%s: the fact has no %s", example, name)
		case slices.Contains(own, name):
		case fmt.Sprint(have) != fmt.Sprint(value):
			t.Errorf("%s: %s is %v, want %v", example, name, have, value)
		}
	}
	for name, have := range got.Fields {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: the fact has a %s the example has not: %v", example, name, have)
		}
	}
}

// Example is the example of facts/v1 the file name holds, copied in package
// facts/schema: its fields by name.
func Example(t testing.TB, name string) map[string]any {
	t.Helper()
	b, err := schema.Copies.ReadFile("examples/" + name)
	if err != nil {
		t.Fatal(err)
	}
	Check(t, strings.Join(strings.Split(name, ".")[:3], "."), b)
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatalf("the example %s: %v", name, err)
	}
	return fields
}

// On has st write facts, as a service with an event bus does.
func On(t testing.TB, st *store.Store) {
	t.Helper()
	if err := st.SetFactBus(context.Background(), true); err != nil {
		t.Fatalf("note that there is a bus: %v", err)
	}
}

// Send sends the facts that wait in st and answers them, each held to its
// schema, those of each topic in the order they went.
func Send(t testing.TB, st *store.Store) []Fact {
	t.Helper()
	bus := &Bus{}
	sender := facts.NewSender(st, bus)
	for {
		more, err := sender.Pass(context.Background())
		if err != nil {
			t.Fatalf("send the facts: %v", err)
		}
		if !more {
			break
		}
	}
	var out []Fact
	for _, m := range bus.Take() {
		f := Fact{Topic: nameOf(m.Topic)}
		Check(t, f.Topic, m.Value)
		if err := json.Unmarshal(m.Value, &f); err != nil {
			t.Fatalf("a fact: %v", err)
		}
		if err := json.Unmarshal(m.Value, &f.Fields); err != nil {
			t.Fatalf("a fact: %v", err)
		}
		if m.Key != f.ItemID+f.ExtraID+f.ScanID {
			t.Errorf("a fact went to %s by %q, want by its title, extra or scan: %s", m.Topic, m.Key, m.Value)
		}
		out = append(out, f)
	}
	return out
}

// Waiting is how many facts wait in st.
func Waiting(t testing.TB, st *store.Store) int {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_facts`)
}

// RollBack has every transaction that writes a step, an extra, an original, a
// version, a title or a scan of st fail at its commit, after the facts are
// written, until the function it answers is called.
func RollBack(t testing.TB, st *store.Store) (undo func()) {
	t.Helper()
	storetest.Exec(t, st, `CREATE OR REPLACE FUNCTION zz_roll_back() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'rolled back by the test'; END $$`)
	tables := []string{"com_nalet_katalog_itemprocessingsteps", "com_nalet_katalog_itemextras", "com_nalet_katalog_itemsources",
		"com_nalet_katalog_itemversions", "com_nalet_katalog_items", "com_nalet_katalog_scanjobs"}
	for _, table := range tables {
		storetest.Exec(t, st, `CREATE CONSTRAINT TRIGGER zz_roll_back AFTER INSERT OR UPDATE ON `+table+`
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION zz_roll_back()`)
	}
	return func() {
		t.Helper()
		for _, table := range tables {
			storetest.Exec(t, st, `DROP TRIGGER zz_roll_back ON `+table)
		}
	}
}
