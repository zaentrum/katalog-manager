// Package filenames has the answers of the catalog name files by their volume
// and the path on it, media:/movies/…, for who asks for names (L.C38): a request
// with the header Zaentrum-File-Names: 1. Everybody else is answered as before,
// with the full paths of the catalog's container, which the records keep.
//
// It is the one place that turns an answer's fields, by the lists in fields.go:
// a REST answer's as it leaves (Answers), a GraphQL answer's as its resolver
// gives it (Path, Text). A file on no volume the catalog has mounted has no
// name: who asks for names is refused then (NO_VOLUME), and never told the path.
// What hands titles out passes over one whose file has none (Turns).
package filenames

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/names"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// Header asks for names, with the value 1, and says in an answer that it has
// them.
const Header = "Zaentrum-File-Names"

type asked struct{}

// namer writes the names of one configuration.
type namer struct {
	cfg   config.Config
	table names.Table
}

// path is the name of what lies at the full path, "" for none.
func (n *namer) path(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	name, err := n.table.Name(path)
	if err != nil {
		return "", storage.Refuse(storage.RefusedNoVolume)
	}
	return name, nil
}

// text is a sentence with the paths in it written as names.
func (n *namer) text(text string) string {
	return n.cfg.InText(text, func(volume, within string) string { return volume + ":/" + within })
}

// Asked is ctx of a request that asked for names of the files of cfg.
func Asked(ctx context.Context, cfg config.Config) (context.Context, error) {
	table, err := cfg.FileNames()
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, asked{}, &namer{cfg, table}), nil
}

func of(ctx context.Context) *namer {
	n, _ := ctx.Value(asked{}).(*namer)
	return n
}

// Path is the value of a GraphQL field that holds a path, one of graphPaths: the
// path as it is, or its name for who asked for names.
func Path(ctx context.Context, field, path string) (string, error) {
	n := of(ctx)
	if n == nil {
		return path, nil
	}
	if _, listed := graphPaths[field]; !listed {
		return "", fmt.Errorf("the field %s is on no list of file names", field)
	}
	name, err := n.path(path)
	if err != nil {
		log.Printf("file names: %s: %v", field, err)
	}
	return name, err
}

// PathOf is Path of a path there may be none of.
func PathOf(ctx context.Context, field string, path *string) (*string, error) {
	if path == nil || of(ctx) == nil {
		return path, nil
	}
	name, err := Path(ctx, field, *path)
	if err != nil {
		return nil, err
	}
	return &name, nil
}

// Within is the value of a GraphQL field that says the file at path by where it
// lies on its storage: said, as it is, and nothing for who asked for names where
// that is the whole path, as the file lies on none.
func Within(ctx context.Context, field, path, said string) (string, error) {
	if _, err := Path(ctx, field, path); err != nil {
		return "", err
	}
	return said, nil
}

// Paths is Path of each.
func Paths(ctx context.Context, field string, paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		name, err := Path(ctx, field, p)
		if err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, nil
}

// Text is the value of a GraphQL field that is a text, one of graphTexts: as it
// is, or with names in it for who asked for them.
func Text(ctx context.Context, field, text string) string {
	if n := of(ctx); n != nil && graphTexts[field] {
		return n.text(text)
	}
	return text
}

// TextOf is Text of a text there may be none of.
func TextOf(ctx context.Context, field string, text *string) *string {
	if text == nil || of(ctx) == nil {
		return text
	}
	said := Text(ctx, field, *text)
	return &said
}

// Answers names the files in the answers of the routes behind it to who asks for
// names, and says so in the answer's header. Where files have no names
// (config.FileNames) nobody is answered with any.
func Answers(cfg config.Config) func(http.Handler) http.Handler {
	ctx, err := Asked(context.Background(), cfg)
	if err != nil {
		return func(next http.Handler) http.Handler { return next }
	}
	n := of(ctx)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(Header) != "1" {
				next.ServeHTTP(w, r)
				return
			}
			pattern := chi.RouteContext(r.Context()).RoutePattern()
			if graphRoutes[pattern] {
				// The answer of a call with a key is kept, and given to every further call
				// of the key, whatever that asks for: it has full paths, and says no names.
				if len(r.Header.Values(automation.KeyHeader)) > 0 {
					next.ServeHTTP(w, r)
					return
				}
				w.Header().Set(Header, "1")
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), asked{}, n)))
				return
			}
			route := r.Method + " " + pattern
			f, ok := routes[route]
			if !ok { // a file or a stream (notJSON)
				next.ServeHTTP(w, r)
				return
			}
			h := &held{ResponseWriter: w}
			next.ServeHTTP(h, r.WithContext(context.WithValue(r.Context(), naming{}, n)))
			n.answer(w, route, f, h)
		})
	}
}

// held is an answer kept until it is whole.
type held struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (h *held) WriteHeader(status int) {
	if h.status == 0 {
		h.status = status
	}
}

func (h *held) Write(b []byte) (int, error) {
	h.WriteHeader(http.StatusOK)
	return h.body.Write(b)
}

// answer sends the answer h of the route on, its files named.
func (n *namer) answer(w http.ResponseWriter, route string, f fields, h *held) {
	h.WriteHeader(http.StatusOK)
	status, body := h.status, h.body.Bytes()
	if len(body) > 0 {
		said, err := n.body(f, status, w.Header().Get("Content-Type"), body)
		if err != nil {
			var no *storage.Refused
			if !errors.As(err, &no) {
				no = &storage.Refused{Status: http.StatusInternalServerError, Message: "the answer could not be written with names"}
			}
			log.Printf("file names: %s: %v", route, err)
			refused := map[string]any{"error": no.Message}
			if no.Code != "" {
				refused["code"] = no.Code
			}
			said, _ = json.Marshal(refused)
			status = no.Status
			w.Header().Set("Content-Type", "application/json")
		}
		body = said
	}
	w.Header().Del("Content-Length")
	w.Header().Set(Header, "1")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (n *namer) body(f fields, status int, contentType string, body []byte) ([]byte, error) {
	refused := status >= 400
	if !strings.HasPrefix(contentType, "application/json") {
		if refused { // a sentence
			return []byte(n.text(string(body))), nil
		}
		return body, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // a number stays as it is written
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	for _, at := range f.paths {
		if err := turn(v, strings.Split(at, "."), n.path); err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
	}
	texts := f.texts
	if refused {
		texts = append([]string{"error", "message"}, texts...)
	}
	for _, at := range texts {
		_ = turn(v, strings.Split(at, "."), func(text string) (string, error) { return n.text(text), nil })
	}
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// turn gives each text at the place at in v what to makes of it; * is each
// element of a list.
func turn(v any, at []string, to func(string) (string, error)) error {
	each := func(is any, set func(string)) error {
		if len(at) > 1 {
			return turn(is, at[1:], to)
		}
		text, ok := is.(string)
		if !ok {
			return nil
		}
		text, err := to(text)
		if err == nil {
			set(text)
		}
		return err
	}
	switch in := v.(type) {
	case map[string]any:
		if is, ok := in[at[0]]; ok {
			return each(is, func(text string) { in[at[0]] = text })
		}
	case []any:
		if at[0] != "*" {
			return nil
		}
		for i := range in {
			if err := each(in[i], func(text string) { in[i] = text }); err != nil {
				return err
			}
		}
	}
	return nil
}
