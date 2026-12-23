package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C32 of the specification, for the collections of L.C12: the commands from
// a terminal.

// collectionIn is the id of the collection named name.
func collectionIn(t *testing.T, c *libraryCLI, name string) string {
	t.Helper()
	var id string
	if err := c.in.st.Pool().QueryRow(t.Context(),
		`SELECT id FROM com_nalet_katalog_collections WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatalf("no collection %s: %v", name, err)
	}
	return id
}

// The commands the chapter names are declared, those of the pictures, which
// wait for K.C10, are not; set, remove and hand-back ask first.
func TestTheCatalogDeclaresTheCommandsOfTheCollections_K_C32_L_C12(t *testing.T) {
	c := newLibraryCLI(t)
	var declared []string
	for name := range c.commands {
		if word, _, _ := strings.Cut(name, " "); word == "collection" || word == "collections" {
			declared = append(declared, name)
		}
	}
	slices.Sort(declared)
	want := []string{"collection", "collections", "collections add", "collections add-titles", "collections hand-back",
		"collections move", "collections remove", "collections remove-title", "collections set"}
	if !slices.Equal(declared, want) {
		t.Fatalf("declared %q, want %q", declared, want)
	}
	for _, name := range declared {
		asks := slices.Contains([]string{"collections set", "collections remove", "collections hand-back"}, name)
		if (c.commands[name].Confirm != nil) != asks {
			t.Errorf("%s asks before it runs: %v, want %v", name, c.commands[name].Confirm != nil, asks)
		}
	}

	var d struct {
		Commands []struct {
			Name, Role string
			Page       *struct {
				Size, Cursor, Next, Total string
				Default, Max              int
			}
			Params []struct {
				Name, Type           string
				Required, Positional bool
			}
		}
	}
	code, raw := c.in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatal(code, raw)
	}
	inputs := map[string]string{
		"collections":              "search string, by string, sort string, descending bool, first int, after string",
		"collection":               "<id>! string",
		"collections add":          "<name>! string, description string",
		"collections set":          "<id>! string, name string, description string",
		"collections remove":       "<id>! string",
		"collections add-titles":   "<id>! string, <titles>! list",
		"collections remove-title": "<id>! string, <title>! string",
		"collections move":         "<id>! string, <title>! string, <position>! int",
		"collections hand-back":    "<id>! string",
	}
	for _, one := range d.Commands {
		want, ours := inputs[one.Name]
		if !ours {
			continue
		}
		var takes []string
		for _, p := range one.Params {
			name := p.Name
			if p.Positional {
				name = "<" + name + ">"
			}
			if p.Required {
				name += "!"
			}
			takes = append(takes, name+" "+p.Type)
		}
		if got := strings.Join(takes, ", "); got != want || one.Role != "admin" {
			t.Errorf("%s takes %q as %s, want %q", one.Name, got, one.Role, want)
		}
		if p := one.Page; one.Name != "collections" && p != nil {
			t.Errorf("%s is paged", one.Name)
		} else if one.Name == "collections" && (p == nil || p.Size != "first" || p.Default != 50 || p.Max != 200 ||
			p.Cursor != "after" || p.Next != "nextCursor" || p.Total != "") {
			t.Errorf("collections is paged %+v", p)
		}
	}
}

// Each command of the collections does what its text says, and says what it
// did.
func TestTheCommandsOfTheCollectionsDoWhatTheySay_K_C32_L_C12(t *testing.T) {
	c := newLibraryCLI(t)
	st := c.in.st
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items`)
	storetest.AddItem(t, st, "m1", "movie", "A Coastal Film", "")
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.AddItem(t, st, "s1", "series", "A Coastal Show", "")

	if got := c.does(t, "collections", nil).out; !slices.Equal(got, []string{"collections: 0"}) {
		t.Errorf("without a collection: %q", got)
	}
	added := c.does(t, "collections add", given{"name": "Coast", "description": "By the sea."}).out
	coast := collectionIn(t, c, "Coast")
	has(t, "collections add", added, "Collection created", "name: Coast", "id: "+coast, "description: By the sea.")
	bare := c.does(t, "collections add", given{"name": "Bare"}).out
	if slices.ContainsFunc(bare, func(l string) bool { return strings.HasPrefix(l, "description") }) {
		t.Errorf("collections add without a description: %q", bare)
	}

	has(t, "collections add-titles",
		c.does(t, "collections add-titles", given{"id": coast, "titles": []string{"s1", "m1"}}).out,
		"2 titles added", "collection: Coast", "titles: 2")
	more := c.does(t, "collections add-titles", given{"id": coast, "titles": []string{"m1", "m2"}}).out
	has(t, "collections add-titles", more, "1 title added", "titles: 3")
	hasNot(t, "collections add-titles", more, "nothing to change")
	same := c.does(t, "collections add-titles", given{"id": coast, "titles": []string{"m1"}}).out
	has(t, "collections add-titles of one in it", same, "nothing to change", "titles: 3")
	hasNot(t, "collections add-titles of one in it", same, "1 title added", "0 titles added")

	moved := c.does(t, "collections move", given{"id": coast, "title": "m2", "position": 1}).out
	has(t, "collections move", moved, "collection: Coast")
	if got := cells(moved, "id"); !slices.Equal(got, []string{"m2", "s1", "m1"}) {
		t.Errorf("after the move: %q", got)
	}

	one := c.does(t, "collection", given{"id": coast}).out
	has(t, "collection", one, "collection: Coast", "description: By the sea.", "made by: by hand",
		"title A Coastal Film", "type movie", "type series")
	if got := cells(one, "id"); !slices.Equal(got, []string{"m2", "s1", "m1"}) {
		t.Errorf("the titles of the collection: %q", got)
	}
	if got := c.does(t, "collection", given{"id": "nothing"}).out; !slices.Equal(got, []string{"unknown collection: nothing"}) {
		t.Errorf("no collection: %q", got)
	}

	has(t, "collections remove-title", c.does(t, "collections remove-title", given{"id": coast, "title": "s1"}).out,
		"1 title removed", "collection: Coast", "titles: 2")

	set := c.does(t, "collections set", given{"id": coast, "name": "The Coast"})
	has(t, "the plan of collections set", set.plan, "name: Coast", "description: By the sea.")
	has(t, "collections set", set.out, "Collection saved", "name: The Coast", "description: By the sea.")
	hasNot(t, "collections set", set.out, "nothing to change")
	for _, typed := range []given{{"id": coast}, {"id": coast, "name": "The Coast"}} {
		out := c.does(t, "collections set", typed).out
		has(t, "collections set without a change", out, "nothing to change", "name: The Coast")
		hasNot(t, "collections set without a change", out, "Collection saved")
	}
	gone := c.does(t, "collections set", given{"id": coast, "description": ""}).out
	has(t, "collections set", gone, "Collection saved")
	if slices.ContainsFunc(gone, func(l string) bool { return strings.HasPrefix(l, "description") }) {
		t.Errorf("the description is said to stay: %q", gone)
	}

	// One the catalog made, changed by hand, and handed back.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name, madeby, filmseries, modifiedat)
		VALUES ('saga', 'A Saga', 'catalog', '7', '2026-01-02 03:04:05+00')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
		VALUES ('saga', 'm1', 1)`)
	has(t, "collection", c.does(t, "collection", given{"id": "saga"}).out, "made by: the catalog")
	list := c.does(t, "collections", nil).out
	has(t, "collections", list, "collections: 3", "name A Saga", "made by the catalog", "made by by hand",
		"titles 1", "titles 2", "titles 0")
	if got := cells(list, "name"); !slices.Equal(got, []string{"A Saga", "Bare", "The Coast"}) {
		t.Errorf("by name: %q", got)
	}
	// zae writes a time in its own words; here it is as the answer has it.
	if got, err := time.Parse(time.RFC3339, cells(list, "changed")[0]); err != nil ||
		!got.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("when A Saga changed: %v %v", got, err)
	}
	// Each word sends its own value.
	for _, w := range []struct {
		typed given
		want  []string
	}{
		{given{"search": "coast"}, []string{"The Coast"}},
		{given{"by": "catalog"}, []string{"A Saga"}},
		{given{"by": "hand"}, []string{"Bare", "The Coast"}},
		{given{"sort": "name", "descending": true}, []string{"The Coast", "Bare", "A Saga"}},
		{given{"sort": "titles"}, []string{"Bare", "A Saga", "The Coast"}},
		{given{"sort": "changed"}, []string{"A Saga", "Bare", "The Coast"}},
		{given{"first": 2}, []string{"A Saga", "Bare"}},
	} {
		if got := cells(c.does(t, "collections", w.typed).out, "name"); !slices.Equal(got, w.want) {
			t.Errorf("collections %v: %q, want %q", w.typed, got, w.want)
		}
	}

	back := c.does(t, "collections hand-back", given{"id": "saga"})
	has(t, "the plan of collections hand-back", back.plan, "collection: A Saga", "made by: the catalog",
		"The catalog sets this collection's name, description and titles again. The changes made by hand to them go.")
	has(t, "collections hand-back", back.out, "Collection handed back")

	removed := c.does(t, "collections remove", given{"id": coast})
	has(t, "the plan of collections remove", removed.plan, "collection: The Coast", "titles: 2",
		"The collection goes. Its titles stay in the library.")
	has(t, "collections remove", removed.out, "Collection deleted")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 3 {
		t.Errorf("%d of 3 titles stay", n)
	}
	has(t, "collections", c.does(t, "collections", nil).out, "collections: 2")
}

// What is refused is said, and nothing changes: by the plan, which ends the
// command, where the collection is not there, and else in the server's
// sentence. Where the collection changed after its plan was read, nothing
// changes.
func TestTheCommandsOfTheCollectionsRefuse_K_C32_L_C12(t *testing.T) {
	c := newLibraryCLI(t)
	st := c.in.st
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items`)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.AddItem(t, st, "e1", "episode", "One", "")
	c.does(t, "collections add", given{"name": "Kept"})
	kept := collectionIn(t, c, "Kept")
	c.does(t, "collections add-titles", given{"id": kept, "titles": []string{"m1"}})
	state := func() string {
		t.Helper()
		v, no := c.call(t, &declaredBody{Query: `{ collections { rows { id name description madeBy items { id } } } }`,
			Result: "collections"}, nil, nil)
		if no != "" {
			t.Fatal(no)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := state()

	for _, name := range []string{"collections set", "collections remove", "collections hand-back"} {
		c.older = false
		r := c.run(t, name, given{"id": "nothing"})
		if !r.stopped || !slices.Equal(r.plan, []string{"unknown collection: nothing"}) {
			t.Errorf("%s of none: stopped %v, %q", name, r.stopped, r.plan)
		}
		// A zae that does not know that a plan may end a command gets the
		// server's refusal.
		c.older = true
		if r := c.run(t, name, given{"id": "nothing"}); r.refused != "unknown collection: nothing" {
			t.Errorf("%s of none by an older zae: %q", name, r.refused)
		}
	}
	c.older = false

	for _, w := range []struct {
		name  string
		typed given
		says  string
	}{
		{"collections add", given{"name": " "}, "Give the collection a name of 1 to 120 characters."},
		{"collections add", given{"name": "kept"}, "A collection with this name already exists. Choose another name."},
		{"collections set", given{"id": kept, "description": strings.Repeat("x", 2001)}, "A description has 2,000 characters at most."},
		{"collections add-titles", given{"id": kept, "titles": []string{"m2", "e1"}}, "A collection holds movies and shows, not single episodes."},
		{"collections add-titles", given{"id": kept, "titles": []string{"nothing"}}, "unknown item: nothing"},
		{"collections add-titles", given{"id": "nothing", "titles": []string{"m2"}}, "unknown collection: nothing"},
		{"collections remove-title", given{"id": kept, "title": "m2"}, "unknown title of the collection " + kept + ": m2"},
		{"collections move", given{"id": kept, "title": "m2", "position": 1}, "unknown title of the collection " + kept + ": m2"},
		{"collections hand-back", given{"id": kept}, "Only a collection the catalog made from a series of films can be handed back."},
	} {
		if r := c.run(t, w.name, w.typed); r.refused != w.says {
			t.Errorf("%s %.60v is refused with %q, want %q", w.name, w.typed, r.refused, w.says)
		}
	}
	if after := state(); after != before {
		t.Errorf("what was refused changed something:\n%s\nwas\n%s", after, before)
	}

	const changed = "This collection was changed meanwhile. Nothing was changed now. Look at it again."
	for _, w := range []struct {
		name  string
		typed given
	}{
		{"collections set", given{"id": kept, "name": "Mine"}},
		{"collections remove", given{"id": kept}},
		{"collections hand-back", given{"id": kept}},
	} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_collections SET madeby = 'hand', filmseries = '9'
			WHERE id = $1`, kept)
		c.between = func() {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_collections SET description = COALESCE(description, '') || '.'
				WHERE id = $1`, kept)
		}
		if r := c.run(t, w.name, w.typed); r.refused != changed {
			t.Errorf("%s of a collection changed meanwhile: %q, printed %q", w.name, r.refused, r.out)
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections
		WHERE id = $1 AND name = 'Kept' AND madeby = 'hand'`, kept); n != 1 {
		t.Error("a refused command changed it")
	}
}
