package graph

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/graph-gophers/graphql-go/introspection"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: updateItemFields. Every title here is made up.

// fakeFields is enrichment and the scanner: what they give of any title, and
// what they were asked.
type fakeFields struct {
	st    *store.Store
	match store.MatchFields
	err   error
	name  store.NameFields
	asked []string
	named int
	// meanwhile is done as enrichment is asked for the nth time (from 1), once
	// the match it is asked by was read.
	meanwhile func(nth int)
}

func (f *fakeFields) EnrichedFields(ctx context.Context, id string, fields []string) (store.MatchFields, error) {
	f.asked = append(f.asked, id+" "+strings.Join(fields, ","))
	if f.err != nil {
		return store.MatchFields{}, f.err
	}
	m := f.match
	var err error
	if m.Of, err = store.MatchOf(ctx, f.st.Pool(), id); err == nil && f.meanwhile != nil {
		f.meanwhile(len(f.asked))
	}
	return m, err
}

func (f *fakeFields) NameFields(context.Context, string) (store.NameFields, error) {
	f.named++
	return f.name, nil
}

// written runs updateItemFields on m1 with args, and answers what it answers, or
// "code: message" and the field it names, of a refusal.
func written(t *testing.T, st *store.Store, svc Services, who *auth.Principal, args string) string {
	t.Helper()
	resp := MustSchema(NewResolver(st, testConfig, svc)).Exec(as(who), `mutation { updateItemFields(`+args+`) {
		title sortTitle originalTitle year tagline description genres { name } tags fieldSources { title sortTitle year tagline description genres tags minAge } } }`, "", nil)
	if len(resp.Errors) > 0 {
		e := resp.Errors[0]
		if e.Extensions["code"] == nil {
			t.Fatalf("%s: %v", args, resp.Errors)
		}
		field := ""
		if e.Extensions["field"] != nil {
			field = fmt.Sprint(e.Extensions["field"], " ")
		}
		return fmt.Sprint(e.Extensions["code"], ": ", field, e.Message)
	}
	return string(resp.Data)
}

func aFilm(t *testing.T) (*store.Store, *fakeFields, Services) {
	t.Helper()
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET sorttitle = 'a film', year = 2001, tagline = 'A line.', description = 'About it.',
		fieldsources = '{"title": "FILE_NAME", "sorttitle": "FILE_NAME", "year": "FILE_NAME", "tagline": "ENRICHMENT", "description": "ENRICHMENT"}'`)
	y := int32(2002)
	f := &fakeFields{st: st, name: store.NameFields{Title: "Named By File"},
		match: store.MatchFields{Title: "Found", Year: &y, Tagline: "Its line.", Description: "Its words.", Genres: []string{"Drama"}}}
	return st, f, Services{Fields: f, Names: f}
}

// heldNow is the title's row but for the columns without, its facets and its
// fields by hand.
func heldNow(t *testing.T, st *store.Store, without ...string) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT (to_jsonb(i) - COALESCE($1::text[], '{}'))::text ||
			(SELECT COALESCE(string_agg(tag, ','), '') FROM com_nalet_katalog_itemtags) ||
			(SELECT COALESCE(string_agg(field, ','), '') FROM com_nalet_katalog_handfields)
		FROM com_nalet_katalog_items i WHERE id = 'm1'`, without).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// K.C6: a write sets the fields it names, texts without the blanks around them
