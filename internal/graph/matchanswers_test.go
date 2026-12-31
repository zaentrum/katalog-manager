package graph_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C50: who may say what of a title's match, and how it is answered. The
// titles are made up.

// told is an enricher and a remover that note what they are asked.
type told struct {
	graph.Enricher
	graph.Remover
	graph.Matcher
	calls []string
	err   error // what a match by hand ends with
}

func (n *told) IdentifyOne(_ context.Context, id, _ string, _ *int64) (string, string, error) {
	n.calls = append(n.calls, "identify "+id)
	return "done", "", n.err
}

func (n *told) IdentifyAsked(_ context.Context, id, _ string, _ *int64, ask store.MatchAsk) (string, string, error) {
	n.calls = append(n.calls, "identify "+id+said(ask))
	return "done", "", n.err
}

func (n *told) DescribeByHand(_ context.Context, id string, on bool, seen *string) error {
	n.calls = append(n.calls, fmt.Sprintf("describe %s %v", id, on)+said(store.MatchAsk{Seen: seen}))
	return n.err
}

func (n *told) RemoveItem(_ context.Context, id string, _, _ bool, _ string) (graph.RemoveResult, error) {
	n.calls = append(n.calls, "remove "+id)
	return graph.RemoveResult{Deleted: true}, nil
}

func (n *told) RemoveAsked(_ context.Context, id string, _, _ bool, _ string, episodes *int32, ask store.MatchAsk) (graph.RemoveResult, error) {
	n.calls = append(n.calls, fmt.Sprintf("remove %s of %v", id, episodes != nil)+said(ask))
	return graph.RemoveResult{Deleted: true}, nil
}

func said(ask store.MatchAsk) string {
	if ask.Seen == nil {
		return fmt.Sprintf(" nil %v", ask.FileWrong)
	}
	return fmt.Sprintf(" %s %v", *ask.Seen, ask.FileWrong)
}

// seenOf is what is seen of the title's match now.
func seenOf(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	of, err := st.MatchChecksOf(context.Background(), []string{id})
	if err != nil || of[id] == nil {
		t.Fatalf("%s has no match: %v", id, err)
	}
	return of[id].Seen
}

func matchedCatalog(t *testing.T) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	graph.WithItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "e1", "episode", "One", "s1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2 WHERE id = 'e1'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', 'm1', 'tmdb', '7'), ('x2', 's1', 'tmdb', '8')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a1', 'm1', '/media/a', true), ('a2', 'e1', '/media/e', true)`)
	return st
}

