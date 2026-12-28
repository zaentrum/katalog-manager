package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C36: katalog-manager declares series, series csv and episodes in its
// descriptor, titles and titles csv take a view, and titles and title say the
// title's status, title a series' numbers and an episode's series and the
// episodes before and after. Each command runs against the service as wired.
func TestK_C36_SeriesAndEpisodesFromATerminal(t *testing.T) {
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
	for name, method := range map[string]string{"series": "POST", "series csv": "GET", "episodes": "POST"} {
		c, ok := commands[name]
		if !ok || c.Role != "admin" || c.Method != method || c.Confirm != nil {
			t.Fatalf("zae catalog %s: %+v", name, c)
		}
	}
	inputs := map[string]string{}
	for _, c := range more.Commands {
		var s []string
		for _, p := range c.Params {
			if p.Positional {
				s = append(s, "<"+p.Name+">")
			} else {
				s = append(s, p.Name)
			}
		}
		inputs[c.Name] = strings.Join(s, " ")
		if c.Name == "series" {
			if p := c.Page; p == nil || p.Size != "first" || p.Cursor != "after" || p.Next != "nextCursor" ||
				p.Total != "" || p.Default != 50 || p.Max != 200 {
				t.Errorf("series is paged %+v", p)
			}
		}
		// --offset is typed, so no page fills it
		if c.Name == "episodes" && c.Page != nil {
			t.Errorf("episodes is paged %+v", c.Page)
		}
	}
	for name, want := range map[string]string{
		"series":     "search genre year library match missing gaps sort descending first after",
		"series csv": "search genre year library match missing gaps sort descending",
		"episodes":   "<series> offset",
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

	// Two series beside the instance's film: s1 with a season of two episodes,
	// one of them without its file, and a special; s2 with no episode.
	storetest.StatusView(t, in.st)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat, parent_id,
		seasonnumber, episodenumber, durationms, year) VALUES
		('s1', 'series', 'Lantern', '2026-01-01', now(), NULL, NULL, NULL, NULL, 2010),
		('sn1', 'season', 'Season 1', '2026-01-02', now(), 's1', 1, NULL, NULL, NULL),
		('e1', 'episode', 'First light', '2026-01-03', now(), 'sn1', 1, 1, 3240000, NULL),
		('e2', 'episode', 'Winter', '2026-01-04', now(), 'sn1', 1, 2, 2640000, NULL),
		('e0', 'episode', 'Behind the trees', '2026-01-05', now(), 's1', 0, 1, NULL, NULL),
		('s2', 'series', 'Meadow', '2026-01-06', now(), NULL, NULL, NULL, NULL, 2015)`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, sizebytes,
		isprimary, kind) VALUES ('p-e1', 'e1', '/p/e1', 'hvc1.2', 2000, false, 'packaged')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince)
		VALUES ('a-e2', 'e2', '/o/e2', true, now())`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES ('e1p', 'e1', 'package', 'done'), ('e2p', 'e2', 'package', 'done'), ('e0p', 'e0', 'package', 'done')`)

	run := func(name string, given map[string]any) any {
		t.Helper()
		return in.run(t, d.Base, admin, commands[name].Body, commands[name].given(given), nil)
	}
	shown := func(name string, given map[string]any) []string {
		t.Helper()
		return printed(t, name, out[name], run(name, given))
	}
	ids := func(name, list string, given map[string]any) []string {
		t.Helper()
		rows, _ := member(run(name, given), list)
		var ids []string
		for _, row := range rows.([]any) {
			ids = append(ids, row.(map[string]any)["id"].(string))
		}
		return ids
	}

	// series: the columns, the status of a series with a file gone.
	listed := shown("series", map[string]any{"first": 50, "search": "lantern"})
	has(t, "series", listed, "series: 1", "id s1", "title Lantern", "year 2010", "seasons 1", "episodes 3", "ready 1",
		"files gone 1", "size 2000", "status files gone")
	has(t, "series", shown("series", map[string]any{"first": 50, "search": "Meadow"}), "episodes 0", "size —",
		"status waiting", "match not matched")
	// every filter and order of series, as typed
	for typed, c := range map[string]struct {
		given map[string]any
		want  []string
	}{
		"(none)":                          {map[string]any{}, []string{"s2", "s1"}},
		"--search winter (an episode's)":  {map[string]any{"search": "winter"}, []string{"s1"}},
		"--year 2015":                     {map[string]any{"year": 2015}, []string{"s2"}},
		"--missing":                       {map[string]any{"missing": true}, []string{"s1"}},
		"--missing=false":                 {map[string]any{"missing": false}, []string{"s2"}},
		"--match not-matched":             {map[string]any{"match": word("series", "match", "not-matched")}, []string{"s2", "s1"}},
		"--genre none":                    {map[string]any{"genre": "none"}, nil},
		"--library shows":                 {map[string]any{"library": "shows"}, []string{"s2", "s1"}},
		"--sort episodes":                 {map[string]any{"sort": word("series", "sort", "episodes")}, []string{"s1", "s2"}},
		"--sort episodes, ascending":      {map[string]any{"sort": word("series", "sort", "episodes"), "descending": false}, []string{"s2", "s1"}},
		"--sort seasons":                  {map[string]any{"sort": word("series", "sort", "seasons")}, []string{"s1", "s2"}},
		"--sort ready-episodes":           {map[string]any{"sort": word("series", "sort", "ready-episodes")}, []string{"s1", "s2"}},
		"--sort gone-episodes":            {map[string]any{"sort": word("series", "sort", "gone-episodes")}, []string{"s1", "s2"}},
		"--sort episodes-size, ascending": {map[string]any{"sort": word("series", "sort", "episodes-size"), "descending": false}, []string{"s1", "s2"}},
		"--sort title":                    {map[string]any{"sort": word("series", "sort", "title")}, []string{"s1", "s2"}},
		"--sort year":                     {map[string]any{"sort": word("series", "sort", "year")}, []string{"s2", "s1"}},
		"--sort added, the oldest first":  {map[string]any{"sort": word("series", "sort", "added"), "descending": false}, []string{"s1", "s2"}},
	} {
		c.given["first"] = 50
		if got := ids("series", "rows", c.given); !slices.Equal(got, c.want) {
			t.Errorf("series %s: %v, want %v", typed, got, c.want)
		}
	}

	// titles: the views, and the title's status with and without one.
	movies := map[string]any{"first": 50, "view": word("titles", "view", "movies")}
	if got := ids("titles", "rows", movies); !slices.Equal(got, []string{"m1"}) {
		t.Errorf("titles --view movies: %v", got)
	}
	other := map[string]any{"first": 50, "view": word("titles", "view", "other")}
	if got := ids("titles", "rows", other); len(got) != 0 {
		t.Errorf("titles --view other: %v", got)
	}
	has(t, "titles", shown("titles", map[string]any{"first": 50, "type": "episode"}), "status done", "status file gone")

	// series csv and titles csv, at the address zae makes of the declared path
	// and the inputs given.
	csv := func(name, query, header string, rows int) {
		t.Helper()
		path := commands[name].Path
		if strings.Contains(path, "?") {
			path += "&" + query
		} else {
			path += "?" + query
		}
		code, body := in.get(t, d.Base+path, admin)
		lines := strings.Split(strings.TrimRight(body, "\r\n"), "\n")
		if code != http.StatusOK || strings.TrimRight(lines[0], "\r") != header || len(lines) != rows+1 {
			t.Errorf("%s?%s: %d, %q", name, query, code, body)
		}
	}
	csv("series csv", "sort="+word("series csv", "sort", "episodes"),
		"title,year,library,match,seasons,episodes,ready,files_gone,size_bytes,status,added,id,missing_episodes", 2)
	csv("series csv", "missing=true",
		"title,year,library,match,seasons,episodes,ready,files_gone,size_bytes,status,added,id,missing_episodes", 1)
	csv("titles csv", "view="+word("titles csv", "view", "movies"),
		"title,year,library,match,has_original,original_bytes,package_bytes,packaged,status,added,id", 1)
	csv("titles csv", "view="+word("titles csv", "view", "other"),
		"title,type,year,library,match,has_original,original_bytes,package_bytes,packaged,status,added,id", 0)

	// episodes: the newest first, from an offset, with how many there are.
	eps := shown("episodes", map[string]any{"series": "s1"})
	has(t, "episodes", eps, "episodes: 3", "id e0", "season specials", "episode 1", "length (min) —", "id e1",
		"season 1", "length (min) 54", "status done", "status file gone", "title Winter")
	if got := ids("episodes", "episodes", map[string]any{"series": "s1"}); !slices.Equal(got, []string{"e0", "e2", "e1"}) {
		t.Errorf("episodes s1: %v", got)
	}
	if got := ids("episodes", "episodes", map[string]any{"series": "s1", "offset": 2}); !slices.Equal(got, []string{"e1"}) {
		t.Errorf("episodes s1 --offset 2: %v", got)
	}
	has(t, "episodes of nothing", shown("episodes", map[string]any{"series": "nothing"}), "not in catalog")

	// title: a series' numbers, an episode's series and neighbours, neither for
	// a film.
	series := shown("title", map[string]any{"id": "s1"})
	has(t, "title of a series", series, "status: files gone", "seasons: 1", "episodes: 3", "ready: 1", "files gone: 1",
		"size: 2000")
	hasNot(t, "title of a series", series, "status: file gone")
	middle := shown("title", map[string]any{"id": "e2"})
	has(t, "title of an episode", middle, "status: file gone", "series: Lantern, s1",
		"previous episode: First light, e1", "next episode: Behind the trees, e0")
	hasNot(t, "title of an episode", middle, "seasons: 1", "episodes: —")
	first := shown("title", map[string]any{"id": "e1"})
	has(t, "title of the first episode", first, "status: done", "series: Lantern, s1", "next episode: Winter, e2")
	for _, line := range first {
		if strings.HasPrefix(line, "previous episode") {
			t.Errorf("the first episode has one before it: %q", first)
		}
	}
	film := shown("title", map[string]any{"id": "m1"})
	for _, line := range film {
		if strings.HasPrefix(line, "series: ") || strings.HasPrefix(line, "seasons: ") || strings.HasPrefix(line, "next ") {
			t.Errorf("a film prints %q: %q", line, film)
		}
	}
}
