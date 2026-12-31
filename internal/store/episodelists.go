package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The episode lists (migration 084, K.C40): the episodes each matched series
// has, as the reference database lists them. A listed episode is never an item:
// nothing but these two tables holds one.
const (
	episodeListsTable   = "com_nalet_katalog_episodelists"
	listedEpisodesTable = "com_nalet_katalog_listedepisodes"
)

// matchedSeriesSQL is a row (id, tmdbid) for each series that is matched: it
// has the metadata service's id, and not one of its details file the service
// knows no title of (hasMetadataID). A series an admin describes by hand is
// none (MatchByHand), once the catalog can say so (describedKnown).
func matchedSeriesSQL(described bool) string {
	return `SELECT i.id, min(btrim(x.externalid)) AS tmdbid FROM com_nalet_katalog_items i
	JOIN com_nalet_katalog_itemexternalids x ON x.item_id = i.id AND x.source = 'tmdb'
	WHERE i.type = 'series' AND btrim(x.externalid) <> ''
	  AND COALESCE(to_jsonb(x)->>'setby', '') <> '` + ByDetailsUnknown + `' AND NOT ` + describedSQL("i.id", described) + `
	GROUP BY i.id`
}

// EnsureEpisodeLists applies migration 084 when its tables are missing.
func (s *Store) EnsureEpisodeLists(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, episodeListsReady, migrations.EpisodeLists)
}

func episodeListsReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL`,
		episodeListsTable, listedEpisodesTable).Scan(&ok)
	return ok, err
}

// EpisodeListsReady reports whether migration 084 is in place.
func (s *Store) EpisodeListsReady(ctx context.Context) (bool, error) {
	if s.episodeLists.Load() {
		return true, nil
	}
	ok, err := episodeListsReady(ctx, s.pool)
	if ok {
		s.episodeLists.Store(true)
	}
	return ok, err
}

// ListedEpisode is an episode of a series' list: its season and number, its
// title ("" where the list names none) and the day it aired or airs, as
// 2026-12-27 ("" where the list names none).
type ListedEpisode struct {
	Season, Episode int32
	Title, AirDate  string
}

// DueEpisodeList is a matched series whose list is due to be read, and its
// match.
type DueEpisodeList struct{ Series, TmdbID string }

// How long a list stands before it is read again: a day, and 30 days for a
// series the database has as ended or cancelled. A read that failed is tried
// again after a day.
const (
	episodeListAge      = 24 * time.Hour
	episodeListEndedAge = 30 * 24 * time.Hour
)

// DueEpisodeLists are the matched series whose list is to be read at now,
// those without one of their match first, then the longest not asked for:
//   - no list of the series' match was asked for;
//   - it was last asked for a day ago, or, read whole then, 30 days ago for a
//     series that ended;
//   - the series has an episode of season 1 or more that the list doesn't
//     have, added or changed since it was asked for: it is read once more, so
//     that a new episode is not taken for one that doesn't fit for long. After
//     a read that failed this asks nothing: that one waits its day.
func (s *Store) DueEpisodeLists(ctx context.Context, now time.Time) ([]DueEpisodeList, error) {
	described, err := s.describedKnown(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `WITH m AS (`+matchedSeriesSQL(described)+`)
		SELECT m.id, m.tmdbid FROM m LEFT JOIN `+episodeListsTable+` l ON l.series_id = m.id
		WHERE l.series_id IS NULL OR l.tmdbid <> m.tmdbid
		   OR l.triedat <= CASE WHEN l.ended AND l.readat >= l.triedat THEN $2::timestamptz ELSE $1::timestamptz END
		   OR l.readat >= l.triedat AND EXISTS (SELECT 1 FROM (`+SeriesEpisodesSQL("= m.id")+`) of
				JOIN com_nalet_katalog_items e ON e.id = of.id
				WHERE e.seasonnumber >= 1 AND e.episodenumber IS NOT NULL
				  AND GREATEST(e.createdat, e.modifiedat) > l.triedat AT TIME ZONE 'UTC'
				  AND NOT EXISTS (SELECT 1 FROM `+listedEpisodesTable+` x WHERE x.series_id = m.id
						AND x.season = e.seasonnumber AND x.episode = e.episodenumber))
		ORDER BY (l.series_id IS NOT NULL AND l.tmdbid = m.tmdbid), l.triedat NULLS FIRST, m.id`,
		now.Add(-episodeListAge), now.Add(-episodeListEndedAge))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (d DueEpisodeList, err error) {
		return d, row.Scan(&d.Series, &d.TmdbID)
	})
}

// stillMatched reports whether the series is matched to tmdbID now, holding
// its row to the end of tx so that it isn't removed under the list. Its ids are
// read in a statement after the one that may have waited for its row: that sees
// the match it was put in place of another meanwhile.
func stillMatched(ctx context.Context, tx pgx.Tx, series, tmdbID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT true FROM com_nalet_katalog_items WHERE id = $1 AND type = 'series' FOR KEY SHARE`, series).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids
		WHERE item_id = $1 AND source = 'tmdb' AND btrim(externalid) = $2)`, series, tmdbID).Scan(&ok)
	return ok, err
}

// SaveEpisodeList keeps the list of the series as it was read of its match
// tmdbID, whole and in place of the one before; asked is when the read began,
// and ended whether the database has the series as ended or cancelled. A
// series that has another match by now, or is none any more, keeps what it has.
// Of two episodes of one season and number the first is kept.
func (s *Store) SaveEpisodeList(ctx context.Context, series, tmdbID string, ended bool, episodes []ListedEpisode,
	asked time.Time) error {
	seasons, numbers := make([]int32, 0, len(episodes)), make([]int32, 0, len(episodes))
	titles, days := make([]string, 0, len(episodes)), make([]string, 0, len(episodes))
	for _, e := range episodes {
		seasons, numbers = append(seasons, e.Season), append(numbers, e.Episode)
		titles, days = append(titles, e.Title), append(days, e.AirDate)
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if ok, err := stillMatched(ctx, tx, series, tmdbID); err != nil || !ok {
			return err
		}
		// The list's row first: of two reads at once one waits for the other.
		if _, err := tx.Exec(ctx, `INSERT INTO `+episodeListsTable+` (series_id, tmdbid, readat, triedat, ended)
			VALUES ($1, $2, $3, $3, $4)
			ON CONFLICT (series_id) DO UPDATE SET tmdbid = EXCLUDED.tmdbid, readat = EXCLUDED.readat,
				triedat = EXCLUDED.triedat, ended = EXCLUDED.ended`, series, tmdbID, asked, ended); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+listedEpisodesTable+` WHERE series_id = $1`, series); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO `+listedEpisodesTable+` (series_id, season, episode, title, airdate)
			SELECT $1, u.s, u.e, NULLIF(u.t, ''), NULLIF(u.d, '')::date
			FROM unnest($2::int[], $3::int[], $4::text[], $5::text[]) AS u(s, e, t, d)
			ON CONFLICT (series_id, season, episode) DO NOTHING`, series, seasons, numbers, titles, days)
		return err
	})
}

// FailEpisodeList notes that the list of the series' match tmdbID was asked
// for at asked and could not be read: the list and its day stay as they are.
// A list of an earlier match, which is not used, goes.
func (s *Store) FailEpisodeList(ctx context.Context, series, tmdbID string, asked time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if ok, err := stillMatched(ctx, tx, series, tmdbID); err != nil || !ok {
			return err
		}
		var read bool
		if err := tx.QueryRow(ctx, `INSERT INTO `+episodeListsTable+` AS l (series_id, tmdbid, triedat)
			VALUES ($1, $2, $3)
			ON CONFLICT (series_id) DO UPDATE SET triedat = EXCLUDED.triedat, tmdbid = EXCLUDED.tmdbid,
				readat = CASE WHEN l.tmdbid = EXCLUDED.tmdbid THEN l.readat END,
				ended = l.tmdbid = EXCLUDED.tmdbid AND l.ended
			RETURNING readat IS NOT NULL`, series, tmdbID, asked).Scan(&read); err != nil || read {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM `+listedEpisodesTable+` WHERE series_id = $1`, series)
		return err
	})
}