// and lists without blank and repeated entries, empties those it names empty,
// and gives fields back, and answers the new values with their sources.
func TestKC6UpdateItemFields(t *testing.T) {
	st, f, svc := aFilm(t)
	got := written(t, st, svc, admin, `id: "m1", set: {title: "  Typed ", tagline: "", year: null, genres: ["Drama", " Drama ", " ", "Crime"],
		tags: null, minAge: 16}`)
	if want := `{"updateItemFields":{"title":"Typed","sortTitle":"a film","originalTitle":null,"year":null,"tagline":null,"description":"About it.",` +
		`"genres":[{"name":"Crime"},{"name":"Drama"}],"tags":[],"fieldSources":{"title":"MANUAL","sortTitle":"FILE_NAME","year":"MANUAL","tagline":"MANUAL",` +
		`"description":"ENRICHMENT","genres":"MANUAL","tags":"MANUAL","minAge":"MANUAL"}}}`; got != want {
		t.Errorf("fields set:\n%s, want\n%s", got, want)
	}
	if len(f.asked)+f.named != 0 {
		t.Errorf("a write that gives nothing back asked %v, and for %d names", f.asked, f.named)
	}
	got = written(t, st, svc, admin, `id: "m1", set: {description: "Typed\nwords."}, giveBack: [TITLE, TAGLINE, YEAR, GENRES, TAGS, MIN_AGE, TAGS]`)
	if want := `{"updateItemFields":{"title":"Found","sortTitle":"found","originalTitle":null,"year":2002,"tagline":"Its line.","description":"Typed\nwords.",` +
		`"genres":[{"name":"Drama"}],"tags":[],"fieldSources":{"title":"ENRICHMENT","sortTitle":"ENRICHMENT","year":"ENRICHMENT","tagline":"ENRICHMENT",` +
		`"description":"MANUAL","genres":"ENRICHMENT","tags":null,"minAge":null}}}`; got != want {
		t.Errorf("fields given back:\n%s, want\n%s", got, want)
	}
	if got, want := strings.Join(f.asked, " "), "m1 title,tagline,year,genres,tags,minage"; got != want {
		t.Errorf("enrichment was asked %q, want %q", got, want)
	}

	// One that names nothing writes nothing.
	before := heldNow(t, st)
	written(t, st, svc, admin, `id: "m1"`)
	written(t, st, svc, admin, `id: "m1", set: {}, giveBack: []`)
	if after := heldNow(t, st); after != before {
		t.Errorf("a write of nothing made it\n%s, it was\n%s", after, before)
	}
}

// K.C6: where enrichment has to be asked and gives no answer the whole write is
// refused, and nothing changes.
func TestKC6EnrichmentUnavailableRefusesTheWholeWrite(t *testing.T) {
	st, f, svc := aFilm(t)
	before := heldNow(t, st)
	const args = `id: "m1", set: {title: "Typed", tags: ["one"]}, giveBack: [DESCRIPTION, YEAR]`
	const want = "ENRICHMENT_UNAVAILABLE: Enrichment gives no answer. Nothing was changed. Try again later."
	f.err = fmt.Errorf("%w: %w", store.ErrEnrichmentUnavailable, errors.New("why"))
	if got := written(t, st, svc, admin, args); got != want {
		t.Errorf("without an answer: %s", got)
	}
	if got := written(t, st, Services{Names: f}, admin, args); got != want {
		t.Errorf("without enrichment: %s", got)
	}
	if after := heldNow(t, st); after != before {
		t.Errorf("refused, and yet it is\n%s, it was\n%s", after, before)
	}
	// What a file beside the title gives needs no answer, while files are read.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sidecarfiles (item_id, role, path, readat, readable, gave)
		VALUES ('m1', 'details', '/films/a.nfo', now(), true, '{"description": "The file''s words.", "year": 1960}')`)
	if got := written(t, st, svc, admin, args); !strings.Contains(got, `"year":1960,"tagline":"A line.","description":"The file's words."`) {
		t.Errorf("a file's: %s", got)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s', 'scan.sidecars', 'off')`)
	if got := written(t, st, svc, admin, args); got != want {
		t.Errorf("with the files not read: %s", got)
	}
}

