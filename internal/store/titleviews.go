package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/model"
)

// The views of the list of titles (K.C33), a title's status, a series' numbers
// and an episode's series and neighbours (the specification's catalog console,
// "Titles, paged" and "A title's status and a series' numbers"). Each is read
// for a page of items at once, as their sizes on disk are (sizes.go), and the
// list sorts and filters by the same SQL, so that what a page shows is what it
// is ordered by.

// The views of the list: GraphQL TitleView. "" is every item.
const (
	ViewMovies = "MOVIES" // the movies
	ViewSeries = "SERIES" // the series
	// ViewOther is every item that is neither, but for the episodes and
	// seasons of a series.
	ViewOther = "OTHER"
)

// A title's status, GraphQL CatalogStatus. Where more than one holds, the
// first of this order is the status.
const (
	StatusFailed        = "FAILED"
	StatusPartlyFailed  = "PARTLY_FAILED"
	StatusFileGone      = "FILE_GONE"
	StatusRunning       = "RUNNING"
	StatusWaiting       = "WAITING"
	StatusDone          = "DONE"
	StatusNotApplicable = "NOT_APPLICABLE"
)

// catalogStatuses are the statuses in their order: a status' rank in SQL is its
// place here, counted from 1.
var catalogStatuses = []string{StatusFailed, StatusPartlyFailed, StatusFileGone, StatusRunning, StatusWaiting,
	StatusDone, StatusNotApplicable}

// statusView is the database's view of the overall status of a title's steps.
// It groups every item's steps: it is asked by ids, which the database takes
// into the grouping.
const statusView = "katalogservice_itemoverallstatus"

// statusRankSQL is the rank of the status of a title whose steps the row steps
// of the status view sums up, and whose file is gone where gone holds.
//
// The view says 'pending' both for a title without a step and for one none of
// whose steps applies (all skipped or not applicable). The second, which has
// steps, is read as not_applicable here: a step that waits makes the view say
// 'queued' or more, never 'pending'.
func statusRankSQL(steps, gone string) string {
	pipeline := `CASE WHEN ` + steps + `.overallstatus = 'pending' AND ` + steps + `.totalsteps > 0
		THEN 'not_applicable' ELSE ` + steps + `.overallstatus END`
	return `CASE WHEN ` + pipeline + ` = 'failed' THEN 1 WHEN ` + pipeline + ` = 'partial_failure' THEN 2
		WHEN ` + gone + ` THEN 3 WHEN ` + pipeline + ` = 'processing' THEN 4
		WHEN ` + pipeline + ` IN ('queued', 'pending') THEN 5 WHEN ` + pipeline + ` = 'complete' THEN 6
		WHEN ` + pipeline + ` = 'not_applicable' THEN 7 END`
}

// statusNameSQL is the status of the rank rank.
func statusNameSQL(rank string) string {
	return `(ARRAY['` + strings.Join(catalogStatuses, "', '") + `']::text[])[` + rank + `]`
}

// titleParts is which migrations what a title has on disk and of its file is
// read from are in place: 040 (sources), 045 (an episode's holder) and 066
// (the files the scans found gone).
type titleParts struct{ sources, covers, scans bool }

func (s *Store) titleParts(ctx context.Context) (p titleParts, err error) {
	if p.sources, p.covers, err = s.originalsReady(ctx); err != nil {
		return p, err
	}
	p.scans, err = s.LibraryScansReady(ctx)
	return p, err
}

// goneSQL is the SQL condition that the file of the title of the row alias is
// gone: that of its holder, where another episode's file covers it. A catalog
// without migration 066 marked none.
func (p titleParts) goneSQL(alias string) string {
	if !p.scans {
		return "false"
	}
	return missingFilter(holderOf(alias, p.covers), true)
}

// readySQL is the SQL condition that the title of the row alias, or its
// holder, is packaged, as ItemIsPackaged says a movie and an episode are.
func (p titleParts) readySQL(alias string) string { return hevcOf(holderOf(alias, p.covers)) }

// ---- the views ----

