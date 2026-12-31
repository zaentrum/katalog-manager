package main

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
	"github.com/zaentrum/katalog-manager/internal/tmdb"
)

// matcher describes titles by hand as the service does, and finds what it is
// told to; asked is how it was last asked.
type matcher struct {
	*tmdb.Service
	found []graph.MatchCandidate
	asked string
}

func (m *matcher) MatchCandidates(_ context.Context, id, words string, year *int) ([]graph.MatchCandidate, error) {
	m.asked = fmt.Sprintf("%s %q", id, words)
	if year != nil {
		m.asked += fmt.Sprintf(" %d", *year)
	}
	return m.found, nil
}

func newMatchesCLI(t *testing.T) (*libraryCLI, *matcher) {
	t.Helper()
	m := &matcher{}
	in := newInstanceWired(t, wiring{matches: func(st *store.Store, cfg config.Config) graph.Matcher {
		m.Service = tmdb.New(st, cfg, processing.New(st.Pool()), nil, nil)
		return m
	}})
	return cliOf(t, in), m
}

// K.C8: zae catalog matches prints the titles to choose among, best first, and
// passes the words and the year on.
func TestKC8TheMatchesFromATerminal(t *testing.T) {
	c, m := newMatchesCLI(t)
	if got := c.does(t, "matches", given{"id": "m1"}).out; !slices.Equal(got, []string{"nothing found"}) {
		t.Errorf("matches of none: %q", got)
	}
	year, minutes := 2020, 100
	storetest.AddItem(t, c.in.st, "m2", "movie", "Another", "")
	m.found = []graph.MatchCandidate{
		{TmdbID: 20, Title: "A Film", OriginalTitle: "Een Film", Year: &year, Minutes: &minutes, Description: "About it", InLibrary: []string{"m2"}},
		{TmdbID: 10, Title: "A Film Again"}}
	want := []string{"tmdb id 20", "title A Film", "original title Een Film", "year 2020", "minutes 100", "in library 1", "description About it",
		"tmdb id 10", "title A Film Again", "original title —", "year —", "minutes —", "in library 0", "description —"}
	if got := c.does(t, "matches", given{"id": "m1", "title": "Words", "year": 1999}).out; !slices.Equal(got, want) {
		t.Errorf("matches: %q, want %q", got, want)
	}
	if m.asked != `m1 "Words" 1999` {
		t.Errorf("it asked %s", m.asked)
	}
}

// K.C8: zae catalog describe says what goes and asks; --on=false gives the
// title back. An episode, a season and no title at all stop at the plan.
func TestKC8DescribeFromATerminal(t *testing.T) {
	c, _ := newMatchesCLI(t)
	st := c.in.st
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', 'm1', 'tmdb', '7')`)
	// Matched again once its plan was read, it keeps that match.
	c.between = func() {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '8' WHERE item_id = 'm1'`)
	}
	if r := c.run(t, "describe", given{"id": "m1", "on": true}); r.refused != "m1 changed since you looked: its match, the answer to it or its file is another one now. Nothing was changed." {
		t.Errorf("matched again meanwhile: %q %q", r.refused, r.out)
	}
	r := c.does(t, "describe", given{"id": "m1", "on": true})
	has(t, "the plan", r.plan, "title: A Film", "match: matched", "its match goes, with all the match gave it", "enrichment leaves it from now on")
	if !slices.Equal(r.out, []string{"described by hand"}) {
		t.Errorf("describe: %q", r.out)
	}
	r = c.does(t, "describe", given{"id": "m1", "on": false})
	has(t, "the plan of --on=false", r.plan, "match: described by hand", "enrichment looks for its match again")
	hasNot(t, "the plan of --on=false", r.plan, "enrichment leaves it from now on", "its match goes, with all the match gave it")
	if !slices.Equal(r.out, []string{"not described by hand"}) {
		t.Errorf("describe --on=false: %q", r.out)
	}
	r = c.does(t, "describe", given{"id": "m1", "on": true})
	hasNot(t, "the plan of one without a match", r.plan, "its match goes, with all the match gave it")

	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "n1", "season", "Season 1", "s1")
	storetest.AddItem(t, st, "e1", "episode", "An Episode", "s1")
	for _, id := range []string{"n1", "e1", "nobody"} {
		if r := c.run(t, "describe", given{"id": id, "on": true}); !r.stopped {
			t.Errorf("describe of %s is not stopped: %q %q", id, r.plan, r.refused)
		}
	}
	c.older = true
	for id, want := range map[string]string{"nobody": "there is no item nobody",
		"e1": "e1 is no movie and no series: an episode is matched and described with its series"} {
		if r := c.run(t, "describe", given{"id": id, "on": true}); r.refused != want {
			t.Errorf("describe of %s: %q, want %q", id, r.refused, want)
		}
	}
}
