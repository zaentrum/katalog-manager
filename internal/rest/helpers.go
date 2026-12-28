package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// libraryAway answers 503 where err says that the library is away
// (library.Away), and reports whether it did: nothing is wrong with what was
// asked, and the caller asks again, as for any storage that does not answer.
// Where it is a storage that is away the answer says so (STORAGE_AWAY), and
// what a worker waits for.
func libraryAway(w http.ResponseWriter, what string, err error) bool {
	var refused *storage.Refused
	if errors.As(err, &refused) && refused.Code == storage.RefusedAway {
		log.Printf("%s: %v", what, err)
		writeJSON(w, refused.Status, map[string]any{"error": refused.Message, "code": refused.Code, "reason": storage.WaitsAway})
		return true
	}
	var away *library.Away
	if !errors.As(err, &away) {
		return false
	}
	if refused := library.RefusedAway(err); refused != nil {
		return libraryAway(w, what+": "+err.Error(), refused)
	}
	log.Printf("%s: %v", what, err)
	writeError(w, http.StatusServiceUnavailable, "the library is not there: its volume is not mounted, it seems")
	return true
}

// inThisContainer makes each path of a worker's report, which names a file in
// either form, the full path here (config.FullPath), before anything compares
// it. It answers a name that says none, and reports whether it did: 400 for one
// that is no name, and 503 for one on a volume that is not mounted here, which
// says nothing of the title: the worker reports again.
func (h *Handlers) inThisContainer(w http.ResponseWriter, paths ...*string) bool {
	for _, p := range paths {
		path, err := h.d.Cfg.FullPath(*p)
		var no *storage.Refused
		if errors.As(err, &no) {
			status := no.Status
			if no.Code == storage.RefusedVolumeUnknown {
				status = http.StatusServiceUnavailable
			}
			log.Printf("a report names a file that can't be told: %s", no.Code)
			writeJSON(w, status, map[string]any{"error": no.Message, "code": no.Code})
			return true
		}
		*p = path
	}
	return false
}

// reqCtx returns the request context (handlers carry no per-request deadline of
// their own; the server's timeouts govern). Centralised so swapping in a
// per-handler timeout later is a one-line change.
func reqCtx(r *http.Request) context.Context { return r.Context() }

// writeJSON serialises v as JSON with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError emits {"error": msg} with the given status (mirrors the CAP
// controllers' error bodies).
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

// asString mirrors Java's String.valueOf for the lenient JSON coercions: a JSON
// string passes through; numbers/bools are stringified; null -> nil.
func asString(o any) *string {
	if o == nil {
		return nil
	}
	switch v := o.(type) {
	case string:
		return &v
	case json.Number:
		s := v.String()
		return &s
	case bool:
		s := "false"
		if v {
			s = "true"
		}
		return &s
	default:
		return nil
	}
}

// asLong coerces a JSON number or numeric string to int64 (Java asLong).
func asLong(o any) (int64, bool) {
	switch v := o.(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			// fall back via float (e.g. "12.0")
			f, ferr := v.Float64()
			if ferr != nil {
				return 0, false
			}
			return int64(f), true
		}
		return n, true
	case float64:
		return int64(v), true
	case string:
		// Long.parseLong only accepts integer strings.
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

// asDouble coerces a JSON number or numeric string to float64 (Java asDouble).
func asDouble(o any) (float64, bool) {
	switch v := o.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// asInt coerces a JSON number or numeric string to int (Java asInt).
func asInt(o any) (int, bool) {
	if n, ok := asLong(o); ok {
		return int(n), true
	}
	return 0, false
}