// K.C50: administrators alone answer a match and say that a file is wrong. An
// automation is refused with ADMIN_ONLY, whatever its command asks for, also one
// that acts for a flow an administrator started; it may say what it saw.
func TestKC50AnAdministratorAloneAnswers(t *testing.T) {
	st := matchedCatalog(t)
	n := &told{}
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{Enricher: n, Remover: n, Matches: n}))
	now := seenOf(t, st, "m1")
	automation := func(fields ...string) context.Context {
		all := map[string]bool{}
		for _, f := range fields {
			all[f] = true
		}
		return graph.As((&auth.Automation{Name: "tidy", Run: "r1", Step: "s1", Command: "catalog match", Fields: all}).Principal())
	}
	allowed := automation("Mutation.answerMatch", "Mutation.identify", "Mutation.deleteItem", "Mutation.describeByHand", "Query.item")
	for _, c := range []struct {
		doc         string
		automations string // the code an automation is refused with that asks for the field
		calls       string
	}{
		{`mutation { answerMatch(id: "m1", seen: "` + now + `", answer: RIGHT) { revision } }`, "ADMIN_ONLY", ""},
		{`mutation { answerMatch(id: "m1", seen: "` + now + `", answer: PART) { revision } }`, "ADMIN_ONLY", ""},
		{`mutation { identify(id: "m1", seen: "s", fileWrong: true) { status } }`, "ADMIN_ONLY", "identify m1 s true"},
		{`mutation { identify(id: "m1", seen: "s", fileWrong: false) { status } }`, "", "identify m1 s false"},
		{`mutation { identify(id: "m1", seen: "s") { status } }`, "", "identify m1 s false"},
		{`mutation { identify(id: "m1") { status } }`, "", "identify m1"},
		{`mutation { deleteItem(id: "m1", seen: "s", fileWrong: true, expectedEpisodes: 1) { deleted } }`, "ADMIN_ONLY", "remove m1 of true s true"},
		{`mutation { deleteItem(id: "m1", fileWrong: true) { deleted } }`, "ADMIN_ONLY", "remove m1 of false nil true"},
		{`mutation { deleteItem(id: "m1", seen: "s") { deleted } }`, "", "remove m1 of false s false"},
		{`mutation { deleteItem(id: "m1") { deleted } }`, "", "remove m1"},
		{`mutation { describeByHand(id: "m1", on: true, seen: "s") { id } }`, "", "describe m1 true s false"},
		{`mutation { describeByHand(id: "m1", on: true) { id } }`, "", "describe m1 true nil false"},
		// What is seen is shown to nobody who may not act on it.
		{`{ item(id: "m1") { matchCheck { seen } } }`, "", ""},
	} {
		callers := map[string]struct {
			ctx  context.Context
			code string
		}{
			"an admin": {graph.As(admin), ""}, "a viewer": {graph.As(graph.Viewer), "FORBIDDEN"}, "an addon": {graph.As(graph.Addon), "FORBIDDEN"},
			"a service": {graph.As(&auth.Principal{Subject: "service", Client: "zaentrum-manager"}), "FORBIDDEN"}, "nobody": {context.Background(), "FORBIDDEN"},
			"an automation": {allowed, c.automations},
		}
		if c.automations == "ADMIN_ONLY" {
			callers["an automation of another command"] = struct {
				ctx  context.Context
				code string
			}{automation("Query.titles"), "ADMIN_ONLY"}
		}
		for who, caller := range callers {
			n.calls = nil
			resp := schema.Exec(caller.ctx, c.doc, "", nil)
			code := ""
			if len(resp.Errors) > 0 {
				code = fmt.Sprint(resp.Errors[0].Extensions["code"])
			}
			if code != caller.code {
				t.Errorf("%s: %s: %v, want %q", who, c.doc, resp.Errors, caller.code)
			}
			want := c.calls
			if caller.code != "" {
				want = ""
			}
			if got := strings.Join(n.calls, "; "); got != want {
				t.Errorf("%s: %s called %q, want %q", who, c.doc, got, want)
			}
			answered := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_matchanswers`)
			if (answered == 1) != (caller.code == "" && strings.Contains(c.doc, "answerMatch")) {
				t.Errorf("%s: %s: %d answers", who, c.doc, answered)
			}
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_matchanswers`)
		}
	}
}