// K.C6: a title matched to another while enrichment is asked is asked for again;
// one whose match never holds still is refused.
func TestKC6AMatchThatChangesIsAskedAgain(t *testing.T) {
	st, f, svc := aFilm(t)
	rematch := func(nth int) {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x' || $1::int, 'm1', 'tmdb', $1::int)`, nth)
	}
	f.meanwhile = func(nth int) {
		if nth == 1 {
			rematch(1)
			f.match.Description = "The new match's words."
		}
	}
	if got := written(t, st, svc, admin, `id: "m1", giveBack: [DESCRIPTION]`); !strings.Contains(got, `"description":"The new match's words."`) {
		t.Errorf("the write: %s", got)
	}
	if len(f.asked) != 2 {
		t.Errorf("enrichment was asked %d times, want twice", len(f.asked))
	}
	before := heldNow(t, st, "modifiedat") // which an id given changes
	f.match.Description = "Not to be written."
	f.meanwhile = rematch
	if got := written(t, st, svc, admin, `id: "m1", giveBack: [DESCRIPTION]`); !strings.HasPrefix(got, "CATALOG_BUSY: ") {
		t.Errorf("a match that never holds still: %s", got)
	}
	if after := heldNow(t, st, "modifiedat"); after != before {
		t.Errorf("refused, and yet it is\n%s, it was\n%s", after, before)
	}
}

// K.C6: a value a field does not take refuses the whole write, naming the field;
// an item there is not, and a caller who is no admin, are refused.
func TestKC6WritesThatAreRefused(t *testing.T) {
	st, _, svc := aFilm(t)
	before := heldNow(t, st)
	long := func(n int) string { return strings.Repeat("é", n) }
	genres := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`"g%d"`, i))
		}
		return strings.Join(out, ",")
	}
	for args, want := range map[string]string{
		`set: {title: " ", tagline: "Typed"}`:                 "TITLE " + wordsTitle,
		`set: {title: null}`:                                  "TITLE " + wordsTitle,
		`set: {title: "` + long(256) + `"}`:                   "TITLE " + wordsTitle,
		`set: {title: "a\u0000b"}`:                            "TITLE " + wordsControl,
		`set: {sortTitle: "` + long(256) + `"}`:               "SORT_TITLE " + words255,
		`set: {originalTitle: "` + long(256) + `"}`:           "ORIGINAL_TITLE " + words255,
		`set: {year: 1887}`:                                   "YEAR " + wordsYear,
		`set: {year: 2101}`:                                   "YEAR " + wordsYear,
		`set: {tagline: "` + long(501) + `"}`:                 "TAGLINE " + words500,
		`set: {tagline: "a\nb"}`:                              "TAGLINE " + wordsControl,
		`set: {description: "a\u0007b"}`:                      "DESCRIPTION " + wordsControl,
		`set: {genres: [` + genres(21) + `]}`:                 "GENRES " + wordsGenres,
		`set: {genres: ["` + long(81) + `"]}`:                 "GENRES " + wordsGenres,
		`set: {title: "\u200b"}`:                              "TITLE " + wordsTitle,
		`set: {title: "\ufeff \u200b"}`:                       "TITLE " + wordsTitle,
		`set: {title: "\u202egnp"}`:                           "TITLE " + wordsControl,
		`set: {description: "a\u202db"}`:                      "DESCRIPTION " + wordsControl,
		`set: {tags: ["\u202egnp"]}`:                          "TAGS " + wordsControl,
		`set: {tags: [` + genres(101) + `]}`:                  "TAGS " + wordsTags,
		`set: {tags: ["` + long(121) + `"]}`:                  "TAGS " + wordsTags,
		`set: {tags: ["a\u0000b"]}`:                           "TAGS " + wordsControl,
		`set: {minAge: -1}`:                                   "MIN_AGE " + wordsMinAge,
		`set: {minAge: 22}`:                                   "MIN_AGE " + wordsMinAge,
		`set: {title: "Typed", year: 1950}, giveBack: [YEAR]`: "YEAR " + wordsBothWays,
	} {
		if got := written(t, st, svc, admin, `id: "m1", `+args); got != "ITEM_FIELD: "+want {
			t.Errorf("%.60s: %s, want %s", args, got, want)
		}
	}
	if got := written(t, st, svc, admin, `id: "none", set: {title: "Typed"}`); !strings.HasPrefix(got, "NOT_FOUND: ") {
		t.Errorf("an item there is not: %s", got)
	}
	if got := written(t, st, svc, admin, `id: "none"`); !strings.HasPrefix(got, "NOT_FOUND: ") {
		t.Errorf("an item there is not, and nothing to write: %s", got)
	}
	for _, who := range []*auth.Principal{viewer, addon} {
		if got := written(t, st, svc, who, `id: "m1", set: {title: "Typed"}`); !strings.HasPrefix(got, "FORBIDDEN") {
			t.Errorf("%s: %s", who.Subject, got)
		}
	}
	if after := heldNow(t, st); after != before {
		t.Errorf("refused, and yet it is\n%s, it was\n%s", after, before)
	}

	// The longest and the outermost values are taken.
	got := written(t, st, svc, admin, `id: "m1", set: {title: "`+long(255)+`", sortTitle: "`+long(255)+`", originalTitle: "`+long(255)+`",
		year: 1888, tagline: "`+long(500)+`", genres: [`+genres(19)+`, "`+long(80)+`"], tags: [`+genres(99)+`, "`+long(120)+`"], minAge: 0}`)
	if !strings.Contains(got, `"year":1888`) {
		t.Errorf("the longest values: %.300s", got)
	}
}

