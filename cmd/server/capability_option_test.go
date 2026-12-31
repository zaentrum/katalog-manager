package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// edit without an option would lock a title's fields as they stand, and match
// without one would drop its match: both say that they need one, so zae
// refuses the line. Every other command that changes something and takes an
// option means something without it, or changes nothing then.
func TestACommandThatNeedsAnOptionSaysSo_K_C32(t *testing.T) {
	in := newInstance(t)
	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Commands []struct {
			Name        string
			NeedsOption *bool
			Params      []struct{ Required bool }
			Body        *struct{ Query string }
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	bare := []string{
		"remove",               // the title; --files takes its files too
		"describe",             // by hand; --on=false no more
		"rules check",          // every title
		"rework matching",      // every title of the rules
		"retry all",            // every failed step
		"collections add",      // its name is given
		"collections set",      // changes nothing, and says so
		"libraries add",        // its name and kind are given
		"libraries set",        // changes nothing, and says so
		"libraries remove",     // a library that is empty
		"libraries add-folder", // the folder is given
		"scan",                 // every library
		"settings add",         // the key and value are given
		"settings set",         // the value is given
		"extras add",           // the file and its kind are given
		"storages add",         // the volume is given
		"storages set",         // changes nothing, and says so
	}
	var need, mean []string
	for _, c := range d.Commands {
		if c.NeedsOption != nil {
			if !*c.NeedsOption {
				t.Errorf("%s says that it needs no option", c.Name)
			}
			need = append(need, c.Name)
			continue
		}
		option := slices.ContainsFunc(c.Params, func(p struct{ Required bool }) bool { return !p.Required })
		if option && c.Body != nil && strings.HasPrefix(c.Body.Query, "mutation") {
			mean = append(mean, c.Name)
		}
	}
	slices.Sort(need)
	if want := []string{"edit", "match"}; !slices.Equal(need, want) {
		t.Errorf("an option is needed by %q, want %q", need, want)
	}
	slices.Sort(mean)
	slices.Sort(bare)
	if !slices.Equal(mean, bare) {
		t.Errorf("run without an option: %q, want %q; does a new one change something then?", mean, bare)
	}
}
