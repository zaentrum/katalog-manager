package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the test of the titles' commands reads of the descriptor beside what
// declared holds.
type declaredTitles struct {
	Commands []struct {
		Name   string
		Params []struct {
			Name, Type           string
			Required, Positional bool
			Clear                *string
			Values               any
		}
		Confirm *struct {
			Type     *struct{ Plan string }
			TypeWhen string
		}
		Page *struct {
			Size, Offset, Cursor, Next, Total string
			Default, Max                      int
		}
	}
}

type declaredRead struct {
	Body   *declaredBody
	Output *declaredOutput
}

// holds is whether a when holds for an answer, as zae reads one.
func holds(w *declaredCondition, v any) bool {
	if w == nil {
		return true
	}
	got, _ := member(v, w.Path)
	if w.Set != nil {
		switch x := got.(type) {
		case nil:
			return !*w.Set
		case bool:
			return x == *w.Set
		case string:
			return (x != "") == *w.Set
		case float64:
			return (x != 0) == *w.Set
		case []any:
			return (len(x) > 0) == *w.Set
		}
		return *w.Set
	}
	among := func(values []any) bool {
		return slices.ContainsFunc(values, func(want any) bool { return reflect.DeepEqual(want, got) })
	}
	if len(w.Is) > 0 {
		return among(w.Is)
	}
	return !among(w.Not)
}

// The descriptor's output with its conditions, which declaredOutput reads
// only the paths of.
type declaredCondition struct {
	Path    string
	Set     *bool
	Is, Not []any
}

type shownPart struct {
	Items   *string
	Title   string
	When    *declaredCondition
	Columns []struct {
		Heading, Path, Format string
		Values                map[string]string
	}
	Fields []struct {
		Label, Path, Format string
		Values              map[string]string
		When                *declaredCondition
	}
	Lines []struct {
		Text string
		When *declaredCondition
	}
	Sections []shownPart
}

// printed is what zae prints of an answer: the sentences, "label: value" of
// each field and "heading value" of each cell, of the parts and lines whose
// condition holds. Every path a printed part names has to be in the answer.
func printed(t *testing.T, name string, o *shownPart, v any) []string {
	t.Helper()
	var out []string
	at := func(on any, path string) any {
		t.Helper()
		got, ok := member(on, path)
		// a value under one that is null prints as a dash
		for p := path; !ok && strings.Contains(p, "."); {
			p = p[:strings.LastIndex(p, ".")]
			if h, held := member(on, p); held && h == nil {
				return nil
			}
		}
		if !ok {
			t.Errorf("%s shows %q, which its answer does not hold: %v", name, path, on)
		}
		return got
	}
	cell := func(value any, values map[string]string) string {
		word := "null"
		switch x := value.(type) {
		case nil:
		case string:
			word = x
		default:
			b, _ := json.Marshal(x)
			word = string(b)
		}
		if as, ok := values[word]; ok {
			return as
		}
		switch x := value.(type) {
		case nil:
			return "—"
		case []any:
			var s []string
			for _, e := range x {
				s = append(s, fmt.Sprint(e))
			}
			return strings.Join(s, ", ")
		}
		return word
	}
	for _, l := range o.Lines {
		if l.When != nil && v != nil {
			at(v, l.When.Path)
		}
		if holds(l.When, v) {
			out = append(out, sentenceValue.ReplaceAllStringFunc(l.Text, func(m string) string {
				return cell(at(v, sentenceValue.FindStringSubmatch(m)[1]), nil)
			}))
		}
	}
	for _, f := range o.Fields {
		if holds(f.When, v) {
			value := at(v, f.Path)
			// A count of a list is how many it holds.
			if list, ok := value.([]any); ok && f.Format == "count" {
				value = len(list)
			}
			out = append(out, f.Label+": "+cell(value, f.Values))
		}
	}
	if len(o.Columns) > 0 || o.Items != nil {
		rows := v
		if o.Items != nil {
			rows = at(v, *o.Items)
		}
		list, _ := rows.([]any)
		for _, row := range list {
			if len(o.Columns) == 0 {
				out = append(out, cell(row, nil))
			}
			for _, c := range o.Columns {
				value := at(row, c.Path)
				if list, ok := value.([]any); ok && c.Format == "count" {
					value = len(list)
				}
				out = append(out, c.Heading+" "+cell(value, c.Values))
			}
		}
	}
	for i := range o.Sections {
		sec := &o.Sections[i]
		// left is selected only without --files, on and off by --on, item.wrong
		// with --file-wrong
		if sec.When != nil && v != nil && !slices.Contains([]string{"left", "on", "off", "item.wrong"}, sec.When.Path) {
			at(v, sec.When.Path)
		}
		if holds(sec.When, v) {
			out = append(out, printed(t, name, sec, v)...)
		}
	}
	return out
}

