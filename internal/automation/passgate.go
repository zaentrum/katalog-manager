package automation

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/querylimit"
	"github.com/zaentrum/katalog-manager/internal/store"
)

const callerAutomation = "automation"

// automation serves a call made with a pass.
func (g *Gate) automation(w http.ResponseWriter, r *http.Request, next http.Handler) {
	no := func(status int, code, why string) {
		log.Printf("automation: a pass refused at %s %s: %s", r.Method, strconv.Quote(r.URL.Path), why)
		refuse(w, status, code, why)
	}
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		no(http.StatusForbidden, CodeRefused, "a pass stands alone: one Authorization header")
		return
	}
	raw, ok := strings.CutPrefix(headers[0], "Bearer ")
	if !ok || raw == "" || strings.ContainsAny(raw, " ,\t") {
		no(http.StatusUnauthorized, CodeRefused, "a pass stands alone: Bearer and the pass")
		return
	}
	p, err := checkPass(r.Context(), g.keys, raw, g.now())
	switch {
	case errors.Is(err, errKeysUnread):
		log.Printf("automation: %v", err)
		refuse(w, http.StatusServiceUnavailable, CodeUnavailable, errKeysUnread.Error())
		return
	case err != nil:
		no(http.StatusUnauthorized, CodeRefused, "the pass: "+err.Error())
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, querylimit.Default.Body+1))
	if err != nil {
		no(http.StatusBadRequest, CodeRefused, "the request can't be read")
		return
	}
	if int64(len(body)) > querylimit.Default.Body {
		no(http.StatusRequestEntityTooLarge, CodeRefused, "the request is too large")
		return
	}
	if requestHash(r.Method, r.RequestURI, body) != p.request {
		no(http.StatusForbidden, CodeRefused, "the pass is for another request")
		return
	}
	name, ok := strings.CutPrefix(p.Command, g.commands.service+" ")
	if !ok {
		no(http.StatusForbidden, CodeRefused, "the pass names no command of this service")
		return
	}
	req, err := parseRequest(body)
	if err != nil {
		no(http.StatusForbidden, CodeRefused, "no call of a command: "+err.Error())
		return
	}
	declared, err := g.commands.match(name, r.Method, r.RequestURI, req)
	if err != nil {
		no(http.StatusForbidden, CodeRefused, err.Error())
		return
	}
	reads := Reads(r.Method, req.document)
	if p.Test && !reads {
		no(http.StatusForbidden, CodeRefused, "a test changes nothing")
		return
	}
	key := p.Key()
	sent := r.Header.Values(KeyHeader)
	if len(sent) > 1 || (len(sent) == 1 && sent[0] != key) || (len(sent) == 0 && !reads) {
		no(http.StatusForbidden, CodeRefused, "the call's key is not the pass's run, step and call")
		return
	}

	a := p.Automation
	a.Fields = map[string]bool{}
	for _, f := range declared.fields {
		a.Fields[f] = true
	}
	r = r.WithContext(auth.WithPrincipal(r.Context(), a.Principal()))
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	said := a.Name + " run " + a.Run
	if a.Again != "" {
		said += " again " + a.Again
	}
	said = "automation: " + said + " step " + a.Step + " call " + strconv.FormatInt(a.Call, 10) + ": " + a.Command
	if a.Test {
		said += " (test)"
	}
	if reads {
		log.Printf("%s: read", said)
		run, report := querylimit.Watched(r.Context())
		report.Bare = true
		next.ServeHTTP(w, r.WithContext(run))
		logFailed(said, report.Withheld)
		return
	}
	g.once(w, r, next, store.CommandKey{Caller: callerAutomation, Key: key, Request: p.request,
		Command: a.Command, By: a.Name}, said)
}
