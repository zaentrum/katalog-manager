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

// gapColumns are the columns of the CSV of the missing episodes, in order.
var gapColumns = []string{"series", "season", "episode", "title", "aired", "library", "series_id"}

// gapParameters are the query parameters of the CSV of the missing episodes.
var gapParameters = []string{"search", "library", "series", "sort", "descending"}

// getGapsCSV serves GET /api/manage/gaps.csv, for admins, as GraphQL's
// episodeGaps is: every missing episode the filters match, not a page, in the
// order asked, as CSV (RFC 4180, UTF-8, a header row of gapColumns), written as
// it is read, all of one reading of the catalog. The query is that of
// episodeGaps, by the names of its arguments: search, library, series, sort
// (AIRED, the default, or SERIES) and descending; one that is empty is as one
// left out. The file is named after when it was made, in UTC
// (Content-Disposition, "missing-episodes-2026-12-28T1343Z.csv"). aired is a
// day, 2026-12-27; a title the list doesn't have is empty. 400 for a parameter
// it does not know, and for a filter or an order it doesn't take. A CSV that
// can't be read to its end is cut off, never ended as if it were whole.
func (h *Handlers) getGapsCSV(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "the query could not be read: "+err.Error())
		return
	}
	// A filter named wrongly would answer every episode as if it were meant.
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(gapParameters, name) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is no parameter of gaps.csv, which takes %s",
				name, strings.Join(gapParameters, ", ")))
			return
		}
	}
	f := store.GapFilter{Search: q.Get("search"), Library: q.Get("library"), Series: q.Get("series")}
	o := store.GapOrder{Sort: strings.ToUpper(strings.TrimSpace(q.Get("sort")))}
	if v := strings.TrimSpace(q.Get("descending")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("descending is %q: true or false", v))
			return
		}
		o.Descending = &b
	}

	cw := csvtext.NewWriter(w)
	rc := http.NewResponseController(w)
	name := "missing-episodes-" + time.Now().UTC().Format("2006-01-02T1504Z") + ".csv"
	started, written := false, 0
	start := func() {
		started = true
		w.Header().Set("Content-Type", "text/csv; charset=utf-8; header=present")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = cw.Write(gapColumns) // an error shows at the next call
	}
	err = h.d.Store.EachEpisodeGap(reqCtx(r), f, o, start, func(e store.EpisodeGapRecord) error {
		if err := cw.Write(gapRecord(e)); err != nil {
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
		writeError(w, http.StatusInternalServerError, "the missing episodes could not be read: "+err.Error())
		return
	}
	if !errors.Is(err, context.Canceled) {
		log.Printf("gaps: the CSV %s was cut off after %d rows: %v", name, written, err)
	}
	panic(http.ErrAbortHandler)
}

// gapRecord is a missing episode as the CSV writes it, a title or a library's
// name that a spreadsheet would take for a formula with a ' before it.
func gapRecord(e store.EpisodeGapRecord) []string {
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return csvtext.Cell(*s)
	}
	return []string{csvtext.Cell(e.SeriesTitle), strconv.Itoa(int(e.Season)), strconv.Itoa(int(e.Episode)),
		text(e.Title), e.AirDate, text(e.Library), e.Series}
}
