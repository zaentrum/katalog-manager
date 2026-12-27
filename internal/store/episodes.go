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

// allSeriesEpisodesSQL is SeriesEpisodesSQL for a query of every series: a row
// for each episode, its columns and series_id, the id of what it hangs under,
// the series itself or the series of its season.
const allSeriesEpisodesSQL = `SELECT CASE WHEN p.type = 'season' THEN p.parent_id ELSE e.parent_id END AS series_id, e.*
	FROM com_nalet_katalog_items e LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id
	WHERE e.type = 'episode'`

// SeriesOfSQL is the same the other way round: in SQL, the id of the series of
// an item whose parent is joined as parent and its parent's parent as
// grandparent. It is the parent, or the series of a parent that is a season;
// NULL for a season of no series, and for an item without a parent.
func SeriesOfSQL(parent, grandparent string) string {
	return `CASE WHEN ` + parent + `.type = 'season'
		THEN CASE WHEN ` + grandparent + `.type = 'series' THEN ` + grandparent + `.id END
		ELSE ` + parent + `.id END`
}

// EpisodesOfSQL is, in SQL, the ids of the episodes of the series whose id is
// the parameter param ("$1").
func EpisodesOfSQL(param string) string {
	return `SELECT id FROM (` + SeriesEpisodesSQL("= "+param) + `) episodes`
}

// RemovedWithSQL is, in SQL, the ids of what is removed with the series or the
// season whose id is the parameter param ("$1"): its episodes (a season's are
// those directly under it), and whatever else stands directly under it, a
// series' seasons.
func RemovedWithSQL(param string) string {
	return EpisodesOfSQL(param) + ` UNION SELECT id FROM com_nalet_katalog_items WHERE parent_id = ` + param
}

// UnderSQL is, in SQL, a row (id) for each item that stands under the item
// whose id is the parameter param ("$1"), at any depth: each once, the item
// itself too when its parents lead back to it.
func UnderSQL(param string) string {
	return `WITH RECURSIVE under(id) AS (
		SELECT id FROM com_nalet_katalog_items WHERE parent_id = ` + param + `
		UNION SELECT c.id FROM com_nalet_katalog_items c JOIN under ON c.parent_id = under.id)
		SELECT id FROM under`
}
