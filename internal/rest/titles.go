package rest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/csvtext"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// titleColumns are the columns of the titles' CSV, in order: without a view,
// and of the view OTHER.
var titleColumns = []string{"title", "type", "year", "library", "match", "has_original", "original_bytes",
	"package_bytes", "packaged", "status", "added", "id"}

// movieColumns and seriesColumns are those of the views MOVIES and SERIES.
var (
	movieColumns = []string{"title", "year", "library", "match", "has_original", "original_bytes",
		"package_bytes", "packaged", "status", "added", "id"}
	seriesColumns = []string{"title", "year", "library", "match", "seasons", "episodes", "ready", "files_gone",
		"size_bytes", "status", "added", "id", "missing_episodes"}
)

// titleCSV is how the CSV of a view is written: the file's name before the time
// it was made, its columns and a title's record.
func titleCSV(view string) (name string, columns []string, record func(store.TitleRecord) []string) {
	switch view {
	case store.ViewMovies:
		return "movies", movieColumns, func(t store.TitleRecord) []string {
			// The columns of every title without the type.
			return slices.Delete(titleRecord(t), 1, 2)
		}
	case store.ViewSeries:
		return "series", seriesColumns, seriesRecord
	case store.ViewOther:
		return "other", titleColumns, titleRecord
	}
	return "titles", titleColumns, titleRecord
}

// titlesFlushEvery is how many rows are written before they are sent on.
const titlesFlushEvery = 500

// titleParameters are the query parameters of the titles' CSV.
var titleParameters = []string{"search", "type", "genre", "year", "hasOriginal", "missing", "library", "match",
	"sort", "descending", "view", "gaps", "check"}

// getTitlesCSV serves GET /api/manage/titles.csv, for admins, as GraphQL's
// titles is: every title the filters match, not a page, in the order asked, as
// CSV (RFC 4180, UTF-8, a header row of the view's columns, titleCSV), written
// as it is read, all of one reading of the catalog. The query is that of titles,
// by the names of its arguments: search, type, genre, year, hasOriginal,
// missing, library, match (MATCHED, NOT_MATCHED or BY_HAND), view (MOVIES,
// SERIES or OTHER), gaps (SOME, NONE or UNKNOWN, with view SERIES), check
// (FAILED), sort (ADDED,
// TITLE, YEAR, ORIGINAL_SIZE or PACKAGE_SIZE, with view SERIES also SEASONS,
// EPISODES, READY_EPISODES, GONE_EPISODES, EPISODES_SIZE and GAPS; ADDED
// without) and descending; one that is empty is as one left out. The file of
// view SERIES ends in missing_episodes, the series' GraphQL gapCount, empty
// where the number is unknown. The file is named after the view and when it was
// made, in UTC
// (Content-Disposition, "titles-2026-11-15T1343Z.csv", "series-…"). With a
// view the status is the title's (GraphQL Item.catalogStatus), without one the
// pipeline's. A fact a title does not have is empty; numbers are whole, a time
// is RFC 3339 in UTC. 400 for a parameter it does not know, and for a filter or
// an order it doesn't take. A CSV that can't be read to its end is cut off,
// never ended as if it were whole.
func (h *Handlers) getTitlesCSV(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "the query could not be read: "+err.Error())
		return
	}
	// A filter named wrongly would answer every title as if it were meant.
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(titleParameters, name) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is no parameter of titles.csv, which takes %s",
				name, strings.Join(titleParameters, ", ")))
			return
		}
	}
	f := store.TitleFilter{Search: q.Get("search"), Type: q.Get("type"), Genre: q.Get("genre"),
		Library: q.Get("library"), Match: strings.ToUpper(strings.TrimSpace(q.Get("match"))),
		View: strings.ToUpper(strings.TrimSpace(q.Get("view"))), Gaps: strings.ToUpper(strings.TrimSpace(q.Get("gaps"))),
		Check: strings.ToUpper(strings.TrimSpace(q.Get("check")))}
	o := store.TitleOrder{Sort: strings.ToUpper(strings.TrimSpace(q.Get("sort")))}
	if v := strings.TrimSpace(q.Get("year")); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("year is %q: a whole number", v))
			return
		}
		year := int32(n)
		f.Year = &year
	}
	for name, into := range map[string]**bool{"hasOriginal": &f.HasOriginal, "missing": &f.Missing,
		"descending": &o.Descending} {
		if v := strings.TrimSpace(q.Get(name)); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is %q: true or false", name, v))
				return
			}
			*into = &b
		}
	}

	cw := csvtext.NewWriter(w)
	rc := http.NewResponseController(w)
	of, columns, record := titleCSV(f.View)
	name := of + "-" + time.Now().UTC().Format("2006-01-02T1504Z") + ".csv"
	started, written := false, 0
	start := func() {
		started = true
		w.Header().Set("Content-Type", "text/csv; charset=utf-8; header=present")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = cw.Write(columns) // an error shows at the next call
	}
	err = h.d.Store.EachTitle(reqCtx(r), f, o, start, func(t store.TitleRecord) error {
		if err := cw.Write(record(t)); err != nil {
			return err
		}
		if written++; written%titlesFlushEvery == 0 {
			if err := cw.Flush(); err != nil {
				return err
			}
			_ = rc.Flush()
		}
		return nil
	})
	if err == nil {
		err = cw.Flush()
	}
	if err == nil {
		return
	}
	if !started {
		var refused *store.TitleRefused
		if errors.As(err, &refused) {
			writeError(w, http.StatusBadRequest, refused.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "the titles could not be read: "+err.Error())
		return
	}
	// The rows sent can't be taken back: the response is cut off, so that a
	// CSV that misses rows is never read as a whole one.
	if !errors.Is(err, context.Canceled) {
		log.Printf("titles: the CSV %s was cut off after %d rows: %v", name, written, err)
	}
	panic(http.ErrAbortHandler)
}

// titleRecord is a title as the CSV writes it: nothing for a fact it does not
// have, and a title or a library's name that a spreadsheet would take for a
// formula with a ' before it.
func titleRecord(t store.TitleRecord) []string {
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return csvtext.Cell(*s)
	}
	whole := func(n *int64) string {
		if n == nil {
			return ""
		}
		return strconv.FormatInt(*n, 10)
	}
	year, has, added := "", "", ""
	if t.Year != nil {
		year = strconv.Itoa(int(*t.Year))
	}
	if t.HasOriginal != nil {
		has = strconv.FormatBool(*t.HasOriginal)
	}
	if t.Added != nil {
		added = t.Added.UTC().Format(time.RFC3339)
	}
	return []string{csvtext.Cell(t.Title), csvtext.Cell(t.Type), year, text(t.Library), text(t.Match), has,
		whole(t.OriginalBytes), whole(t.PackageBytes), strconv.FormatBool(t.Packaged), text(t.Status), added, t.ID}
}

// seriesRecord is a series as the CSV of the view SERIES writes it: its numbers
// in place of a title's file, the cells it shares with titleRecord the same.
func seriesRecord(t store.TitleRecord) []string {
	count := func(n *int32) string {
		if n == nil {
			return ""
		}
		return strconv.Itoa(int(*n))
	}
	size := ""
	if t.SizeBytes != nil {
		size = strconv.FormatInt(*t.SizeBytes, 10)
	}
	// title, type, year, library, match, …, status, added, id
	all := titleRecord(t)
	return append(append([]string{all[0]}, all[2:5]...), count(t.Seasons), count(t.Episodes), count(t.Ready),
		count(t.Gone), size, all[9], all[10], all[11], count(t.Gaps))
}