// K.C6: a variable that is declared and not sent leaves its field out, as the
// GraphQL specification has it; one sent as null empties it.
func TestKC6AVariableNotSentLeavesItsFieldOut(t *testing.T) {
	const declared = `($t: String, $s: String, $o: String, $y: Int, $l: String, $d: String, $g: [String!], $k: [String!], $a: Int)`
	const set = `{title: $t, sortTitle: $s, originalTitle: $o, year: $y, tagline: $l, description: $d, genres: $g, tags: $k, minAge: $a}`
	const answer = ` { title sortTitle originalTitle year tagline description genres { name } tags ageRating { minAgeOverride }
		fieldSources { title sortTitle originalTitle year tagline description genres tags minAge } }`
	const one = `mutation` + declared + ` { updateItemFields(id: "m1", set: ` + set + `)` + answer + ` }`
	film := func(t *testing.T) (*store.Store, func(q string, vars map[string]any) string) {
		st, _, svc := aFilm(t)
		written(t, st, svc, admin, `id: "m1", set: {originalTitle: "Der Film", genres: ["Drama"], tags: ["one"], minAge: 12}`)
		return st, func(q string, vars map[string]any) string {
			t.Helper()
			resp := MustSchema(NewResolver(st, testConfig, svc)).Exec(as(admin), q, "", maps.Clone(vars))
			if len(resp.Errors) > 0 {
				t.Fatalf("%s: %v", q, resp.Errors)
			}
			return string(resp.Data)
		}
	}
	const kept = `"sortTitle":"a film","originalTitle":"Der Film","year":2001,"tagline":"A line.","description":"About it.",` +
		`"genres":[{"name":"Drama"}],"tags":["one"],"ageRating":{"minAgeOverride":12},"fieldSources":{"title":"MANUAL","sortTitle":"FILE_NAME","originalTitle":"MANUAL",` +
		`"year":"FILE_NAME","tagline":"ENRICHMENT","description":"ENRICHMENT","genres":"MANUAL","tags":"MANUAL","minAge":"MANUAL"}}`
	typed := map[string]any{"t": "Typed"}
	for what, c := range map[string]struct {
		q    string
		vars map[string]any
	}{
		"only the title": {one, typed},
		"another name for the call, in a fragment": {`mutation` + declared + ` { ...f } fragment f on Mutation { a: updateItemFields # not )
			(set: ` + set + `, id: "m1")` + answer + ` }`, typed},
		"a text with a bracket before them": {strings.NewReplacer(`$t: String, `, ``, `title: $t`, `title: "Ty)ped"`).Replace(one), nil},
		"a call beside it": {`mutation` + declared + ` { x: updateItemFields(id: "m1", set: {title: "a) {\" b"}) { id }
			updateItemFields(id: "m1", set: ` + set + `)` + answer + ` }`, typed},
		"by its default": {strings.Replace(one, `$t: String`, `$t: String = "Typed"`, 1), nil},
		"the whole object": {`mutation($s: ItemFieldsInput) { updateItemFields(id: "m1", set: $s)` + answer + ` }`,
			map[string]any{"s": map[string]any{"title": "Typed"}}},
	} {
		t.Run(what, func(t *testing.T) {
			_, run := film(t)
			if got := run(c.q, c.vars); !strings.Contains(strings.Replace(got, "Ty)ped", "Typed", 1), `"title":"Typed",`+kept) {
				t.Errorf("it holds\n%s, want\n%s", got, kept)
			}
		})
	}
	t.Run("none sent", func(t *testing.T) {
		st, run := film(t)
		before := heldNow(t, st)
		run(one, nil)
		run(`mutation($s: ItemFieldsInput) { updateItemFields(id: "m1", set: $s) { id } }`, nil)
		if after := heldNow(t, st); after != before {
			t.Errorf("the title is\n%s, it was\n%s", after, before)
		}
	})
	t.Run("sent as null", func(t *testing.T) {
		_, run := film(t)
		vars := map[string]any{"t": "Typed"}
		for _, name := range []string{"s", "o", "y", "l", "d", "g", "k", "a"} {
			vars[name] = nil
		}
		if got := run(one, vars); !strings.Contains(got, `"title":"Typed","sortTitle":null,"originalTitle":null,"year":null,"tagline":null,"description":null,"genres":[],"tags":[],"ageRating":{"minAgeOverride":null}`) ||
			strings.Count(got, `"MANUAL"`) != 9 {
			t.Errorf("each field emptied: %s", got)
		}
	})
}

