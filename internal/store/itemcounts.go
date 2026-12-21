package store

import "context"

// How many episodes and tracks a title has (GraphQL Item.episodeCount and
// trackCount), each counted for a page of items at once, as its sizes on disk
// are read (sizes.go), without the rows being read.

// episodeCountSQL counts the episodes of each of the items $1: those directly
// under it and those under a season under it. An episode has one parent, so it
// counts once for its series whichever of the two it is.
const episodeCountSQL = `SELECT of.id, count(*) FROM (
		SELECT e.parent_id AS id FROM com_nalet_katalog_items e
		WHERE e.type = 'episode' AND e.parent_id = ANY($1)
		UNION ALL
		SELECT s.parent_id FROM com_nalet_katalog_items s
		JOIN com_nalet_katalog_items e ON e.parent_id = s.id AND e.type = 'episode'
		WHERE s.type = 'season' AND s.parent_id = ANY($1)
	) of GROUP BY of.id`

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
