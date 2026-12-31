package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A made-up word that stands in a title's name and nowhere else.
const kcWord = "zyxquorv"

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type kcType struct {
	Kind   string  `json:"kind"`
	Name   string  `json:"name"`
	OfType *kcType `json:"ofType"`
}

func (t *kcType) named() *kcType {
	for t.OfType != nil {
		t = t.OfType
	}
	return t
}

type kcField struct {
	Name string `json:"name"`
	Args []struct {
		Name         string  `json:"name"`
		Type         *kcType `json:"type"`
		DefaultValue *string `json:"defaultValue"`
	} `json:"args"`
	Type *kcType `json:"type"`
}

type kcDeclared struct {
	Kind          string    `json:"kind"`
	Name          string    `json:"name"`
	Fields        []kcField `json:"fields"`
	PossibleTypes []kcType  `json:"possibleTypes"`
	EnumValues    []struct {
		Name string `json:"name"`
	} `json:"enumValues"`
}

// kcAsk writes the fields of a type, deep levels down, that need no argument.
func kcAsk(types map[string]kcDeclared, name string, deep int) string {
	d := types[name]
	var out []string
	if d.Kind == "UNION" {
		for _, p := range d.PossibleTypes {
			if sub := kcAsk(types, p.Name, deep); sub != "" {
				out = append(out, "... on "+p.Name+" { "+sub+" }")
			}
		}
	}
next:
	for _, f := range d.Fields {
		for _, a := range f.Args {
			if a.Type.Kind == "NON_NULL" && a.DefaultValue == nil {
				continue next
			}
		}
		to := f.Type.named()
		switch to.Kind {
		case "SCALAR", "ENUM":
			out = append(out, f.Name)
		default:
			if deep > 0 {
				if sub := kcAsk(types, to.Name, deep-1); sub != "" {
					out = append(out, f.Name+" { "+sub+" }")
				}
			}
		}
	}
	return strings.Join(out, " ")
}