// K.C50: answerMatch answers the check with the answer; matchCheck has it from then
// on, an episode's with its series' revision and nothing said against it.
func TestKC50TheAnswerIsReadWithTheMatch(t *testing.T) {
	st := matchedCatalog(t)
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{}))
	ask := func(doc string) string {
		t.Helper()
		resp := schema.Exec(graph.As(admin), doc, "", nil)
		if len(resp.Errors) > 0 {
			return fmt.Sprint(resp.Errors[0].Extensions["code"], " ", resp.Errors[0].Message)
		}
		return string(resp.Data)
	}
	// answer answers the title for one who sees it now.
	answer := func(id, a string) string {
		return `mutation { answerMatch(id: "` + id + `", seen: "` + seenOf(t, st, id) + `", answer: ` + a + `) { revision answer { answer } } }`
	}
	const read = `{ item(id: "%s") { matchCheck { revision signs { kind } nameDiffers fileMinutes answer { answer } } } }`
	for _, c := range [][2]string{
		{fmt.Sprintf(read, "m1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":null}}}`},
		{answer("m1", "PART"), `{"answerMatch":{"revision":1,"answer":{"answer":"PART"}}}`},
		{fmt.Sprintf(read, "m1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":{"answer":"PART"}}}}`},
		{answer("e1", "RIGHT"), `{"answerMatch":{"revision":1,"answer":{"answer":"RIGHT"}}}`},
		{fmt.Sprintf(read, "e1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":{"answer":"RIGHT"}}}}`},
		{fmt.Sprintf(read, "s1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":null}}}`},
		{`mutation { answerMatch(id: "m1", seen: "of another day", answer: RIGHT) { revision } }`,
			`MATCH_CHANGED m1 changed since you looked: its match, the answer to it or its file is another one now. Nothing was changed.`},
		{`mutation { answerMatch(id: "nobody", seen: "s", answer: RIGHT) { revision } }`, `NOT_FOUND there is no item nobody`},
	} {
		if got := ask(c[0]); got != c[1] {
			t.Errorf("%s\n%s\nwant %s", c[0], got, c[1])
		}
	}
	if got := ask(`{ item(id: "m1") { matchCheck { answer { at } } } }`); !strings.Contains(got, `Z"}`) {
		t.Errorf("the time of the answer: %s", got)
	}
	// Given up three times the catalog is busy, and the answer is as it was.
	storetest.Exec(t, st, `CREATE FUNCTION give_up() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		RAISE EXCEPTION 'deadlock detected' USING ERRCODE = 'deadlock_detected'; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER give_up BEFORE INSERT OR UPDATE ON com_nalet_katalog_matchanswers FOR EACH ROW EXECUTE FUNCTION give_up()`)
	if got := ask(answer("m1", "RIGHT")); got != "CATALOG_BUSY The catalog is busy. Nothing was changed. Try again." {
		t.Errorf("given up: %s", got)
	}
	if got := ask(`{ item(id: "m1") { matchCheck { answer { answer } } } }`); !strings.Contains(got, "PART") {
		t.Errorf("given up it is answered %s", got)
	}
}

// K.C50: a match by hand and a description by hand that the database gave up three
// times say so, with what was seen and without.
func TestKC50ABusyCatalogIsSaidSo(t *testing.T) {
	st := matchedCatalog(t)
	n := &told{err: fmt.Errorf("match m1: %w", store.ErrBusy)}
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{Enricher: n, Matches: n}))
	for _, doc := range []string{
		`mutation { identify(id: "m1", tmdbId: 9) { status } }`,
		`mutation { identify(id: "m1", tmdbId: 9, seen: "s") { status } }`,
		`mutation { identify(id: "m1", tmdbId: 9, seen: "s", fileWrong: true) { status } }`,
		`mutation { describeByHand(id: "m1", on: true, seen: "s") { id } }`,
	} {
		resp := schema.Exec(graph.As(admin), doc, "", nil)
		if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "CATALOG_BUSY" {
			t.Errorf("%s: %v", doc, resp.Errors)
		}
	}
}

// K.C50: what is seen is the same in the list as of the title, is no more than a
// digest, and says nothing of the file: a move does not change it.
func TestKC50WhatIsSeenIsADigest(t *testing.T) {
	st := matchedCatalog(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_matches SET searched = true, searchyear = 1950, matchyear = 2000 WHERE item_id = 'm1'`)
	seen := seenOf(t, st, "m1")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(seen) {
		t.Errorf("it is %q", seen)
	}
	page, err := st.MatchChecks(context.Background(), 0, "")
	if err != nil || len(page.Rows) != 1 || page.Rows[0].Check.Seen != seen {
		t.Errorf("the list says %+v, %v, want %s", page.Rows, err, seen)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere/a' WHERE item_id = 'm1'`)
	if got := seenOf(t, st, "m1"); got != seen {
		t.Error("a file that moved is seen as another")
	}
	// Of a title without an original it is of its package.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET kind = 'packaged', isprimary = false WHERE item_id = 'm1'`)
	seen = seenOf(t, st, "m1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 7 WHERE item_id = 'm1'`)
	if seenOf(t, st, "m1") == seen {
		t.Error("another package is not seen")
	}
	// An episode's is of its own file and its series' match.
	was, show := seenOf(t, st, "e1"), seenOf(t, st, "s1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = 7 WHERE item_id = 'e1'`)
	if now := seenOf(t, st, "e1"); now == was || seenOf(t, st, "s1") != show {
		t.Error("another file of an episode is not seen, or is seen of its series")
	} else if storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '9' WHERE item_id = 's1'`); seenOf(t, st, "e1") == now {
		t.Error("another match of its series is not seen of an episode")
	}
}
