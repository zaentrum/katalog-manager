package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/extras"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newPagesCLI runs the declared commands against a service whose extras are
// the real ones.
func newPagesCLI(t *testing.T) *libraryCLI {
	t.Helper()
	return cliOf(t, newInstanceWired(t, wiring{extras: func(st *store.Store, cfg config.Config) *extras.Service {
		return extras.New(st, cfg, processing.DefaultPolicy(), nil)
	}}))
}

// cliOf runs the commands the instance declares against it.
func cliOf(t *testing.T, in *instance) *libraryCLI {
	t.Helper()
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
	return c
}

// K.C31: of a title's pages the commands are declared whose operations are
// built, the matches (K.C8), the files, the hold and the extras, and none of
// those that wait: artwork for K.C10, subtitles for K.C15, extras sources for
// K.C17. Those that let go or remove ask first.
func TestTheCatalogDeclaresTheCommandsOfATitlesPages_K_C31(t *testing.T) {
	c := newPagesCLI(t)
	for name, asks := range map[string]bool{"matches": false, "describe": true, "files": false, "hold": false, "unhold": true, "extras": false,
		"extras add": false, "extras remove": true, "extras package": false, "extras package-all": false} {
		one, ok := c.commands[name]
		if !ok {
			t.Errorf("zae catalog %s is not declared", name)
			continue
		}
		if (one.Confirm != nil) != asks {
			t.Errorf("%s asks before it runs: %v, want %v", name, one.Confirm != nil, asks)
		}
	}
	for _, name := range []string{"artwork", "artwork use", "artwork upload", "artwork reset",
		"subtitles", "subtitles add", "subtitles remove", "extras sources"} {
		if _, ok := c.commands[name]; ok {
			t.Errorf("zae catalog %s is declared, and its operation is not built", name)
		}
	}
	// edit keeps fields one by one with K.C6; until then it and unlock stay
	for name, want := range map[string]string{"edit": "id title year tagline description", "unlock": "id"} {
		var takes []string
		for _, p := range c.commands[name].Params {
			takes = append(takes, p.Name)
		}
		if got := strings.Join(takes, " "); got != want {
			t.Errorf("%s takes %q, want %q", name, got, want)
		}
	}
}

