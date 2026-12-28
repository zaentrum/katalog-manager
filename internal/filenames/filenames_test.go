package filenames

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

var two = config.Config{Share: "/srv/a", LibraryVolumes: map[string]string{"fast": "/srv/b"}}

// answered is what the route METHOD pattern, whose handler answers with status,
// type and body, sends to a request with the header's value.
func answered(cfg config.Config, route, value string, status int, contentType, body string) *httptest.ResponseRecorder {
	method, pattern, _ := strings.Cut(route, " ")
	r := chi.NewRouter()
	r.With(Answers(cfg)).MethodFunc(method, pattern, func(w http.ResponseWriter, _ *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	req := httptest.NewRequest(method, strings.NewReplacer("{", "", "}", "").Replace(pattern), nil)
	if value != "" {
		req.Header.Set(Header, value)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// built is an answer with a value at each place of f.
func built(t *testing.T, places []string, value string) string {
	t.Helper()
	root := map[string]any{}
	for _, place := range places {
		in := root
		parts := strings.Split(place, ".")
		for i, part := range parts {
			switch last := i == len(parts)-1; {
			case part == "*":
			case last:
				in[part] = value
			case parts[i+1] == "*":
				list, _ := in[part].([]any)
				if list == nil {
					list = []any{map[string]any{}, map[string]any{}}
					in[part] = list
				}
				in = list[1].(map[string]any)
			default:
				next, _ := in[part].(map[string]any)
				if next == nil {
					next = map[string]any{}
					in[part] = next
				}
				in = next
			}
		}
	}
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func same(t *testing.T, got, want string) bool {
	t.Helper()
	var g, w any
	if err := errors.Join(json.Unmarshal([]byte(got), &g), json.Unmarshal([]byte(want), &w)); err != nil {
		t.Fatalf("%v: %s, %s", err, got, want)
	}
	a, _ := json.Marshal(g)
	b, _ := json.Marshal(w)
	return string(a) == string(b)
}

// Every field on the lists is named, on each volume, and one that lies on none
// has the whole answer refused, without its path.
func TestL_C38_EveryListedFieldIsNamed(t *testing.T) {
	for route, f := range routes {
		if len(f.paths) > 0 {
			for path, name := range map[string]string{"/srv/a/movies/x.mkv": "media:/movies/x.mkv", "/srv/b/x: y.mkv": "fast:/x: y.mkv", "/srv/a": "media:/", "": ""} {
				before := built(t, f.paths, path)
				w := answered(two, route, "1", 200, "application/json", before)
				if want := built(t, f.paths, name); w.Code != 200 || !same(t, w.Body.String(), want) || w.Header().Get(Header) != "1" {
					t.Errorf("%s: %d %v %s, want %s", route, w.Code, w.Header(), w.Body, want)
				}
				for _, value := range []string{"", "0", "true", "1 "} {
					if w := answered(two, route, value, 200, "application/json", before); w.Body.String() != before || w.Header().Get(Header) != "" {
						t.Errorf("%s with %q: %v %s", route, value, w.Header(), w.Body)
					}
				}
			}
			for _, place := range f.paths { // each alone
				w := answered(two, route, "1", 200, "application/json", built(t, []string{place}, "/srv/ab/x.mkv"))
				if want := `{"code":"NO_VOLUME","error":"This file lies on no volume the catalog has mounted."}`; w.Code != 500 ||
					!same(t, w.Body.String(), want) || w.Header().Get(Header) != "1" {
					t.Errorf("%s %s on no volume: %d %v %s", route, place, w.Code, w.Header(), w.Body)
				}
			}
		}
		if len(f.texts) > 0 {
			w := answered(two, route, "1", 200, "application/json", built(t, f.texts, "of /srv/a/x.mkv and /srv/b/y.mkv: no"))
			if want := built(t, f.texts, "of media:/x.mkv and fast:/y.mkv: no"); !same(t, w.Body.String(), want) {
				t.Errorf("%s: %s, want %s", route, w.Body, want)
			}
		}
	}
}

// The rest of an answer stays what it was: its status, its numbers and what is
// none of a file, also where that begins like a path.
func TestL_C38_TheRestOfAnAnswerStays(t *testing.T) {
	const route = "GET /api/analyze/items/{id}"
	const body = `{"id":"/srv/a/x","title":"/srv/a/x <&>","sizeBytes":9007199254740993,"rate":1.50,"path":null,"library":null,"subtitleFiles":[]}`
	w := answered(two, route, "1", 200, "application/json", body)
	if !strings.Contains(w.Body.String(), `"sizeBytes":9007199254740993`) || !strings.Contains(w.Body.String(), `"rate":1.50`) || !same(t, w.Body.String(), body) {
		t.Errorf("%s", w.Body)
	}
	for _, c := range []struct {
		route, contentType, body, want string
		status                         int
	}{
		{route, "application/json", `{"error":"/srv/b/x.mkv can't be read"}`, `{"error":"fast:/x.mkv can't be read"}`, 503},
		{route, "text/plain; charset=utf-8", "/srv/b/x.mkv can't be read\n", "fast:/x.mkv can't be read\n", 500},
		{route, "", "", "", 204},
		{"GET /api/settings", "application/json", `{"note":"/srv/a/x"}`, `{"note":"/srv/a/x"}`, 200},
	} {
		w := answered(two, c.route, "1", c.status, c.contentType, c.body)
		if strings.TrimSpace(w.Body.String()) != strings.TrimSpace(c.want) || w.Code != c.status || w.Header().Get(Header) != "1" {
			t.Errorf("%s: %d %v %q, want %q", c.body, w.Code, w.Header(), w.Body, c.want)
		}
		if w := answered(two, c.route, "", c.status, c.contentType, c.body); w.Body.String() != c.body || w.Code != c.status {
			t.Errorf("without the header: %d %q", w.Code, w.Body)
		}
	}
	// a route on no list, a picture's say, has no names and does not say it has
	if w := answered(two, "GET /api/artwork/{itemId}/{kind}", "1", 200, "image/jpeg", "/srv/a/x"); w.Body.String() != "/srv/a/x" || w.Header().Get(Header) != "" {
		t.Errorf("a picture: %v %s", w.Header(), w.Body)
	}
}

// The answer of a call with a key is given to every further call of the key, so
// it has full paths whatever the first one asked for, and does not say names.
func TestL_C38_AKeptAnswerHasFullPaths(t *testing.T) {
	r := chi.NewRouter()
	r.With(Answers(two)).Post("/api/manage/query", func(w http.ResponseWriter, r *http.Request) {
		said, err := Path(r.Context(), "Extra.sourcePath", "/srv/b/x.mkv")
		_, _ = w.Write([]byte(said + Text(r.Context(), "ScanNote.reason", " in /srv/a/y.mkv")))
		if err != nil {
			t.Error(err)
		}
	})
	for key, want := range map[string]string{"": "fast:/x.mkv in media:/y.mkv 1", "k1": "/srv/b/x.mkv in /srv/a/y.mkv "} {
		req := httptest.NewRequest(http.MethodPost, "/api/manage/query", nil)
		req.Header.Set(Header, "1")
		if key != "" {
			req.Header.Set(automation.KeyHeader, key)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if got := w.Body.String() + " " + w.Header().Get(Header); got != want {
			t.Errorf("with the key %q: %s, want %s", key, got, want)
		}
	}
}

// What a GraphQL field says: the path as it is, or the name for who asked, and
// never the path of a file without one.
func TestL_C38_AGraphQLFieldIsNamed(t *testing.T) {
	plain := context.Background()
	asked, err := Asked(plain, two)
	if err != nil {
		t.Fatal(err)
	}
	const in, none = "/srv/b/x.mkv", "/srv/ab/x.mkv"
	for field, full := range graphPaths {
		if got, err := Path(plain, field, none); err != nil || got != none {
			t.Errorf("%s: %q, %v", field, got, err)
		}
		if got, err := Path(asked, field, in); err != nil || got != "fast:/x.mkv" {
			t.Errorf("%s: %q, %v", field, got, err)
		}
		var no *storage.Refused
		if got, err := Path(asked, field, none); !errors.As(err, &no) || no.Code != storage.RefusedNoVolume || got != "" || strings.Contains(err.Error(), none) {
			t.Errorf("%s of a file on no volume: %q, %v", field, got, err)
		}
		if full {
			continue
		}
		if got, err := Within(asked, field, in, "x.mkv"); err != nil || got != "x.mkv" {
			t.Errorf("%s: %q, %v", field, got, err)
		}
		if got, err := Within(asked, field, none, none); err == nil || got != "" {
			t.Errorf("%s of a file on no volume: %q, %v", field, got, err)
		}
	}
	if got, err := Path(asked, "Item.somewhere", in); err == nil || got != "" {
		t.Errorf("a field on no list: %q, %v", got, err)
	}
	for field := range graphTexts {
		if got := Text(asked, field, "of "+in); got != "of fast:/x.mkv" {
			t.Errorf("%s: %q", field, got)
		}
		if got := Text(plain, field, "of "+in); got != "of "+in {
			t.Errorf("%s: %q", field, got)
		}
	}
	if got, err := PathOf(asked, "PictureArea.path", nil); got != nil || err != nil {
		t.Errorf("no path: %v, %v", got, err)
	}
	if got, err := Paths(asked, "LeftoverPage.unread", []string{in, none}); err == nil {
		t.Errorf("one of two on no volume: %v", got)
	}
}