// graphViews gives a test schema the views an item and its files are read by.
func graphViews(t testing.TB, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `CREATE VIEW katalogservice_items AS SELECT id, createdat, createdby, modifiedat,
		modifiedby, type, title, sorttitle, year, description, rating, durationms, parent_id, seasonnumber,
		episodenumber, tagline, NULL::varchar AS posterurl, NULL::varchar AS backdropurl, NULL::bigint AS runtimemin,
		NULL::varchar AS yeartext FROM com_nalet_katalog_items`)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, (sizebytes / 1048576)::int AS sizemb
		FROM com_nalet_katalog_playbackassets`)
}

// K.C48: the name searched leaves the database nowhere: no answer of the whole
// schema, no log line, no other row of the database, which holds the records,
// the facts of the steps and what waits to be sent, and no message's identity.
func TestKC48TheNameSearchedIsNowhereElse(t *testing.T) {
	st, f, s := films(t)
	graphViews(t, st)
	f.named["movie "+kcWord] = []int64{10}
	logged := &lockedBuffer{}
	was := log.Writer()
	log.SetOutput(logged)
	defer log.SetOutput(was)

	cfg := config.Config{AdminRole: "zaentrum-admin", RolesClaim: auth.DefaultRolesClaim}
	admin := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "a", Client: "web",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-admin"}}}})
	// The service's schema without its limits on a document's size: the
	// questions below ask for everything.
	schema := graphql.MustParseSchema(graph.SDL(), graph.NewResolver(st, cfg, graph.Services{Enricher: s, Matches: s}),
		graphql.UseStringDescriptions())

	aFilm(t, st, kcWord, 0)
	enrichOne(t, s, context.Background(), kcFilm)
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 "+kcWord+"/- settled differs")
	// From here on the reference database calls the film by its own name, as it
	// does: the candidates below are asked for by the name kept.
	f.wrong("/3/search/movie", `{"results": [{"id": 10, "title": "A Film"}]}`)

	var answers []string
	ask := func(query string) string {
		resp := schema.Exec(admin, query, "", nil)
		b, err := json.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, string(b))
		return string(b)
	}
	// An admin's identify, and a failure to keep what the match is.
	ask(`mutation { identify(id: "` + kcFilm + `", tmdbId: 10) { status message } }`)
	storetest.Exec(t, st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.countedin IS NOT DISTINCT FROM OLD.countedin THEN RAISE EXCEPTION 'refused'; END IF;
		RETURN NEW; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER refuse BEFORE UPDATE ON com_nalet_katalog_matches
		FOR EACH ROW EXECUTE FUNCTION refuse()`)
	ask(`mutation { enrichOne(id: "` + kcFilm + `") { status message } }`)
	storetest.Exec(t, st, `DROP TRIGGER refuse ON com_nalet_katalog_matches`)
	if !strings.Contains(logged.String(), "could not be kept") {
		t.Fatal("the failure was not logged, so nothing is shown of its line")
	}

	var intro struct {
		Schema struct {
			QueryType kcType       `json:"queryType"`
			Types     []kcDeclared `json:"types"`
		} `json:"__schema"`
	}
	const typeOf = `type { kind name ofType { kind name ofType { kind name ofType { kind name } } } }`
	resp := schema.Exec(admin, `{ __schema { queryType { name } types { kind name possibleTypes { kind name }
		enumValues { name } fields { name args { name defaultValue `+typeOf+` } `+typeOf+` } } } }`, "", nil)
	if len(resp.Errors) > 0 {
		t.Fatal(resp.Errors)
	}
	if err := json.Unmarshal(resp.Data, &intro); err != nil {
		t.Fatal(err)
	}
	types := map[string]kcDeclared{}
	for _, d := range intro.Schema.Types {
		types[d.Name] = d
	}
	asked, held := 0, 0
	for _, field := range types[intro.Schema.QueryType.Name].Fields {
		var args []string
		for _, a := range field.Args {
			if a.Type.Kind != "NON_NULL" || a.DefaultValue != nil {
				continue
			}
			of, list := a.Type.OfType, false
			if of.Kind == "LIST" {
				of, list = of.named(), true
			}
			value := `"` + kcFilm + `"`
			switch {
			case of.Kind == "ENUM":
				value = types[of.Name].EnumValues[0].Name
			case of.Name == "Int":
				value = "1"
			case of.Name == "Boolean":
				value = "false"
			}
			if list {
				value = "[" + value + "]"
			}
			args = append(args, a.Name+": "+value)
		}
		query := field.Name
		if len(args) > 0 {
			query += "(" + strings.Join(args, ", ") + ")"
		}
		if to := field.Type.named(); to.Kind != "SCALAR" && to.Kind != "ENUM" {
			query += " { " + kcAsk(types, to.Name, 3) + " }"
		}
		answer := ask("{ " + query + " }")
		asked++
		if strings.Contains(answer, `"matchCheck":{`) {
			held++
		}
		if strings.Contains(answer, "graphql:") {
			t.Errorf("%s was not asked: %.400s", field.Name, answer)
		}
	}
	if asked < 30 || held < 3 {
		t.Fatalf("%d root fields asked, %d answers with a match check", asked, held)
	}
	list := ask(`{ matchChecks { total rows { item { id title } matchCheck { nameDiffers signs { kind file match } } } } }`)
	if !strings.Contains(list, `"total":0`) {
		// an admin's match, listed for nothing but its name, is not in the list
		t.Errorf("an admin's match is listed for its name alone: %s", list)
	}
	for _, answer := range answers {
		if strings.Contains(strings.ToLower(answer), kcWord) {
			t.Errorf("an answer holds the name searched: %.600s", answer)
		}
	}
	if strings.Contains(strings.ToLower(logged.String()), kcWord) {
		t.Errorf("a log line holds the name searched:\n%s", logged.String())
	}
	identity, err := json.Marshal(st.EventIdentity(context.Background(), kcFilm))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(identity)), kcWord) {
		t.Errorf("a message's identity holds the name searched: %s", identity)
	}
	rows, err := st.Pool().Query(context.Background(), `SELECT tablename::text FROM pg_tables
		WHERE schemaname = current_schema() AND tablename <> 'com_nalet_katalog_matches'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if n := storetest.Count(t, st, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()+` AS r
			WHERE r::text ILIKE '%' || $1 || '%'`, kcWord); n != 0 {
			t.Errorf("%s holds the name searched in %d rows", table, n)
		}
	}
}
