package graph

import (
	"context"
	"slices"
	"strings"
	"text/scanner"

	graphql "github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/introspection"
	"github.com/graph-gophers/graphql-go/trace/noop"
	"github.com/graph-gophers/graphql-go/trace/tracer"
)

// A variable that is declared and not sent leaves out the field of an input
// object it stands for, by the GraphQL specification. graphql-go reads it as
// null, which empties a title's field in updateItemFields. So before an
// operation that calls it runs, such a variable gets notSent as its value; one
// the operation uses elsewhere too refuses it, as notSent means nothing there.
// An operation that does not call updateItemFields is left as it is.

// notSent is the value of a variable that was not sent. It is a struct so that
// graphql-go takes it for no text, number or list.
type notSent struct{}

// fieldsCall is the mutation whose set may leave fields out.
const fieldsCall = "updateItemFields"

// notSentVariables gives the variables that were not sent their notSent. The
// tracer is what graphql-go calls with a valid operation's variables, defaults
// filled in, before it reads them.
type notSentVariables struct{ noop.Tracer }

func (n notSentVariables) TraceQuery(ctx context.Context, query, operation string, variables map[string]any,
	declared map[string]*introspection.Type) (context.Context, tracer.QueryFinishFunc) {
	ctx, finish := n.Tracer.TraceQuery(ctx, query, operation, variables, declared)
	fields, others := variableUses(query, operation)
	unsent := slices.DeleteFunc(fields, func(name string) bool {
		_, sent := variables[name]
		return sent || declared[name] == nil
	})
	for _, name := range unsent {
		if others[name] {
			refused := &variableNotSent{name}
			return refusedContext{ctx, refused}, func(errs []*gqlerrors.QueryError) {
				for _, e := range errs {
					e.Extensions = refused.Extensions()
				}
				finish(errs)
			}
		}
	}
	for _, name := range unsent {
		variables[name] = notSent{}
	}
	return ctx, finish
}

// variableNotSent refuses an operation for the variable of that name.
type variableNotSent struct{ name string }

func (e *variableNotSent) Error() string {
	return "The variable $" + e.name + " was not sent, and is used outside the set of " + fieldsCall + " too. Nothing was changed. Send it."
}

func (e *variableNotSent) Extensions() map[string]any {
	return map[string]any{"code": "VARIABLE_NOT_SENT"}
}

// refusedContext is the context of an operation refused before it runs: one
// that is over, for why. graphql-go calls no resolver with it, and answers why
// alone.
type refusedContext struct {
	context.Context
	why error
}

func (c refusedContext) Err() error { return c.why }

func (refusedContext) Done() <-chan struct{} { return over }

var over = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// queryPart is an operation or a fragment of a query: the variables that stand
// for a field of updateItemFields' set, those used anywhere else, and the
// fragments it spreads.
type queryPart struct{ fields, others, spreads []string }

// variableUses are the variables the operation of that name uses, itself and by
// the fragments it reaches: those that stand for a field of updateItemFields'
// set, each once, and those used elsewhere. query is one graphql-go took. Its
// parser is internal to it, so the query is read here, by the tokens its parser
// reads.
func variableUses(query, operation string) (fields []string, others map[string]bool) {
	if !strings.Contains(query, fieldsCall) {
		return nil, nil
	}
	operations, fragments := queryParts(queryTokens(query))
	seen, others := map[string]bool{}, map[string]bool{}
	var add func(p *queryPart)
	add = func(p *queryPart) {
		if p == nil {
			return
		}
		fields = append(fields, p.fields...)
		for _, name := range p.others {
			others[name] = true
		}
		for _, name := range p.spreads {
			if !seen[name] {
				seen[name] = true
				add(fragments[name])
			}
		}
	}
	add(operations[operation])
	slices.Sort(fields)
	return slices.Compact(fields), others
}

// queryTokens are the tokens of a query, a string as one, as graphql-go's lexer
// reads them: with the same scanner, whose mode Init sets. Commas and comments
// are none.
func queryTokens(query string) (tokens []string) {
	var sc scanner.Scanner
	sc.Init(strings.NewReader(query))
	sc.Error = func(*scanner.Scanner, string) {}
	for t := sc.Scan(); t != scanner.EOF; t = sc.Scan() {
		switch {
		case t == '#':
			for r := sc.Next(); r != '\r' && r != '\n' && r != scanner.EOF; {
				r = sc.Next()
			}
		case t == scanner.String && sc.Peek() == '"' && len(tokens) > 0 && tokens[len(tokens)-1] == "$":
			// What describes a declared variable, between its $ and its name, is
			// the one block string of a query.
			for quotes := -1; quotes < 3; {
				switch sc.Next() {
				case '"':
					quotes++
				case scanner.EOF:
					return tokens
				default:
					quotes = 0
				}
			}
		case t == scanner.String && len(tokens) > 0 && tokens[len(tokens)-1] == "$":
		case t != ',':
			tokens = append(tokens, sc.TokenText())
		}
	}
	return tokens
}

// queryParts reads the operations and fragments of a query, by name, from its
// tokens.
func queryParts(tokens []string) (operations, fragments map[string]*queryPart) {
	operations, fragments = map[string]*queryPart{}, map[string]*queryPart{}
	at := func(i int) string {
		if i >= 0 && i < len(tokens) {
			return tokens[i]
		}
		return ""
	}
	// past is the index after the bracket that closes the one at i.
	past := func(i int) int {
		for depth := 0; i < len(tokens); i++ {
			switch tokens[i] {
			case "(", "{", "[":
				depth++
			case ")", "}", "]":
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return i
	}
	for i := 0; i < len(tokens); {
		p, name, into := &queryPart{}, "", operations
		if at(i) != "{" {
			if at(i) == "fragment" {
				into = fragments
			}
			if i++; !strings.Contains("({@", at(i)) {
				name = at(i)
				i++
			}
			if at(i) == "(" {
				i = past(i) // the variables it declares
			}
		}
		into[name] = p
		for ; i < len(tokens) && at(i) != "{"; i++ { // its directives
			if at(i) == "(" {
				end := past(i)
				p.others = append(p.others, variablesIn(tokens[i:end])...)
				i = end - 1
			}
		}
		for end := past(i); i < end; i++ {
			switch {
			case at(i) == "." && at(i-1) == "." && at(i-2) == "." && at(i+1) != "on" && !strings.Contains("{@", at(i+1)):
				p.spreads = append(p.spreads, at(i+1))
			case at(i) == "(":
				after := past(i)
				if at(i-1) == fieldsCall {
					p.readCall(tokens[i:after])
				} else {
					p.others = append(p.others, variablesIn(tokens[i:after])...)
				}
				i = after - 1
			}
		}
	}
	return operations, fragments
}

// readCall reads the arguments of a call of updateItemFields, brackets with
// them.
func (p *queryPart) readCall(args []string) {
	depth, arg := 0, ""
	for i, t := range args {
		switch t {
		case "(", "{", "[":
			depth++
		case ")", "}", "]":
			depth--
		case ":":
			if depth == 1 {
				arg = args[i-1]
			}
		case "$":
			// ( set : { field : $name
			if arg == "set" && depth == 2 && args[i-1] == ":" {
				p.fields = append(p.fields, args[i+1])
			} else {
				p.others = append(p.others, args[i+1])
			}
		}
	}
}

// variablesIn are the variables among tokens.
func variablesIn(tokens []string) (names []string) {
	for i, t := range tokens {
		if t == "$" && i+1 < len(tokens) {
			names = append(names, tokens[i+1])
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