// has holds what was printed to the lines wanted.
func has(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s does not print %q: %q", what, w, got)
		}
	}
}

func hasNot(t *testing.T, what string, got []string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if slices.Contains(got, w) {
			t.Errorf("%s prints %q: %q", what, w, got)
		}
	}
}

// K.C28: katalog-manager declares the commands of a title in its descriptor,
// and each one runs against the service: its GraphQL operation against the
// schema, with and without its inputs, what it changes in the catalog, and
// what it prints of the answer.
func TestTheCatalogsCommandsForATitle_K_C28(t *testing.T) {
	bus := &markingBus{}
	var media string
	in := newInstanceWired(t, wiring{
		pipeline: func(st *store.Store) graph.Pipeline {
			return retry.New(st, processing.DefaultPolicy(), bus, time.Minute)
		},
		actions: func(st *store.Store, cfg config.Config) titleActions {
			media = cfg.NFSRoot
			return itemactions.New(st, cfg, processing.New(st.Pool()), nil)
		},
	})
	admin := in.iss.Admin(t)

	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d declared
	var more declaredTitles
	var full struct {
		Commands []struct {
			Name    string
			Output  *shownPart
			Confirm *struct {
				Plan *struct {
					Body   *declaredBody
					Output *shownPart
				}
			}
		}
	}
	for _, into := range []any{&d, &more, &full} {
		if code != http.StatusOK || json.Unmarshal([]byte(raw), into) != nil {
			t.Fatalf("the descriptor: %d %s", code, raw)
		}
	}
	commands := map[string]declaredCommand{}
	for _, c := range d.Commands {
		commands[c.Name] = c
	}
	names := []string{"titles", "title", "person", "match", "edit", "unlock", "remove", "track-language",
		"enrich", "check", "package", "reencode"}
	asks := []string{"edit", "unlock", "remove", "reencode"}
	for _, n := range names {
		c, ok := commands[n]
		if !ok {
			t.Fatalf("zae catalog %s is not declared", n)
		}
		if c.Role != "admin" || c.Method != http.MethodPost || c.Path != "/query" {
			t.Errorf("%s: %s %s for %q", n, c.Method, c.Path, c.Role)
		}
		if (c.Confirm != nil) != slices.Contains(asks, n) {
			t.Errorf("%s asks before it runs: %v", n, c.Confirm != nil)
		}
	}
	csv, ok := commands["titles csv"]
	if !ok || csv.Role != "admin" || csv.Method != http.MethodGet || csv.Path != "/titles.csv" || csv.Confirm != nil ||
		csv.Output == nil || !csv.Output.File {
		t.Fatalf("zae catalog titles csv: %+v", csv)
	}
	inputs := map[string]string{}
	for _, c := range more.Commands {
		var s []string
		for _, p := range c.Params {
			in := p.Name
			if p.Positional {
				in = "<" + in + ">"
			}
			s = append(s, in)
		}
		inputs[c.Name] = strings.Join(s, " ")
		if c.Name == "titles" {
			// titles answers 200 rows at most and says where the next page
			// starts; how many there are in all is a line, no total of the page
			if p := c.Page; p == nil || p.Size != "first" || p.Offset != "" || p.Cursor != "after" ||
				p.Next != "nextCursor" || p.Total != "" || p.Default != 50 || p.Max != 200 {
				t.Errorf("titles is paged %+v", p)
			}
		}
		if c.Name == "remove" {
			if f := c.Confirm; f == nil || f.Type == nil || f.Type.Plan != "item.title" || f.TypeWhen != "files" {
				t.Errorf("remove does not ask for the title to be typed with --files: %+v", f)
			}
		}
		if c.Name == "track-language" {
			if l := c.Params[3].Clear; l == nil || *l != "none" {
				t.Errorf("track-language takes no none: %v", l)
			}
		}
	}
	for n, want := range map[string]string{
		"titles":     "search type genre year hasOriginal missing library match check view sort descending first after",
		"titles csv": "search type genre year hasOriginal missing library match check view sort descending", "title": "<id>", "person": "<id>",
		"match": "<id> title tmdbId", "edit": "<id> title year tagline description", "unlock": "<id>",
		"remove": "<id> files fileWrong", "check-match": "<id>", "track-language": "<id> <kind> <ordinal> <language>", "enrich": "<id>",
		"check": "<id>", "package": "<id>", "reencode": "<id>",
	} {
		if inputs[n] != want {
			t.Errorf("%s takes %q, want %q", n, inputs[n], want)
		}
	}

	out := map[string]*shownPart{}
	plans := map[string]declaredRead{}
	planOut := map[string]*shownPart{}
	for _, c := range full.Commands {
		out[c.Name] = c.Output
		if c.Confirm != nil && c.Confirm.Plan != nil {
			plans[c.Name], planOut[c.Name] = declaredRead{Body: c.Confirm.Plan.Body}, c.Confirm.Plan.Output
		}
	}
	run := func(name string, given map[string]any) any {
		t.Helper()
		return in.run(t, d.Base, admin, commands[name].Body, commands[name].given(given), nil)
	}
	shown := func(name string, given map[string]any) []string {
		t.Helper()
		return printed(t, name, out[name], run(name, given))
	}
	plan := func(name, id string) []string {
		t.Helper()
		v := in.run(t, d.Base, admin, plans[name].Body, map[string]any{"id": id}, nil)
		return printed(t, "the plan of "+name, planOut[name], v)
	}

	// The view the platform's chart makes of a title's steps, as far as the
	// commands read it.
	storetest.Exec(t, in.st, `CREATE VIEW katalogservice_itemoverallstatus AS SELECT item_id,
		CASE WHEN bool_or(status = 'failed') THEN 'failed' WHEN bool_and(status = 'done') THEN 'complete'
			ELSE 'pending' END::varchar AS overallstatus,
		count(*) FILTER (WHERE status = 'done')::int AS donecount, 0 AS pendingcount, 0 AS failedcount,
		0 AS inprogresscount, 0 AS notapplicablecount, count(*)::int AS totalsteps, NULL::timestamp AS laststepfinishedat
		FROM com_nalet_katalog_itemprocessingsteps GROUP BY item_id`)
	storetest.Exec(t, in.st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, (sizebytes / 1048576)::int AS sizemb
		FROM com_nalet_katalog_playbackassets`)
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 1500000000 WHERE id = 'src-m1'`)

	// Beside m1, a film with a failed transcode: a series with an episode,
	// and a film with all a title's overview shows.
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_items (id, type, title, year, rating, durationms, tagline,
		description, createdat, modifiedat) VALUES ('m2', 'movie', 'Sintel', 2010, 7.5, 888000, 'A girl and a dragon',
		'She looks for it.', now() + interval '1 minute', now())`)
	storetest.AddItem(t, in.st, "s1", "series", "Pioneer One", "")
	storetest.AddItem(t, in.st, "e1", "episode", "Earthfall", "s1")
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2 WHERE id = 'e1'`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g1', 'Animation')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id) VALUES ('ig1', 'm2', 'g1')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag) VALUES ('t1', 'm2', 'open')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', 'm2', 'tmdb', '45745')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itempeople (id, item_id, person_id, role)
		VALUES ('c1', 'm2', 'p1', 'director'), ('c2', 'e1', 'p1', 'actor')`)
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_people SET biography = '{"en": "A director."}' WHERE id = 'p1'`)

	// titles: the newest first, each filter and order, a page after the other
	// with the count of all. word is what zae sends for a word typed.
	word := func(name, param, typed string) string {
		t.Helper()
		for _, p := range commands[name].Params {
			if v, ok := p.Values[typed]; ok && p.Name == param {
				return v
			}
		}
		t.Errorf("%s: %s takes no %q", name, param, typed)
		return typed
	}
	listOf := func(given map[string]any) (rows []string, total float64, next any) {
		t.Helper()
		page := run("titles", given)
		list, _ := member(page, "rows")
		for _, row := range list.([]any) {
			rows = append(rows, row.(map[string]any)["id"].(string))
		}
		n, _ := member(page, "total")
		next, _ = member(page, "nextCursor")
		total, _ = n.(float64)
		return rows, total, next
	}
	page := func(given map[string]any) map[string]any {
		given["first"] = 50
		return given
	}
	all, total, next := listOf(page(map[string]any{}))
	if len(all) != 4 || all[0] != "m2" || total != 4 || next != nil {
		t.Errorf("every title, the newest first: %v of %v, then %v", all, total, next)
	}
	// Every filter, as the flag of its name is typed.
	filters := map[string]struct {
		given map[string]any
		want  []string
	}{
		"--type series":            {map[string]any{"type": "series"}, []string{"s1"}},
		"--genre Animation":        {map[string]any{"genre": "Animation"}, []string{"m2"}},
		"--year 2010":              {map[string]any{"year": 2010}, []string{"m2"}},
		"--search pioneer":         {map[string]any{"search": "pioneer"}, []string{"s1"}},
		"--has-original":           {map[string]any{"hasOriginal": true}, []string{"m1"}},
		"--has-original=false":     {map[string]any{"hasOriginal": false}, []string{"m2", "e1"}},
		"--type movie --year 1999": {map[string]any{"type": "movie", "year": 1999}, nil},
		"--library shows":          {map[string]any{"library": "shows"}, []string{"s1", "e1"}},
		"--match matched":          {map[string]any{"match": word("titles", "match", "matched")}, []string{"m2"}},
		"--match not-matched":      {map[string]any{"match": word("titles", "match", "not-matched")}, []string{"m1", "s1", "e1"}},
		"--match by-hand":          {map[string]any{"match": word("titles", "match", "by-hand")}, nil},
	}
	for what, f := range filters {
		got, total, _ := listOf(page(maps.Clone(f.given)))
		slices.Sort(got)
		want := slices.Clone(f.want)
		slices.Sort(want)
		if !slices.Equal(got, want) || int(total) != len(want) {
			t.Errorf("titles %s: %v of %v, want %v", what, got, total, want)
		}
	}
	// --missing, of a catalog where one file is gone for the moment.
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET missingsince = now() WHERE id = 'src-m1'`)
	for missing, want := range map[bool][]string{true: {"m1"}, false: {"e1", "m2", "s1"}} {
		got, total, _ := listOf(page(map[string]any{"missing": missing}))
		slices.Sort(got)
		if !slices.Equal(got, want) || int(total) != len(want) {
			t.Errorf("titles --missing=%t: %v of %v, want %v", missing, got, total, want)
		}
	}
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET missingsince = NULL WHERE id = 'src-m1'`)
	for _, sort := range []string{"added", "title", "year", "original-size", "package-size"} {
		if got, _, _ := listOf(page(map[string]any{"sort": word("titles", "sort", sort)})); len(got) != 4 {
			t.Errorf("titles --sort %s: %v", sort, got)
		}
	}
	byTitle := map[string]any{"sort": word("titles", "sort", "title")}
	if got, _, _ := listOf(page(maps.Clone(byTitle))); !slices.Equal(got, []string{"m1", "e1", "s1", "m2"}) {
		t.Errorf("titles --sort title: %v", got)
	}
	byTitle["descending"] = true
	if got, _, _ := listOf(page(byTitle)); !slices.Equal(got, []string{"m2", "s1", "e1", "m1"}) {
		t.Errorf("titles --sort title --descending: %v", got)
	}
	a, total, next := listOf(map[string]any{"first": 1})
	b, _, _ := listOf(map[string]any{"first": 1, "after": next})
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] || total != 4 {
		t.Errorf("a page after the other: %v then %v, of %v", a, b, total)
	}
	listed := shown("titles", page(map[string]any{"type": "movie", "year": 2010}))
	has(t, "titles", listed, "titles: 1", "id m2", "title Sintel", "type movie", "year 2010", "packaged —", "status unknown", "original —", "package —")
	// The line says how many match in all, also of a page that holds one.
	has(t, "titles", shown("titles", map[string]any{"first": 1}), "titles: 4")
	if none := shown("titles", page(map[string]any{"year": 1900})); !slices.Equal(none, []string{"titles: 0"}) {
		t.Errorf("titles that match nothing: %q", none)
	}
	has(t, "titles", shown("titles", page(map[string]any{"search": "A Film"})), "status failed", "original 1500000000")

	// titles csv: the filters and the order of titles, by the names the route
	// reads in its query
	download := func(given map[string]any) []string {
		t.Helper()
		q := url.Values{}
		for name, v := range given {
			if !slices.ContainsFunc(csv.Params, func(p declaredParam) bool { return p.Name == name && p.In == "query" }) {
				t.Errorf("titles csv declares no input %q in the query", name)
			}
			q.Set(name, fmt.Sprint(v))
		}
		code, body := in.get(t, d.Base+csv.Path+"?"+q.Encode(), admin)
		lines := strings.Split(strings.TrimSuffix(body, "\r\n"), "\r\n")
		if code != http.StatusOK || !strings.HasPrefix(lines[0], "title,type,year,library,match,") {
			t.Fatalf("titles csv %v: %d %s", q, code, body)
		}
		var ids []string
		for _, line := range lines[1:] {
			ids = append(ids, line[strings.LastIndex(line, ",")+1:])
		}
		return ids
	}
	for what, f := range filters {
		given := maps.Clone(f.given)
		if m, ok := given["match"].(string); ok && m != word("titles csv", "match", strings.ReplaceAll(strings.ToLower(m), "_", "-")) {
			t.Errorf("titles csv %s sends another value than titles: %s", what, m)
		}
		got := download(given)
		slices.Sort(got)
		want := slices.Clone(f.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("titles csv %s: %v, want %v", what, got, want)
		}
	}
	if got := download(map[string]any{"sort": word("titles csv", "sort", "title"), "descending": true}); !slices.Equal(got,
		[]string{"m2", "s1", "e1", "m1"}) {
		t.Errorf("titles csv --sort title --descending: %v", got)
	}

	// title
	has(t, "title", shown("title", map[string]any{"id": "m2"}), "title: Sintel", "year: 2010", "rating: 7.5",
		"packaged: no", "locked: no", "tagline: A girl and a dragon", "description: She looks for it.", "tags: open",
		"runtime: 14 min", "genres Animation", "source tmdb", "id 45745")
	bare := shown("title", map[string]any{"id": "s1"})
	has(t, "title of a bare series", bare, "title: Pioneer One", "tags: —", "description: —", "rating: —")
	hasNot(t, "title of a bare series", bare, "not in catalog")
	if got := shown("title", map[string]any{"id": "gone"}); !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("a title that is not there: %q", got)
	}

	// person, with the titles that credit them
	has(t, "person", shown("person", map[string]any{"id": "p1"}), "name: Ada", "locked: no", "also known as: —",
		"language en", "text A director.", "id m2", "title Sintel", "role director", "title Earthfall",
		"series Pioneer One", "season 1", "episode 2")
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_people (id, name, metadatalocked) VALUES ('p2', 'Nobody', true)`)
	has(t, "person without credits", shown("person", map[string]any{"id": "p2"}), "no credits.", "locked: every field")
	if got := shown("person", map[string]any{"id": "gone"}); !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("a person who is not there: %q", got)
	}

	// match: by a title, or by a TMDB id; enrich
	for given, want := range map[*map[string]any]map[string]any{
		{"id": "m2", "title": "Sintel"}: {"id": "m2", "title": "Sintel"},
		{"id": "m2", "tmdbId": 45745}:   {"id": "m2", "tmdbId": 45745},
	} {
		if got := variables(commands["match"].Body, *given, nil); !reflect.DeepEqual(got, want) {
			t.Errorf("match sends %v, want %v", got, want)
		}
		in.f.take()
		has(t, "match", shown("match", *given), "matched")
		if c := in.f.take(); !slices.Equal(c, []string{"identify m2"}) {
			t.Errorf("match calls %v", c)
		}
	}
	has(t, "enrich", shown("enrich", map[string]any{"id": "m2"}), "enriched")
	if c := in.f.take(); !slices.Equal(c, []string{"enrich m2"}) {
		t.Errorf("enrich calls %v", c)
	}
	// an answer that is not done says so, in the server's words
	for _, n := range []string{"match", "enrich"} {
		got := printed(t, n, out[n], map[string]any{"status": "not_found", "message": "no result"})
		has(t, n, got, "not_found: no result")
		hasNot(t, n, got, "matched", "enriched")
		has(t, n, printed(t, n, out[n], map[string]any{"status": "skipped", "message": nil}), "skipped")
	}

	// edit: what it is given, and no other, and the title is locked
	title := func(cols string) string {
		t.Helper()
		var s string
		if err := in.st.Pool().QueryRow(context.Background(),
			`SELECT concat_ws('|', `+cols+`) FROM com_nalet_katalog_items WHERE id = 'm2'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	const texts = "title, year, tagline, description, metadatalocked"
	has(t, "edit", shown("edit", map[string]any{"id": "m2", "year": 2011}), "saved")
	if got := title(texts); got != "Sintel|2011|A girl and a dragon|She looks for it.|t" {
		t.Errorf("edit --year: %s", got)
	}
	run("edit", map[string]any{"id": "m2", "title": "Sintel, restored", "tagline": "", "description": "Again."})
	if got := title(texts); got != "Sintel, restored|2011||Again.|t" {
		t.Errorf("edit of the texts: %s", got)
	}
	run("edit", map[string]any{"id": "m2", "title": "  "})
	if got := title(texts); got != "Sintel, restored|2011||Again.|t" {
		t.Errorf("edit of a blank title: %s", got)
	}
	has(t, "unlock", shown("unlock", map[string]any{"id": "m2"}), "unlocked")
	if got := title(texts); got != "Sintel, restored|2011||Again.|f" {
		t.Errorf("unlock: %s", got)
	}

	// track-language: set, and none as the source says
	tracks := func() int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_itemtracklanguages
			WHERE item_id = 'm1' AND kind = 'audio' AND ordinal = 0 AND language = 'deu'`)
	}
	set := map[string]any{"id": "m1", "kind": "audio", "ordinal": 0, "language": "deu"}
	has(t, "track-language", shown("track-language", set), "language set", "applied to package: after re-encode")
	if tracks() != 1 {
		t.Error("track-language set none")
	}
	set["language"] = nil
	has(t, "track-language none", shown("track-language", set), "language set")
	if tracks() != 0 {
		t.Error("track-language none left the language")
	}
	set["id"] = "gone"
	if got := shown("track-language", set); !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("track-language of no title: %q", got)
	}

	// check: a series' rollup of its episodes, a film's file that is gone
	series := shown("check", map[string]any{"id": "s1"})
	has(t, "check of a series", series, "code episodes", "finding 1")
	hasNot(t, "check of a series", series, "validated", "couldn’t validate the title")
	film := shown("check", map[string]any{"id": "m1"})
	has(t, "check", film, "couldn’t validate the title", "source path: /media/a-film.mkv")
	if !slices.ContainsFunc(film, func(l string) bool { return strings.HasPrefix(l, "source_missing: ") }) {
		t.Errorf("check does not say what it found: %q", film)
	}

	// package: queued once, then under way
	has(t, "package", shown("package", map[string]any{"id": "e1"}), "packaging")
	has(t, "package again", shown("package", map[string]any{"id": "e1"}), "already packaging")
	if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = 'e1' AND step = 'transcode' AND status = 'pending'`); n != 1 {
		t.Errorf("package enqueued %d transcodes", n)
	}

	// reencode: the console's question, then the answer
	has(t, "the plan of reencode", plan("reencode", "m1"), "title: A Film", "encodes: the title",
		"plays meanwhile: current package", "viewers: start again")
	has(t, "the plan of reencode", plan("reencode", "s1"), "encodes: each episode with a file")
	if got := plan("reencode", "gone"); !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("the plan of reencode of no title: %q", got)
	}
	has(t, "reencode", shown("reencode", map[string]any{"id": "m1"}), "re-encoding", "started: 1", "busy: 0")
	has(t, "reencode of a series with no file", shown("reencode", map[string]any{"id": "s1"}),
		"couldn’t re-encode the title", "started: 0")
	// a series of which one episode waits for its transcode: the other is
	// encoded again
	storetest.AddItem(t, in.st, "e2", "episode", "The Man From Mars", "s1")
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('r-e1', 'e1', '/media/e1.mkv', true), ('r-e2', 'e2', '/media/e2.mkv', true)`)
	partly := shown("reencode", map[string]any{"id": "s1"})
	has(t, "reencode in part", partly, "re-encode partly started", "started: 1", "busy: 1")
	hasNot(t, "reencode in part", partly, "re-encoding", "couldn’t re-encode the title")
	storetest.Exec(t, in.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id IN ('e1', 'e2')`)
	storetest.Exec(t, in.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = 'e2'`)
	storetest.Exec(t, in.st, `DELETE FROM com_nalet_katalog_items WHERE id = 'e2'`)

	// remove: the plan reads what goes; the files stay unless asked
	file := func(id, name string) string {
		t.Helper()
		p := filepath.Join(media, id, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ($1, $2, $3, true)`, "a-"+id, id, p)
		return p
	}
	kept, dropped := file("m2", "sintel.mkv"), file("e1", "earthfall.mkv")
	has(t, "the plan of remove", plan("remove", "m2"),
		"removes “Sintel, restored” from the catalog. this cannot be undone.", "kind original", "storage —", "path "+kept)
	has(t, "the plan of remove", plan("remove", "s1"),
		"removes “Pioneer One” from the catalog — including ALL of its episodes. this cannot be undone.")
	if p := in.run(t, d.Base, admin, plans["remove"].Body, map[string]any{"id": "m2"}, nil); p.(map[string]any)["item"].(map[string]any)["title"] != "Sintel, restored" {
		t.Errorf("what --files has typed: %v", p)
	}
	items := func(id string) int {
		return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = '`+id+`'`)
	}
	removed := shown("remove", map[string]any{"id": "m2"})
	has(t, "remove", removed, "deleted", "items removed: 1")
	if len(removed) == 0 || removed[len(removed)-1] != "files: left on disk" {
		t.Errorf("remove without --files does not end with the files left on disk: %q", removed)
	}
	hasNot(t, "remove", removed, "media files removed: 0")
	if _, err := os.Stat(kept); err != nil || items("m2") != 0 {
		t.Errorf("remove without --files: the title %d, its file %v", items("m2"), err)
	}
	// a file recorded outside every known folder would keep each file
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'src-m1'`, filepath.Join(media, "a-film.mkv"))
	deleted := shown("remove", map[string]any{"id": "s1", "files": true})
	has(t, "remove --files", deleted, "deleted", "items removed: 2", "media files removed: 1")
	hasNot(t, "remove --files", deleted, "files: left on disk")
	if _, err := os.Stat(dropped); !os.IsNotExist(err) || items("s1")+items("e1") != 0 {
		t.Errorf("remove --files: the series %d, its file %v", items("s1")+items("e1"), err)
	}
}

// zae v0.6.9 reads no cursor where a page also names a total: it would print
// the first page, end with 0 and call that the list, also with --all. How many
// there are in all is a line of its own.
func TestNoPageNamesATotalBesideItsCursor_K_C3(t *testing.T) {
	in := newInstance(t)
	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Commands []struct {
			Name string
			Page *struct{ Cursor, Total string }
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	cursors := 0
	for _, c := range d.Commands {
		if c.Page == nil || c.Page.Cursor == "" {
			continue
		}
		cursors++
		if c.Page.Total != "" {
			t.Errorf("%s: its page names the total %q beside its cursor", c.Name, c.Page.Total)
		}
	}
	// titles, rules, scans and scans files at least are read after a cursor.
	if cursors < 4 {
		t.Errorf("%d commands are read after a cursor: the test reads the descriptor wrong", cursors)
	}
}
