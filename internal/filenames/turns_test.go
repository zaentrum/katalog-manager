package filenames

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// logged is what was logged while do ran.
func logged(t *testing.T, do func()) string {
	t.Helper()
	var said bytes.Buffer
	before := log.Writer()
	log.SetOutput(&said)
	defer log.SetOutput(before)
	do()
	return said.String()
}

// A claim looks at as many titles as it did before names were known; those whose
// file has none come on top of that for who asks for names, and take nobody's turn.
func TestL_C38_TheTurnsOfAClaim(t *testing.T) {
	asked, err := Asked(context.Background(), two)
	if err != nil {
		t.Fatal(err)
	}
	lacking.Clear()
	named := context.WithValue(context.Background(), naming{}, of(asked))
	// "o3" is a title without a name, "g3" one with one
	titles := func(run string, all ...string) (paths []string) {
		for i, one := range all {
			paths = append(paths, fmt.Sprintf("%s-%s%d", run, one, i))
		}
		return paths
	}
	odd, good := strings.Split(strings.Repeat("o", 20), ""), strings.Split(strings.Repeat("g", 20), "")
	for name, c := range map[string]struct {
		ctx           context.Context
		all           []string
		seen, lacking int
		first         string // the first that is looked at and not passed over
		lists         []int
	}{
		"all with a name":            {named, titles("a", good...), 8, 0, "a-g0", []int{8}},
		"many without one in front":  {named, titles("b", append(slices.Clone(odd), good...)...), 8, 20, "b-g20", []int{8, 16, 32}},
		"none with one":              {named, titles("c", odd...), 0, 20, "", []int{8, 16, 32}},
		"fewer than are looked at":   {named, titles("d", "g", "o", "g"), 2, 1, "d-g0", []int{8}},
		"a worker of before":         {context.Background(), titles("e", append(slices.Clone(odd), good...)...), 8, 0, "e-o0", []int{8}},
		"no title":                   {named, nil, 0, 0, "", []int{8}},
		"without one behind the end": {named, titles("f", append(slices.Clone(good[:8]), odd...)...), 8, 0, "f-g0", []int{8}},
	} {
		t.Run(name, func(t *testing.T) {
			var lists []int
			turns := NewTurns(8, func(one string) string { return one }, func(limit int) ([]string, error) {
				lists = append(lists, limit)
				return c.all[:min(limit, len(c.all))], nil
			})
			var looked []string
			run := func() {
				for one := range turns.All() {
					path := "/srv/a/" + one + ".mkv"
					if strings.Contains(one, "-o") {
						path = "/srv/a/" + one + "\uFFFD.mkv"
					}
					if !turns.Lacks(c.ctx, one, path) {
						looked = append(looked, one)
					}
				}
			}
			said := logged(t, run)
			first := ""
			if len(looked) > 0 {
				first = looked[0]
			}
			if turns.Seen != c.seen || len(looked) != c.seen || turns.Lacking != c.lacking || first != c.first || !slices.Equal(lists, c.lists) || turns.Err != nil {
				t.Errorf("seen %d %v, lacking %d, lists %v, %v", turns.Seen, looked, turns.Lacking, lists, turns.Err)
			}
			if strings.Count(said, "\n") != c.lacking || strings.Contains(said, "/srv") || strings.Contains(said, ".mkv") {
				t.Errorf("it says %q", said)
			}
			lists, looked, turns.Seen, turns.Lacking = nil, nil, 0, 0
			if again := logged(t, run); again != "" {
				t.Errorf("at the next claim it says %q", again)
			}
		})
	}

	broken := errors.New("the connection is gone")
	turns := NewTurns(8, func(one string) string { return one }, func(int) ([]string, error) { return nil, broken })
	for one := range turns.All() {
		t.Errorf("a turn of %q", one)
	}
	if turns.Err != broken {
		t.Errorf("the error is %v", turns.Err)
	}
}

// An answer that can't be named is logged by its route and field, and nothing it
// says is.
func TestL_C38_TheLogSaysNoFile(t *testing.T) {
	for body, field := range map[string]string{
		`{"path": "/srv/elsewhere/A Film.mkv", "title": "A Film"}`: "path",
		`{"path": "/srv/a/A Film.mkv", "title": "A Film`:           "",
		`{"title": "A Film"} /srv/a/A Film.mkv`:                    "none",
		`{"library": {"current": {"dir": "/srv/a/A Film\uFFFD"}}}`: "library.current.dir",
	} {
		const route = "GET /api/analyze/items/{id}"
		status := 0
		said := logged(t, func() { status = answered(two, route, "1", http.StatusOK, "application/json", body).Code })
		if field == "none" {
			if status != http.StatusOK || said != "" {
				t.Errorf("%s: %d, %q", body, status, said)
			}
			continue
		}
		if status != http.StatusInternalServerError || strings.Count(said, "\n") != 1 || !strings.Contains(said, route+": "+field) ||
			strings.Contains(said, "A Film") || strings.Contains(said, "/srv") {
			t.Errorf("%s: %d, it says %q", body, status, said)
		}
	}
}
