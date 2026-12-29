package main

import (
	"os"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// L.C31: the finished titles of a storage go to another by `storages set`, which says
// before it how many they are and whether they fit, and `storages` and `storages moves`
// say what is still to go.
func TestTheFinishedTitlesOnTheCommandLine_L_C31(t *testing.T) {
	const film = "3f0c0000-0000-4000-8000-000000000001"
	storage.Hook(t, storage.Hooks{OneCase: true, Room: func(string) (int64, int64, error) { return 1000, 500, nil }})
	c := newLibraryCLI(t)
	has(t, "one storage", c.does(t, "storages", nil).out, "finished titles —", "to go —", "not moved —")
	st := c.in.st
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('set-layout', 'library.layout', 'v2')`)
	if err := os.MkdirAll(c.in.cfg.LibraryRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	c.does(t, "storages add", given{"volume": "archive"})
	storetest.AddItem(t, st, film, "movie", "Sintel", "")
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id <> $1`, film)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recordedat)
		VALUES ('s', $1, 'x.mkv', 600, 'present', now())`, film)

	plain := c.does(t, "storages set", given{"name": "media", "leaveFree": 2})
	has(t, "a plan of another field", plain.plan, "finished titles: stay")
	hasNot(t, "a plan of another field", plain.plan, "fits: no", "fits: yes", "to: archive")
	set := c.does(t, "storages set", given{"name": "media", "finishedTo": "archive"})
	has(t, "the plan", set.plan, "to: archive", "titles: 1", "size: 600", "free: 500", "fits: no")
	has(t, "storages set", set.out, "finished titles: archive")
	has(t, "storages", c.does(t, "storages", nil).out, "finished titles archive", "to go 1", "not moved 0")
	has(t, "what is to go", c.does(t, "storages moves", given{"state": "to-go"}).out, "moves: 1", "title Sintel", "from media", "to archive",
		"state to go", "waits for —")
	has(t, "the moves", c.does(t, "storages moves", nil).out, "moves: 0")

	const chain = "The storage “media” passes its finished titles on to “archive”."
	if r := c.run(t, "storages set", given{"name": "archive", "finishedTo": "media"}); r.refused != chain {
		t.Errorf("a chain: %+v", r)
	}
	if r := c.run(t, "storages move", given{"id": film, "storage": "media"}); r.refused != chain {
		t.Errorf("a move to it: %+v", r)
	}
	back := c.does(t, "storages set", given{"name": "media", "finishedTo": "stay"})
	hasNot(t, "the plan of stay", back.plan, "fits: no", "fits: yes")
	has(t, "set back", back.out, "finished titles: stay")
}