// ofASeriesSQL is the SQL condition that the item of the row alias is an
// episode or a season of a series.
func ofASeriesSQL(alias string) string {
	parent := `SELECT 1 FROM com_nalet_katalog_items vp
		LEFT JOIN com_nalet_katalog_items vg ON vg.id = vp.parent_id WHERE vp.id = ` + alias + `.parent_id`
	return `(` + alias + `.type = 'season' AND EXISTS (` + parent + ` AND vp.type = 'series')
		OR ` + alias + `.type = 'episode' AND EXISTS (` + parent + `
			AND (vp.type = 'series' OR vp.type = 'season' AND vg.type = 'series')))`
}

// viewWhere are the conditions of the view, none for "", and whether the list
// has such a view.
func viewWhere(view string) ([]string, bool) {
	switch view {
	case "":
		return nil, true
	case ViewMovies:
		return []string{"i.type = 'movie'"}, true
	case ViewSeries:
		return []string{"i.type = 'series'"}, true
	case ViewOther:
		return []string{"i.type NOT IN ('movie', 'series')", "NOT " + ofASeriesSQL("i")}, true
	}
	return nil, false
}

// ---- a series' numbers ----

// The numbers of a series, each an aggregate over its episodes as rows e (id,
// seasonnumber and, where the catalog has it, coveredby): the page's numbers
// and the list's sorts by them are these.

const (
	// seasonsAgg counts the season numbers of 1 or more its episodes have.
	seasonsAgg  = `count(DISTINCT e.seasonnumber) FILTER (WHERE e.seasonnumber >= 1)`
	episodesAgg = `count(*)`
)

func (p titleParts) readyAgg() string {
	return `count(*) FILTER (WHERE ` + p.readySQL("e") + `)`
}

func (p titleParts) goneAgg() string {
	return `count(*) FILTER (WHERE ` + p.goneSQL("e") + `)`
}

// bytesAgg is the size of the originals and the packages of the episodes, null
// where nothing is recorded. An episode another's file covers has neither, so
// a file that several share counts once, on its holder.
func (p titleParts) bytesAgg() string {
	return `sum((SELECT sum(v.x) FROM (VALUES (` + originalBytesOf("e.id", p.sources) + `), (` +
		packageBytesOf("e.id") + `)) v(x)))::bigint`
}

// seriesNumbersSQL is the query of the numbers and the status of the series
// among the items where picks ("" for every series), a row each: id, seasons,
// episodes, ready, gone, bytes and status. It reads those series' episodes and
// no other, and asks the view of the status for those items by their ids.
func (p titleParts) seriesNumbersSQL(where string) string {
	covered := ""
	if p.covers {
		covered = ", e.coveredby"
	}
	if where != "" {
		where = " AND " + where
	}
	return `WITH series_numbers AS (SELECT i.id FROM com_nalet_katalog_items i WHERE i.type = 'series'` + where + `),
		ep AS (SELECT of.series_id, e.id, e.seasonnumber` + covered + `
			FROM (` + SeriesEpisodesSQL("= ANY(ARRAY(SELECT id FROM series_numbers))") + `) of
			JOIN com_nalet_katalog_items e ON e.id = of.id),
		st AS (SELECT item_id, overallstatus, totalsteps FROM ` + statusView + `
			WHERE item_id = ANY(ARRAY(SELECT id FROM ep UNION ALL SELECT id FROM series_numbers))),
		n AS (SELECT e.series_id, ` + seasonsAgg + ` AS seasons, ` + episodesAgg + ` AS episodes, ` +
		p.readyAgg() + ` AS ready, ` + p.goneAgg() + ` AS gone, ` + p.bytesAgg() + ` AS bytes,
			min(` + statusRankSQL("st", p.goneSQL("e")) + `) AS rank
			FROM ep e LEFT JOIN st ON st.item_id = e.id GROUP BY e.series_id)
		SELECT s.id, COALESCE(n.seasons, 0) AS seasons, COALESCE(n.episodes, 0) AS episodes,
			COALESCE(n.ready, 0) AS ready, COALESCE(n.gone, 0) AS gone, n.bytes,
			` + statusNameSQL("CASE WHEN n.series_id IS NULL THEN "+statusRankSQL("own", "false")+
		" ELSE n.rank END") + ` AS status
		FROM series_numbers s LEFT JOIN n ON n.series_id = s.id LEFT JOIN st own ON own.item_id = s.id`
}