// K.C31: files says whether the title is held, and its originals and
// versions with the states and the lines of the console's tab files; hold and
// unhold set the hold and say so.
func TestTheFilesAndTheHoldFromATerminal_K_C31(t *testing.T) {
	c := newPagesCLI(t)
	st := c.in.st
	filesView(t, st)

	bare := c.does(t, "files", given{"id": "m1"}).out
	has(t, "files of a title without a record", bare, "Hold the original: off",
		"The library keeps no record of this title's versions.")

	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, createdat,
			deletedat, lost, error, supersededby, supersededat, supersededhold) VALUES
		('s1', 'm1', 'gone.mkv', 100, 'deleted', '2026-01-01', '2026-11-12 10:00:00+00', '["surround","losslessAudio","subtitleLanguages:de"]', NULL, NULL, NULL, NULL),
		('s2', 'm1', 'old.mkv', 200, 'superseded', '2026-01-02', NULL, NULL, NULL, 's5', '2026-11-12 10:00:00+00', NULL),
		('s3', 'm1', 'waits.mkv', 300, 'superseded', '2026-01-03', NULL, NULL, NULL, 's5', '2026-11-12 10:00:00+00', 'it has more'),
		('s4', 'm1', 'stuck.mkv', 400, 'present', '2026-01-04', NULL, NULL, 'permission denied', NULL, NULL, NULL),
		('s5', 'm1', 'new.mkv', 500, 'present', '2026-01-05', NULL, NULL, NULL, NULL, NULL, NULL),
		('s6', 'm1', 'going.mkv', 600, 'retiring', '2026-01-06', NULL, NULL, NULL, NULL, NULL, NULL),
		('s7', 'm1', 'never.mkv', 700, 'removed', '2026-01-07', NULL, NULL, NULL, NULL, NULL, NULL)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, completedat, verifiedat,
			verifiedlevel, supersededat, removedat, createdat) VALUES
		('v1', 'm1', 'removed', NULL, NULL, NULL, NULL, '2026-11-10 10:00:00+00', '2026-01-01'),
		('v2', 'm1', 'superseded', NULL, NULL, NULL, '2026-11-11 10:00:00+00', NULL, '2026-01-02'),
		('v3', 'm1', 'complete', '2026-11-12', '2026-11-12 10:00:00+00', 'chain', NULL, NULL, '2026-01-03'),
		('v4', 'm1', 'building', NULL, NULL, NULL, NULL, NULL, '2026-01-04'),
		('v5', 'm1', 'taken', NULL, NULL, NULL, NULL, NULL, '2026-01-05')`)

	out := c.does(t, "files", given{"id": "m1"}).out
	has(t, "files", out, "file gone.mkv", "size 100", "state deleted",
		" 12 Nov 2026 · not in the package: surround, lossless audio, subtitles (de)",
		"state replaced", " Another file took its place on 12 Nov 2026.", "state waits for an admin", " it has more",
		"state couldn't be deleted", " permission denied", "state kept", "state being deleted", "state removed",
		"id v3", "state verified", " 12 Nov 2026 · the records only", "state being made", "state original only",
		" No package. It plays from the original.", " 11 Nov 2026", " 10 Nov 2026")
	hasNot(t, "files", out, "The library keeps no record of this title's versions.", "state held")
	// the newest version first, the oldest original first
	at := func(line string) int { return slices.Index(out, line) }
	if at("file gone.mkv") > at("file never.mkv") || at("id v5") > at("id v1") {
		t.Errorf("the order of files: %q", out)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET verifiedat = NULL, verifiedlevel = NULL WHERE id = 'v3'`)
	has(t, "files of a version not verified", c.does(t, "files", given{"id": "m1"}).out, "state not verified yet")

	// hold, then let go
	has(t, "hold", c.does(t, "hold", given{"id": "m1"}).out, "Original held")
	held := c.does(t, "files", given{"id": "m1"}).out
	has(t, "files of a held title", held, "Hold the original: on", "state held", " Not deleted while the hold is on.")
	let := c.does(t, "unhold", given{"id": "m1"})
	has(t, "the plan of unhold", let.plan, "title: A Film", "type: movie")
	has(t, "unhold", let.out, "Original not held")
	if storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold`) != 0 {
		t.Error("unhold left the hold")
	}

	// a series has the switch and its sentence
	storetest.AddItem(t, st, "s1", "series", "Pioneer One", "")
	series := c.does(t, "files", given{"id": "s1"}).out
	has(t, "files of a series", series, "Hold the original: off",
		"A series has no file of its own. Its episodes have theirs.")

	if got := c.does(t, "files", given{"id": "gone"}).out; !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("files of no title: %q", got)
	}
	if r := c.run(t, "unhold", given{"id": "gone"}); !r.stopped || !slices.Equal(r.plan, []string{"not in catalog"}) {
		t.Errorf("unhold of no title: %v %q %q", r.stopped, r.plan, r.refused)
	}
	if r := c.run(t, "hold", given{"id": "gone"}); r.refused != "unknown item: gone" {
		t.Errorf("hold of no title: %q", r.refused)
	}
}

// filesView is the view a title's files are read through.
func filesView(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, NULL::int AS sizemb FROM com_nalet_katalog_playbackassets`)
}

