package rest

import (
	"context"
	"errors"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/storage"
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
	over, err := svc.Reading(ctx, title.ItemID)
	if err != nil {
		refuse(w, err)
		return
	}
	defer over()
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
	release = sync.OnceFunc(release)
	defer release()
	out := &sending{w: w, rc: http.NewResponseController(w), idle: svc.Idle, name: title.Name + ".mkv",
		stopping: svc.Stopping()}
	// The join ends with the request, and with the service.
	joining, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := context.AfterFunc(svc.Stopping(), func() {
		cancel()
		out.cut()
	})
	defer stopped()
	whole, ok := resetOnClose(r)
	if !ok {
		writeError(w, http.StatusHTTPVersionNotSupported, "this export needs HTTP/1.1")
		return
	}
	err = plan.Join(joining, out)
	entry.Bytes = out.sent
	var write *export.WriteError
	// The turn is given back before the log says how the join ended.
	end := func() {
		release()
		svc.Log(entry)
	}
	switch {
	case err == nil && out.sent > 0:
		entry.End = "ended whole"
		out.done()
		whole()
		end()
		return
	case svc.Stopping().Err() != nil:
		entry.End = "broken off: the service stopped"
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
	// Broken off before its turn is given back: Stop waits for the turns, and
	// the process may end once it has them.
	if out.sent == 0 && ctx.Err() == nil {
		whole()
		writeError(w, http.StatusInternalServerError, "the export failed")
		end()
		return
	}
	// The connection is broken, so that no client takes a part of a file for
	// the whole of it: an answer without a length is never ended.
	defer end()
	panic(http.ErrAbortHandler)
}

type connKey struct{}

// ConnContext keeps each request's connection in its context, for the
// http.Server that serves Export (its ConnContext): an export to a client of
// HTTP/1.0 is sent only where its connection can be reset.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// resetOnClose sees to it that a part of a file sent to a client before
// HTTP/1.1 is not taken for the whole. There the closed connection is how an
// answer of no length ends, so for as long as the file is sent the connection
// is one that is reset however it is closed: by the server, which closes it by
// itself after a write that failed, or with the process. whole puts it back,
// once the file has gone whole; ok is false where it can't be done.
func resetOnClose(r *http.Request) (whole func(), ok bool) {
	if r.ProtoAtLeast(1, 1) {
		return func() {}, true
	}
	c, ok := r.Context().Value(connKey{}).(interface{ SetLinger(int) error })
	if !ok || c.SetLinger(0) != nil {
		return nil, false
	}
	return func() { _ = c.SetLinger(-1) }, true
}

// sending writes a join to its reader as it comes: the answer's head with the
// first byte, and each write within idle.
type sending struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
	name string
	sent int64

	// stopping ends when the service stops; mu keeps a write's deadline from
	// replacing the one that cuts it then.
	stopping context.Context
	mu       sync.Mutex
}

var errStopping = errors.New("the service stops")

// cut ends the write that waits for the reader.
func (s *sending) cut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.rc.SetWriteDeadline(time.Now())
}

func (s *sending) Write(b []byte) (int, error) {
	if s.sent == 0 {
		s.w.Header().Set("Content-Type", "video/x-matroska")
		s.w.Header().Set("Content-Disposition", attachment(s.name))
	}
	// Not every writer takes a deadline: a test's recorder takes none.
	s.mu.Lock()
	if s.stopping.Err() != nil {
		s.mu.Unlock()
		return 0, errStopping
	}
	_ = s.rc.SetWriteDeadline(time.Now().Add(s.idle))
	s.mu.Unlock()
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
	f, err := storage.Open(original.Path)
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
	http.ServeContent(counted, r, name, info.ModTime(), f.Plain())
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
