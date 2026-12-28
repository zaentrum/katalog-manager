package store

import (
	"context"
	"strings"
)

// RecordPaths are the columns of the catalog that hold a file's or a folder's
// full path in this container, by their table. A new column that holds one has to
// be written down here: a test reads the catalog's schema, and fails otherwise.
var RecordPaths = map[string][]string{
	"com_nalet_katalog_chapterreads":     {"path"},
	"com_nalet_katalog_filelinks":        {"path"},
	"com_nalet_katalog_fontassets":       {"path"},
	"com_nalet_katalog_itemdiagnostics":  {"sourcepath"},
	"com_nalet_katalog_itemextras":       {"sourcepath", "recordpath", "packagepath"},
	"com_nalet_katalog_itemsources":      {"arrivalpath", "recorddir", "trashpath"},
	"com_nalet_katalog_itemtrailerlinks": {"localpath"},
	"com_nalet_katalog_itemversions":     {"dir"},
	"com_nalet_katalog_pictureareas":     {"path"},
	"com_nalet_katalog_playbackassets":   {"path"},
	"com_nalet_katalog_sidecarfiles":     {"path"},
	"com_nalet_katalog_subtitleassets":   {"path", "styledpath"},
}

// recordsUnder is how many rows of RecordPaths' tables name the folder place or
// what lies in it. A table or a column the catalog does not have yet names
// nothing.
func recordsUnder(ctx context.Context, q querier, place string) (n int, err error) {
	for table, columns := range RecordPaths {
		var there []string
		if err := q.QueryRow(ctx, `SELECT COALESCE(array_agg(attname::text), '{}') FROM pg_attribute
			WHERE attrelid = to_regclass($1) AND attname = ANY($2::text[]) AND NOT attisdropped`, table, columns).Scan(&there); err != nil {
			return 0, err
		}
		if len(there) == 0 {
			continue
		}
		var under []string
		for _, column := range there {
			under = append(under, column+` = $1 OR starts_with(`+column+`, $1 || '/')`)
		}
		var rows int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+strings.Join(under, " OR "), place).Scan(&rows); err != nil {
			return 0, err
		}
		n += rows
	}
	return n, nil
}
