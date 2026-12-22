package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// aScan is a scan as the scanner records one: of a library ("": the one that
// makes the first libraries), started at the time at of 12 November 2026, and,
// unless it runs, ended after took with its counts, files and error.
type aScan struct {
	library string
	by      model.ScanBy
	at      string
	runs    bool
	took    time.Duration
	counts  store.ScanCounts
	files   []store.ScanFile
	failed  string
}

func records(t *testing.T, st *store.Store, s aScan) string {
	t.Helper()
	ctx := context.Background()
	job, started, err := st.StartLibraryScan(ctx, s.library, s.by, "test-host/fake")
	if err != nil || !started {
		t.Fatalf("a scan of %q: started %v, %v", s.library, started, err)
	}
	if _, err := st.ListScanFiles(ctx, job.ID, s.counts, 0, s.files); err != nil {
		t.Fatal(err)
	}
	if !s.runs {
		end := store.ScanJobResult{Status: "done"}
		if s.failed != "" {
			end = store.ScanJobResult{Status: "failed", ErrorMessage: &s.failed}
		}
		if err := st.EndScan(ctx, job.ID, s.counts, end); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_scanjobs SET startedat = $2::timestamp,
		finishedat = CASE WHEN status = 'running' THEN NULL ELSE $2::timestamp + make_interval(secs => $3::float8) END
		WHERE id = $1`, job.ID, "2026-11-12 "+s.at, s.took.Seconds())
	return job.ID
}

// newScansCLI is the commands on a catalog with a films and a shows library and
// no scan yet.
func newScansCLI(t *testing.T) *libraryCLI {
	t.Helper()
	c := newLibraryCLI(t)
	storetest.AddItem(t, c.in.st, "s1", "series", "A Coastal Show", "")
	storetest.Exec(t, c.in.st, `DELETE FROM com_nalet_katalog_scanjobs`)
	return c
}

// answer is what the command's call answers for the inputs typed, the words
// sent as what they stand for.
func (c *libraryCLI) answer(t *testing.T, name string, typed given) any {
	t.Helper()
	command := c.commands[name]
	sent := given{}
	for _, p := range command.Params {
		if v, is := typed[p.Name]; is {
			if p.Values != nil {
				v = p.Values[v.(string)]
			}
			sent[p.Name] = v
		}
	}
	answer, no := c.call(t, command.Body, sent, nil)
	if no != "" {
		t.Fatalf("%s %v: %s", name, typed, no)
	}
	return answer
}

// cells are what the column of heading says, row by row.
func cells(out []string, heading string) []string {
	var all []string
	for _, line := range out {
		if v, ok := strings.CutPrefix(line, heading+" "); ok {
			all = append(all, v)
		}
	}
	return all
}

// scanInputs are the inputs of each command of the scans as a line types them,
// in <> the ones given by their place, with ! the ones that have to be, and
// where each is sent as what.
var scanInputs = map[string]string{
	"scan": "<libraries> body list",
	"scans": "library body string, by body string, state body string, changes body bool, sort body string, " +
		"descending body bool, first body int, after body string",
	"scans files": "<scan>! body string, show body string, search body string, first body int, after body string",
	"scans csv":   "<scan>! path string, show query string, search query string",
}

// K.C32: katalog-manager declares the four commands of the scans as the
// chapter names them. None asks, none waits or follows, and none stops a scan,
// which the service has no operation for.
func TestTheCatalogDeclaresTheScanCommands_K_C32(t *testing.T) {
	c := newLibraryCLI(t)
	code, raw := c.in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Commands []struct {
			Name, Method, Path, Role string
			Confirm, Wait            json.RawMessage
			Params                   []struct {
				Name, In, Type       string
				Positional, Required bool
			}
			Body *declaredBody
			Page *struct {
				Size, Cursor, Next, Total string
				Default, Max              int
			}
			Output struct {
				File   bool
				Follow json.RawMessage
			}
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	found := map[string]bool{}
	for _, one := range d.Commands {
		words := strings.Fields(one.Name)
		if words[0] != "scan" && words[0] != "scans" {
			continue
		}
		found[one.Name] = true
		if one.Role != "admin" || one.Confirm != nil || one.Wait != nil || one.Output.Follow != nil {
			t.Errorf("%s: role %q, asks %s, waits %s, follows %s", one.Name, one.Role, one.Confirm, one.Wait, one.Output.Follow)
		}
		// Each input is typed and sent as the command says: a library named is
		// the argument of scan, every one that is named.
		var inputs []string
		variables := map[string]any{}
		for _, p := range one.Params {
			name := p.Name
			if p.Positional {
				name = "<" + name + ">"
			}
			if p.Required {
				name += "!"
			}
			inputs = append(inputs, name+" "+p.In+" "+p.Type)
			if p.In == "body" {
				variables[p.Name] = "{" + p.Name + "}"
			}
		}
		if got := strings.Join(inputs, ", "); got != scanInputs[one.Name] {
			t.Errorf("%s takes %q, want %q", one.Name, got, scanInputs[one.Name])
		}
		if one.Body != nil && !reflect.DeepEqual(one.Body.Variables, variables) {
			t.Errorf("%s sends %v, want %v", one.Name, one.Body.Variables, variables)
		}
		if next := map[string]string{"scans": "nextCursor", "scans files": "scanFiles.nextCursor"}[one.Name]; next != "" &&
			(one.Page == nil || one.Page.Next != next) {
			t.Errorf("%s: the next page is where %+v says, not %s", one.Name, one.Page, next)
		}
		switch one.Name {
		case "scan":
			if one.Page != nil {
				t.Errorf("scan is paged: %+v", one.Page)
			}
		case "scans", "scans files":
			// 50 at a time after a cursor. No total beside it: zae v0.6.9
			// reads no cursor where a page names one, and --all would end
			// after its first page.
			if p := one.Page; p == nil || p.Size != "first" || p.Default != 50 || p.Max != 200 || p.Cursor != "after" ||
				p.Next == "" || p.Total != "" {
				t.Errorf("%s is paged %+v", one.Name, p)
			}
		case "scans csv":
			if one.Method != http.MethodGet || one.Path != "/scans/{scan}/files.csv" || !one.Output.File {
				t.Errorf("scans csv: %s %s, a file %v", one.Method, one.Path, one.Output.File)
			}
		default:
			t.Errorf("zae catalog %s is declared, and the chapter has no such command", one.Name)
		}
	}
	for _, name := range []string{"scan", "scans", "scans files", "scans csv"} {
		if !found[name] {
			t.Errorf("zae catalog %s is not declared", name)
		}
	}
	// A time is written as a date and a number as a count.
	formats := map[string]string{}
	var walk func(command string, o *shownPart)
	walk = func(command string, o *shownPart) {
		// A table without a row is not printed, not even its headings.
		if strings.HasPrefix(command, "scan") && o.Items != nil &&
			(o.When == nil || o.When.Path != *o.Items || o.When.Set == nil || !*o.When.Set) {
			t.Errorf("%s: the table of %q is printed also without a row", command, *o.Items)
		}
		for _, col := range o.Columns {
			formats[command+": "+col.Heading] = col.Format
		}
		for _, f := range o.Fields {
			formats[command+": "+f.Label] = f.Format
		}
		for i := range o.Sections {
			walk(command, &o.Sections[i])
		}
	}
	for _, name := range []string{"libraries", "scan", "scans", "scans files"} {
		var o shownPart
		if err := json.Unmarshal(c.commands[name].Output, &o); err != nil {
			t.Fatal(err)
		}
		walk(name, &o)
	}
	for at, want := range map[string]string{
		"libraries: last scan": "date", "scan: when": "date", "scan: scans": "count", "scans: when": "date", "scans: scans": "count",
		"scans: added": "count", "scans: changed": "count", "scans: gone": "count", "scans: passed over": "count",
		"scans files: when": "date", "scans files: files": "count",
	} {
		if got := formats[at]; got != want {
			t.Errorf("%s has the format %q, want %q", at, got, want)
		}
	}

	// Every word an input takes is one the service takes.
	id := records(t, c.in.st, aScan{library: "movies", by: model.ScanByFolder, at: "10:00:00"})
	for name, typed := range map[string]given{"scans": {}, "scans files": {"scan": id}} {
		for _, p := range c.commands[name].Params {
			for word := range p.Values {
				with := given{p.Name: word}
				for k, v := range typed {
					with[k] = v
				}
				c.answer(t, name, with)
			}
		}
	}
	for name, words := range map[string]map[string][]string{
		"scans": {"by": {"admin", "schedule", "watch"}, "state": {"done", "failed", "running"},
			"sort": {"added", "changed", "gone", "passed", "took", "when"}},
		"scans files": {"show": {"added", "changed", "gone", "passed"}},
		"scans csv":   {"show": {"added", "changed", "gone", "passed"}},
	} {
		for _, p := range c.commands[name].Params {
			if want, ok := words[p.Name]; ok {
				var got []string
				for word := range p.Values {
					got = append(got, word)
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s takes %q as %s, want %q", name, got, p.Name, want)
				}
			}
		}
	}
}

// scan starts a scan of the libraries named, or of every one, and says which
// scans those are: of a library being scanned, the one that runs.
func TestTheScanCommandStartsScans_K_C32(t *testing.T) {
	c := newScansCLI(t)
	c.in.f.take()

	all := c.does(t, "scan", nil).out
	has(t, "scan", all, "scans: 2", "library Movies", "library Shows", "state running")
	if calls := c.in.f.take(); !slices.Equal(calls, []string{"scan library movies", "scan library shows"}) {
		t.Errorf("scan starts %q", calls)
	}
	ids, by := cells(all, "id"), cells(all, "started by")
	if len(ids) != 2 || len(cells(all, "when")) != 2 || len(by) != 2 || by[0] == "" || by[0] == "—" {
		t.Fatalf("scan: %q", all)
	}

	// One library, named once or twice: its running scan is the answer.
	one := c.does(t, "scan", given{"libraries": []string{"movies", "movies"}}).out
	has(t, "scan", one, "scans: 1", "id "+ids[0], "library Movies", "state running")
	hasNot(t, "scan", one, "library Shows")
	if calls := c.in.f.take(); !slices.Equal(calls, []string{"scan library movies"}) {
		t.Errorf("scan movies starts %q", calls)
	}

	// A library that isn't there: none is started.
	r := c.run(t, "scan", given{"libraries": []string{"movies", "nothing"}})
	if r.refused != "unknown library: nothing" {
		t.Errorf("scan of a library that isn't there: %q %q", r.refused, r.out)
	}
	if calls := c.in.f.take(); len(calls) != 0 {
		t.Errorf("a refused scan starts %q", calls)
	}

	storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_libraries SET deletedat = now()`)
	if none := c.does(t, "scan", nil).out; !slices.Equal(none, []string{"scans: 0"}) {
		t.Errorf("scan without a library: %q", none)
	}
}

