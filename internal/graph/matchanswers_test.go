package graph_test

import (
	"context"
	"fmt"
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
	calls []string
}

func (n *told) IdentifyOne(_ context.Context, id, _ string, _ *int64) (string, string, error) {
	n.calls = append(n.calls, "identify "+id)
	return "done", "", nil
}

func (n *told) IdentifyAsked(_ context.Context, id, _ string, _ *int64, ask store.MatchAsk) (string, string, error) {
	n.calls = append(n.calls, "identify "+id+said(ask))
	return "done", "", nil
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
	if ask.Revision == nil {
		return fmt.Sprintf(" nil %v", ask.FileWrong)
	}
	return fmt.Sprintf(" %d %v", *ask.Revision, ask.FileWrong)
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
// that acts for a flow an administrator started; it may name the revision.
func TestKC50AnAdministratorAloneAnswers(t *testing.T) {
	st := matchedCatalog(t)
	n := &told{}
	schema := graph.MustSchema(graph.NewResolver(st, graph.TestConfig, graph.Services{Enricher: n, Remover: n}))
	automation := func(fields ...string) context.Context {
		all := map[string]bool{}
		for _, f := range fields {
			all[f] = true
		}
		return graph.As((&auth.Automation{Name: "tidy", Run: "r1", Step: "s1", Command: "catalog match", Fields: all}).Principal())
	}
	allowed := automation("Mutation.answerMatch", "Mutation.identify", "Mutation.deleteItem")
	for _, c := range []struct {
		doc         string
		automations string // the code an automation is refused with that asks for the field
		calls       string
	}{
		{`mutation { answerMatch(id: "m1", revision: 1, answer: RIGHT) { revision } }`, "ADMIN_ONLY", ""},
		{`mutation { answerMatch(id: "m1", revision: 1, answer: PART) { revision } }`, "ADMIN_ONLY", ""},
		{`mutation { identify(id: "m1", revision: 1, fileWrong: true) { status } }`, "ADMIN_ONLY", "identify m1 1 true"},
		{`mutation { identify(id: "m1", revision: 1, fileWrong: false) { status } }`, "", "identify m1 1 false"},
		{`mutation { identify(id: "m1", revision: 1) { status } }`, "", "identify m1 1 false"},
		{`mutation { identify(id: "m1") { status } }`, "", "identify m1"},
		{`mutation { deleteItem(id: "m1", revision: 1, fileWrong: true, expectedEpisodes: 1) { deleted } }`, "ADMIN_ONLY", "remove m1 of true 1 true"},
		{`mutation { deleteItem(id: "m1", fileWrong: true) { deleted } }`, "ADMIN_ONLY", "remove m1 of false nil true"},
		{`mutation { deleteItem(id: "m1", revision: 1) { deleted } }`, "", "remove m1 of false 1 false"},
		{`mutation { deleteItem(id: "m1") { deleted } }`, "", "remove m1"},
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
	const read = `{ item(id: "%s") { matchCheck { revision signs { kind } nameDiffers fileMinutes answer { answer } } } }`
	for _, c := range [][2]string{
		{fmt.Sprintf(read, "m1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":null}}}`},
		{`mutation { answerMatch(id: "m1", revision: 1, answer: PART) { revision answer { answer } } }`, `{"answerMatch":{"revision":1,"answer":{"answer":"PART"}}}`},
		{fmt.Sprintf(read, "m1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":{"answer":"PART"}}}}`},
		{`mutation { answerMatch(id: "e1", revision: 1, answer: RIGHT) { revision answer { answer } } }`, `{"answerMatch":{"revision":1,"answer":{"answer":"RIGHT"}}}`},
		{fmt.Sprintf(read, "e1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":{"answer":"RIGHT"}}}}`},
		{fmt.Sprintf(read, "s1"), `{"item":{"matchCheck":{"revision":1,"signs":[],"nameDiffers":false,"fileMinutes":null,"answer":null}}}`},
		{`mutation { answerMatch(id: "m1", revision: 4, answer: RIGHT) { revision } }`,
			`MATCH_CHANGED m1 was matched again since you looked: its match is of the revision 1 now, not 4. Nothing was changed.`},
		{`mutation { answerMatch(id: "nobody", revision: 1, answer: RIGHT) { revision } }`, `NOT_FOUND there is no item nobody`},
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
	if got := ask(`mutation { answerMatch(id: "m1", revision: 1, answer: RIGHT) { revision } }`); got != "CATALOG_BUSY The catalog is busy. Nothing was changed. Try again." {
		t.Errorf("given up: %s", got)
	}
	if got := ask(`{ item(id: "m1") { matchCheck { answer { answer } } } }`); !strings.Contains(got, "PART") {
		t.Errorf("given up it is answered %s", got)
	}
}
