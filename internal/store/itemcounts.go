package store

import "context"

// How many episodes and tracks a title has (GraphQL Item.episodeCount and
// trackCount), each counted for a page of items at once, as its sizes on disk
// are read (sizes.go), without the rows being read.

// episodeCountSQL counts the episodes of each of the items $1
// (SeriesEpisodesSQL: a season's are those directly under it).
var episodeCountSQL = `SELECT of.series_id, count(*) FROM (` + SeriesEpisodesSQL("= ANY($1)") + `) of
	GROUP BY of.series_id`

// trackCountSQL counts the tracks Tracks lists of each of the items $1: one per
// kind and ordinal a package reported or an admin set a language for.
const trackCountSQL = `SELECT item_id, count(*) FROM (
		SELECT item_id, kind, ordinal FROM com_nalet_katalog_itemtracks WHERE item_id = ANY($1)
		UNION
		SELECT item_id, kind, ordinal FROM com_nalet_katalog_itemtracklanguages WHERE item_id = ANY($1)
	) t GROUP BY item_id`

// EpisodeCounts is how many episodes each of the items ids has, a series' of
// all its seasons. An item with none is not in the map.
func (s *Store) EpisodeCounts(ctx context.Context, ids []string) (map[string]int32, error) {
	return s.countsOf(ctx, episodeCountSQL, ids)
}

// TrackCounts is how many tracks each of the items ids has; an item with none
// is not in the map. A catalog without migration 037 knows none of any item:
// the map is nil.
func (s *Store) TrackCounts(ctx context.Context, ids []string) (map[string]int32, error) {
	out, err := s.countsOf(ctx, trackCountSQL, ids)
	if undefinedTable(err) {
		return nil, nil
	}
	return out, err
}

// countsOf runs a query of an id and its count per row over the items ids.
func (s *Store) countsOf(ctx context.Context, query string, ids []string) (map[string]int32, error) {
	rows, err := s.pool.Query(ctx, query, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int32, len(ids))
	for rows.Next() {
		var id string
		var n int32
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
