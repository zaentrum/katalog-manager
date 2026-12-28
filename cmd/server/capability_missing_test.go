package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C42: katalog-manager declares missing and missing csv in its descriptor,
// and series, series csv and title say how many episodes are missing. Each
// command runs against the service as wired.
func TestK_C42_MissingEpisodesFromATerminal(t *testing.T) {
	in := newInstance(t)
	admin := in.iss.Admin(t)

	code, raw := in.get(t, "/.well-known/zaentrum-capability-v2.json", "")
	var d declared
	var more declaredTitles
	var full struct {
		Commands []struct {
			Name   string
			Output *shownPart
		}
	}
	for _, into := range []any{&d, &more, &full} {
		if code != http.StatusOK || json.Unmarshal([]byte(raw), into) != nil {
			t.Fatalf("the descriptor: %d %s", code, raw)
		}
	}
	commands := map[string]declaredCommand{}
	for _, c := range d.Commands {
		commands[c.Name] = c
	}
	out := map[string]*shownPart{}
	for _, c := range full.Commands {
		out[c.Name] = c.Output
	}
	for name, method := range map[string]string{"missing": "POST", "missing csv": "GET"} {
		c, ok := commands[name]
		if !ok || c.Role != "admin" || c.Method != method || c.Confirm != nil {
			t.Fatalf("zae catalog %s: %+v", name, c)
		}
	}
	if c := commands["missing csv"]; c.Path != "/gaps.csv" || c.Output == nil || !c.Output.File {
		t.Errorf("zae catalog missing csv: %+v", c)
	}
	inputs := map[string]string{}
	for _, c := range more.Commands {
		var s []string
		for _, p := range c.Params {
			s = append(s, p.Name)
		}
		inputs[c.Name] = strings.Join(s, " ")
		if c.Name == "missing" {
			if p := c.Page; p == nil || p.Size != "first" || p.Cursor != "after" || p.Next != "nextCursor" ||
				p.Total != "" || p.Default != 50 || p.Max != 200 {
				t.Errorf("missing is paged %+v", p)
			}
		}
	}
	for name, want := range map[string]string{
		"missing":     "search library series sort descending first after",
		"missing csv": "search library series sort descending",
	} {
		if inputs[name] != want {
			t.Errorf("%s takes %q, want %q", name, inputs[name], want)
		}
	}
	// word is what zae sends for a word typed.
	word := func(name, param, typed string) string {
		t.Helper()
		for _, p := range commands[name].Params {
			if v, ok := p.Values[typed]; ok && p.Name == param {
				return v
			}
		}
		t.Errorf("%s: %s takes no %q", name, param, typed)
		return typed
	}

	// Pellam Bay lacks two episodes, Ostrow Harbour none; Meadow is not
	// matched.
	storetest.StatusView(t, in.st)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat, parent_id,
		seasonnumber, episodenumber) VALUES
		('p', 'series', 'Pellam Bay', '2026-01-01', now(), NULL, NULL, NULL),
		('p1', 'episode', 'Arrival', '2026-01-02', now(), 'p', 1, 1),
		('o', 'series', 'Ostrow Harbour', '2026-01-03', now(), NULL, NULL, NULL),
		('o1', 'episode', 'Quay', '2026-01-04', now(), 'o', 1, 1),
		('m', 'series', 'Meadow', '2026-01-05', now(), NULL, NULL, NULL)`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x-p', 'p', 'tmdb', '20'), ('x-o', 'o', 'tmdb', '21')`)
	for series, l := range map[string]struct {
		tmdb     string
		episodes []store.ListedEpisode
	}{
		"p": {"20", []store.ListedEpisode{{Season: 1, Episode: 1, Title: "Arrival", AirDate: "2021-03-01"},
			{Season: 1, Episode: 2, Title: "Ebb", AirDate: "2021-03-08"}, {Season: 1, Episode: 3, AirDate: "2021-03-15"}}},
		"o": {"21", []store.ListedEpisode{{Season: 1, Episode: 1, Title: "Quay", AirDate: "2021-03-01"}}},
	} {
		if err := in.st.SaveEpisodeList(context.Background(), series, l.tmdb, false, l.episodes, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	run := func(name string, given map[string]any) any {
		t.Helper()
		return in.run(t, d.Base, admin, commands[name].Body, commands[name].given(given), nil)
	}
	shown := func(name string, given map[string]any) []string {
		t.Helper()
		return printed(t, name, out[name], run(name, given))
	}

	got := shown("missing", map[string]any{"first": 50})
	has(t, "missing", got, "missing: 2", "series unknown: 1", "series id p", "series Pellam Bay", "season 1",
		"episode 3", "title —", "aired 2021-03-15", "episode 2", "title Ebb", "aired 2021-03-08")
	if i, j := slices.Index(got, "episode 3"), slices.Index(got, "episode 2"); i > j {
		t.Errorf("missing, the newest first: %q", got)
	}
	// Every filter and order, as typed: the episodes' numbers in order.
	numbers := func(given map[string]any) string {
		t.Helper()
		given["first"] = 50
		var out []string
		rows, _ := member(run("missing", given), "rows")
		list, _ := rows.([]any)
		for _, row := range list {
			b, _ := json.Marshal(row.(map[string]any)["episodeNumber"])
			out = append(out, string(b))
		}
		return strings.Join(out, " ")
	}
	for typed, c := range map[string]struct {
		given map[string]any
		want  string
	}{
		"(none)":             {map[string]any{}, "3 2"},
		"--descending=false": {map[string]any{"descending": false}, "2 3"},
		"--sort series":      {map[string]any{"sort": word("missing", "sort", "series")}, "2 3"},
		"--sort aired":       {map[string]any{"sort": word("missing", "sort", "aired")}, "3 2"},
		"--search ebb":       {map[string]any{"search": "ebb"}, "2"},
		"--series o":         {map[string]any{"series": "o"}, ""},
		"--library shows":    {map[string]any{"library": "shows"}, "3 2"},
	} {
		if got := numbers(c.given); got != c.want {
			t.Errorf("missing %s: %q, want %q", typed, got, c.want)
		}
	}

	// missing csv, at the address zae makes of the declared path and the inputs.
	code, body := in.get(t, d.Base+commands["missing csv"].Path+"?sort="+word("missing csv", "sort", "series"), admin)
	if code != http.StatusOK || !strings.HasPrefix(body, "series,season,episode,title,aired,library,series_id\r\n") ||
		strings.Count(body, "\r\n") != 3 {
		t.Errorf("missing csv: %d %q", code, body)
	}

	// series: the number, its filter and its order.
	listed := shown("series", map[string]any{"first": 50, "sort": word("series", "sort", "gaps")})
	has(t, "series", listed, "missing 2", "missing 0", "missing —")
	if i, j := slices.Index(listed, "id p"), slices.Index(listed, "id o"); i < 0 || j < i {
		t.Errorf("series --sort gaps: %q", listed)
	}
	for typed, want := range map[string]string{"some": "p", "none": "o", "unknown": "m"} {
		rows, _ := member(run("series", map[string]any{"first": 50, "gaps": word("series", "gaps", typed)}), "rows")
		var ids []string
		list, _ := rows.([]any)
		for _, row := range list {
			ids = append(ids, row.(map[string]any)["id"].(string))
		}
		if strings.Join(ids, " ") != want {
			t.Errorf("series --gaps %s: %v, want %s", typed, ids, want)
		}
	}
	code, body = in.get(t, d.Base+commands["series csv"].Path+"&gaps="+word("series csv", "gaps", "some"), admin)
	if code != http.StatusOK || !strings.Contains(body, ",missing_episodes\r\n") || !strings.HasSuffix(body, ",p,2\r\n") ||
		strings.Count(body, "\r\n") != 2 {
		t.Errorf("series csv --gaps some: %d %q", code, body)
	}

	// title: a series' number and its episode list, the day it was read or why
	// there is no number.
	pellam := shown("title", map[string]any{"id": "p"})
	has(t, "title of a series with gaps", pellam, "missing: 2")
	if !slices.ContainsFunc(pellam, func(line string) bool { return strings.HasPrefix(line, "episode list: 2") }) {
		t.Errorf("title of a series read: %q", pellam)
	}
	meadow := shown("title", map[string]any{"id": "m"})
	has(t, "title of a series not matched", meadow, "missing: —", "episode list: not matched")
	for _, line := range shown("title", map[string]any{"id": "p1"}) {
		if strings.HasPrefix(line, "missing: ") || strings.HasPrefix(line, "episode list: ") {
			t.Errorf("an episode prints %q", line)
		}
	}
}
