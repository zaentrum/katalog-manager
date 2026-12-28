package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Every missing episode of the library in one list (GraphQL episodeGaps and
// GET /api/manage/gaps.csv): the listed episodes of season 1 or more of the
// series whose number is known, their day past, that are not there
// (episodegaps.go). Both are one query, so that the CSV holds what the pages
// show.

// The orders of the list.
const (
	GapsByAired  = "AIRED"  // the day the list names, the newest first
	GapsBySeries = "SERIES" // the series' title, A first, then season and episode
)

// GapFilter picks episodes of the list. A field left empty picks all.
type GapFilter struct {
	// Search is held by the series' title, sort title or original title, or by
	// the episode's title as the list has it, whatever the case.
	Search  string `json:"q,omitempty"`
	Library string `json:"l,omitempty"` // a library's id
	Series  string `json:"s,omitempty"` // a series' id
}

// GapOrder is the list's order. Sort "" is GapsByAired. Without Descending the
// newest and A come first.
type GapOrder struct {
	Sort       string
	Descending *bool
}

// EpisodeGap is a missing episode: its series, season and number, the title the
// list has (nil where it has none) and the day it aired, as 2026-12-27.
type EpisodeGap struct {
	Series          string
	Season, Episode int32
	Title           *string
	AirDate         string
}

// EpisodeGapPage is a page of the list: its episodes, how many the filter
// picks in all, how many series of the library or the series asked for have no
// number, and the cursor of the next page, nil on the last.
type EpisodeGapPage struct {
	Rows          []EpisodeGap
	Total         int32
	UnknownSeries int32
	NextCursor    *string
}

// gapQuery is a filter and an order of the list as SQL.
type gapQuery struct {
	parts      gapParts
	libraries  bool
	filter     GapFilter
	sort       string
	descending bool
	// with is the WITH entries of the list, gap_found the last: a row for each
	// missing episode the filter picks, with its series' title (series_title)
	// and what the series is ordered by (k).
	with string
	// unknown is the query of how many of the series picked by the library
	// and the series filter have no number.
	unknown string
	args    []any
}

func (q *gapQuery) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

func (s *Store) gapQueryOf(ctx context.Context, f GapFilter, o GapOrder) (*gapQuery, error) {
	f.Search = strings.TrimSpace(f.Search)
	for _, t := range []struct{ name, v string }{{"search", f.Search}, {"library", f.Library}, {"series", f.Series}} {
		if err := titleText(t.name, t.v); err != nil {
			return nil, err
		}
	}
	q := &gapQuery{filter: f, sort: o.Sort}
	switch q.sort {
	case "":
		q.sort = GapsByAired
	case GapsByAired, GapsBySeries:
	default:
		return nil, refusedTitles("sort is %q: AIRED or SERIES", o.Sort)
	}
	q.descending = q.sort == GapsByAired
	if o.Descending != nil {
		q.descending = *o.Descending
	}
	var err error
	if q.parts, err = s.gapParts(ctx); err != nil {
		return nil, err
	}
	if q.libraries, err = librariesReady(ctx, s.pool); err != nil {
		return nil, err
	}

	// The library and the series filter pick series: those that have no number
	// are counted among them. One series is worked out alone; a library's are
	// picked from all of them, which is faster than picking by their episodes.
	found := []string{"r.listed", "NOT r.there", "r.airdate < " + q.parts.day()}
	of := ""
	q.unknown = `SELECT count(*) FROM gap_state s WHERE s.gaps IS NULL`
	if f.Library != "" {
		if !q.libraries {
			return nil, refusedTitles("the catalog has no libraries yet, so no series can be picked by one")
		}
		p := q.arg(f.Library)
		found = append(found, "i.library_id = "+p)
		q.unknown += ` AND s.series_id IN (SELECT id FROM com_nalet_katalog_items WHERE library_id = ` + p + `)`
	}
	if f.Series != "" {
		of = "i.id = " + q.arg(f.Series)
	}

	if f.Search != "" {
		p := q.arg(f.Search)
		columns := titleSearchColumns
		if ready, err := s.TitleFieldsReady(ctx, s.pool); err != nil {
			return nil, err
		} else if ready {
			columns = append(slices.Clone(columns), "originaltitle")
		}
		found = append(found, "("+holdsTextSQL(columns, "i", p)+
			" OR strpos("+searchForm("r.title")+", "+searchForm(p+"::text")+") > 0)")
	}
	q.with = q.parts.ctes(of) + `,
	gap_found AS MATERIALIZED (SELECT r.series_id, r.season, r.episode, r.title, r.airdate, i.title AS series_title,
			` + titleKey + ` AS k
		FROM gap_rows r
		JOIN gap_state s ON s.series_id = r.series_id AND s.state = '` + ListRead + `'
		JOIN com_nalet_katalog_items i ON i.id = r.series_id
		WHERE ` + strings.Join(found, " AND ") + `)`
	return q, nil
}

// orderSQL is the list's order over the columns of gap_found named with the
// prefix alias.
func (q *gapQuery) orderSQL(alias string) string {
	dir := " ASC"
	if q.descending {
		dir = " DESC"
	}
	by := []string{alias + "airdate" + dir, alias + "k ASC"}
	if q.sort == GapsBySeries {
		by = []string{alias + "k" + dir}
	}
	by = append(by, alias+"series_id ASC", alias+"season ASC", alias+"episode ASC")
	return " ORDER BY " + strings.Join(by, ", ")
}

// ---- the cursor ----

// gapCursor is where a page ended: the list and the form of the cursor, the
// filter and the order it was made for, and of the last episode its day, what
// its series is ordered by and its place.
type gapCursor struct {
	List    string `json:"l"`
	V       int    `json:"v"`
	Of      string `json:"f"`
	Day     string `json:"d"`
	Key     string `json:"k"`
	Series  string `json:"i"`
	Season  int32  `json:"s"`
	Episode int32  `json:"e"`
}

const (
	gapCursorList = "gaps"
	gapCursorV    = 1
)

func (q *gapQuery) of() string {
	b, _ := json.Marshal(struct {
		F GapFilter `json:"f"`
		S string    `json:"s"`
		D bool      `json:"d"`
	}{q.filter, q.sort, q.descending})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// afterSQL is the condition that an episode of gap_found comes after the
// cursor's, "" for "".
func (q *gapQuery) afterSQL(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	foreign := refusedCursor("after is no cursor of the list of missing episodes: pass the nextCursor of a page")
	var c gapCursor
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(b, &c) != nil || c.List != gapCursorList {
		return "", foreign
	}
	if c.V != gapCursorV {
		return "", refusedCursor("after is a cursor of another version of the list of missing episodes: start from the first page again")
	}
	if c.Of != q.of() {
		return "", refusedCursor("after is a cursor of other filters or another order: pass the nextCursor of a page of these")
	}
	if _, err := time.Parse(time.DateOnly, c.Day); err != nil || c.Series == "" || !cursorValue(c.Series, "text") ||
		!cursorValue(c.Key, "text") {
		return "", foreign
	}
	past := ">"
	if q.descending {
		past = "<"
	}
	rest := "(series_id, season, episode) > (" + q.arg(c.Series) + "::text, " + q.arg(c.Season) + "::int, " +
		q.arg(c.Episode) + "::int)"
	key := q.arg(c.Key) + "::text"
	if q.sort == GapsBySeries {
		return " WHERE (k " + past + " " + key + " OR k = " + key + " AND " + rest + ")", nil
	}
	day := q.arg(c.Day) + "::text::date"
	return " WHERE (airdate " + past + " " + day + " OR airdate = " + day +
		" AND (k > " + key + " OR k = " + key + " AND " + rest + "))", nil
}

// EpisodeGapRecord is a missing episode as the CSV has it: beside the episode
// its series' title and the name of the series' library (nil where there are
// no libraries).
type EpisodeGapRecord struct {
	EpisodeGap
	SeriesTitle string
	Library     *string
}

// EachEpisodeGap reads every missing episode f picks, in the order o, one at a
// time and all of one view of the catalog: start is called once, when the
// query has answered, then row for each. An error of either ends the read.
func (s *Store) EachEpisodeGap(ctx context.Context, f GapFilter, o GapOrder, start func(),
	row func(EpisodeGapRecord) error) error {
	q, err := s.gapQueryOf(ctx, f, o)
	if err != nil {
		return err
	}
	library, join := "NULL::text", ""
	if q.libraries {
		library = "l.name"
		join = ` JOIN com_nalet_katalog_items i ON i.id = g.series_id
			LEFT JOIN ` + LibrariesTable + ` l ON l.id = i.library_id AND l.deletedat IS NULL`
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := noJIT(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `WITH `+q.with+`
		SELECT g.series_id, g.season, g.episode, g.title, g.airdate::text, g.series_title, `+library+`
		FROM gap_found g`+join+q.orderSQL("g."), q.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	started := false
	for rows.Next() {
		var r EpisodeGapRecord
		if err := rows.Scan(&r.Series, &r.Season, &r.Episode, &r.Title, &r.AirDate, &r.SeriesTitle,
			&r.Library); err != nil {
			return err
		}
		if !started {
			start()
			started = true
		}
		if err := row(r); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !started {
		start()
	}
	return nil
}

// EpisodeGaps is a page of the missing episodes f picks, in the order o: at
// most first (1 to 200, else 50) after the cursor after ("" for the first
// page), with how many f picks in all and how many series have no number, all
// of one view of the catalog.
func (s *Store) EpisodeGaps(ctx context.Context, f GapFilter, o GapOrder, first int32, after string) (EpisodeGapPage, error) {
	var out EpisodeGapPage
	q, err := s.gapQueryOf(ctx, f, o)
	if err != nil {
		return out, err
	}
	past, err := q.afterSQL(after)
	if err != nil {
		return out, err
	}
	n := int(first)
	if n <= 0 || n > titlePageMax {
		n = titlePageDefault
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := noJIT(ctx, tx); err != nil {
		return out, err
	}
	// One more than the page, to know whether another follows; a page without
	// an episode still says the counts.
	rows, err := tx.Query(ctx, `WITH `+q.with+`
		SELECT c.total, c.unknown, p.series_id, p.season, p.episode, p.title, p.airdate::text, p.k
		FROM (SELECT (SELECT count(*) FROM gap_found) AS total,
				(`+q.unknown+`) AS unknown) c
		LEFT JOIN LATERAL (SELECT * FROM gap_found`+past+q.orderSQL("")+` LIMIT `+strconv.Itoa(n+1)+`) p ON true`+
		q.orderSQL("p."), q.args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var key string
	for rows.Next() {
		var total, unknown int64
		var series, day, k *string
		var season, episode *int32
		var title *string
		if err := rows.Scan(&total, &unknown, &series, &season, &episode, &title, &day, &k); err != nil {
			return out, err
		}
		out.Total, out.UnknownSeries = int32(min(total, math.MaxInt32)), int32(min(unknown, math.MaxInt32))
		if series == nil {
			break
		}
		if len(out.Rows) == n {
			last := out.Rows[n-1]
			b, _ := json.Marshal(gapCursor{List: gapCursorList, V: gapCursorV, Of: q.of(), Day: last.AirDate, Key: key,
				Series: last.Series, Season: last.Season, Episode: last.Episode})
			next := base64.RawURLEncoding.EncodeToString(b)
			out.NextCursor = &next
			break
		}
		key = *k
		out.Rows = append(out.Rows, EpisodeGap{Series: *series, Season: *season, Episode: *episode, Title: title,
			AirDate: *day})
	}
	rows.Close()
	return out, rows.Err()
}
