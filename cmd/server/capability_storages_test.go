package main

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// L.C28: katalog-manager declares the commands of the storages, and each that
// changes something asks.
func TestTheCatalogDeclaresTheStoragesCommands_L_C28(t *testing.T) {
	c := newLibraryCLI(t)
	for name, asks := range map[string]bool{"storages": false, "storages add": true, "storages set": true, "storages remove": true} {
		one, ok := c.commands[name]
		if !ok {
			t.Errorf("zae catalog %s is not declared", name)
			continue
		}
		if (one.Confirm != nil) != asks {
			t.Errorf("%s asks before it runs: %v, want %v", name, one.Confirm != nil, asks)
		}
	}
}

// With one storage it is shown with its room and its titles alone, and nothing
// is set of it.
func TestTheStoragesCommandsWithOneStorage_L_C28(t *testing.T) {
	c := newLibraryCLI(t)
	has(t, "storages", c.does(t, "storages", nil).out, "name media", "titles 1", "new titles —", "state —", "leaves free —", "when full —")
	if r := c.run(t, "storages set", given{"name": "archive", "newTitles": true}); !r.stopped {
		t.Errorf("a storage there is not is set: %+v", r)
	} else {
		has(t, "the plan of storages set", r.plan, "unknown storage: archive")
	}
	if r := c.run(t, "storages remove", given{"name": "archive"}); !r.stopped {
		t.Errorf("a storage there is not is removed: %+v", r)
	}
	if r := c.run(t, "storages remove", given{"name": "media"}); r.refused == "" {
		t.Errorf("the one storage is removed: %+v", r)
	}
	if r := c.run(t, "storages add", given{"volume": "archive"}); r.refused != storage.Refuse(storage.RefusedUnavailable).Message {
		t.Errorf("a second storage: %+v", r)
	}
}
