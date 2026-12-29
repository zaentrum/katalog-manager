// Package automation is how this service takes a call an automation makes
// (changes R.C31 and R.C32 of the specification): which of the declared
// commands an automation may call, the pass it calls them with, and the key
// that has a call made twice act once. Where something is in doubt, the
// command stays closed and the call is refused.
package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/zaentrum/katalog-manager/internal/querylimit"
)

// endpoints are where a command's GraphQL operation is posted: the declared
// path, as it is and behind the service's base.
var endpoints = []string{"/query", "/api/manage/query"}

// graphqlAliases are the endpoint's other names, which a person's key is
// kept at too.
var graphqlAliases = []string{"/graphql", "/api/manage/graphql"}

// What the descriptor says, as far as it matters here.
type descriptor struct {
	Service  string    `json:"service"`
	Commands []command `json:"commands"`
}

type command struct {
	Name       string          `json:"name"`
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Automation bool            `json:"automation"`
	Key        bool            `json:"key"`
	Params     []param         `json:"params"`
	Body       json.RawMessage `json:"body"`
	Confirm    *struct {
		Plan json.RawMessage `json:"plan"`
	} `json:"confirm"`
	Wait json.RawMessage `json:"wait"`
}

type param struct {
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Required bool            `json:"required"`
	Values   json.RawMessage `json:"values"`
}

// Commands are the service's declared commands as an automation and a key
// see them.
type Commands struct {
	service string
	// open are the commands an automation may call, by name.
	open map[string]*openCommand
	// keyed are the calls whose key is kept: those of the commands that
	// declare one.
	keyed []call
	// Refused are the commands that say automation and stay closed all the
	// same, each with why.
	Refused map[string]string
}

type openCommand struct {
	name string
	// call is the command's own, reads its plan's and its wait's.
	call  call
	reads []call
}

// call is one declared GraphQL operation.
type call struct {
	// name is the command's.
	name      string
	document  string
	variables map[string]any
	params    map[string]param
	values    map[string][]string
	reads     bool
	fields    []string
}

// Open lists the commands an automation may call, sorted.
func (c *Commands) Open() []string {
	out := make([]string, 0, len(c.open))
	for n := range c.open {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Load reads a descriptor. A command is open to automations only where it
// says automation, its call is one GraphQL operation at the endpoint, it
// says key where that operation is no query, and its plan and what its wait
// reads are queries.
func Load(raw []byte) (*Commands, error) {
	var d descriptor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("the descriptor: %w", err)
	}
	if d.Service == "" {
		return nil, errors.New("the descriptor names no service")
	}
	c := &Commands{service: d.Service, open: map[string]*openCommand{}, Refused: map[string]string{}}
	for _, cmd := range d.Commands {
		own, err := callOf(cmd, cmd.Method, cmd.Path, cmd.Body)
		if err == nil && cmd.Key && !own.reads {
			c.keyed = append(c.keyed, own)
		}
		if !cmd.Automation {
			continue
		}
		refuse := func(why string) { c.Refused[cmd.Name] = why }
		switch {
		case err != nil:
			refuse(err.Error())
			continue
		case !own.reads && !cmd.Key:
			refuse("changes something and says no key")
			continue
		}
		o := &openCommand{name: cmd.Name, call: own}
		var reads []json.RawMessage
		if cmd.Confirm != nil && len(cmd.Confirm.Plan) > 0 {
			reads = append(reads, cmd.Confirm.Plan)
		}
		if len(cmd.Wait) > 0 {
			var wait struct {
				Read json.RawMessage `json:"read"`
			}
			if json.Unmarshal(cmd.Wait, &wait) != nil {
				refuse("not a read")
				continue
			}
			reads = append(reads, wait.Read)
		}
		all := true
		for _, raw := range reads {
			read, ok := readOf(cmd, raw)
			o.reads, all = append(o.reads, read), all && ok
		}
		if !all {
			refuse("not a read")
			continue
		}
		c.open[cmd.Name] = o
	}
	return c, nil
}

// readOf is the call of a plan, or of a wait's read, of the command: false where
// it is none, or changes something.
func readOf(cmd command, raw json.RawMessage) (call, bool) {
	var read struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		As     string          `json:"as"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &read); err != nil || read.As != "" {
		return call{}, false
	}
	// One that names neither is the command's own route.
	if read.Method == "" {
		read.Method = cmd.Method
	}
	if read.Path == "" {
		read.Path = cmd.Path
	}
	is, err := callOf(cmd, read.Method, read.Path, read.Body)
	return is, err == nil && is.reads
}

// callOf is a declared call as it is matched: one GraphQL operation posted to
// the endpoint.
func callOf(cmd command, method, path string, body json.RawMessage) (call, error) {
	if method != http.MethodPost || path != endpoints[0] {
		return call{}, errors.New("no GraphQL operation at the endpoint")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return call{}, errors.New("no GraphQL operation at the endpoint")
	}
	for k := range obj {
		if k != "query" && k != "variables" && k != "result" {
			return call{}, errors.New("a body beside the operation")
		}
	}
	out := call{name: cmd.Name, params: map[string]param{}, values: map[string][]string{}}
	if json.Unmarshal(obj["query"], &out.document) != nil || out.document == "" {
		return call{}, errors.New("no document")
	}
	if v, ok := obj["variables"]; ok {
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		if dec.Decode(&out.variables) != nil {
			return call{}, errors.New("its variables are no object")
		}
	}
	op, err := only(out.document)
	if err != nil {
		return call{}, err
	}
	out.reads = op.Kind == "query"
	kind := map[string]string{"query": "Query.", "mutation": "Mutation."}[op.Kind]
	for _, f := range op.Fields {
		out.fields = append(out.fields, kind+f)
	}
	for _, p := range cmd.Params {
		out.params[p.Name] = p
		if len(p.Values) == 0 {
			continue
		}
		var list []string
		if json.Unmarshal(p.Values, &list) != nil {
			var words map[string]string
			if json.Unmarshal(p.Values, &words) != nil {
				return call{}, fmt.Errorf("the values of %s", p.Name)
			}
			for _, v := range words {
				list = append(list, v)
			}
		}
		out.values[p.Name] = list
	}
	return out, nil
}

// only is the one operation of a document that holds one, a query or a
// mutation.
func only(document string) (querylimit.Operation, error) {
	ops, err := querylimit.Operations(document)
	if err != nil {
		return querylimit.Operation{}, err
	}
	if len(ops) != 1 || (ops[0].Kind != "query" && ops[0].Kind != "mutation") || len(ops[0].Fields) == 0 {
		return querylimit.Operation{}, errors.New("not one query or one mutation")
	}
	return ops[0], nil
}

// Reads reports whether a request reads, judged by the request itself and by
// nothing that declares it: a GET, or a GraphQL document whose one operation
// is a query. Every other request changes something.
func Reads(method, document string) bool {
	if method == http.MethodGet {
		return document == ""
	}
	op, err := only(document)
	return err == nil && op.Kind == "query"
}

// keyedCall reports whether a person's request to the endpoint is the call of
// a command whose key is kept, by its document, and names the command.
func (c *Commands) keyedCall(method, uri, document string) (string, bool) {
	if method != http.MethodPost || !(slices.Contains(endpoints, uri) || slices.Contains(graphqlAliases, uri)) {
		return "", false
	}
	i := slices.IndexFunc(c.keyed, func(d call) bool { return d.document == document })
	if i < 0 {
		return "", false
	}
	return c.keyed[i].name, true
}