// SeriesNumbers are a series' numbers: its season numbers of 1 or more, its
// episodes, those ready and those whose file is gone, what its episodes take
// on disk (nil where nothing is recorded), and its status, which follows its
// episodes; "" where the pipeline's status is none the list knows.
type SeriesNumbers struct {
	Seasons, Episodes, Ready, Gone int32
	Bytes                          *int64
	Status                         string
}

// SeriesNumbersOf are the numbers of the series among the items ids, all read
// in one query; an item that is no series is not in the map.
func (s *Store) SeriesNumbersOf(ctx context.Context, ids []string) (map[string]SeriesNumbers, error) {
	parts, err := s.titleParts(ctx)
	if err != nil {
		return nil, err
	}
	return readByID(ctx, s, parts.seriesNumbersSQL("i.id = ANY($1)"), ids,
		func(row pgx.Rows) (id string, n SeriesNumbers, err error) {
			var status *string
			err = row.Scan(&id, &n.Seasons, &n.Episodes, &n.Ready, &n.Gone, &n.Bytes, &status)
			if status != nil {
				n.Status = *status
			}
			return id, n, err
		})
}

// FileFacts are whether a title's file is gone and whether it is packaged, an
// episode another's file covers by that one.
type FileFacts struct{ Gone, Ready bool }

// FileFactsOf are the FileFacts of each of the items ids, read in one query.
func (s *Store) FileFactsOf(ctx context.Context, ids []string) (map[string]FileFacts, error) {
	parts, err := s.titleParts(ctx)
	if err != nil {
		return nil, err
	}
	return readByID(ctx, s, `SELECT i.id, `+parts.goneSQL("i")+`, `+parts.readySQL("i")+`
		FROM com_nalet_katalog_items i WHERE i.id = ANY($1)`, ids,
		func(row pgx.Rows) (id string, f FileFacts, err error) {
			err = row.Scan(&id, &f.Gone, &f.Ready)
			return id, f, err
		})
}

// StatusesOf is the status of each of the items ids by its own pipeline and
// file, read in one query: a title's status, but for a series with episodes
// (SeriesNumbersOf). An item whose pipeline's status is none the list knows is
// not in the map.
func (s *Store) StatusesOf(ctx context.Context, ids []string) (map[string]string, error) {
	parts, err := s.titleParts(ctx)
	if err != nil {
		return nil, err
	}
	return readByID(ctx, s, `SELECT i.id, COALESCE(`+statusNameSQL(statusRankSQL("st", parts.goneSQL("i")))+`, '')
		FROM com_nalet_katalog_items i
		LEFT JOIN (SELECT item_id, overallstatus, totalsteps FROM `+statusView+` WHERE item_id = ANY($1)) st
			ON st.item_id = i.id
		WHERE i.id = ANY($1)`, ids,
		func(row pgx.Rows) (id, status string, err error) {
			err = row.Scan(&id, &status)
			return id, status, err
		})
}

// ---- an episode's series and neighbours ----

// episodeSeriesSQL is the query of the series of each episode of a series among
// the items $1: its parent, or the series of a parent that is a season.
const episodeSeriesSQL = `SELECT i.id, CASE WHEN p.type = 'series' THEN p.id ELSE g.id END AS series_id
	FROM com_nalet_katalog_items i
	JOIN com_nalet_katalog_items p ON p.id = i.parent_id
	LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
	WHERE i.id = ANY($1) AND i.type = 'episode' AND (p.type = 'series' OR p.type = 'season' AND g.type = 'series')`

// SeriesOf is the series of each of the items ids that is an episode of one.
func (s *Store) SeriesOf(ctx context.Context, ids []string) (map[string]string, error) {
	return readByID(ctx, s, episodeSeriesSQL, ids, func(row pgx.Rows) (id, series string, err error) {
		err = row.Scan(&id, &series)
		return id, series, err
	})
}

// episodeOrder is the order a series' episodes are listed in, of the row e: the
// numbered seasons in order, then the episodes without a season, the specials
// (season 0) last; in each by episode number, those without one last. Episodes
// at one place keep the order they were added in.
const episodeOrder = `CASE WHEN e.seasonnumber = 0 THEN 2 WHEN e.seasonnumber IS NULL THEN 1 ELSE 0 END,
	e.seasonnumber, e.episodenumber NULLS LAST, COALESCE(e.createdat, 'infinity'::timestamp), e.id`

