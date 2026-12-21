package store

// Which episodes belong to a series: those whose parent_id is the series, and
// those whose parent is a season of it. Both forms are written, and one series
// may have both. An episode has one parent, so it belongs once.

// SeriesEpisodesSQL is, in SQL, a row (series_id, id) for each episode of the
// series series picks, a comparison with a series' id such as "= $1" or
// "= ANY($1)".
func SeriesEpisodesSQL(series string) string {
	return `SELECT e.parent_id AS series_id, e.id FROM com_nalet_katalog_items e
		WHERE e.type = 'episode' AND e.parent_id ` + series + `
		UNION ALL
		SELECT s.parent_id, e.id FROM com_nalet_katalog_items s
		JOIN com_nalet_katalog_items e ON e.parent_id = s.id AND e.type = 'episode'
		WHERE s.type = 'season' AND s.parent_id ` + series
}

// EpisodesOfSQL is, in SQL, the ids of the episodes of the series whose id is
// the parameter param ("$1").
func EpisodesOfSQL(param string) string {
	return `SELECT id FROM (` + SeriesEpisodesSQL("= "+param) + `) episodes`
}
