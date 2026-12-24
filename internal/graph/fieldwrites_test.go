package graph

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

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
		`set: {tags: ["` + long(121) + `"]}`:                  "TAGS " + wordsTag,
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
		year: 1888, tagline: "`+long(500)+`", genres: [`+genres(19)+`, "`+long(80)+`"], tags: ["`+long(120)+`"], minAge: 0}`)
	if !strings.Contains(got, `"year":1888`) {
		t.Errorf("the longest values: %.300s", got)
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
