package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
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
	if r := c.run(t, "storages add", given{"volume": "archive"}); r.refused != storage.Refuse(storage.RefusedLayoutLegacy).Message {
		t.Errorf("a second storage with the layout legacy: %+v", r)
	}
}

// A volume is made a storage, gets the new titles, and is taken out again, all
// from the command line.
func TestTheStoragesCommandsWithTwoStorages_L_C28(t *testing.T) {
	storage.Hook(t, storage.Hooks{OneCase: true})
	c := newLibraryCLI(t)
	storetest.Exec(t, c.in.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('set-layout', 'library.layout', 'v2')`)
	if err := os.MkdirAll(c.in.cfg.LibraryRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	added := c.does(t, "storages add", given{"volume": "archive", "leaveFree": 2}).out
	has(t, "storages add", added, "Storage added", "name: archive", "new titles: no", "leaves free: 2", "when full: wait")
	if r := c.run(t, "storages add", given{"volume": "archive"}); r.refused != storage.Refuse(storage.RefusedInUse).Message {
		t.Errorf("a storage made a second time: %+v", r)
	}
	set := c.does(t, "storages set", given{"name": "archive", "newTitles": true, "whenFull": "media"})
	has(t, "the plan of storages set", set.plan, "name: archive")
	has(t, "storages set", set.out, "new titles: yes", "when full: media")
	c.does(t, "storages set", given{"name": "media", "newTitles": true})
	c.does(t, "storages remove", given{"name": "archive"})
	has(t, "storages", c.does(t, "storages", nil).out, "name media", "new titles —", "state —")
	if _, err := os.Stat(filepath.Join(c.in.cfg.LibraryVolumes["archive"], storage.MarkFile)); !os.IsNotExist(err) {
		t.Errorf("the mark of a storage taken out: %v", err)
	}
}
