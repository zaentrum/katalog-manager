package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// The episodes a series lacks (K.C40), worked out from its list (migration
// 084, episodelists.go) and the library as it is asked for: nothing is stored
// as missing, so a new day makes an episode missing without anything being
// read. A listed episode of season 1 or more that the series has, with a file
// of its own or in another episode's file, a file that is gone too, is there.
// Specials, season 0, are left out of it.

// The states of a series' episode list, GraphQL EpisodeListState. Where more
// than one holds, the first of this order after READ is the state; the number
// of missing episodes is known in ListRead alone.
const (
	ListRead          = "READ"
	ListNotMatched    = "NOT_MATCHED"    // not matched, or described by hand
	ListMatchedTwice  = "MATCHED_TWICE"  // another series has the same match
	ListNotRead       = "NOT_READ"       // no list of the match was read yet
	ListNoList        = "NO_LIST"        // no episode of season 1 or more is listed
	ListNumbersDiffer = "NUMBERS_DIFFER" // the series has one the list doesn't have, or one without a season or a number
)

// gapParts is what the gaps are worked out from: whether migration 084 is in
// place, and the day it is, the server's in UTC, as 2026-12-28.
type gapParts struct {
	lists bool
	today string
}

func (s *Store) gapParts(ctx context.Context) (gapParts, error) {
	now := time.Now
	if s.clock != nil {
		now = s.clock
	}
	lists, err := s.EpisodeListsReady(ctx)
	return gapParts{lists: lists, today: now().UTC().Format(time.DateOnly)}, err
}

// day is the SQL of the day it is: an episode is missing from 00:00 UTC after
// the day the list names.
func (g gapParts) day() string { return "'" + g.today + "'::date" }

// ctes are the WITH entries that work out the gaps of the series where picks,
// a condition over the series' row i ("" for every series):
//
//	gap_series  (series_id, tmdbid)        the series, tmdbid null where not matched
//	gap_list    (series_id, readat)        those with a list of their match read
//	gap_have    (series_id, id, season, episode, createdat)  their episodes but the specials
//	gap_rows    (series_id, season, episode, there, listed, airdate, title)
//	            a row for each season and number a series has or its list names
//	gap_state   (series_id, state, readat, gaps)  a row for each series of
//	            gap_series; gaps null unless the state is READ
//
// What a series has and what its list names are grouped together rather than
// joined: a join of two such sets the planner knows no sizes of may be read a
// row at a time.
func (g gapParts) ctes(where string) string {
	// Every series' episodes are read at once, those of some series by their
	// parents' index.
	have := `SELECT e.series_id, e.id, e.seasonnumber AS season, e.episodenumber AS episode, e.createdat
		FROM (` + allSeriesEpisodesSQL + `) e WHERE e.seasonnumber IS DISTINCT FROM 0`
	if where != "" {
		where = " AND " + where
		have = `SELECT of.series_id, e.id, e.seasonnumber AS season, e.episodenumber AS episode, e.createdat
			FROM (` + SeriesEpisodesSQL("= ANY(ARRAY(SELECT series_id FROM gap_series))") + `) of
			JOIN com_nalet_katalog_items e ON e.id = of.id WHERE e.seasonnumber IS DISTINCT FROM 0`
	}
	list := `SELECT NULL::varchar AS series_id, NULL::timestamptz AS readat WHERE false`
	listed := ""
	if g.lists {
		list = `SELECT l.series_id, l.readat FROM gap_series s JOIN ` + episodeListsTable + ` l
			ON l.series_id = s.series_id AND l.tmdbid = s.tmdbid WHERE l.readat IS NOT NULL`
		listed = ` UNION ALL SELECT x.series_id, x.season, x.episode, false, true, x.airdate, x.title
			FROM gap_list l JOIN ` + listedEpisodesTable + ` x ON x.series_id = l.series_id WHERE x.season >= 1`
	}
	return `gap_matched AS (` + matchedSeriesSQL + `),
	gap_twice AS (SELECT tmdbid FROM gap_matched GROUP BY tmdbid HAVING count(*) > 1),
	gap_series AS (SELECT i.id AS series_id, m.tmdbid FROM com_nalet_katalog_items i
		LEFT JOIN gap_matched m ON m.id = i.id WHERE i.type = 'series'` + where + `),
	gap_list AS (` + list + `),
	gap_have AS (` + have + `),
	gap_rows AS (SELECT u.series_id, u.season, u.episode, bool_or(u.there) AS there, bool_or(u.listed) AS listed,
			max(u.airdate) AS airdate, max(u.title) AS title
		FROM (SELECT series_id, season, episode, true AS there, false AS listed, NULL::date AS airdate,
				NULL::text AS title FROM gap_have` + listed + `) u
		GROUP BY u.series_id, u.season, u.episode),
	gap_sums AS (SELECT series_id, count(*) FILTER (WHERE listed AND NOT there AND airdate < ` + g.day() + `) AS gaps,
			bool_or(listed) AS listed, bool_or(there AND NOT listed) AS unfit
		FROM gap_rows GROUP BY series_id),
	gap_state AS (SELECT q.series_id, q.state, q.readat, CASE WHEN q.state = '` + ListRead + `' THEN q.gaps END AS gaps
		FROM (SELECT s.series_id, l.readat, COALESCE(n.gaps, 0) AS gaps,
				CASE WHEN s.tmdbid IS NULL THEN '` + ListNotMatched + `'
					WHEN t.tmdbid IS NOT NULL THEN '` + ListMatchedTwice + `'
					WHEN l.series_id IS NULL THEN '` + ListNotRead + `'
					WHEN n.listed IS NOT TRUE THEN '` + ListNoList + `'
					WHEN n.unfit THEN '` + ListNumbersDiffer + `'
					ELSE '` + ListRead + `' END AS state
			FROM gap_series s
			LEFT JOIN gap_twice t ON t.tmdbid = s.tmdbid
			LEFT JOIN gap_list l ON l.series_id = s.series_id
			LEFT JOIN gap_sums n ON n.series_id = s.series_id) q)`
}

