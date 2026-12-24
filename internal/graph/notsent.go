package graph

import (
	"context"
	"regexp"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/graph-gophers/graphql-go/introspection"
	"github.com/graph-gophers/graphql-go/trace/noop"
	"github.com/graph-gophers/graphql-go/trace/tracer"
)

// A variable that is declared and not sent leaves out the field of an input
// object it stands for, by the GraphQL specification. graphql-go reads it as
// null, which empties a title's field in updateItemFields. So before an
// operation runs, such a variable gets notSent as its value.

// notSent is the value of the variable of that name, which was not sent.
type notSent string

// GoString is how graphql-go names it, where it is used elsewhere too and that
// place refuses it.
func (v notSent) GoString() string { return "the variable $" + string(v) + ", which was not sent" }

// notSentVariables gives the variables that stand for a field of
// updateItemFields' set, and were not sent, their notSent. The tracer is what
// graphql-go calls with an operation's variables, defaults filled in, before it
// reads them.
type notSentVariables struct{ noop.Tracer }

func (n notSentVariables) TraceQuery(ctx context.Context, query, operation string, variables map[string]any,
	declared map[string]*introspection.Type) (context.Context, tracer.QueryFinishFunc) {
	for _, name := range fieldVariables(query) {
		if _, sent := variables[name]; !sent && declared[name] != nil {
			variables[name] = notSent(name)
		}
	}
	return n.Tracer.TraceQuery(ctx, query, operation, variables, declared)
}

// queryToken is a string, a comment, a name or any other character of a query.
var queryToken = regexp.MustCompile(`"""(?s:\\"""|.)*?"""|"(?:\\.|[^"\\\n])*"|#[^\n\r]*|[_A-Za-z][_0-9A-Za-z]*|[^\s,]`)

// fieldVariables are the variables that stand for a field of an object given to
// updateItemFields, wherever the query calls it.
func fieldVariables(query string) []string {
	var tokens, names []string
	for _, t := range queryToken.FindAllString(query, -1) {
		if t[0] != '#' {
			tokens = append(tokens, t)
		}
	}
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] != "updateItemFields" || tokens[i+1] != "(" {
			continue
		}
		object := 0
		for i += 2; i+2 < len(tokens) && tokens[i] != ")"; i++ {
			switch {
			case tokens[i] == "{":
				object++
			case tokens[i] == "}":
				object--
			case object > 0 && tokens[i] == ":" && tokens[i+1] == "$":
				names = append(names, tokens[i+2])
			}
		}
	}
	return names
}

// fieldText is a text of an input object that tells null, a value and one that
// is left out, also by a variable that was not sent.
type fieldText struct{ graphql.NullString }

func (t *fieldText) UnmarshalGraphQL(input any) error {
	if _, is := input.(notSent); is {
		return nil
	}
	return t.NullString.UnmarshalGraphQL(input)
}

// fieldNumber is fieldText for a whole number.
type fieldNumber struct{ graphql.NullInt }

func (n *fieldNumber) UnmarshalGraphQL(input any) error {
	if _, is := input.(notSent); is {
		return nil
	}
	return n.NullInt.UnmarshalGraphQL(input)
}
