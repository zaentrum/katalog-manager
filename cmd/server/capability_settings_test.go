package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C30: katalog-manager declares the commands of the settings, each that
// changes something asks first, a key's value is a secret input, and nothing
// of the settings by name is declared before K.C23 is built.
func TestTheCatalogDeclaresTheSettingsCommands_K_C30(t *testing.T) {
	in := newInstance(t)
	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Commands []struct {
			Name, Role string
			Confirm    *struct{}
			Params     []struct {
				Name                         string
				Required, Positional, Secret bool
				Values                       declaredValues
			}
		}
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	asks := map[string]bool{"settings": false, "settings add": true, "settings set": true, "settings remove": true,
		"keys set": true, "keys clear": true}
	inputs := map[string]string{"settings": "", "settings add": "<key> <value> type description",
		"settings set": "<id> <value> type description", "settings remove": "<id>", "keys set": "<key> value(secret)",
		"keys clear": "<key>"}
	seen := map[string]bool{}
	for _, c := range d.Commands {
		if c.Name == "settings reset" {
			t.Error("settings reset is declared, and K.C23 is not built")
		}
		want, ours := asks[c.Name]
		if !ours {
			continue
		}
		seen[c.Name] = true
		if c.Role != "admin" || (c.Confirm != nil) != want {
			t.Errorf("%s is %q's and asks %v", c.Name, c.Role, c.Confirm != nil)
		}
		var takes []string
		for _, p := range c.Params {
			s := p.Name
			if p.Positional {
				s = "<" + s + ">"
			}
			if p.Secret {
				s += "(secret)"
				if !p.Required || p.Positional {
					t.Errorf("%s: the secret %s is required %v, positional %v", c.Name, p.Name, p.Required, p.Positional)
				}
			}
			takes = append(takes, s)
			if strings.HasPrefix(c.Name, "keys ") && p.Name == "key" {
				var keys []string
				for k := range p.Values {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				if !slices.Equal(keys, []string{"fanart.api_key", "fanart.client_key", "omdb.api_key", "tmdb.api_key"}) {
					t.Errorf("%s takes the keys %v", c.Name, keys)
				}
			}
		}
		if got := strings.Join(takes, " "); got != inputs[c.Name] {
			t.Errorf("%s takes %q, want %q", c.Name, got, inputs[c.Name])
		}
	}
	for name := range asks {
		if !seen[name] {
			t.Errorf("zae catalog %s is not declared", name)
		}
	}
}

// K.C30: each command of the settings runs against the service, changes what
// it says and prints what its answer holds; a key's value is never printed.
func TestTheSettingsCommandsDoWhatTheySay_K_C30(t *testing.T) {
	c := newLibraryCLI(t)
	st := c.in.st
	rows := func(where string) int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_settings WHERE `+where)
	}
	never := func(what string, r libraryRun, value string) {
		t.Helper()
		if said := strings.Join(append(slices.Clone(r.plan), r.out...), "\n") + r.refused; strings.Contains(said, value) {
			t.Errorf("%s says the key's value: %s", what, said)
		}
	}

	// nothing stored: every key is not set
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_settings`)
	empty := c.does(t, "settings", nil).out
	has(t, "settings", empty, "tmdb.api_key: not set", "omdb.api_key: not set", "fanart.api_key: not set",
		"fanart.client_key: not set", "no settings.")

	// add
	added := c.does(t, "settings add", given{"key": "extras.scan", "value": "off", "type": "string", "description": "a switch"}).out
	has(t, "settings add", added, "created")
	if rows(`key = 'extras.scan' AND valuetext = 'off' AND description = 'a switch'`) != 1 {
		t.Fatal("settings add stored nothing")
	}
	var id string
	if err := st.Pool().QueryRow(t.Context(), `SELECT id FROM com_nalet_katalog_settings WHERE key = 'extras.scan'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	has(t, "settings add", added, "id: "+id)
	// without a type and a description
	c.does(t, "settings add", given{"key": "a.list", "value": "en,de"})
	if rows(`key = 'a.list' AND valuetype = 'string' AND description IS NULL`) != 1 {
		t.Error("settings add without options")
	}
	// a secret's key is refused in the server's words, its value not said
	refused := c.run(t, "settings add", given{"key": "tmdb.api_key", "value": "typed-in-the-open"})
	if !strings.Contains(refused.refused, "tmdb.api_key is a secret setting") || rows(`key = 'tmdb.api_key'`) != 0 {
		t.Errorf("settings add of a key: %q", refused.refused)
	}

	// keys set: asked of the service it is for, stored, never said
	set := c.does(t, "keys set", given{"key": "tmdb.api_key", "value": "kept-to-itself"})
	has(t, "keys set", set.out, "set")
	never("keys set", set, "kept-to-itself")
	if rows(`key = 'tmdb.api_key' AND valuetext = 'kept-to-itself'`) != 1 {
		t.Error("keys set stored nothing")
	}
	unchecked := c.does(t, "keys set", given{"key": "tmdb.api_key", "value": uncheckedToken})
	has(t, "keys set unchecked", unchecked.out, "set", "could not check the token with TMDB (HTTP 503): it is saved all the same")
	no := c.run(t, "keys set", given{"key": "tmdb.api_key", "value": refusedToken})
	if !strings.Contains(no.refused, "nothing was saved") {
		t.Errorf("keys set of a refused key: %q", no.refused)
	}
	never("keys set refused", no, refusedToken)

	// the list: the keys, and every stored setting, a key's without its value
	listed := c.does(t, "settings", nil).out
	has(t, "settings", listed, "tmdb.api_key: set", "omdb.api_key: not set", "fanart.api_key: not set",
		"fanart.client_key: not set", "id "+id, "key extras.scan", "value off", "type string", "description a switch",
		"key tmdb.api_key", "value —")
	hasNot(t, "settings", listed, "tmdb.api_key: not set", "no settings.", "value "+uncheckedToken)

	// set: the plan shows the stored setting, the call changes what is given
	changed := c.does(t, "settings set", given{"id": id, "value": "on"})
	has(t, "the plan of settings set", changed.plan, "key: extras.scan", "value: off", "type: string", "description: a switch")
	has(t, "settings set", changed.out, "saved")
	if rows(`key = 'extras.scan' AND valuetext = 'on' AND valuetype = 'string' AND description = 'a switch'`) != 1 {
		t.Error("settings set changed more or less than the value")
	}
	c.does(t, "settings set", given{"id": id, "value": "on", "type": "bool", "description": "another"})
	if rows(`key = 'extras.scan' AND valuetype = 'bool' AND description = 'another'`) != 1 {
		t.Error("settings set --type --description")
	}
	for _, name := range []string{"settings set", "settings remove"} {
		typed := given{"id": "gone"}
		if name == "settings set" {
			typed["value"] = "x"
		}
		if r := c.run(t, name, typed); !r.stopped || !slices.Equal(r.plan, []string{"no such setting: gone"}) {
			t.Errorf("%s of no setting: stopped %v, %q %q", name, r.stopped, r.plan, r.refused)
		}
	}

	// remove: the console's question, "delete <key>"
	removed := c.does(t, "settings remove", given{"id": id})
	has(t, "the plan of settings remove", removed.plan, "delete extras.scan", "value: on")
	has(t, "settings remove", removed.out, "deleted")
	if rows(`key = 'extras.scan'`) != 0 || rows(`key = 'a.list'`) != 1 {
		t.Error("settings remove removed another or nothing")
	}

	// keys clear: the console's question, "clear <key>"; nothing where it is
	// not set
	cleared := c.does(t, "keys clear", given{"key": "tmdb.api_key"})
	has(t, "the plan of keys clear", cleared.plan, "clear tmdb.api_key")
	has(t, "keys clear", cleared.out, "cleared")
	if rows(`key = 'tmdb.api_key'`) != 0 {
		t.Error("keys clear left the key")
	}
	if r := c.run(t, "keys clear", given{"key": "tmdb.api_key"}); !r.stopped || !slices.Equal(r.plan, []string{"tmdb.api_key: not set"}) {
		t.Errorf("keys clear of a key not set: stopped %v, %q", r.stopped, r.plan)
	}
}
