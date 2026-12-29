package main

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// waits makes one read of the command's wait, as zae does each 5 seconds: whether
// the wait ends with it, ends as failed, and what it prints then.
func (c *libraryCLI) waits(t *testing.T, name string, typed given) (ended, failed bool, out []string) {
	t.Helper()
	w := c.commands[name].Wait
	if w == nil {
		t.Fatalf("%s has no wait", name)
	}
	is, no := c.call(t, w.Read.Body, typed, nil)
	if no != "" {
		t.Fatalf("the wait of %s: %s", name, no)
	}
	ended = holds(w.Until, is)
	return ended, ended && holds(w.Failed, is), c.said(t, "the wait of "+name, w.Output, typed, is)
}

// L.C27: katalog-manager declares the commands of the moves, says what each prints,
// and what `--wait` follows.
func TestTheStoragesMoveCommands_L_C27(t *testing.T) {
	const film, series, episode = "3f0c0000-0000-4000-8000-000000000001", "5e1e0000-0000-4000-8000-000000000001", "5e1e0000-0000-4000-8000-0000000000e1"
	storage.Hook(t, storage.Hooks{OneCase: true})
	c := newLibraryCLI(t)
	for name, asks := range map[string]bool{"storages move": true, "storages end-move": true, "storages moves": false} {
		if one, ok := c.commands[name]; !ok || (one.Confirm != nil) != asks {
			t.Errorf("%s is declared: %v, and asks before it runs: %v, want %v", name, ok, one.Confirm != nil, asks)
		}
	}
	if limit, err := time.ParseDuration(c.commands["storages move"].Wait.Limit); err != nil || limit != time.Hour {
		t.Errorf("it waits %s: %v", limit, err)
	}
	st := c.in.st
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('set-layout', 'library.layout', 'v2')`)
	if err := os.MkdirAll(c.in.cfg.LibraryRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	c.does(t, "storages add", given{"volume": "archive"})
	storetest.AddItem(t, st, film, "movie", "Sintel", "")
	storetest.AddItem(t, st, series, "series", "Pioneer One", "")
	storetest.AddItem(t, st, episode, "episode", "Earthfall", series)

	has(t, "no moves", c.does(t, "storages moves", nil).out, "moves: 0")
	to := given{"id": film, "storage": "archive"}
	moved := c.does(t, "storages move", to)
	has(t, "the plan of storages move", moved.plan, "title: Sintel", "size: 0", "from: media", "to: archive")
	hasNot(t, "the plan of a movie's move", moved.plan, "episodes: 0")
	has(t, "storages move", moved.out, "Move added")
	hasNot(t, "storages move", moved.out, "nothing to change")
	has(t, "the plan of a series' move", c.does(t, "storages move", given{"id": series, "storage": "archive"}).plan, "title: Pioneer One", "episodes: 1")
	has(t, "storages moves", c.does(t, "storages moves", nil).out, "moves: 3", "title Sintel", "id "+film, "title Earthfall", "from media",
		"to archive", "state waiting", "waits for turn", "size 0", "done —", "file —")
	has(t, "a series' moves", c.does(t, "storages moves", given{"item": series, "storage": "archive", "state": "waiting"}).out, "moves: 2")
	has(t, "moves of a state", c.does(t, "storages moves", given{"state": "copying"}).out, "moves: 0")

	if ended, _, out := c.waits(t, "storages move", to); ended {
		t.Errorf("the wait ends with a move that waits: %q", out)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'copying', reason = NULL, bytes = 100, copied = 50, readback = 30 WHERE item_id = $1`, film)
	if ended, _, out := c.waits(t, "storages move", to); ended {
		t.Errorf("the wait ends with a copy: %q", out)
	} else {
		has(t, "a wait whose time is up", out, "state copying", "done 40 %", "waits for —")
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'file-gone', file = 'versions/1/original.mkv' WHERE item_id = $1`, film)
	if ended, failed, out := c.waits(t, "storages move", to); !ended || !failed {
		t.Errorf("a title that stays: ended %v, failed %v", ended, failed)
	} else {
		has(t, "a wait that failed", out, "state stays", "waits for file gone", "file versions/1/original.mkv")
	}
	has(t, "the move of a title that stays", c.does(t, "storages moves", given{"state": "stays"}).out, "file versions/1/original.mkv")

	has(t, "storages end-move", c.does(t, "storages end-move", given{"id": film}).out, "Move ended")
	if r := c.run(t, "storages end-move", given{"id": film}); r.refused != "No move of this title waits or runs." {
		t.Errorf("ended twice: %+v", r)
	}
	if ended, failed, out := c.waits(t, "storages move", to); !ended || !failed || !slices.Equal(out, []string{"state: ended"}) {
		t.Errorf("the wait for a move that was ended: ended %v, failed %v: %q", ended, failed, out)
	}
	removed := given{"id": "3f0c0000-0000-4000-8000-00000000dead", "storage": "archive"}
	if ended, failed, out := c.waits(t, "storages move", removed); !ended || !failed || !slices.Equal(out, []string{"state: removed"}) {
		t.Errorf("the wait for a title that was removed: ended %v, failed %v: %q", ended, failed, out)
	}
	home := given{"id": film, "storage": "media"}
	has(t, "a move to where it lies", c.does(t, "storages move", home).out, "nothing to change")
	if ended, failed, out := c.waits(t, "storages move", home); !ended || failed || len(out) > 0 {
		t.Errorf("a title that lies there: ended %v, failed %v: %q", ended, failed, out)
	}
	if r := c.run(t, "storages move", given{"id": film, "storage": "none"}); r.refused != "unknown storage: none" {
		t.Errorf("to a storage there is not: %+v", r)
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'failed', file = 'versions/1/original.mkv' WHERE item_id = $1`, series)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET reason = 'retry' WHERE item_id = $1`, episode)
	has(t, "a move that failed", c.does(t, "storages moves", given{"state": "stays"}).out, "waits for failed", "file versions/1/original.mkv")
	has(t, "one that is tried again", c.does(t, "storages moves", given{"state": "waiting"}).out, "waits for another try", "file —")

	// An episode on a storage of its own: what would move lies on two, and the plan names none.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ('large', 'large', false, 5, 'wait')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = 'large' WHERE id = $1`, episode)
	several := c.does(t, "storages move", given{"id": series, "storage": "archive"})
	has(t, "the plan of a series on two storages", several.plan, "title: Pioneer One", "to: archive")
	if slices.ContainsFunc(several.plan, func(line string) bool { return strings.HasPrefix(line, "from") }) {
		t.Errorf("the plan of a series on two storages names one: %q", several.plan)
	}
}