// scans lists the scans, the newest first, with what each counted and how long
// it took, filtered, ordered and paged as its inputs say.
func TestTheScansCommandListsScans_K_C32(t *testing.T) {
	c := newScansCLI(t)
	st := c.in.st
	list := func(typed given) []string { t.Helper(); return c.does(t, "scans", typed).out }
	if none := list(nil); !slices.Equal(none, []string{"scans: 0"}) {
		t.Errorf("scans without any: %q", none)
	}

	first := records(t, st, aScan{by: model.ScanBy{Trigger: "startup", StartedBy: "the catalog, after it started"}, at: "13:00:00", took: time.Minute})
	admin := records(t, st, aScan{library: "movies", by: model.ScanByAdmin("Alex Urban"), at: "14:00:00", took: 42 * time.Second,
		counts: store.ScanCounts{Added: 2, Changed: 3, Gone: 4, PassedOver: 5}})
	night := records(t, st, aScan{library: "shows", by: model.ScanBy{Trigger: "schedule", StartedBy: "the schedule"}, at: "15:00:00", took: 185 * time.Second})
	broken := records(t, st, aScan{library: "movies", by: model.ScanBy{Trigger: "watch", StartedBy: "a file change"}, at: "16:00:00",
		took: 59900 * time.Millisecond, failed: "interrupted: the service restarted while the scan ran"})
	running := records(t, st, aScan{library: "shows", by: model.ScanByAdmin("Mia"), at: "17:00:00", runs: true})

	all := list(nil)
	has(t, "scans", all, "scans: 5", "when 2026-11-12T14:00:00Z", "library Movies", "library Shows", "library —",
		"started by Alex Urban", "started by the schedule", "started by a file change", "started by the catalog, after it started",
		"state running", "state done", "state failed", "added 2", "changed 3", "gone 4", "passed over 5")
	for heading, want := range map[string][]string{
		"id":   {running, broken, night, admin, first},
		"took": {"—", "59 s", "3 min", "42 s", "1 min"},
	} {
		if got := cells(all, heading); !slices.Equal(got, want) {
			t.Errorf("scans, %s: %q, want %q", heading, got, want)
		}
	}

	for _, w := range []struct {
		typed given
		want  []string
	}{
		{given{"library": "shows"}, []string{running, night}},
		{given{"by": "admin"}, []string{running, admin}},
		{given{"by": "schedule"}, []string{night}},
		{given{"by": "watch"}, []string{broken, first}},
		{given{"state": "failed"}, []string{broken}},
		{given{"state": "done"}, []string{night, admin, first}},
		{given{"changes": true}, []string{admin}},
		{given{"sort": "took", "descending": true}, []string{night, first, broken, admin, running}},
		{given{"sort": "took"}, []string{running, admin, broken, first, night}},
		{given{"sort": "when"}, []string{first, admin, night, broken, running}},
	} {
		out := list(w.typed)
		if got := cells(out, "id"); !slices.Equal(got, w.want) || !slices.Contains(out, "scans: "+strconv.Itoa(len(w.want))) {
			t.Errorf("scans %v: %q, want the scans %q", w.typed, out, w.want)
		}
	}
	if none := list(given{"library": "nothing"}); !slices.Equal(none, []string{"scans: 0"}) {
		t.Errorf("scans of a library without one: %q", none)
	}

	// 50 at a time after a cursor, which the answer holds where zae reads it.
	var seen []string
	typed := given{"first": 2}
	for range 4 {
		answer := c.answer(t, "scans", typed)
		rows, _ := member(answer, "rows")
		if len(rows.([]any)) > 2 {
			t.Fatalf("a page of 2 holds %d", len(rows.([]any)))
		}
		for _, row := range rows.([]any) {
			id, _ := member(row, "id")
			seen = append(seen, id.(string))
		}
		next, ok := member(answer, "nextCursor")
		if !ok {
			t.Fatalf("the answer names no next cursor: %v", answer)
		}
		if next == nil {
			break
		}
		typed["after"] = next
	}
	if want := []string{running, broken, night, admin, first}; !slices.Equal(seen, want) {
		t.Errorf("scans page by page: %q, want %q", seen, want)
	}
}

