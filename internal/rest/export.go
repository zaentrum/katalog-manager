package rest

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/export"
)

// Export serves GET /api/manage/export/{itemId} (L.C17): a movie or an episode
// as one file, to an admin by the bearer, or by a ticket of requestExport,
// which stands for the bearer of who asked for it. admin is what lets an
// admin's bearer through: the authentication and the admins' policy.
func (h *Handlers) Export(admin func(http.Handler) http.Handler) http.HandlerFunc {
	byBearer := admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.export(w, r, export.Source(r.URL.Query().Get("source")), auth.Actor(r.Context(), "unknown"))
	}))
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ticket := r.URL.Query().Get("ticket")
		if ticket == "" || r.Header.Get("Authorization") != "" || h.d.Export == nil {
			byBearer.ServeHTTP(w, r)
			return
		}
		source, actor, ok, err := h.d.Export.Redeem(r.Context(), ticket, chi.URLParam(r, "itemId"),
			export.Source(r.URL.Query().Get("source")))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "the export's ticket could not be read")
			return
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		h.export(w, r, source, actor)
	}
}

func (h *Handlers) export(w http.ResponseWriter, r *http.Request, source export.Source, actor string) {
	svc, ctx, id := h.d.Export, r.Context(), chi.URLParam(r, "itemId")
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "exports are not set up")
		return
	}
	switch source {
	case "":
		source = export.FromPackage
	case export.FromPackage, export.FromOriginal:
	default:
		writeError(w, http.StatusBadRequest, "source is package or original")
		return
	}
	title, err := svc.Title(ctx, id)
	if err != nil {
		refuse(w, err)
		return
	}
	entry := export.Entry{Actor: actor, ItemID: title.ItemID, Name: title.Name, Source: source}
	if source == export.FromOriginal {
		sendOriginal(w, r, svc, title, entry)
		return
	}
	plan, err := svc.Plan(ctx, title)
	if err != nil {
		refuse(w, err)
		return
	}
	release, err := svc.Take()
	if err != nil {
		refuse(w, err)
		return
	}
	defer release()
	out := &sending{w: w, rc: http.NewResponseController(w), idle: svc.Idle, name: title.Name + ".mkv"}
	err = plan.Join(ctx, out)
	entry.Bytes = out.sent
	var write *export.WriteError
	switch {
	case err == nil && out.sent > 0:
		entry.End = "ended whole"
		svc.Log(entry)
		out.done()
		return
	case ctx.Err() != nil && !errors.Is(err, os.ErrDeadlineExceeded):
		entry.End = "given up by the caller"
	case errors.Is(err, os.ErrDeadlineExceeded):
		entry.End = "broken off: the reader took nothing for " + svc.Idle.String()
	case errors.As(err, &write):
		entry.End = "given up by the caller: " + err.Error()
	case err == nil:
		entry.End = "failed: nothing was written"
	default:
		entry.End = "failed: " + err.Error()
	}
	svc.Log(entry)
	if out.sent == 0 && ctx.Err() == nil {
		writeError(w, http.StatusInternalServerError, "the export failed")
		return
	}
	breakOff(w, r)
}

// breakOff breaks the connection, so that no client takes a part of a file for
// the whole of it: an answer without a length is never ended.
func breakOff(w http.ResponseWriter, r *http.Request) {
	// Before HTTP/1.1 the closed connection is how an answer of no length
	// ends: it is reset instead.
	if !r.ProtoAtLeast(1, 1) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			if tcp, ok := conn.(interface{ SetLinger(int) error }); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// sending writes a join to its reader as it comes: the answer's head with the
// first byte, and each write within idle.
type sending struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
	name string
	sent int64
}

func (s *sending) Write(b []byte) (int, error) {
	if s.sent == 0 {
		s.w.Header().Set("Content-Type", "video/x-matroska")
		s.w.Header().Set("Content-Disposition", attachment(s.name))
	}
	// Not every writer takes a deadline: a test's recorder takes none.
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.idle))
	n, err := s.w.Write(b)
	s.sent += int64(n)
	if err == nil {
		if err = s.rc.Flush(); errors.Is(err, http.ErrNotSupported) {
			err = nil
		}
	}
	return n, err
}

// done takes the deadline off the connection, which may serve another request.
func (s *sending) done() { _ = s.rc.SetWriteDeadline(time.Time{}) }

// sendOriginal sends the title's original as it is, with byte ranges.
func sendOriginal(w http.ResponseWriter, r *http.Request, svc *export.Service, title export.Title, entry export.Entry) {
	original, err := svc.Original(r.Context(), title.ItemID)
	if err != nil {
		refuse(w, err)
		return
	}
	f, err := os.Open(original.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the original could not be read")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the original could not be read")
		return
	}
	name := title.Name + original.Ext
	w.Header().Set("Content-Type", contentTypeForFile(name))
	w.Header().Set("Content-Disposition", attachment(name))
	counted := &counting{ResponseWriter: w}
	defer func() {
		entry.Bytes = counted.sent
		switch {
		case counted.status >= http.StatusBadRequest:
			entry.End = "refused: " + strconv.Itoa(counted.status)
		case r.Context().Err() != nil || counted.failed != nil:
			entry.End = "broken off"
		default:
			entry.End = "ended whole"
		}
		svc.Log(entry)
	}()
	http.ServeContent(counted, r, name, info.ModTime(), f)
}

type counting struct {
	http.ResponseWriter
	sent   int64
	status int
	failed error
}

func (c *counting) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *counting) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.sent += int64(n)
	if err != nil {
		c.failed = err
	}
	return n, err
}

func attachment(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

// refuse answers a refusal of an export, {"error": …, "code": …}.
func refuse(w http.ResponseWriter, err error) {
	var no *export.Refusal
	if !errors.As(err, &no) {
		if !errors.Is(err, context.Canceled) {
			writeError(w, http.StatusInternalServerError, "the export could not be prepared: "+err.Error())
		}
		return
	}
	if no.Status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", strconv.Itoa(export.RetryAfter))
	}
	writeJSON(w, no.Status, map[string]any{"error": no.Message, "code": no.Code})
}
