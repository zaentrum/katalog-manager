package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// zae catalog leftovers lists what the API lists, and leftovers remove says
// what it would delete, deletes what is removable and says so.
func TestTheLeftoversFromATerminal(t *testing.T) {
	var packages string
	in := newInstanceWired(t, wiring{
		actions: func(st *store.Store, cfg config.Config) titleActions {
			packages = cfg.PackagesRoot
			return itemactions.New(st, cfg, processing.New(st.Pool()), nil)
		},
	})
	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d struct {
		Base     string
		Commands []libraryCommand
	}
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &d) != nil {
		t.Fatalf("the descriptor: %d %s", code, raw)
	}
	c := &libraryCLI{in: in, base: d.Base, admin: in.iss.Admin(t), commands: map[string]libraryCommand{}}
	for _, one := range d.Commands {
		c.commands[one.Name] = one
	}

	const gone = "b1b1b1b1-0000-4000-8000-000000000001"
	storetest.AddItem(t, in.st, gone, "movie", "A Lost Film", "")
	// removed with its packages asked: an older handoff of it is a leftover
	if _, err := in.st.DeleteItems(context.Background(), []string{gone}, store.Deletion{By: "test", Packages: true}); err != nil {
		t.Fatal(err)
	}
	handoff := filepath.Join(packages, "_inbox", gone)
	file := filepath.Join(handoff, "prepared.mkv")
	if err := os.MkdirAll(handoff, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("an encode"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{file, handoff} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	list := c.does(t, "leftovers", nil).out
	has(t, "leftovers", list, "leftovers: 1", "id "+gone, "title A Lost Film", "kind handoff", "state removable", "path "+handoff)
	api, no := c.call(t, &declaredBody{Query: `{ leftovers { total rows { titleId kind path sizeBytes state } } }`, Result: "leftovers"}, nil, nil)
	if no != "" {
		t.Fatal(no)
	}
	want := `{"rows":[{"kind":"HANDOFF","path":"` + handoff + `","sizeBytes":9,"state":"REMOVABLE","titleId":"` + gone + `"}],"total":1}`
	if b, _ := json.Marshal(api); string(b) != want {
		t.Errorf("the API lists %s, want %s", b, want)
	}

	// a folder the title's package could lie in, that cannot be read
	shut := filepath.Join(packages, "shows", gone[:2])
	if err := os.MkdirAll(shut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })

	removed := c.does(t, "leftovers remove", given{"id": gone})
	has(t, "the plan of leftovers remove", removed.plan, "title A Lost Film", "kind handoff", "state removable", "path "+handoff,
		"goes for good: the folders that are removable. this cannot be undone.")
	has(t, "leftovers remove", removed.out, "removed: 1", shut)
	if _, err := os.Stat(handoff); !os.IsNotExist(err) {
		t.Errorf("the handoff is there still: %v", err)
	}

	again := c.run(t, "leftovers remove", given{"id": gone})
	if !again.stopped {
		t.Errorf("leftovers remove of none is not stopped: %+v", again)
	}
	has(t, "the plan of leftovers remove of none", again.plan, "no leftovers: "+gone)
}
