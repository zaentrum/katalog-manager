package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// newAnswersCLI runs the declared commands on a catalog whose movie m1 is matched,
// with the service's own removal.
func newAnswersCLI(t *testing.T) *libraryCLI {
	t.Helper()
	in := newInstanceWired(t, wiring{actions: func(st *store.Store, cfg config.Config) titleActions {
		return itemactions.New(st, cfg, processing.New(st.Pool()), nil)
	}})
	storetest.Exec(t, in.st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, (sizebytes / 1048576)::int AS sizemb
		FROM com_nalet_katalog_playbackassets`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', 'm1', 'tmdb', '7')`)
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_items SET year = 1999 WHERE id = 'm1'`)
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_matches SET matchedat = '2026-01-02 03:04:05+00', matchminutes = 100, searchyear = 1990, searched = true WHERE item_id = 'm1'`)
	factstest.On(t, in.st)
	return cliOf(t, in)
}

// K.C53: zae catalog check-match shows one title's check, its match and its last
// answer.
func TestKC53CheckMatchFromATerminal(t *testing.T) {
	c := newAnswersCLI(t)
	got := c.does(t, "check-match", given{"id": "m1"}).out
	has(t, "check-match", got, "title: A Film", "year: 1999", "matched by: enrichment", "matched at: 2026-01-02T03:04:05Z", "movie length: 100",
		"year searched: 1990", "answer: —")
	hasNot(t, "check-match", got, "name: differs", "match: not matched")
	if err := c.in.st.AnswerMatch(t.Context(), "m1", 1, store.AnswerPart); err != nil {
		t.Fatal(err)
	}
	got = c.does(t, "check-match", given{"id": "m1"}).out
	has(t, "check-match of one answered", got, "answer: file is a part")
	if !slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "answered at: 20") }) {
		t.Errorf("it does not say when: %q", got)
	}
	storetest.AddItem(t, c.in.st, "m2", "movie", "Another", "")
	got = c.does(t, "check-match", given{"id": "m2"}).out
	if !slices.Equal(got, []string{"title: Another", "match: not matched"}) {
		t.Errorf("without a match: %q", got)
	}
	if got := c.does(t, "check-match", given{"id": "nobody"}).out; !slices.Equal(got, []string{"not in catalog"}) {
		t.Errorf("no title: %q", got)
	}
}

// K.C53: zae catalog remove --file-wrong names what will be missing before it
// asks, and sends the revision its plan read: with another match by then nothing
// goes. Without the option it says nothing of it.
func TestKC53RemoveFileWrongFromATerminal(t *testing.T) {
	c := newAnswersCLI(t)
	wrongs := func() int { return len(factstest.Of(factstest.FileWrong, factstest.Send(t, c.in.st))) }
	there := func() bool {
		return storetest.Count(t, c.in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'm1'`) == 1
	}
	c.between = func() {
		storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '8' WHERE item_id = 'm1'`)
	}
	r := c.run(t, "remove", given{"id": "m1", "files": false, "fileWrong": true})
	if !strings.Contains(r.refused, "m1 was matched again since you looked") || !there() || wrongs() != 0 {
		t.Errorf("matched again meanwhile: refused %q, there %v", r.refused, there())
	}
	has(t, "the plan", r.plan, "title: A Film", "year: 1999")

	storetest.AddItem(t, c.in.st, "m2", "movie", "Another", "")
	if r := c.run(t, "remove", given{"id": "m2", "files": false, "fileWrong": true}); !strings.HasPrefix(r.refused, "m2 has no match") {
		t.Errorf("one without a match: %q", r.refused)
	}
	r = c.does(t, "remove", given{"id": "m2", "files": false, "fileWrong": false})
	hasNot(t, "the plan without --file-wrong", r.plan, "title: Another")

	r = c.does(t, "remove", given{"id": "m1", "files": false, "fileWrong": true})
	has(t, "remove", r.out, "deleted")
	if there() || wrongs() != 1 {
		t.Error("it is not removed, or not told once")
	}

	// An episode's by its numbers.
	storetest.AddItem(t, c.in.st, "s1", "series", "A Show", "")
	storetest.AddItem(t, c.in.st, "e1", "episode", "One", "s1")
	storetest.Exec(t, c.in.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2 WHERE id = 'e1'`)
	storetest.Exec(t, c.in.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('xs', 's1', 'tmdb', '9')`)
	r = c.does(t, "remove", given{"id": "e1", "files": false, "fileWrong": true})
	has(t, "the plan of an episode", r.plan, "title: One", "season: 1", "episode: 2")
	if wrongs() != 1 {
		t.Error("the episode is not told once")
	}
}

// K.C50: who opens no more than the read commands is told nothing new: an
// automation's pass for a command that removes or matches is none that is open.
func TestKC50NoPassAnswersAMatch(t *testing.T) {
	in := wireAutomated(t)
	for command, body := range map[string]string{
		"check-match": `{"query":"mutation { answerMatch(id: \"m1\", revision: 0, answer: RIGHT) { revision } }"}`,
		"checks":      `{"query":"mutation { answerMatch(id: \"m1\", revision: 0, answer: RIGHT) { revision } }"}`,
		"match":       `{"query":"mutation { identify(id: \"m1\", tmdbId: 7, revision: 0, fileWrong: true) { status } }"}`,
		"remove":      `{"query":"mutation { deleteItem(id: \"m1\", revision: 0, fileWrong: true) { deleted } }"}`,
	} {
		if code, answer := in.automation(t, command, "POST", "/api/manage/query", body); code < 400 {
			t.Errorf("a pass for %s: %d %s", command, code, answer)
		}
	}
	if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'm1'`); n != 1 {
		t.Error("the title is gone")
	}
}
