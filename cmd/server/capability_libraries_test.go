package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// libraryCommand is a declared command as this test runs it. The outputs are
// kept as they are written, as their sentences name inputs.
type libraryCommand struct {
	Name    string
	Path    string
	Params  []declaredParam
	Body    *declaredBody
	Output  json.RawMessage
	Confirm *struct {
		Type *struct{ Input string }
		Stop *declaredCondition
		Plan *struct {
			Body   *declaredBody
			Output json.RawMessage
		}
	}
	Wait *struct {
		Read          struct{ Body *declaredBody }
		Until, Failed *declaredCondition
		Output        json.RawMessage
		Limit         string
	}
}

type given = map[string]any

// whoSees is what a plan that moves titles says of the people limited to
// libraries.
const whoSees = "People limited to the old library no longer see these titles; people with the new one do."

// libraryRun is what a command printed of its plan and of its answer, and how
// it ended otherwise: stopped by its plan, or refused by the server.
type libraryRun struct {
	plan, out []string
	stopped   bool
	refused   string
}

// libraryCLI runs the declared commands of the libraries as zae does with
// --yes: the plan is read, it ends the command or not, and the call is made.
type libraryCLI struct {
	in          *instance
	base, admin string
	commands    map[string]libraryCommand
	// between happens once a plan is read, before the call.
	between func()
	// older is a zae that does not know stop, such as v0.6.9.
	older bool
}

func newLibraryCLI(t *testing.T) *libraryCLI {
	t.Helper()
	in := newInstance(t)
	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Base     string
		Commands []libraryCommand
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	c := &libraryCLI{in: in, base: d.Base, admin: in.iss.Admin(t), commands: map[string]libraryCommand{}}
	for _, one := range d.Commands {
		c.commands[one.Name] = one
	}
	return c
}