// scansFixture is one finished scan of the films library that lists a file of
// each kind, one of them in an added folder.
func scansFixture(t *testing.T, st *store.Store, counts store.ScanCounts, failed string) string {
	t.Helper()
	item := "m1"
	return records(t, st, aScan{library: "movies", by: model.ScanByAdmin("Alex Urban"), at: "14:00:00", took: 42 * time.Second,
		counts: counts, failed: failed, files: []store.ScanFile{
			{Path: "a-film.mkv", Outcome: model.ScanAdded, Kind: model.ScanAdded, ItemID: &item},
			{Path: "gone.mkv", Folder: "archive:/films", Outcome: model.ScanGone, Kind: model.ScanGone},
			{Path: "new.mkv", Outcome: model.ScanPassed, Kind: model.ScanStillChanging},
			{Path: "new-too.mkv", Outcome: model.ScanChanged, Kind: model.ScanChanged, ItemID: &item},
		}})
}

// scans files says what the scan was and lists its files with what happened to
// each and the scan's sentence for it.
func TestTheScansFilesCommandListsAScansFiles_K_C32(t *testing.T) {
	c := newScansCLI(t)
	st := c.in.st
	id := scansFixture(t, st, store.ScanCounts{Unlisted: 12}, "")
	files := func(typed given) []string { t.Helper(); return c.does(t, "scans files", typed).out }

	out := files(given{"scan": id})
	has(t, "scans files", out, "library: Movies", "when: 2026-11-12T14:00:00Z", "started by: Alex Urban", "state: done", "took: 42 s",
		"files: 4", "This scan found 12 more files than it lists.", "what happened added", "what happened gone",
		"what happened passed over", "what happened changed", "reason Taken in as “A Film”.",
		"reason The file is no longer in its folder. The title stays in the catalog.",
		"reason The file is still being written. The next scan takes it in.", "title A Film", "title —")
	hasNot(t, "scans files", out, "This scan found 1 more file than it lists.")
	// By path; a file of an added folder says the folder, as the CSV does.
	if got, want := cells(out, "file"), []string{"a-film.mkv", "archive:/films/gone.mkv", "new-too.mkv", "new.mkv"}; !slices.Equal(got, want) {
		t.Errorf("the files: %q, want %q", got, want)
	}
	if slices.ContainsFunc(out, func(l string) bool { return strings.HasPrefix(l, "error:") }) {
		t.Errorf("a scan without an error says one: %q", out)
	}

	for typed, want := range map[string]string{"show=passed": "new.mkv", "show=gone": "archive:/films/gone.mkv",
		"search=archive": "archive:/films/gone.mkv", "search=new too": "new-too.mkv"} {
		name, value, _ := strings.Cut(typed, "=")
		got := files(given{"scan": id, name: value})
		if !slices.Equal(cells(got, "file"), []string{want}) || !slices.Contains(got, "files: 1") {
			t.Errorf("scans files --%s: %q", typed, got)
		}
	}
	if none := files(given{"scan": id, "search": "nowhere"}); !slices.Contains(none, "files: 0") || len(cells(none, "file")) != 0 {
		t.Errorf("scans files without a match: %q", none)
	}

	// 50 at a time after a cursor, under the files.
	first := c.answer(t, "scans files", given{"scan": id, "first": 3})
	next, ok := member(first, "scanFiles.nextCursor")
	if !ok || next == nil {
		t.Fatalf("no next cursor: %v", first)
	}
	second := c.answer(t, "scans files", given{"scan": id, "first": 3, "after": next})
	rows, _ := member(second, "scanFiles.rows")
	if end, _ := member(second, "scanFiles.nextCursor"); len(rows.([]any)) != 1 || end != nil {
		t.Errorf("the second page: %v", second)
	}

	// A failed scan says its error; one file too many is one file.
	one := scansFixture(t, st, store.ScanCounts{Unlisted: 1}, "interrupted: the service restarted while the scan ran")
	bad := files(given{"scan": one})
	has(t, "a failed scan", bad, "state: failed", "error: interrupted: the service restarted while the scan ran",
		"This scan found 1 more file than it lists.")
	hasNot(t, "a failed scan", bad, "This scan found 1 more files than it lists.")

	// The scan that makes the first libraries is of none, and one may be of
	// nobody: neither line is printed.
	bare := records(t, st, aScan{by: model.ScanBy{Trigger: "startup"}, at: "13:00:00", took: time.Second})
	if got, want := files(given{"scan": bare}), []string{"when: 2026-11-12T13:00:00Z", "state: done", "took: 1 s", "files: 0"}; !slices.Equal(got, want) {
		t.Errorf("a scan of no library, started by nobody: %q, want %q", got, want)
	}

	// One that runs has taken no time yet; one that lists every file says
	// nothing of files it left out.
	running := records(t, st, aScan{library: "shows", by: model.ScanByFolder, at: "15:00:00", runs: true})
	now := files(given{"scan": running})
	if want := []string{"library: Shows", "when: 2026-11-12T15:00:00Z", "started by: a new folder", "state: running", "files: 0"}; !slices.Equal(now, want) {
		t.Errorf("a running scan: %q, want %q", now, want)
	}

	if r := c.run(t, "scans files", given{"scan": "nothing"}); r.refused != "unknown scan: nothing" {
		t.Errorf("a scan that isn't there: %q %q", r.refused, r.out)
	}
}

