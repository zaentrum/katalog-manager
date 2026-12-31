package scanner

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// NameFields reads the title and the year that the name of the item's file says,
// as a scan takes them of a new one: for a title an admin gives back which no
// other source names. A series is named by the folder, or the file, of one of
// its episodes, the one the scanner made it under first. An item without a file
// that names it has none.
func (s *Scanner) NameFields(ctx context.Context, id string) (store.NameFields, error) {
	return NameFieldsOf(ctx, s.st.Pool(), id, s.cfg.NFSRoot)
}

// NameFieldsOf is NameFields read through q; root is the default folder.
func NameFieldsOf(ctx context.Context, q store.Querier, id, root string) (store.NameFields, error) {
	var none store.NameFields
	var typ, made string
	err := q.QueryRow(ctx, `SELECT type, COALESCE(to_jsonb(i)->>'scantitle', '') FROM com_nalet_katalog_items i WHERE i.id = $1`,
		id).Scan(&typ, &made)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	of := `SELECT $1::varchar`
	if typ == "series" {
		of = store.EpisodesOfSQL("$1")
	}
	// An original in the library is named original.<ext> there: what it was
	// called as it came is its source's name.
	rows, err := q.Query(ctx, `SELECT path FROM (
			SELECT a.path, 0 AS nth, NOT COALESCE(a.isprimary, false) AS other, a.id FROM com_nalet_katalog_playbackassets a
				WHERE a.item_id IN (`+of+`) AND COALESCE(a.kind, '') NOT IN ('packaged', 'trailer')
			UNION ALL SELECT s.arrivalpath, 1, false, s.id FROM com_nalet_katalog_itemsources s
				WHERE s.item_id IN (`+of+`) AND s.arrivalpath IS NOT NULL
			UNION ALL SELECT s.filename, 2, false, s.id FROM com_nalet_katalog_itemsources s WHERE s.item_id IN (`+of+`)
		) files ORDER BY nth, other, path, id LIMIT 500`, id)
	if err != nil {
		return none, err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return none, err
	}
	if typ == "series" {
		return seriesNamed(paths, made, root), nil
	}
	for _, p := range paths {
		if name := path.Base(p); !library.IsOriginalName(name) {
			return store.NameFields{Title: extractTitle(name, typ), Year: extractYear(name)}, nil
		}
	}
	return none, nil
}

// seriesNamed is what names the series whose episodes' files lie at paths: what
// gives the name the scanner made it under (made), else what names the show of
// the first file below root, the default folder; else made.
func seriesNamed(paths []string, made, root string) store.NameFields {
	named := func(raw string) store.NameFields {
		f := store.NameFields{Title: showTitle(raw)}
		if y := showYear(raw); y > 0 && y <= 9999 {
			year := int32(y)
			f.Year = &year
		}
		return f
	}
	root = strings.TrimSuffix(root, "/") + "/"
	var first store.NameFields
	for _, p := range paths {
		name := path.Base(p)
		dirs := strings.Split(path.Dir(p), "/")
		// The nearest folder first: a season's is none that names the show.
		for i := len(dirs) - 1; i >= 0 && made != ""; i-- {
			if strings.EqualFold(showTitle(dirs[i]), made) {
				return named(dirs[i])
			}
		}
		if library.IsOriginalName(name) {
			continue
		}
		if made != "" && strings.EqualFold(showTitle(beforeNumber(name)), made) {
			return named(beforeNumber(name))
		}
		if rel, below := strings.CutPrefix(p, root); below && first.Title == "" {
			first = named(showName(rel, name))
		}
	}
	if first.Title == "" {
		first.Title = made
	}
	return first
}