// Neighbours are the episodes before and after one in its series, "" at an end.
type Neighbours struct{ Previous, Next string }

// NeighboursOf are the neighbours of each of the items ids that is an episode
// of a series, read in one query over those series' episodes.
func (s *Store) NeighboursOf(ctx context.Context, ids []string) (map[string]Neighbours, error) {
	return readByID(ctx, s, `WITH wanted AS (SELECT DISTINCT series_id FROM (`+episodeSeriesSQL+`) mine)
		SELECT id, previous, next FROM (
			SELECT e.id, COALESCE(lag(e.id) OVER w, '') AS previous, COALESCE(lead(e.id) OVER w, '') AS next
			FROM (`+SeriesEpisodesSQL("= ANY(ARRAY(SELECT series_id FROM wanted))")+`) of
			JOIN com_nalet_katalog_items e ON e.id = of.id
			WINDOW w AS (PARTITION BY of.series_id ORDER BY `+episodeOrder+`)) walk
		WHERE id = ANY($1)`, ids,
		func(row pgx.Rows) (id string, n Neighbours, err error) {
			err = row.Scan(&id, &n.Previous, &n.Next)
			return id, n, err
		})
}

// ItemsBase are the items ids as GetItemBase reads one, read in one query; an
// id that is no item's is not in the map.
func (s *Store) ItemsBase(ctx context.Context, ids []string) (map[string]*model.Item, error) {
	return readByID(ctx, s, `SELECT id, createdat, createdby, modifiedat, modifiedby, type, title,
		sorttitle, year, description, rating, durationms, parent_id, seasonnumber, episodenumber, tagline
		FROM com_nalet_katalog_items WHERE id = ANY($1)`, ids,
		func(row pgx.Rows) (string, *model.Item, error) {
			var i model.Item
			err := row.Scan(&i.ID, &i.CreatedAt, &i.CreatedBy, &i.ModifiedAt, &i.ModifiedBy, &i.Type, &i.Title,
				&i.SortTitle, &i.Year, &i.Description, &i.Rating, &i.DurationMs, &i.ParentID, &i.SeasonNumber,
				&i.EpisodeNumber, &i.Tagline)
			return i.ID, &i, err
		})
}

