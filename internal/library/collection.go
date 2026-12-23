package library

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// collectionOf is the collection field of the movie id's metadata.json (change
// L.C13 of the specification): the series of films the reference database says
// it belongs to, and, while the catalog holds the movie in the collection of
// that series, the collection's name and the movie's position in it. A position
// orders the movies; where one left the catalog it leaves a gap, and the records
// of the others stay as they are. nil for a movie of no series. A theme an admin
// put together is no series, and no record names it.
func collectionOf(ctx context.Context, q Querier, id string) (Doc, error) {
	var kept bool // migration 070
	if err := q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_collections') IS NOT NULL
		AND to_regclass('com_nalet_katalog_collectionitems') IS NOT NULL`).Scan(&kept); err != nil {
		return nil, err
	}
	cols, join := "NULL::text, NULL::int", ""
	if kept {
		cols, join = "c.name, c.position", ` LEFT JOIN (SELECT c.filmseries, c.name, n.position
			FROM com_nalet_katalog_collections c JOIN com_nalet_katalog_collectionitems n ON n.collection_id = c.id
			WHERE n.item_id = $1) c ON c.filmseries = e.externalid`
	}
	var series string
	var name *string
	var position *int64
	err := q.QueryRow(ctx, `SELECT btrim(e.externalid), `+cols+` FROM com_nalet_katalog_itemexternalids e`+join+`
		WHERE e.item_id = $1 AND e.source = 'tmdb-collection' ORDER BY e.id LIMIT 1`, id).Scan(&series, &name, &position)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !tmdbIDRE.MatchString(series) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	doc := Doc{{"tmdbCollection", series}}
	if name != nil {
		doc = append(doc, Field{"name", oneLine(*name)}, Field{"order", ptrInt(position)})
	}
	return doc, nil
}