// call makes one operation, and answers what is at its result, or the message
// of its refusal.
func (c *libraryCLI) call(t *testing.T, b *declaredBody, sent given, plan any) (any, string) {
	t.Helper()
	body, _ := json.Marshal(given{"query": b.Query, "variables": variables(b, sent, plan)})
	req, err := http.NewRequest(http.MethodPost, c.in.url+c.base+"/query", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var a struct {
		Data   any
		Errors []struct{ Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %v", body, resp.StatusCode, err)
	}
	if len(a.Errors) > 0 {
		return nil, a.Errors[0].Message
	}
	v, ok := member(a.Data, b.Result)
	if !ok {
		t.Fatalf("%s: no %q in %v", b.Query, b.Result, a.Data)
	}
	return v, ""
}

// said is what an output prints of an answer, the inputs its sentences name
// written in.
func (c *libraryCLI) said(t *testing.T, what string, output json.RawMessage, typed given, answer any) []string {
	t.Helper()
	text := string(output)
	for name, v := range typed {
		if s, ok := v.(string); ok {
			text = strings.ReplaceAll(text, "{input."+name+"}", s)
		}
	}
	var o shownPart
	if err := json.Unmarshal([]byte(text), &o); err != nil {
		t.Fatal(err)
	}
	return printed(t, what, &o, answer)
}

func (c *libraryCLI) run(t *testing.T, name string, typed given) (r libraryRun) {
	t.Helper()
	command, ok := c.commands[name]
	if !ok {
		t.Fatalf("zae catalog %s is not declared", name)
	}
	sent := given{}
	for _, p := range command.Params {
		v, is := typed[p.Name]
		if !is {
			continue
		}
		if p.Values != nil {
			if v, ok = p.Values[v.(string)]; !ok {
				t.Fatalf("%s takes no %v as %s", name, typed[p.Name], p.Name)
			}
		}
		sent[p.Name] = v
	}
	if len(sent) != len(typed) {
		t.Fatalf("%s declares not every input of %v", name, typed)
	}
	var plan any
	if q := command.Confirm; q != nil && q.Plan != nil {
		if plan, r.refused = c.call(t, q.Plan.Body, sent, nil); r.refused != "" {
			return r
		}
		// zae prints the plan's answer as it is with --json.
		if b, _ := json.Marshal(plan); strings.Contains(strings.ToLower(string(b)), "fingerprint") {
			t.Errorf("the plan of %s names a fingerprint: %s", name, b)
		}
		r.plan = c.said(t, "the plan of "+name, q.Plan.Output, typed, plan)
		if r.stopped = q.Stop != nil && !c.older && holds(q.Stop, plan); r.stopped {
			return r
		}
	}
	if c.between != nil {
		c.between()
		c.between = nil
	}
	answer, no := c.call(t, command.Body, sent, plan)
	if r.refused = no; no == "" {
		r.out = c.said(t, name, command.Output, typed, answer)
	}
	return r
}

// does runs a command that has to be done.
func (c *libraryCLI) does(t *testing.T, name string, typed given) libraryRun {
	t.Helper()
	r := c.run(t, name, typed)
	if r.stopped || r.refused != "" {
		t.Fatalf("%s %v was not done: stopped %v, refused %q, its plan %q", name, typed, r.stopped, r.refused, r.plan)
	}
	return r
}

// libraries is what the catalog keeps of the libraries, and of which each
// title is.
func (c *libraryCLI) libraries(t *testing.T) string {
	t.Helper()
	v, no := c.call(t, &declaredBody{Query: `{ libraries { id name kind scanMode scanInterval titles folderNames } items { id inLibrary { id } } }`}, nil, nil)
	if no != "" {
		t.Fatal(no)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// K.C32 and L.C18: katalog-manager declares the commands of the libraries whose
// operations are built, and none of those that are not; each that changes
// something asks, and deleting a library has its id typed.
func TestTheCatalogDeclaresTheLibrariesCommands_K_C32_L_C18(t *testing.T) {
	c := newLibraryCLI(t)
	for name, asks := range map[string]bool{"libraries": false, "find": false, "folders": false, "libraries add": true,
		"libraries set": true, "libraries remove": true, "libraries add-folder": true, "libraries remove-folder": true, "move": true} {
		one, ok := c.commands[name]
		if !ok {
			t.Errorf("zae catalog %s is not declared", name)
			continue
		}
		if (one.Confirm != nil) != asks {
			t.Errorf("%s asks before it runs: %v, want %v", name, one.Confirm != nil, asks)
		}
		typed := ""
		if one.Confirm != nil && one.Confirm.Type != nil {
			typed = one.Confirm.Type.Input
		}
		if want := map[string]string{"libraries remove": "id"}[name]; typed != want {
			t.Errorf("%s has %q typed, want %q", name, typed, want)
		}
	}
	for name := range c.commands {
		if word, _, _ := strings.Cut(name, " "); word == "export" || strings.HasPrefix(name, "collections artwork") {
			t.Errorf("zae catalog %s is declared, and its operation is not built", name)
		}
	}
}

// Each command of the libraries does what its text says, and says what it did.
func TestTheLibrariesCommandsDoWhatTheySay_K_C32_L_C18(t *testing.T) {
	c := newLibraryCLI(t)
	st, archive := c.in.st, c.in.cfg.LibraryVolumes["archive"]
	storetest.AddItem(t, st, "s1", "series", "A Coastal Show", "")

	list := c.does(t, "libraries", nil).out
	has(t, "libraries", list, "2 libraries", "name Movies", "id movies", "kind movies", "kind shows", "titles 1",
		"folders "+c.in.cfg.NFSRoot)

	found := c.does(t, "find", given{"words": "coastal", "limit": 51, "offset": 0}).out
	has(t, "find", found, "id s1", "type series", "year —", "title A Coastal Show", "library Shows")
	hasNot(t, "find", found, "id m1", "no title matches “coastal”")
	none := c.does(t, "find", given{"words": "pioneer", "limit": 51, "offset": 0}).out
	if !slices.Equal(none, []string{"no title matches “pioneer”"}) {
		t.Errorf("find without a match: %q", none)
	}

	added := c.does(t, "libraries add", given{"name": "Kids", "kind": "movies", "scans": "schedule", "every": 30}).out
	has(t, "libraries add", added, "Library added", "name: Kids", "id: kids", "kind: movies", "scans: on a schedule", "every, in minutes: 30")
	hand := c.does(t, "libraries add", given{"name": "Old", "kind": "shows", "id": "old-shows", "scans": "manual"}).out
	has(t, "libraries add", hand, "id: old-shows", "kind: shows", "scans: only by hand")
	hasNot(t, "libraries add", hand, "every, in minutes: 60")

	set := c.does(t, "libraries set", given{"id": "kids", "name": "Children", "every": 45})
	has(t, "the plan of libraries set", set.plan, "name: Kids", "scans: on a schedule", "every, in minutes: 30")
	has(t, "libraries set", set.out, "Library saved", "name: Children", "scans: on a schedule", "every, in minutes: 45")
	hasNot(t, "libraries set", set.out, "nothing to change")
	has(t, "libraries set", c.does(t, "libraries set", given{"id": "kids", "scans": "watch"}).out, "Library saved", "scans: when files change")
	for _, typed := range []given{{"id": "kids"}, {"id": "kids", "name": "Children"}} {
		same := c.does(t, "libraries set", typed).out
		has(t, "libraries set without a change", same, "nothing to change", "name: Children")
		hasNot(t, "libraries set without a change", same, "Library saved")
	}

	has(t, "folders", c.does(t, "folders", nil).out, "volume archive", "path /", "can be added yes")
	top := c.does(t, "folders", given{"volume": "archive", "forLibrary": "kids"}).out
	has(t, "folders of a volume", top, "path /films", "can be added yes", "why not —")
	if empty := c.does(t, "folders", given{"volume": "archive", "path": "/films"}).out; !slices.Equal(empty, []string{"folders: 0"}) {
		t.Errorf("folders of a folder without any: %q", empty)
	}

	c.in.f.take()
	folder := c.does(t, "libraries add-folder", given{"library": "kids", "volume": "archive", "path": "/films"})
	has(t, "the plan of libraries add-folder", folder.plan, "library: Children", "kind: movies",
		"With --move-titles, titles already taken in from this folder leave their library for this one.")
	has(t, "libraries add-folder", folder.out, "added archive:/films to Children")
	if calls := c.in.f.take(); !slices.Equal(calls, []string{"scan library kids"}) {
		t.Errorf("the folder added starts %q", calls)
	}
	has(t, "libraries", c.does(t, "libraries", nil).out, "4 libraries", "folders archive:/films", "folders —")
	taken := c.does(t, "folders", given{"volume": "archive"}).out
	has(t, "folders of a volume", taken, "can be added no", "why not This folder is already in a library.")

	// --move-titles moves the titles made from the folder's files too.
	if err := os.MkdirAll(filepath.Join(archive, "more"), 0o755); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
		VALUES ('a-m2', 'm2', $1, true, 'primary')`, filepath.Join(archive, "more", "b.mkv"))
	in := func(library string, ids ...string) {
		t.Helper()
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = $1 AND id = ANY($2)`, library, ids); n != len(ids) {
			t.Errorf("%d of %q are in %s", n, ids, library)
		}
	}
	// The folder is named as it is kept, and as remove-folder takes it.
	more := c.does(t, "libraries add-folder", given{"library": "kids", "volume": "archive", "path": "more", "moveTitles": true})
	has(t, "libraries add-folder", more.out, "added archive:/more to Children")
	in("kids", "m2")
	in("movies", "m1")

	removed := c.does(t, "libraries remove-folder", given{"id": "kids", "folder": "archive:/more"})
	has(t, "the plan of libraries remove-folder", removed.plan, "library: Children", "folder: archive:/more", "titles: 1",
		"The catalog stops looking in this folder.", "The titles it took in from it stay in the library, and no file is deleted.")
	has(t, "libraries remove-folder", removed.out, "Folder removed")
	in("kids", "m2")
	left := c.does(t, "libraries", nil).out
	has(t, "libraries", left, "folders archive:/films")

	moved := c.does(t, "move", given{"titles": []string{"m1", "m2"}, "library": "kids"})
	has(t, "the plan of move", moved.plan, "move to: Children", "kind: movies", "id m1", "title A Film", "library Movies",
		"title Another Film", "library Children", whoSees)
	has(t, "move", moved.out, "1 title moved to kids")
	in("kids", "m1", "m2")
	has(t, "move of what is there", c.does(t, "move", given{"titles": []string{"m1", "m2"}, "library": "kids"}).out, "nothing to change")
	has(t, "move", c.does(t, "move", given{"titles": []string{"m1", "m2"}, "library": "movies"}).out, "2 titles moved to movies")
	c.does(t, "move", given{"titles": []string{"m1"}, "library": "kids"})

	gone := c.does(t, "libraries remove", given{"id": "kids", "moveTitlesTo": "movies"})
	has(t, "the plan of libraries remove", gone.plan, "library: Children", "kind: movies", "titles: 1", "folders: archive:/films",
		"titles move to: Movies", "its kind: movies", "The library goes. Its folders are free again, and no file is deleted.", whoSees)
	if len(gone.plan) != 8 {
		t.Errorf("the plan of libraries remove says more: %q", gone.plan)
	}
	has(t, "libraries remove", gone.out, "Library deleted")
	in("movies", "m1", "m2")
	c.does(t, "libraries add", given{"name": "Older", "kind": "shows"})
	want := []string{"library: Older", "kind: shows", "titles: 0", "folders: —", "titles move to: Old", "its kind: shows",
		"The library goes. Its folders are free again, and no file is deleted."}
	if empty := c.does(t, "libraries remove", given{"id": "older", "moveTitlesTo": "old-shows"}).plan; !slices.Equal(empty, want) {
		t.Errorf("the plan of an empty library's removal into another: %q, want %q", empty, want)
	}
	want = []string{"library: Old", "kind: shows", "titles: 0", "folders: —",
		"The library goes. Its folders are free again, and no file is deleted."}
	if empty := c.does(t, "libraries remove", given{"id": "old-shows"}).plan; !slices.Equal(empty, want) {
		t.Errorf("the plan of an empty library's removal: %q, want %q", empty, want)
	}

	// A first library's default folder goes with its titles; without a library
	// named for them the plan says what follows.
	c.does(t, "libraries add", given{"name": "Films", "kind": "movies"})
	first := c.does(t, "libraries remove", given{"id": "movies", "moveTitlesTo": "films"}).plan
	has(t, "the plan of a first library's removal", first, "The default folder goes to “Films”, with its titles.")
	hasNot(t, "the plan of a first library's removal", first,
		"It has the default folder: the catalog makes another first library when it meets a file of this kind there.")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders WHERE library_id = 'films' AND isdefault`); n != 1 {
		t.Error("the default folder did not go there")
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 's1'`)
	last := c.does(t, "libraries remove", given{"id": "shows"}).plan
	has(t, "the plan of the last first library's removal", last,
		"It has the default folder: the catalog makes another first library when it meets a file of this kind there.")

	has(t, "libraries", c.does(t, "libraries", nil).out, "1 library")
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_playbackassets`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items`)
	c.does(t, "libraries remove", given{"id": "films"})
	nothing := c.does(t, "libraries", nil).out
	if want := "no library yet; files put into the default folder, " + c.in.cfg.NFSRoot + ", make the first ones"; !slices.Equal(nothing, []string{want}) {
		t.Errorf("libraries without any: %q, want %q", nothing, want)
	}
}