// readByID runs a query of the items $1 whose rows each start with an id, and
// answers what scan reads of each row by that id. Without ids it asks nothing.
func readByID[T any](ctx context.Context, s *Store, query string, ids []string,
	scan func(pgx.Rows) (string, T, error)) (map[string]T, error) {
	out := make(map[string]T, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, query, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		id, v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// ---- the list's sorts by a series' numbers ----

// The orders of the series by their numbers, with the view of the series alone.
const (
	TitlesBySeasons       = "SEASONS"
	TitlesByEpisodes      = "EPISODES"
	TitlesByReadyEpisodes = "READY_EPISODES"
	TitlesByGoneEpisodes  = "GONE_EPISODES"
	TitlesByEpisodesSize  = "EPISODES_SIZE"
)

// seriesSortKey is what the sort by a series' number orders by, and whether the
// sort is one. A sort reads every episode, so the numbers it orders by are not
// the page's, an episode at a time, but the same worked out for every series at
// once, each table read once.
func seriesSortKey(sort string, p titleParts) (titleSortKey, bool) {
	agg, joins := "", ""
	switch sort {
	case TitlesBySeasons:
		agg = seasonsAgg
	case TitlesByEpisodes:
		agg = episodesAgg
	case TitlesByReadyEpisodes:
		agg = "count(packaged.item_id)"
		joins = ` LEFT JOIN (SELECT DISTINCT a.item_id FROM com_nalet_katalog_playbackassets a WHERE ` + hevcCodec + `)
			packaged ON packaged.item_id = ` + holderOf("e", p.covers)
	case TitlesByGoneEpisodes:
		agg = "0"
		if p.scans {
			agg = "count(gone.item_id)"
			joins = ` LEFT JOIN (SELECT DISTINCT a.item_id FROM com_nalet_katalog_playbackassets a
				WHERE a.isprimary AND a.missingsince IS NOT NULL) gone ON gone.item_id = ` + holderOf("e", p.covers)
		}
	case TitlesByEpisodesSize:
		// originalBytesOf and packageBytesOf of every item, then those of each
		// episode: one with neither adds nothing.
		// The smallest [id, size] is the first row by id, found without sorting
		// the assets: sorting their ids took longer than the rest of the query.
		first := func(where string) string {
			return `((min(ARRAY[f.id, f.sizebytes::text]) FILTER (WHERE ` + where + `))[2])::bigint`
		}
		original := "asset.file"
		joins = ` LEFT JOIN (SELECT f.item_id, ` + first(sizedFile(p.sources)) + ` AS file, ` +
			first("f.kind = 'packaged'") + ` AS pack FROM com_nalet_katalog_playbackassets f GROUP BY f.item_id)
			asset ON asset.item_id = e.id`
		if p.sources {
			original = "COALESCE(source.sizebytes, asset.file)"
			joins += ` LEFT JOIN (SELECT o.item_id, sum(o.sizebytes)::bigint AS sizebytes FROM ` + SourcesTable + ` o
				WHERE ` + sourcePresent + ` GROUP BY o.item_id) source ON source.item_id = e.id`
		}
		agg = "sum(COALESCE(" + original + " + asset.pack, " + original + ", asset.pack))::bigint"
	default:
		return titleSortKey{}, false
	}
	// MATERIALIZED: the numbers are worked out once. A join to a subquery is
	// run again for each series where the database expects a filter to leave
	// few.
	with := `sk AS MATERIALIZED (SELECT e.series_id, ` + agg + ` AS n FROM (` + allSeriesEpisodesSQL + `) e` + joins + `
		WHERE e.series_id IS NOT NULL GROUP BY e.series_id)`
	join := ` LEFT JOIN sk ON sk.series_id = i.id`
	if sort == TitlesByEpisodesSize {
		// A series with no size recorded comes last either way.
		return titleSortKey{expr: "sk.n", typ: "bigint", last: "'9223372036854775807'::bigint",
			lastDescending: "'-1'::bigint", with: with, join: join}, true
	}
	// A series without an episode has 0.
	return titleSortKey{expr: "COALESCE(sk.n, 0)", typ: "bigint", with: with, join: join}, true
}

// ---- the search and the filter by a gone file over a series' episodes ----

// holdsTextSQL is the SQL condition that one of the columns of the row alias
// holds the text of the parameter p.
func holdsTextSQL(columns []string, alias, p string) string {
	held := make([]string, len(columns))
	for i, col := range columns {
		// strpos, not LIKE: every character is taken as it is.
		held[i] = "strpos(" + searchForm(alias+"."+col) + ", " + searchForm(p+"::text") + ") > 0"
	}
	return "(" + strings.Join(held, " OR ") + ")"
}

// seriesHeldSQL is the search of the series view: the series itself holds the
// text of the parameter p, or one of its episodes does.
func seriesHeldSQL(columns []string, p string) string {
	return "(" + holdsTextSQL(columns, "i", p) + " OR i.id IN (SELECT e.series_id FROM (" + allSeriesEpisodesSQL +
		") e WHERE " + holdsTextSQL(columns, "e", p) + " AND e.series_id IS NOT NULL))"
}

// seriesGoneSQL is the filter of the series view by a gone file: the series
// with an episode whose file is gone (missing), or those with none; "" for
// all of them, on a catalog without migration 066.
func (p titleParts) seriesGoneSQL(missing bool) string {
	switch {
	case !p.scans && missing:
		return "false"
	case !p.scans:
		return ""
	}
	not := "NOT "
	if missing {
		not = ""
	}
	// From the files that are gone, which are few, to the episodes they hold.
	return "i.id " + not + `IN (SELECT e.series_id FROM (` + allSeriesEpisodesSQL + `) e
		WHERE ` + holderOf("e", p.covers) + ` IN (SELECT gone.item_id FROM com_nalet_katalog_playbackassets gone
			WHERE gone.isprimary AND gone.missingsince IS NOT NULL) AND e.series_id IS NOT NULL)`
}