// scans csv writes the scan's files as the service writes them, for what it is
// given of --show and --search.
func TestTheScansCSVCommandWritesAScansFiles_K_C32(t *testing.T) {
	c := newLibraryCLI(t)
	id := scansFixture(t, c.in.st, store.ScanCounts{}, "")
	csv := c.commands["scans csv"]
	code, raw := c.in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Commands []struct {
			Name, Path string
			Params     []struct{ Name, In string }
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	var path string
	in := map[string]string{}
	for _, one := range d.Commands {
		if one.Name == "scans csv" {
			path = one.Path
			for _, p := range one.Params {
				in[p.Name] = p.In
			}
		}
	}
	if in["scan"] != "path" || in["show"] != "query" || in["search"] != "query" || len(in) != 3 {
		t.Errorf("the inputs of scans csv go to %v", in)
	}
	words := map[string]declaredValues{}
	for _, p := range csv.Params {
		words[p.Name] = p.Values
	}
	download := func(scan string, q url.Values) (int, string) {
		t.Helper()
		return c.in.get(t, c.base+strings.Replace(path, "{scan}", url.PathEscape(scan), 1)+"?"+q.Encode(), c.admin)
	}
	const header = "file,what_happened,kind,reason,title,id"
	code, whole := download(id, nil)
	if code != http.StatusOK || !strings.HasPrefix(whole, header) {
		t.Fatalf("scans csv: %d %s", code, whole)
	}
	for _, file := range []string{"a-film.mkv,added", "archive:/films/gone.mkv,gone", "new.mkv,passed over", "new-too.mkv,changed"} {
		if !strings.Contains(whole, file) {
			t.Errorf("scans csv misses %q: %s", file, whole)
		}
	}
	code, passed := download(id, url.Values{"show": {words["show"]["passed"]}})
	if code != http.StatusOK || strings.Count(passed, "\n") != 2 || !strings.Contains(passed, "new.mkv,passed over") {
		t.Errorf("scans csv --show passed: %d %q", code, passed)
	}
	code, searched := download(id, url.Values{"search": {"archive"}})
	if code != http.StatusOK || strings.Count(searched, "\n") != 2 || !strings.Contains(searched, "gone.mkv") {
		t.Errorf("scans csv --search archive: %d %q", code, searched)
	}
	if code, body := download("nothing", nil); code != http.StatusNotFound || !strings.Contains(body, "unknown scan: nothing") {
		t.Errorf("scans csv of a scan that isn't there: %d %s", code, body)
	}
}

// Every word the commands of the scans take stands for itself: each of --by
// and --state picks its own scans, each of --sort orders by its own fact, both
// ways, and each of --show picks its own files, listed and as CSV.
func TestEveryWordOfTheScanCommandsSendsItsOwnValue_K_C32(t *testing.T) {
	c := newScansCLI(t)
	st := c.in.st
	// Three scans no two facts order alike, so that a word that sends another
	// word's value shows.
	a := records(t, st, aScan{library: "movies", by: model.ScanByAdmin("Alex Urban"), at: "10:00:00", took: 3 * time.Second,
		counts: store.ScanCounts{Added: 1, Changed: 2, Gone: 3, PassedOver: 2}})
	b := records(t, st, aScan{library: "shows", by: model.ScanBy{Trigger: "schedule", StartedBy: "the schedule"}, at: "11:00:00",
		took: 2 * time.Second, counts: store.ScanCounts{Added: 3, Changed: 1, Gone: 1, PassedOver: 3}, failed: "no folder"})
	cc := records(t, st, aScan{library: "movies", by: model.ScanBy{Trigger: "watch", StartedBy: "a file change"}, at: "12:00:00",
		took: time.Second, counts: store.ScanCounts{Added: 2, Changed: 3, Gone: 2, PassedOver: 1}})

	// words runs one for every word the input of the command takes; want says
	// what each has to give, a word without it and one not taken being wrong.
	words := func(command, input string, want map[string][]string, run func(word string) []string) {
		t.Helper()
		var taken declaredValues
		for _, p := range c.commands[command].Params {
			if p.Name == input {
				taken = p.Values
			}
		}
		if len(taken) != len(want) {
			t.Errorf("%s takes %d words as %s, want %d", command, len(taken), input, len(want))
		}
		for word, expected := range want {
			if _, ok := taken[word]; !ok {
				t.Errorf("%s does not take %q as %s", command, word, input)
				continue
			}
			if got := run(word); !slices.Equal(got, expected) {
				t.Errorf("%s --%s %s: %q, want %q", command, input, word, got, expected)
			}
		}
	}
	ids := func(typed given) []string { t.Helper(); return cells(c.does(t, "scans", typed).out, "id") }
	ascending := map[string][]string{
		"when": {a, b, cc}, "added": {a, cc, b}, "changed": {b, a, cc}, "gone": {b, cc, a}, "passed": {cc, a, b}, "took": {cc, b, a},
	}
	words("scans", "sort", ascending, func(word string) []string { t.Helper(); return ids(given{"sort": word}) })
	descending := map[string][]string{}
	for word, order := range ascending {
		descending[word] = slices.Clone(order)
		slices.Reverse(descending[word])
	}
	words("scans", "sort", descending, func(word string) []string {
		t.Helper()
		return ids(given{"sort": word, "descending": true})
	})

	running := records(t, st, aScan{library: "shows", by: model.ScanByAdmin("Mia"), at: "13:00:00", runs: true})
	words("scans", "by", map[string][]string{"admin": {running, a}, "schedule": {b}, "watch": {cc}},
		func(word string) []string { t.Helper(); return ids(given{"by": word}) })
	words("scans", "state", map[string][]string{"running": {running}, "done": {cc, a}, "failed": {b}},
		func(word string) []string { t.Helper(); return ids(given{"state": word}) })

	id := scansFixture(t, st, store.ScanCounts{}, "")
	shown := map[string][]string{
		"added": {"a-film.mkv"}, "changed": {"new-too.mkv"}, "gone": {"archive:/films/gone.mkv"}, "passed": {"new.mkv"},
	}
	words("scans files", "show", shown, func(word string) []string {
		t.Helper()
		return cells(c.does(t, "scans files", given{"scan": id, "show": word}).out, "file")
	})
	csv := c.commands["scans csv"]
	words("scans csv", "show", shown, func(word string) []string {
		t.Helper()
		var value string
		for _, p := range csv.Params {
			if p.Name == "show" {
				value = p.Values[word]
			}
		}
		code, body := c.in.get(t, c.base+strings.Replace(csv.Path, "{scan}", id, 1)+"?show="+url.QueryEscape(value), c.admin)
		if code != http.StatusOK {
			t.Fatalf("scans csv --show %s: %d %s", word, code, body)
		}
		var listed []string
		for _, line := range strings.Split(strings.TrimSpace(body), "\n")[1:] {
			file, _, _ := strings.Cut(line, ",")
			listed = append(listed, file)
		}
		return listed
	})
}

// A scan whose end stands before its start, by a clock set back while it ran,
// took no time, never less.
func TestAScanNeverTookLessThanNothing_K_C32(t *testing.T) {
	c := newScansCLI(t)
	id := records(t, c.in.st, aScan{library: "movies", by: model.ScanByFolder, at: "10:00:00", took: -90 * time.Second})
	if got := cells(c.does(t, "scans", nil).out, "took"); !slices.Equal(got, []string{"0 s"}) {
		t.Errorf("scans: took %q", got)
	}
	has(t, "scans files", c.does(t, "scans files", given{"scan": id}).out, "took: 0 s")
}

// libraries says when the last scan of each library that ended began, and
// "never scanned" of one that has none.
func TestTheLibrariesTableSaysTheLastScan_L_C18(t *testing.T) {
	c := newScansCLI(t)
	st := c.in.st
	table := func() []string { t.Helper(); return c.does(t, "libraries", nil).out }
	if got := cells(table(), "last scan"); !slices.Equal(got, []string{"never scanned", "never scanned"}) {
		t.Errorf("libraries before a scan: %q", got)
	}
	records(t, st, aScan{library: "movies", by: model.ScanByFolder, at: "09:00:00", took: time.Second})
	records(t, st, aScan{library: "movies", by: model.ScanByFolder, at: "10:00:00", took: time.Second, failed: "no folder"})
	records(t, st, aScan{library: "movies", by: model.ScanByFolder, at: "11:00:00", runs: true})
	records(t, st, aScan{library: "shows", by: model.ScanByFolder, at: "12:00:00", runs: true})
	if got, want := cells(table(), "last scan"), []string{"2026-11-12T10:00:00Z", "never scanned"}; !slices.Equal(got, want) {
		t.Errorf("libraries: %q, want %q", got, want)
	}
}
