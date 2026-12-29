package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
)

// request is a GraphQL request as a pass's call has to be: an object of a
// document and its variables, and nothing else, no name twice.
type request struct {
	document  string
	variables map[string]any
}

func parseRequest(body []byte) (request, error) {
	v, err := strictJSON(body)
	if err != nil {
		return request{}, err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return request{}, errors.New("the body is no object")
	}
	var out request
	for k, v := range obj {
		switch k {
		case "query":
			if out.document, ok = v.(string); !ok {
				return request{}, errors.New("the query is no text")
			}
		case "variables":
			if out.variables, ok = v.(map[string]any); !ok {
				return request{}, errors.New("the variables are no object")
			}
		default:
			return request{}, fmt.Errorf("the body holds %q", k)
		}
	}
	return out, nil
}

// strictJSON is the one JSON value b holds, its numbers as they are written,
// refused where an object names a key twice or something follows the value.
func strictJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var value func(depth int) (any, error)
	value = func(depth int) (any, error) {
		if depth > 32 {
			return nil, errors.New("too deep")
		}
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t {
		case json.Delim('{'):
			obj := map[string]any{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				name, ok := k.(string)
				if !ok {
					return nil, errors.New("a key is no text")
				}
				if _, twice := obj[name]; twice {
					return nil, fmt.Errorf("%q twice", name)
				}
				if obj[name], err = value(depth + 1); err != nil {
					return nil, err
				}
			}
			_, err := dec.Token()
			return obj, err
		case json.Delim('['):
			list := []any{}
			for dec.More() {
				v, err := value(depth + 1)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err := dec.Token()
			return list, err
		}
		return t, nil
	}
	v, err := value(0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows the value")
	}
	return v, nil
}

// match is the call of command name that req is, posted by method to uri: its
// own, its plan's or its wait's. uri is the path and query as the service received them.
func (c *Commands) match(name, method, uri string, req request) (call, error) {
	o, ok := c.open[name]
	if !ok {
		return call{}, fmt.Errorf("%q is not open to automations", name)
	}
	if method != http.MethodPost || !slices.Contains(endpoints, uri) {
		return call{}, fmt.Errorf("%s %s is not where %q is called", method, uri, name)
	}
	why := errors.New("the document is not the command's")
	for _, d := range append([]call{o.call}, o.reads...) {
		if d.document != req.document {
			continue
		}
		if err := d.holds(req.variables); err != nil {
			why = err
			continue
		}
		return d, nil
	}
	return call{}, why
}

// holds reports why variables are not what the declared call sends.
func (d call) holds(variables map[string]any) error {
	return d.object(d.variables, variables)
}

func (d call) object(declared, sent map[string]any) error {
	for k := range sent {
		if _, ok := declared[k]; !ok {
			return fmt.Errorf("a variable %q the command does not send", k)
		}
	}
	for k, want := range declared {
		got, there := sent[k]
		if err := d.value(k, want, got, there); err != nil {
			return err
		}
	}
	return nil
}

// value holds one variable to what the declared body has there: an input's
// value, a value of the plan's answer, or what is written there.
func (d call) value(key string, want, got any, there bool) error {
	if s, ok := want.(string); ok && len(s) > 2 && s[0] == '{' && s[len(s)-1] == '}' {
		name := s[1 : len(s)-1]
		if strings.HasPrefix(name, "plan.") {
			switch got.(type) {
			case string, json.Number, bool:
				return nil
			}
			return fmt.Errorf("%s: no value of the plan's answer", key)
		}
		if p, ok := d.params[name]; ok {
			if !there {
				if p.Required {
					return fmt.Errorf("%s: missing", name)
				}
				return nil
			}
			return d.input(p, got)
		}
	}
	if !there {
		// An object that holds only inputs that are not given may be left out.
		return fmt.Errorf("%s: missing", key)
	}
	if obj, ok := want.(map[string]any); ok {
		sent, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: no object", key)
		}
		return d.object(obj, sent)
	}
	switch want.(type) {
	case string, json.Number, bool, nil:
		if want == got {
			return nil
		}
	}
	return fmt.Errorf("%s: not what the command sends", key)
}

// input holds a value to its input's type and words. An empty text or list is
// no value: left out by mistake, a filter would mean everything.
func (d call) input(p param, got any) error {
	word := func(v any) error {
		s, ok := v.(string)
		if !ok || s == "" {
			return fmt.Errorf("%s: no text", p.Name)
		}
		if words, ok := d.values[p.Name]; ok && !slices.Contains(words, s) {
			return fmt.Errorf("%s: not one of its values", p.Name)
		}
		return nil
	}
	switch p.Type {
	case "", "string":
		return word(got)
	case "int":
		n, ok := got.(json.Number)
		if i, err := n.Int64(); !ok || err != nil || i < math.MinInt32 || i > math.MaxInt32 {
			return fmt.Errorf("%s: no whole number", p.Name)
		}
		return nil
	case "bool":
		if _, ok := got.(bool); !ok {
			return fmt.Errorf("%s: neither true nor false", p.Name)
		}
		return nil
	case "list":
		list, ok := got.([]any)
		if !ok || len(list) == 0 {
			return fmt.Errorf("%s: no list", p.Name)
		}
		for _, v := range list {
			if err := word(v); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("%s: an input of a type no automation sends", p.Name)
}
