package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/rest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C52: chino-api tells how many people say that a title is the wrong one,
// by its signature alone.

const wrongPath = "/api/library/items/m1/wrong"

// signed asks for path with body as chino-api does at the time at; at nil it is
// not signed. bearer is sent as well where it is one.
func (in *instance) signed(t *testing.T, method, path, body, bearer string, at *time.Time) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, in.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if at != nil {
		authtest.SignWrong(t, r, streamKey, body, *at)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	in.record(string(b))
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func numbers(t *testing.T, in *instance) int {
	t.Helper()
	return storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_wrongcounts`)
}

// K.C52: no sign-in opens the two routes, whoever has it, an admin neither; the
// signature does, with or without one.
func TestKC52NoSignInTellsANumber(t *testing.T) {
	in := newInstance(t)
	const body = `{"count":1,"of":"m1","revision":0,"at":null,"seq":1}`
	now := time.Now()
	who := map[string]string{
		"nobody":              "",
		"a viewer":            in.iss.Viewer(t),
		"an admin":            in.iss.Admin(t),
		"an admin of the CLI": in.iss.CLIAdmin(t),
		"the platform":        in.iss.Service(t, "zaentrum-manager"),
		"an addon":            in.iss.Addon(t),
		"no token":            "x",
	}
	for name, bearer := range who {
		for _, c := range []struct{ method, path, body string }{{http.MethodPut, wrongPath, body}, {http.MethodGet, "/api/library/wrong", ""}} {
			code, answer := in.signed(t, c.method, c.path, c.body, bearer, nil)
			if code != http.StatusUnauthorized || answer != `{"code":"NOT_SIGNED"}` {
				t.Errorf("%s: %s answers %d %s", name, c.method, code, answer)
			}
		}
	}
	old := now.Add(-6 * time.Minute)
	if code, _ := in.signed(t, http.MethodPut, wrongPath, body, who["an admin"], &old); code != http.StatusUnauthorized {
		t.Errorf("signed six minutes ago: %d", code)
	}
	if code, _ := in.signed(t, http.MethodPut, wrongPath, body+strings.Repeat(" ", 5000), "", &now); code != http.StatusUnauthorized {
		t.Errorf("a body of 5,000 characters: %d", code)
	}
	if n := numbers(t, in); n != 0 {
		t.Fatalf("%d numbers were taken", n)
	}
	for name, bearer := range who {
		if code, answer := in.signed(t, http.MethodGet, "/api/library/wrong", "", bearer, &now); code != http.StatusOK || answer != `{"takes":true}` {
			t.Errorf("signed, with the bearer of %s: %d %s", name, code, answer)
		}
	}
	if code, answer := in.signed(t, http.MethodPut, wrongPath, body, "", &now); code != http.StatusNoContent || answer != "" {
		t.Errorf("signed: %d %s", code, answer)
	}
}

// K.C52: each answer by its code; a request sent again, byte for byte, changes
// nothing, also after a later one; and the log names nobody and no title.
func TestKC52WhatIsAnsweredToANumber(t *testing.T) {
	in := newInstance(t)
	var out bytes.Buffer
	was := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(was) })
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x', 'm1', 'tmdb', '7')`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat) VALUES ('al', 'album', 'A Record', now(), now())`)
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_matchanswers (item_id, answer, answeredat, owner, revision, files)
		VALUES ('m1', 'RIGHT', '2026-01-02 03:04:05.123456+01', 'm1', 1, '[]')`)
	const at = `"2026-01-02T02:04:05.123456Z"`
	now := time.Now()
	put := func(path, body string) string {
		t.Helper()
		code, answer := in.signed(t, http.MethodPut, path, body, "", &now)
		return strings.TrimSpace(fmt.Sprint(code, " ", answer))
	}
	number := func(count, seq int) string {
		return fmt.Sprintf(`{"count":%d,"of":"m1","revision":1,"at":%s,"seq":%d}`, count, at, seq)
	}
	const changed = `409 {"code":"MATCH_CHANGED","of":"m1","revision":1,"at":` + at + `}`
	for i, c := range []struct {
		path, body, want string
		viewers          int
	}{
		{wrongPath, number(2, 7), "204", 2},
		{wrongPath, number(2, 7), "204", 2},
		{wrongPath, number(3, 8), "204", 3},
		{wrongPath, number(2, 7), `409 {"code":"NUMBER_OLDER","seq":8}`, 3},
		{wrongPath, number(0, 9), "204", 0},
		{wrongPath, number(3, 8), `409 {"code":"NUMBER_OLDER","seq":9}`, 0},
		{wrongPath, number(4, 10), "204", 4},
		{wrongPath, `{"count":1,"of":"m1","revision":2,"at":` + at + `,"seq":11}`, changed, 4},
		{wrongPath, `{"count":1,"of":"m1","revision":1,"at":null,"seq":11}`, changed, 4},
		{wrongPath, `{"count":1,"of":"m1","revision":1,"seq":11}`, changed, 4},
		{wrongPath, `{"count":1,"of":"m9","revision":1,"at":` + at + `,"seq":11}`, changed, 4},
		{"/api/library/items/nobody/wrong", number(1, 1), `404 {"code":"NOT_FOUND"}`, 4},
		{"/api/library/items/al/wrong", number(1, 1), `404 {"code":"NOT_FOUND"}`, 4},
		{wrongPath, number(-1, 12), `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, number(1_000_001, 12), `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, number(1, 0), `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, `{"count":1,"of":"m1","revision":1}`, `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, `{"count":1,"revision":1,"at":` + at + `,"seq":12}`, `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, ``, `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, number(5, 1<<53+1), `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, number(5, 1<<63-1), `400 {"code":"BAD_REQUEST"}`, 4},
		{wrongPath, number(5, 1<<53), "204", 5},
	} {
		if got := put(c.path, c.body); got != c.want {
			t.Errorf("%d: %s, want %s", i, got, c.want)
		}
		_, a := in.gql(t, "/graphql", in.iss.Admin(t), `{ item(id: "m1") { matchCheck { viewers } } }`)
		var is struct {
			Item struct{ MatchCheck struct{ Viewers int } }
		}
		if err := json.Unmarshal(a.Data, &is); err != nil || len(a.Errors) > 0 || is.Item.MatchCheck.Viewers != c.viewers {
			t.Errorf("%d: %s say it, want %d (%v %v)", i, a.Data, c.viewers, err, a.Errors)
		}
	}
	// A title without a match is answered with revision 0 and no time.
	storetest.AddItem(t, in.st, "m2", "movie", "Another", "")
	if got := put("/api/library/items/m2/wrong", number(1, 1)); got != `409 {"code":"MATCH_CHANGED","of":"m2","revision":0,"at":null}` {
		t.Errorf("a title without a match: %s", got)
	}
	// While another holds the match it is busy, and nothing is taken.
	tx, err := in.st.Pool().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM com_nalet_katalog_matches WHERE item_id = 'm1' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if got := put(wrongPath, number(5, 20)); got != `503 {"code":"CATALOG_BUSY"}` {
		t.Errorf("held: %s", got)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "m1") || strings.Contains(out.String(), "A Film") {
		t.Errorf("the log says %s", out.String())
	}
}

// K.C52: without the key both routes are off for everybody, never open; with
// sign-in off too, where every other route is anyone's.
func TestKC52WithoutTheKeyTheRoutesAreOff(t *testing.T) {
	in := newInstance(t)
	for _, key := range []string{"", "no key!", "c2hvcnQ="} {
		r := chi.NewRouter()
		rest.New(rest.Deps{Store: in.st, Cfg: config.Config{AuthDisabled: true, StreamSigningKey: key}}).RegisterWrongCounts(r)
		for _, c := range []struct{ method, path, body string }{{http.MethodPut, wrongPath, `{"count":1,"revision":0,"at":null,"seq":1}`},
			{http.MethodGet, "/api/library/wrong", ""}} {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			authtest.SignWrong(t, req, streamKey, c.body, time.Now())
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != `{"code":"OFF"}` {
				t.Errorf("key %q: %s answers %d %s", key, c.method, w.Code, w.Body)
			}
		}
	}
	if n := numbers(t, in); n != 0 {
		t.Errorf("%d numbers were taken", n)
	}
}

// K.C52: a catalog that lacks the migration says so, and counts nobody.
func TestKC52WithoutTheMigrationNoNumberIsTaken(t *testing.T) {
	in := newInstance(t)
	storetest.Exec(t, in.st, `DROP TABLE com_nalet_katalog_wrongcounts`)
	now := time.Now()
	if code, answer := in.signed(t, http.MethodGet, "/api/library/wrong", "", "", &now); code != http.StatusServiceUnavailable || answer != `{"code":"OFF"}` {
		t.Errorf("%d %s", code, answer)
	}
	_, a := in.gql(t, "/graphql", in.iss.Admin(t), `{ matchChecks { total } }`)
	if len(a.Errors) > 0 || string(a.Data) != `{"matchChecks":{"total":0}}` {
		t.Errorf("the list: %s %v", a.Data, a.Errors)
	}
}