// A folder inside the default folder says before it is taken out that the
// first libraries take its files, and the default folder that it stays.
func TestTheRemovalOfAFolderSaysWhatFollows_K_C32(t *testing.T) {
	c := newLibraryCLI(t)
	inside := filepath.Join(c.in.cfg.NFSRoot, "kids")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	c.in.cfg.LibraryVolumes["inner"] = inside // the map the service has too
	c.does(t, "libraries add", given{"name": "Kids", "kind": "movies"})
	storetest.Exec(t, c.in.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f1', 'kids', 'inner', '/')`)
	r := c.does(t, "libraries remove-folder", given{"id": "kids", "folder": "inner:/"})
	has(t, "the plan", r.plan, "The folder lies inside the default folder: the next scan takes the new files in it into the first libraries.",
		"The titles it took in from it stay in the library, and no file is deleted.")
	hasNot(t, "the plan", r.plan, "The catalog stops looking in this folder.")

	before := c.libraries(t)
	const keeps = "A first library keeps the default folder. Delete the library instead, once it is empty."
	r = c.run(t, "libraries remove-folder", given{"id": "movies", "folder": c.in.cfg.NFSRoot})
	has(t, "the plan", r.plan, "refused: "+keeps)
	hasNot(t, "the plan", r.plan, "The catalog stops looking in this folder.", "The titles it took in from it stay in the library, and no file is deleted.")
	if r.refused != keeps || c.libraries(t) != before {
		t.Errorf("the default folder taken out: %q", r.refused)
	}
}

// What is refused is said, and nothing changes: by the plan, which ends the
// command, where the library or its folder is not there or the library can't be
// deleted so, and else in the server's sentence. A zae that does not know that
// a plan may end a command gets the server's refusal.
func TestTheLibrariesCommandsRefuse_K_C32_L_C18(t *testing.T) {
	c := newLibraryCLI(t)
	storetest.AddItem(t, c.in.st, "s1", "series", "A Coastal Show", "")
	storetest.AddItem(t, c.in.st, "e1", "episode", "One", "s1")
	c.does(t, "libraries add", given{"name": "Kids", "kind": "movies"})
	before := c.libraries(t)

	for _, w := range []struct {
		name  string
		typed given
		says  string
	}{
		{"libraries set", given{"id": "nothing", "name": "X"}, "unknown library: nothing"},
		{"libraries remove", given{"id": "nothing"}, "unknown library: nothing"},
		{"libraries remove", given{"id": "movies"}, "refused: This library still holds titles. Move them to another library of its kind first."},
		{"libraries remove", given{"id": "movies", "moveTitlesTo": "movies"}, "refused: This library still holds titles. Move them to another library of its kind first."},
		{"libraries remove", given{"id": "kids", "moveTitlesTo": "kids"}, "refused: A library's titles can't move to the library itself. Choose another one of its kind."},
		{"libraries remove", given{"id": "movies", "moveTitlesTo": "shows"}, "refused: Movies go into a movies library, and shows into a shows library."},
		{"libraries remove", given{"id": "movies", "moveTitlesTo": "nothing"}, "refused: unknown library: nothing"},
		{"libraries add-folder", given{"library": "nothing", "volume": "archive", "path": "/films"}, "unknown library: nothing"},
		{"libraries remove-folder", given{"id": "nothing", "folder": "archive:/films"}, "unknown library: nothing"},
		{"libraries remove-folder", given{"id": "kids", "folder": "archive:/films"}, "unknown folder of the library kids: archive:/films"},
		{"move", given{"titles": []string{"m1"}, "library": "nothing"}, "unknown library: nothing"},
	} {
		c.older = false
		r := c.run(t, w.name, w.typed)
		if !r.stopped {
			t.Errorf("%s %v is not ended by its plan", w.name, w.typed)
		}
		has(t, "the plan of "+w.name, r.plan, w.says)
		hasNot(t, "the plan of "+w.name, r.plan, "The library goes. Its folders are free again, and no file is deleted.", whoSees,
			"With --move-titles, titles already taken in from this folder leave their library for this one.")
		w.says = strings.TrimPrefix(w.says, "refused: ")
		c.older = true
		if r = c.run(t, w.name, w.typed); r.refused == "" {
			t.Errorf("%s %v by an older zae is not refused", w.name, w.typed)
		} else if w.name != "libraries remove-folder" && r.refused != w.says {
			t.Errorf("%s %v by an older zae: %q, want %q", w.name, w.typed, r.refused, w.says)
		}
	}
	c.older = false

	for _, w := range []struct {
		name  string
		typed given
		says  string
	}{
		{"libraries add", given{"name": "kids", "kind": "movies"}, "A library with this name already exists. Choose another name."},
		{"libraries add", given{"name": "Kids 2", "kind": "movies", "id": "kids"}, "This id is in use, or was a deleted library's. Choose another id."},
		{"libraries add", given{"name": "X", "kind": "movies", "every": 0}, "Use an interval from 1 minute to 7 days."},
		{"libraries set", given{"id": "kids", "name": " "}, "Give the library a name of 1 to 60 characters."},
		{"libraries add-folder", given{"library": "kids", "volume": "attic", "path": "/films"}, "No volume with this name is mounted."},
		{"libraries add-folder", given{"library": "kids", "volume": "archive", "path": "/nothing"}, "This folder isn't there. Choose another one."},
		{"move", given{"titles": []string{"m1", "nothing"}, "library": "kids"}, "unknown item: nothing"},
		{"move", given{"titles": []string{"e1"}, "library": "shows"}, "An episode moves with its series. Move the series."},
		{"move", given{"titles": []string{"s1"}, "library": "kids"}, "Movies go into a movies library, and shows into a shows library."},
		{"folders", given{"volume": "attic"}, "No volume with this name is mounted."},
		{"folders", given{"forLibrary": "nothing"}, "unknown library: nothing"},
	} {
		if r := c.run(t, w.name, w.typed); r.refused != w.says {
			t.Errorf("%s %v is refused with %q, want %q", w.name, w.typed, r.refused, w.says)
		}
	}
	if now := c.libraries(t); now != before {
		t.Errorf("a refused command changed something:\n%s\nwas\n%s", now, before)
	}
}

// A library that is another when the question is answered than when it was
// asked is not touched, by any command that changes one.
func TestTheLibrariesCommandsAreHeldToTheirPlan_K_C32(t *testing.T) {
	c := newLibraryCLI(t)
	const changed = "This library was changed meanwhile. Nothing was changed now. Look at it again."
	c.does(t, "libraries add", given{"name": "Kids", "kind": "movies"})
	c.does(t, "libraries add-folder", given{"library": "kids", "volume": "archive", "path": "/films"})
	if err := os.MkdirAll(filepath.Join(c.in.cfg.LibraryVolumes["archive"], "more"), 0o755); err != nil {
		t.Fatal(err)
	}
	rename := func(id string) func() {
		return func() {
			storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_libraries SET name = name || '!' WHERE id = $1`, id)
		}
	}
	for _, w := range []struct {
		name    string
		typed   given
		between func()
	}{
		{"libraries set", given{"id": "kids", "name": "Other"}, rename("kids")},
		{"libraries add-folder", given{"library": "kids", "volume": "archive", "path": "/more"}, rename("kids")},
		{"libraries remove-folder", given{"id": "kids", "folder": "archive:/films"}, rename("kids")},
		{"move", given{"titles": []string{"m1"}, "library": "kids"}, rename("kids")},
		{"libraries remove", given{"id": "kids", "moveTitlesTo": "movies"}, rename("kids")},
		{"libraries remove", given{"id": "kids", "moveTitlesTo": "movies"}, rename("movies")},
		{"libraries remove", given{"id": "kids", "moveTitlesTo": "movies"}, func() {
			storetest.AddItem(t, c.in.st, "m3", "movie", "A Third Film", "")
			storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 'm3'`)
		}},
	} {
		var before string
		c.between = func() {
			w.between()
			before = c.libraries(t)
		}
		if r := c.run(t, w.name, w.typed); r.refused != changed {
			t.Errorf("%s of a library changed meanwhile: %q %q", w.name, r.refused, r.out)
		}
		if now := c.libraries(t); now != before {
			t.Errorf("%s changed something:\n%s\nwas\n%s", w.name, now, before)
		}
	}

	// So is a title that is in another library by then than the plan said.
	c.does(t, "libraries add", given{"name": "Third", "kind": "movies"})
	c.between = func() {
		storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_items SET library_id = 'third' WHERE id = 'm1'`)
	}
	r := c.run(t, "move", given{"titles": []string{"m1", "m3"}, "library": "kids"})
	if want := "These titles were moved meanwhile. Nothing was changed now. Look at them again."; r.refused != want {
		t.Errorf("move of a title moved meanwhile: %q %q", r.refused, r.out)
	}
	if n := storetest.Count(t, c.in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = 'third' AND id = 'm1'`); n != 1 {
		t.Error("move took a title moved meanwhile")
	}
}