// K.C6: only an operation that calls updateItemFields is told of the variables
// that were not sent, and one that uses such a variable elsewhere too is refused
// whole, before it writes anything.
func TestKC6AVariableNotSentChangesNothingElse(t *testing.T) {
	const updateItem = `updateItem(id: "m1", input: {type: "movie", description: "D", `
	const refused = "VARIABLE_NOT_SENT: The variable $l was not sent, and is used outside the set of updateItemFields too. Nothing was changed. Send it."
	for what, c := range map[string]struct {
		q, op string
		want  string // the title, its tagline, description and year, or the refusal
	}{
		"updateItem beside it": {`mutation($l: String) { updateItemFields(id: "m1", set: {title: "T", tagline: $l}) { id }
			` + updateItem + `tagline: $l}) { id } }`, "", refused},
		"updateItem before it, in a fragment": {`mutation($l: String) { ` + updateItem + `tagline: $l}) { id } ...f }
			fragment f on Mutation { updateItemFields(id: "m1", set: {title: "T", tagline: $l}) { id } }`, "", refused},
		"a directive": {`mutation($l: Int, $on: Boolean = true) { updateItemFields(id: "m1", set: {title: "T", year: $l}) @include(if: $on) { id } }`,
			"", "T|A line.|About it.|2001"},
		"updateItem in the operation chosen": {`mutation A($tag: String) { updateItemFields(id: "m1", set: {title: "A", tagline: $tag}) { id } }
			mutation B($tag: String) { ` + updateItem + `tagline: $tag}) { id } }`, "B", "A Film|A line.|D|2001"},
		"its year in the operation chosen": {`mutation A($y: Int) { updateItemFields(id: "m1", set: {title: "A", year: $y}) { id } }
			mutation B($y: Int) { ` + updateItem + `year: $y}) { id } }`, "B", "A Film|A line.|D|2001"},
		"another operation that uses it twice": {`mutation A($l: String) { updateItemFields(id: "m1", set: {title: "T", tagline: $l}) { id } }
			mutation B($l: String) { updateItemFields(id: "m1", set: {title: "B", tagline: $l}) { id } ` + updateItem + `tagline: $l}) { id } }`,
			"A", "T|A line.|About it.|2001"},
		"a fragment it does not spread": {`mutation A($l: String) { updateItemFields(id: "m1", set: {title: "T", tagline: $l}) { id } }
			mutation B($l: String) { ...f } fragment f on Mutation { ` + updateItem + `tagline: $l}) { id } }`, "A", "T|A line.|About it.|2001"},
		"an operation of the call's name": {`mutation updateItemFields($tag: String) { ` + updateItem + `tagline: $tag}) { id } }`, "", "A Film|A line.|D|2001"},
		"letters outside ASCII": {`mutation($lé: String, $größe: String) { updateItemFields(id: "m1", set: {title: "T", tagline: $lé, description: $größe}) { id } }`,
			"", "T|A line.|About it.|2001"},
		"comments of every kind the library reads": {"mutation($ \"\"\"d ( \" {\"\"\" l: String, $ \"$x\" d: String) { // }\n updateItemFields /* ) */ ,#{\r( id: \"m1\", " +
			"set: { title: \"T\" tagline: #$x\n $ /* $ */ l, description: $d }) { id } }", "", "T|A line.|About it.|2001"},
	} {
		t.Run(what, func(t *testing.T) {
			st, _, svc := aFilm(t)
			before := heldNow(t, st)
			resp := MustSchema(NewResolver(st, testConfig, svc)).Exec(as(admin), c.q, c.op, nil)
			if strings.Contains(fmt.Sprint(resp.Errors), "notSent") {
				t.Errorf("the answer names what is within: %v", resp.Errors)
			}
			if c.want == refused {
				if len(resp.Errors) != 1 || fmt.Sprint(resp.Errors[0].Extensions["code"], ": ", resp.Errors[0].Message) != refused || resp.Data != nil {
					t.Errorf("%s %v, want it refused", resp.Data, resp.Errors)
				}
				if after := heldNow(t, st); after != before {
					t.Errorf("refused, and yet it is\n%s, it was\n%s", after, before)
				}
				return
			}
			var got string
			if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws('|', title, COALESCE(tagline, '-'), COALESCE(description, '-'),
				COALESCE(year::text, '-')) FROM com_nalet_katalog_items`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != c.want || len(resp.Errors) > 0 {
				t.Errorf("the title holds %s, want %s (%v)", got, c.want, resp.Errors)
			}
		})
	}

	t.Run("a query of the same document", func(t *testing.T) {
		st, _, svc := aFilm(t)
		resp := MustSchema(NewResolver(st, testConfig, svc)).Exec(as(admin), `mutation A($s: String) { updateItemFields(id: "m1", set: {title: $s}) { id } }
			query B($s: String) { items(search: $s) { id } }`, "B", nil)
		if got := string(resp.Data); got != `{"items":[{"id":"m1"}]}` || len(resp.Errors) > 0 {
			t.Errorf("it found %s %v", got, resp.Errors)
		}
	})
}

// K.C6: an operation that does not call updateItemFields runs with the variables
// it came with.
func TestKC6AnotherOperationsVariablesAreLeft(t *testing.T) {
	const call = `mutation A($s: String) { updateItemFields(id: "m1", set: {title: $s}) { id } } `
	for q, want := range map[string]int{
		`query B($s: String) { items(search: $s) { id } }`:                                                   0,
		call + `query B($s: String) { items(search: $s) { id } }`:                                            0,
		call + `mutation B($s: String) { updateItem(id: "updateItemFields(", input: {title: $s}) { id } }`:   0,
		call + `mutation B($s: String) { updateItemFields(id: "m1", set: {title: $s, tagline: $s}) { id } }`: 1,
	} {
		vars, ctx := map[string]any{}, context.Background()
		got, _ := notSentVariables{}.TraceQuery(ctx, q, "B", vars, map[string]*introspection.Type{"s": {}})
		if len(vars) != want || got != ctx {
			t.Errorf("%s: %v, %v", q, vars, got)
		}
	}
}

// K.C6: a long document of calls and variables is read in no time: it is before
// anybody asks who sent it.
func TestKC6ALongDocumentIsReadInNoTime(t *testing.T) {
	const calls, uses = 4000, 200000
	var q strings.Builder
	q.WriteString(`mutation($l: String, $x: String) { `)
	for i := range calls {
		fmt.Fprintf(&q, `a%d: updateItemFields(id: "m1", set: {title: $l, tagline: $l, description: $l}) { id } `, i)
	}
	q.WriteString(`updateItem(id: "m1", input: {title: "T"`)
	for range uses {
		q.WriteString(` tagline: $x`)
	}
	q.WriteString(`}) { id } }`)
	vars := map[string]any{}
	began := time.Now()
	ctx, _ := notSentVariables{}.TraceQuery(context.Background(), q.String(), "", vars, map[string]*introspection.Type{"l": {}, "x": {}})
	if took := time.Since(began); took > time.Second {
		t.Errorf("it took %v", took)
	}
	if ctx.Err() != nil || len(vars) != 1 || vars["l"] != (notSent{}) {
		t.Errorf("%v %v, want l alone marked", vars, ctx.Err())
	}
	if fields, others := variableUses(q.String(), ""); len(fields) != 1 || len(others) != 1 {
		t.Errorf("%d fields and %d others, want one of each", len(fields), len(others))
	}
}

// K.C6: what fails in the catalog is told as that, without the database's words.
func TestKC6AFailureOfTheCatalogIsNotToldRaw(t *testing.T) {
	st, _, svc := aFilm(t)
	const want = "CATALOG_FAILED: The catalog could not do this. Look at the title before you try again."
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemtags RENAME TO away`)
	if got := written(t, st, svc, admin, `id: "m1", set: {tags: ["one"]}`); got != want {
		t.Errorf("a table that is missing: %s", got)
	}
	storetest.Exec(t, st, `ALTER TABLE away RENAME TO com_nalet_katalog_itemtags`)

	st, _, svc = aFilm(t)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN fieldsources CASCADE`)
	resp := MustSchema(NewResolver(st, testConfig, svc)).Exec(as(admin), `mutation { updateItemFields(id: "m1", set: {title: "Typed"}) { id } }`, "", nil)
	if len(resp.Errors) != 1 || fmt.Sprint(resp.Errors[0].Extensions["code"], ": ", resp.Errors[0].Message) != want {
		t.Errorf("a migration that is missing: %v", resp.Errors)
	}
}

// K.C6: the calls of a console and a command line that do not know the write go
// on beside it: updateItem changes a field by hand and unlocks as before.
func TestKC6TheOldCallsGoOnBesideTheWrite(t *testing.T) {
	st, _, svc := aFilm(t)
	written(t, st, svc, admin, `id: "m1", set: {tagline: "Typed line."}`)
	if got, want := query(t, st, `mutation { updateItem(id: "m1", input: {type: "movie", title: "Edited", metadataLocked: true}) {
			title tagline metadataLocked fieldSources { title tagline year } } }`),
		`{"updateItem":{"title":"Edited","tagline":"Typed line.","metadataLocked":true,`+
			`"fieldSources":{"title":"MANUAL","tagline":"MANUAL","year":"MANUAL"}}}`; got != want {
		t.Errorf("edited and locked: %s, want %s", got, want)
	}
	if got, want := query(t, st, `mutation { updateItem(id: "m1", input: {type: "movie", title: "Edited", metadataLocked: false}) {
			title tagline fieldSources { title tagline } } }`),
		`{"updateItem":{"title":"Edited","tagline":"Typed line.","fieldSources":{"title":"FILE_NAME","tagline":"FILE_NAME"}}}`; got != want {
		t.Errorf("unlocked: %s, want %s", got, want)
	}
}
