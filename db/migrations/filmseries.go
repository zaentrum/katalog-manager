package migrations

import _ "embed"

// FilmSeries is 072_film_series.sql: which films were asked for their series
// of films, and which series for their name, text and pictures.
//
//go:embed 072_film_series.sql
var FilmSeries string
