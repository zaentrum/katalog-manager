package main

import (
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Issue 92: where a secret setting is refused, the message names the command
// of zae that does what was asked, or says that there is none, names no
// GraphQL mutation and holds no value.
func TestASecretSettingsRefusalNamesTheCommand_Issue92(t *testing.T) {
	c := newLibraryCLI(t)
	st := c.in.st
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_settings`)
	refused := func(name string, typed given, want string) {
		t.Helper()
		if r := c.run(t, name, typed); r.refused != want {
			t.Errorf("%s %v: %q, want %q", name, typed["key"], r.refused, want)
		}
	}

	for _, key := range []string{"tmdb.api_key", "omdb.api_key", "fanart.api_key", "fanart.client_key"} {
		want := key + " is a secret setting: set it with zae catalog keys set " + key +
			", clear it with zae catalog keys clear " + key
		refused("settings add", given{"key": " " + key + " ", "value": "not-a-real-key"}, strings.Replace(want, key, " "+key+" ", 1))
		// the commands it names take the key
		c.does(t, "keys set", given{"key": key, "value": "not-a-real-key"})
		var id string
		if err := st.Pool().QueryRow(t.Context(), `SELECT id FROM com_nalet_katalog_settings WHERE key = $1`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		refused("settings set", given{"id": id, "value": "another-fake-key"}, want)
		refused("keys set", given{"key": key, "value": "  "},
			key+": a blank value is not set; clear the key with zae catalog keys clear "+key)
		c.does(t, "keys clear", given{"key": key})
	}

	// a key that names a credential and is none of the four: zae sets none
	refused("settings add", given{"key": "smtp.password", "value": "not-a-real-password"},
		"smtp.password is a secret setting, and zae has no command that sets it: zae catalog keys set takes only "+
			"tmdb.api_key, omdb.api_key, fanart.api_key and fanart.client_key")
}