// TitleFilter.Gaps, GraphQL GapsFilter: the series with missing episodes,
// those with none, and those whose number is unknown.
const (
	GapsSome    = "SOME"
	GapsNone    = "NONE"
	GapsUnknown = "UNKNOWN"
)

// gapsPicked is the condition over gap_state of each TitleFilter.Gaps.
var gapsPicked = map[string]string{GapsSome: "gaps > 0", GapsNone: "gaps = 0", GapsUnknown: "gaps IS NULL"}

// TitlesByGaps orders the series by how many of their episodes are missing
// (Item.gapCount).
const TitlesByGaps = "GAPS"

// gapsSortKey is the key of TitlesByGaps. A series whose number is unknown
// comes last either way.
func gapsSortKey(g gapParts) titleSortKey {
	return titleSortKey{expr: "sk.n", typ: "bigint", last: "'9223372036854775807'::bigint",
		lastDescending: "'-1'::bigint", join: ` LEFT JOIN sk ON sk.series_id = i.id`,
		with: `sk AS MATERIALIZED (WITH ` + g.ctes("") + ` SELECT series_id, gaps AS n FROM gap_state)`}
}

// SeriesGaps are a series' episode list in short: its state, when the list of
// its match was last read (nil where none was) and how many of its episodes
// are missing, nil where the number is unknown.
type SeriesGaps struct {
	State  string
	ReadAt *time.Time
	Gaps   *int32
}

// SeriesGapsOf are the SeriesGaps of the series among the items ids, all read
// in one query; an item that is no series is not in the map.
func (s *Store) SeriesGapsOf(ctx context.Context, ids []string) (map[string]SeriesGaps, error) {
	g, err := s.gapParts(ctx)
	if err != nil {
		return nil, err
	}
	return readByID(ctx, s, `WITH `+g.ctes("i.id = ANY($1)")+` SELECT series_id, state, readat, gaps::int FROM gap_state`,
		ids, func(row pgx.Rows) (id string, v SeriesGaps, err error) {
			err = row.Scan(&id, &v.State, &v.ReadAt, &v.Gaps)
			return id, v, err
		})
}

// AbsentEpisode is a listed episode that is not there: its season and number,
// the title and the day the list names (nil where it names none), and whether
// it has aired. One that has aired is missing; one to come is not.
type AbsentEpisode struct {
	Season, Episode int32
	Title, AirDate  *string
	Aired           bool
}

// EpisodeList is what a series' list says beside its state: the listed
// episodes that are not there, by season and number, where the state is READ,
// and the ids of the series' episodes the list doesn't have, or that have no
// season or number, where the numbers differ.
type EpisodeList struct {
	Absent   []AbsentEpisode
	Unlisted []string
}

// EpisodeListsOf are the EpisodeList of the series among the items ids, all
// read in one query; a series with neither is not in the map.
func (s *Store) EpisodeListsOf(ctx context.Context, ids []string) (map[string]EpisodeList, error) {
	g, err := s.gapParts(ctx)
	out := map[string]EpisodeList{}
	// Without the lists no series is read, so none has either.
	if err != nil || !g.lists || len(ids) == 0 {
		return out, err
	}
	rows, err := s.pool.Query(ctx, `WITH `+g.ctes("i.id = ANY($1)")+`
		SELECT r.series_id, r.season, r.episode, r.title, r.airdate::text,
			COALESCE(r.airdate < `+g.day()+`, false), NULL::varchar AS item_id, NULL::timestamp AS createdat
		FROM gap_rows r JOIN gap_state s ON s.series_id = r.series_id AND s.state = '`+ListRead+`'
		WHERE r.listed AND NOT r.there
		UNION ALL
		SELECT e.series_id, e.season, e.episode, NULL, NULL, false, e.id, e.createdat
		FROM gap_have e JOIN gap_state s ON s.series_id = e.series_id AND s.state = '`+ListNumbersDiffer+`'
		WHERE NOT EXISTS (SELECT 1 FROM `+listedEpisodesTable+` x WHERE x.series_id = e.series_id
			AND x.season = e.season AND x.episode = e.episode AND x.season >= 1)
		ORDER BY 1, 2 NULLS LAST, 3 NULLS LAST, 8, 7`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var series string
		var season, episode *int32
		var a AbsentEpisode
		var item *string
		var created *time.Time
		if err := rows.Scan(&series, &season, &episode, &a.Title, &a.AirDate, &a.Aired, &item, &created); err != nil {
			return nil, err
		}
		l := out[series]
		if item != nil {
			l.Unlisted = append(l.Unlisted, *item)
		} else {
			a.Season, a.Episode = *season, *episode
			l.Absent = append(l.Absent, a)
		}
		out[series] = l
	}
	return out, rows.Err()
}
