package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// refusal makes a declared operation as zae makes it, and answers the message
// of the server's refusal, "" for none.
func (in *instance) refusal(t *testing.T, base, token string, b *declaredBody, given map[string]any, plan any) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": b.Query, "variables": variables(b, given, plan)})
	req, err := http.NewRequest(http.MethodPost, in.url+base+"/query", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var a struct{ Errors []struct{ Message string } }
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if len(a.Errors) == 0 {
		return ""
	}
	return a.Errors[0].Message
}

// zae catalog title remove says, before it asks, how many episodes and files
// go and which titles' only copy goes, sends the number of episodes back, and
// says afterwards what went, what stayed and why.
func TestTheCatalogsRemoveCommandSaysWhatGoesForGood_K_C28(t *testing.T) {
	var media, packages string
	in := newInstanceWired(t, wiring{
		actions: func(st *store.Store, cfg config.Config) titleActions {
			media, packages = cfg.NFSRoot, cfg.PackagesRoot
			return itemactions.New(st, cfg, processing.New(st.Pool()), nil)
		},
	})
	admin := in.iss.Admin(t)
	// a file recorded outside every known folder would keep each file
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'src-m1'`, filepath.Join(media, "a-film.mkv"))

	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d declared
	var more declaredTitles
	var full struct {
		Commands []struct {
			Name    string
			Output  *shownPart
			Confirm *struct {
				Plan *struct {
					Body   *declaredBody
					Output *shownPart
				}
			}
		}
	}
	for _, into := range []any{&d, &more, &full} {
		if code != http.StatusOK || json.Unmarshal([]byte(raw), into) != nil {
			t.Fatalf("the descriptor: %d %s", code, raw)
		}
	}
	var command declaredCommand
	for _, c := range d.Commands {
		if c.Name == "remove" {
			command = c
		}
	}
	var output, planOutput *shownPart
	var planBody *declaredBody
	for _, c := range full.Commands {
		if c.Name == "remove" {
			output, planBody, planOutput = c.Output, c.Confirm.Plan.Body, c.Confirm.Plan.Output
		}
	}
	// zae asks, and with --files has the title typed, which the plan reads
	var typed string
	for _, c := range more.Commands {
		if c.Name != "remove" {
			continue
		}
		if f := c.Confirm; f == nil || f.Type == nil || f.TypeWhen != "files" {
			t.Fatalf("remove asks %+v", f)
		}
		typed = c.Confirm.Type.Plan
	}

	planOf := func(id string) any {
		t.Helper()
		return in.run(t, d.Base, admin, planBody, map[string]any{"id": id}, nil)
	}
	plan := func(id string) []string {
		t.Helper()
		return printed(t, "the plan of remove", planOutput, planOf(id))
	}
	remove := func(id string, files bool, read any) []string {
		t.Helper()
		v := in.run(t, d.Base, admin, command.Body, map[string]any{"id": id, "files": files}, read)
		return printed(t, "remove", output, v)
	}

	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	row := func(asset, item, path, kind string) {
		t.Helper()
		storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
			VALUES ($1, $2, $3, $4 = 'primary', $4)`, asset, item, path, kind)
	}
	original := func(id string) string {
		t.Helper()
		p := write(filepath.Join(media, id, id+".mkv"))
		row("a-"+id, id, p, "primary")
		return p
	}
	packaged := func(id string) string {
		t.Helper()
		p := write(filepath.Join(packages, "items", id, "manifest.json"))
		row("p-"+id, id, p, "packaged")
		return p
	}
	episode := func(id, title, series string, number int) {
		t.Helper()
		storetest.AddItem(t, in.st, id, "episode", title, series)
		storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = $2 WHERE id = $1`, id, number)
	}

	// The view of a title's files the platform's chart makes, which the plan's
	// item reads.
	storetest.Exec(t, in.st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, (sizebytes / 1048576)::int AS sizemb
		FROM com_nalet_katalog_playbackassets`)

	// A series: an episode with its original and a package, one whose
	// original is gone, its package the only copy, and one with a file.
	storetest.AddItem(t, in.st, "s1", "series", "Pioneer One", "")
	episode("e1", "Earthfall", "s1", 1)
	episode("e2", "The Man From Mars", "s1", 2)
	original("e1")
	packaged("e1")
	onlyCopy := packaged("e2")

	before := planOf("s1")
	shown := printed(t, "the plan of remove", planOutput, before)
	has(t, "the plan of remove", shown,
		"removes “Pioneer One” from the catalog — including ALL of its episodes. this cannot be undone.",
		"episodes: 2", "seasons: 0", "media files: 1", "packages: 2",
		"without --files: left on disk, the next scan re-imports this item")
	if !slices.ContainsFunc(shown, func(l string) bool { return strings.Contains(l, "The Man From Mars") }) ||
		slices.ContainsFunc(shown, func(l string) bool { return strings.Contains(l, "Earthfall") }) {
		t.Errorf("the plan names the titles whose only copy goes, and those alone: %q", shown)
	}
	for _, l := range shown {
		if strings.Contains(l, "regenerable") || strings.HasPrefix(l, "refused") {
			t.Errorf("the plan says %q", l)
		}
	}
	if title, _ := member(before, typed); title != "Pioneer One" {
		t.Errorf("what --files has typed: %q is %v", typed, title)
	}

	// An episode added after the plan was shown: nothing is removed.
	episode("e3", "Another", "s1", 3)
	said := in.refusal(t, d.Base, admin, command.Body, map[string]any{"id": "s1", "files": true}, before)
	if !strings.Contains(said, "3 episodes now, not the 2 expected") {
		t.Errorf("a removal of more episodes than shown: %q", said)
	}
	if _, err := os.Stat(onlyCopy); err != nil ||
		storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id IN ('s1', 'e1', 'e2', 'e3')`) != 4 {
		t.Fatalf("the refused removal removed something: %v", err)
	}

	// What holds it up is said before it asks.
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES ('st-e3', 'e3', 'package', 'in_progress')`)
	busy := plan("s1")
	if !slices.ContainsFunc(busy, func(l string) bool {
		return strings.HasPrefix(l, "refused: nothing was removed: ") && strings.Contains(l, "its package is running")
	}) {
		t.Errorf("the plan of a removal refused: %q", busy)
	}
	storetest.Exec(t, in.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE id = 'st-e3'`)

	// The series and its files: what went, and whose only copy.
	done := remove("s1", true, planOf("s1"))
	has(t, "remove --files", done, "deleted", "items removed: 4", "media files removed: 1", "packages removed: 2")
	if !slices.ContainsFunc(done, func(l string) bool { return strings.Contains(l, "The Man From Mars") }) {
		t.Errorf("remove does not name the only copy that went: %q", done)
	}

	// A film whose file another title has too: it stays, and why.
	storetest.AddItem(t, in.st, "f1", "movie", "Sintel", "")
	storetest.AddItem(t, in.st, "f2", "movie", "Sintel again", "")
	shared := original("f1")
	row("a-f2", "f2", shared, "primary")
	kept := plan("f1")
	has(t, "the plan of a film", kept, "media files: 0", "packages: 0", "without --files: left on disk")
	hasNot(t, "the plan of a film", kept, "episodes: 0", "seasons: 0")
	why := func(l string) bool { return strings.Contains(l, shared) && strings.Contains(l, "item f2 too") }
	if !slices.ContainsFunc(kept, why) {
		t.Errorf("the plan does not say what stays and why: %q", kept)
	}
	answered := remove("f1", true, planOf("f1"))
	if !slices.ContainsFunc(answered, why) {
		t.Errorf("remove does not say what stayed and why: %q", answered)
	}

	// An episode another's file covers stays when the holder goes.
	storetest.AddItem(t, in.st, "s2", "series", "A Coastal Show", "")
	episode("h1", "Part One", "s2", 1)
	episode("h2", "Part Two", "s2", 2)
	original("h1")
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_items SET coveredby = 'h1' WHERE id = 'h2'`)
	holder := plan("h1")
	if !slices.ContainsFunc(holder, func(l string) bool { return strings.Contains(l, "Part Two") }) {
		t.Errorf("the plan does not name the episode left without a file: %q", holder)
	}
	left := remove("h1", false, planOf("h1"))
	has(t, "remove of a holder", left, "deleted", "files: left on disk")
	if !slices.Contains(left, "h2") {
		t.Errorf("remove does not name the episode left without a file: %q", left)
	}

	// A title that is not there is refused before anything is asked.
	if said := in.refusal(t, d.Base, admin, planBody, map[string]any{"id": "gone"}, nil); !strings.Contains(said, "gone") {
		t.Errorf("the plan of no title: %q", said)
	}
}