// K.C43: files lists the title's files on disk, and every track of each as its
// record has it.
func TestTheFilesOnDiskAndTheirTracksFromATerminal_K_C43(t *testing.T) {
	c := newPagesCLI(t)
	st := c.in.st
	filesView(t, st)
	// the library's layout, with made-up ids
	film := filepath.Join(t.TempDir(), "movies/3f/3f0c2a9e-5b41-4d7a-9c1e-8a2b4c6d0e11")
	dir := filepath.Join(film, "sources/77d04a9b-1c8e-4f62-b3a7-2e5d9c14f806")
	original := filepath.Join(film, "versions/91ab7c34-2d58-4e0f-b6a1-5c3e9f7d2a40/original.mkv")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	record := `{"streams":[{"type":"video","codec":"hevc","width":1920,"height":804,"bitDepth":10,"hdr":{"format":"sdr"}},
		{"type":"audio","codec":"aac","languageRaw":"eng","channels":6},
		{"type":"subtitle","codec":"subrip","languageRaw":"ger","purpose":"sdh"}]}`
	if err := os.WriteFile(filepath.Join(dir, "source.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recorddir)
		VALUES ('s1', 'm1', 'original.mkv', 100, 'present', $1)`, dir)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a1', 'm1', $1, 100, true, 'primary', 's1')`, original)

	out := c.does(t, "files", given{"id": "m1"}).out
	has(t, "files on disk", out, "kind original", "path "+original, "size 100", "file original",
		"track audio", "language English", "format AAC 5.1", "track subtitle", "language German", "format SRT", "note CC")
}

// K.C31: the extras are listed, taken in from the storage, packaged again and
// removed, the removal after the console's question.
func TestTheExtrasFromATerminal_K_C31(t *testing.T) {
	c := newPagesCLI(t)
	st := c.in.st

	if got := c.does(t, "extras", given{"id": "m1"}).out; !slices.Equal(got, []string{"no extras yet"}) {
		t.Errorf("extras of a title without: %q", got)
	}
	if got := c.does(t, "extras", given{"id": "gone"}).out; !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("extras of no title: %q", got)
	}

	file := filepath.Join(c.in.cfg.ExtrasRoot, "a-film", "trailer.mov")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("a trailer"), 0o644); err != nil {
		t.Fatal(err)
	}
	typed := given{"id": "m1", "path": file, "kind": "behind-the-scenes", "language": "en"}
	added := c.does(t, "extras add", typed).out
	has(t, "extras add", added, "Extra added")
	var id string
	if err := st.Pool().QueryRow(t.Context(), `SELECT id FROM com_nalet_katalog_itemextras`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	has(t, "extras add", added, "id: "+id)
	has(t, "extras add again", c.does(t, "extras add", typed).out, "This file is an extra of this title already.")
	if r := c.run(t, "extras add", given{"id": "m1", "path": file + ".none", "kind": "trailer"}); r.refused == "" {
		t.Errorf("extras add of no file: %q", r.out)
	}

	listed := c.does(t, "extras", given{"id": "m1"}).out
	has(t, "extras", listed, "id "+id, "title Behind the Scenes", "kind behind the scenes", "language en", "season —",
		"state waiting")
	hasNot(t, "extras", listed, "no extras yet")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemextras SET state = 'failed', error = 'no space', seasonnumber = 0`)
	has(t, "extras", c.does(t, "extras", given{"id": "m1"}).out, "state failed", "last error no space", "season specials")

	has(t, "extras package", c.does(t, "extras package", given{"extra": id}).out, "Extra queued to be packaged again")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemextras SET state = 'ready'`)
	has(t, "extras package-all", c.does(t, "extras package-all", given{"id": "m1"}).out, "Extra queued to be packaged again")

	removed := c.does(t, "extras remove", given{"extra": id})
	has(t, "the plan of extras remove", removed.plan, "title: Behind the Scenes", "kind: behind the scenes",
		"It stops playing at once. Its file stays where it is, and its package is deleted a day later.")
	has(t, "extras remove", removed.out, "Extra removed")
	if _, err := os.Stat(file); err != nil {
		t.Errorf("extras remove took the file: %v", err)
	}
	if got := c.does(t, "extras", given{"id": "m1"}).out; !slices.Equal(got, []string{"no extras yet"}) {
		t.Errorf("extras after remove: %q", got)
	}
	for _, gone := range []string{id, "gone"} {
		if r := c.run(t, "extras remove", given{"extra": gone}); !r.stopped || !slices.Equal(r.plan, []string{"no such extra: " + gone}) {
			t.Errorf("extras remove of %s: %v %q %q", gone, r.stopped, r.plan, r.refused)
		}
	}
}

// K.C31: a season has no original of its own and the console has no switch
// for one, so hold and unhold refuse it: neither says that anything is held
// or let go, and no episode's hold changes.
func TestASeasonIsNotHeldFromATerminal_K_C31(t *testing.T) {
	c := newPagesCLI(t)
	st := c.in.st
	storetest.AddItem(t, st, "s1", "series", "Pioneer One", "")
	storetest.AddItem(t, st, "sn", "season", "Season 1", "s1")
	storetest.AddItem(t, st, "e1", "episode", "Earthfall", "sn")
	const sentence = "A season cannot be held: it has no original of its own. Hold its series, or its episodes one by one."
	held := func() int {
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE retirehold`)
	}

	r := c.run(t, "hold", given{"id": "sn"})
	if r.refused != sentence || len(r.out) != 0 || held() != 0 {
		t.Errorf("hold of a season: refused %q, printed %q, %d held", r.refused, r.out, held())
	}
	c.does(t, "hold", given{"id": "s1"})
	before := held()
	r = c.run(t, "unhold", given{"id": "sn"})
	if !r.stopped || !slices.Contains(r.plan, sentence) || len(r.out) != 0 || held() != before {
		t.Errorf("unhold of a season: stopped %v, its plan %q, printed %q, %d held of %d", r.stopped, r.plan, r.out, held(), before)
	}
	// a zae that does not know stop asks and sends: the service refuses
	c.older = true
	if r := c.run(t, "unhold", given{"id": "sn"}); r.refused != sentence || held() != before {
		t.Errorf("unhold of a season by an older zae: refused %q, %d held of %d", r.refused, held(), before)
	}
}
