package rest

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// scanFileColumns are the columns of a scan's files as CSV, and scanFileWords
// what happened to a file, as the console says it.
var (
	scanFileColumns = []string{"file", "what_happened", "kind", "reason", "title", "id"}
	scanFileWords   = map[string]string{model.ScanAdded: "added", model.ScanChanged: "changed", model.ScanGone: "gone",
		model.ScanPassed: "passed over"}
)

// scanFilesAtOnce is how many files of a scan the CSV holds at a time.
const scanFilesAtOnce = 1000

// getScanFilesCSV serves GET /api/manage/scans/{id}/files.csv, for admins, as
// GraphQL's scanFiles is: every file of the scan that show (ADDED, CHANGED, GONE
// or PASSED, case aside; every one without) and search (words of its path)
// match, by path, as CSV (RFC 4180, UTF-8, a header row of scanFileColumns),
// written as it is read. file is the path inside the library's folder, after that
// folder for an added one (archive:/films/…). The file is named after now
// ("scan-2026-11-15T1343Z.csv"). 404 for a scan there is not, 400 for a show it
// doesn't know. A CSV that can't be read to its end is cut off, never ended as
// if it were whole.
func (h *Handlers) getScanFilesCSV(w http.ResponseWriter, r *http.Request) {
	ctx, id := reqCtx(r), chi.URLParam(r, "id")
	f := store.ScanFileFilter{Scan: id, Show: strings.ToLower(strings.TrimSpace(r.URL.Query().Get("show"))),
		Search: r.URL.Query().Get("search"), AtOnce: scanFilesAtOnce}
	if _, ok := scanFileWords[f.Show]; !ok && f.Show != "" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("show is %q: ADDED, CHANGED, GONE or PASSED, or none for every file", f.Show))
		return
	}
	job, err := h.d.Store.GetScanJob(ctx, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the scan could not be read: "+err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, "unknown scan: "+id)
		return
	}
	ready, err := h.d.Store.LibraryScansReady(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the scan's files could not be read: "+err.Error())
		return
	}
	name := "scan-" + time.Now().UTC().Format("2006-01-02T1504Z") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8; header=present")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	read := h.d.Store.ScanFiles
	if !ready { // a scan of before migration 066 lists none
		read = func(context.Context, store.ScanFileFilter) ([]store.ScanFile, *string, error) { return nil, nil, nil }
	}
	if err := writeScanFiles(ctx, w, f, read, func() { _ = rc.Flush() }); err != nil {
		// The rows sent can't be taken back: the response is cut off, so that a
		// CSV that misses rows is never read as a whole one.
		if !errors.Is(err, context.Canceled) {
			log.Printf("scans: the CSV of scan %s was cut off: %v", id, err)
		}
		panic(http.ErrAbortHandler)
	}
}

// writeScanFiles writes the files of f to w, a page at a time, and calls flush
// after each.
func writeScanFiles(ctx context.Context, w io.Writer, f store.ScanFileFilter,
	read func(context.Context, store.ScanFileFilter) ([]store.ScanFile, *string, error), flush func()) error {
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(scanFileColumns); err != nil {
		return err
	}
	for {
		files, next, err := read(ctx, f)
		if err != nil {
			return err
		}
		for _, x := range files {
			file := x.Path
			if x.Folder != "" {
				file = strings.TrimSuffix(x.Folder, "/") + "/" + x.Path
			}
			row := []string{file, scanFileWords[x.Outcome], x.Kind, textOf(x.Reason), textOf(x.Title), textOf(x.ItemID)}
			for i := range row {
				row[i] = csvText(row[i])
			}
			if err := cw.Write(row); err != nil {
				return err
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		flush()
		if next == nil {
			return nil
		}
		f.After = *next
	}
}

func textOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// csvText is s with a ' before it when it begins as a spreadsheet's formula
// does, so that a spreadsheet takes it for the text it is.
func csvText(s string) string {
	if s != "" && slices.Contains([]byte("=+-@\t\r"), s[0]) {
		return "'" + s
	}
	return s
}
