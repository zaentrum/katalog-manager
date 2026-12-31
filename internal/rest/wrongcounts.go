package rest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// How many people say that a title is the wrong one, as chino-api tells it
// (change K.C52). Its signature alone opens the two routes (auth.WrongVerifier):
// no bearer does, an admin's neither, and with sign-in off no caller. Without
// STREAM_SIGNING_KEY they answer 503 to everybody, and chino-api offers nothing.

const maxWrongBody = 4 << 10

// wrongSaid is a match as the two services tell it each other: whose it is, which
// one and when it was last answered.
type wrongSaid struct {
	Of       string     `json:"of"`
	Revision int32      `json:"revision"`
	At       *time.Time `json:"at"`
}

// wrongRefusal is why a number was not taken.
type wrongRefusal struct {
	Code string `json:"code"`
	// Of MATCH_CHANGED: the title's match now.
	*wrongSaid
	// Of NUMBER_OLDER: the order of the number the title has.
	Seq *int64 `json:"seq,omitempty"`
}

// RegisterWrongCounts mounts the routes on r, which no sign-in stands before.
func (h *Handlers) RegisterWrongCounts(r chi.Router) {
	v, err := auth.NewWrongVerifier(h.d.Cfg.StreamSigningKey)
	if err != nil {
		log.Printf("wrong counts: off, STREAM_SIGNING_KEY is no key: %v", err)
	}
	signed := func(next func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if v == nil {
				writeJSON(w, http.StatusServiceUnavailable, wrongRefusal{Code: "OFF"})
				return
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWrongBody))
			if err != nil || v.Check(r, body, time.Now()) != nil {
				writeJSON(w, http.StatusUnauthorized, wrongRefusal{Code: "NOT_SIGNED"})
				return
			}
			next(w, r, body)
		}
	}
	// What chino-api asks to know that its numbers are taken.
	r.Get("/api/library/wrong", signed(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if ok, err := h.d.Store.WrongCountsReady(r.Context()); err != nil || !ok {
			writeJSON(w, http.StatusServiceUnavailable, wrongRefusal{Code: "OFF"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"takes": true})
	}))
	r.Put("/api/library/items/{itemId}/wrong", signed(h.putWrongCount))
}

func (h *Handlers) putWrongCount(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		Count    *int32     `json:"count"`
		Of       *string    `json:"of"`
		Revision *int32     `json:"revision"`
		At       *time.Time `json:"at"`
		Seq      *int64     `json:"seq"`
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if err := d.Decode(&in); err != nil || in.Count == nil || in.Of == nil || in.Revision == nil || in.Seq == nil ||
		*in.Count < 0 || *in.Count > store.WrongCountMost || *in.Revision < 0 || *in.Seq < 1 || *in.Seq > store.WrongSeqMost {
		writeJSON(w, http.StatusBadRequest, wrongRefusal{Code: "BAD_REQUEST"})
		return
	}
	err := h.d.Store.SetWrongCount(r.Context(), chi.URLParam(r, "itemId"),
		store.WrongCount{Count: *in.Count, Seq: *in.Seq, Said: store.MatchSaid{Owner: *in.Of, Revision: *in.Revision, At: in.At}})
	var other *store.WrongSaidOfAnother
	var older *store.WrongCountOlder
	var refused *store.MatchRefused
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &other):
		now := wrongSaid{Of: other.Now.Owner, Revision: other.Now.Revision, At: other.Now.At}
		if now.At != nil {
			at := now.At.UTC()
			now.At = &at
		}
		writeJSON(w, http.StatusConflict, wrongRefusal{Code: "MATCH_CHANGED", wrongSaid: &now})
	case errors.As(err, &older):
		writeJSON(w, http.StatusConflict, wrongRefusal{Code: "NUMBER_OLDER", Seq: &older.Seq})
	case errors.As(err, &refused):
		writeJSON(w, refused.Status, wrongRefusal{Code: refused.Code})
	case errors.Is(err, store.ErrBusy):
		writeJSON(w, http.StatusServiceUnavailable, wrongRefusal{Code: "CATALOG_BUSY"})
	default:
		log.Printf("wrong counts: the number of a title could not be kept: %v", err)
		writeJSON(w, http.StatusInternalServerError, wrongRefusal{Code: "FAILED"})
	}
}
