package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// Where a title's identity comes from (migration 073): its reference ids each
// (setby), and its name, series and numbers together (namedby).
const (
	ByFile     = "file"     // the file's name, and what enrichment matched by it
	ByHandOver = "handover" // POST /api/ingest named it
	ByPerson   = "person"   // someone set it
	// An id a title's details file gave (change L.C11, fileids.go), and one
	// that TMDB answered it knows no title of.
	ByDetails        = "details"
	ByDetailsUnknown = "details-unknown"
)

// HandedOverReady reports whether migration 073 is in place in the catalog q
// reads. Without it nothing is marked, and a title a scan made keeps what its
// file's name gave it, as before.
func HandedOverReady(ctx context.Context, q Querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT count(*) = 4 FROM pg_attribute WHERE attnum > 0 AND NOT attisdropped
		AND (attrelid = to_regclass('com_nalet_katalog_items') AND attname IN ('namedby', 'handedover', 'rematch')
		  OR attrelid = to_regclass('com_nalet_katalog_itemexternalids') AND attname = 'setby')`).Scan(&ok)
	return ok, err
}

// EnsureHandedOver applies db/migrations/073_handed_over_identity.sql when one
// of its columns is missing, under the migrations' lock, giving way to the
// readers and writers of the titles in turns (applyLockedInTurns).
func (s *Store) EnsureHandedOver(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, HandedOverReady, migrations.HandedOverIdentity)
}

// NamedBy notes, in q, what the names, series and numbers of the items ids
// come from; nothing without migration 073.
func NamedBy(ctx context.Context, q Querier, by string, ids ...string) error {
	if ok, err := HandedOverReady(ctx, q); err != nil || !ok {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET namedby = $2::varchar, handedover = handedover OR $2::varchar = 'handover'
		WHERE id = ANY($1)`, ids, by)
	return err
}

// ByHand notes that a person changes the item id, before the change is written:
// a hand-over that comes later leaves its texts, series and numbers alone, and
// so does the enrichment that would replace an old match's.
func (s *Store) ByHand(ctx context.Context, id string) error { return byHand(ctx, s.pool, id) }

func byHand(ctx context.Context, q Querier, id string) error {
	if ok, err := HandedOverReady(ctx, q); err != nil || !ok {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET namedby = 'person', rematch = false
		WHERE id = $1 AND (namedby IS DISTINCT FROM 'person' OR rematch)`, id)
	return err
}

// SetBy is a reference id of an item and where it comes from; By is "" when
// that is not known.
type SetBy struct{ ID, By string }

// ExternalIDsSetBy reads the reference ids of the item id with where each comes
// from, by source. The id of a film's series of films is none of them: it names
// no title. It needs migration 073.
func ExternalIDsSetBy(ctx context.Context, q Querier, id string) (map[string]SetBy, error) {
	rows, err := q.Query(ctx, `SELECT lower(btrim(source)), btrim(externalid), COALESCE(setby, '')
		FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source <> $2 ORDER BY id`, id, FilmSeriesSource)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SetBy{}
	for rows.Next() {
		var src string
		var v SetBy
		if err := rows.Scan(&src, &v.ID, &v.By); err != nil {
			return nil, err
		}
		if _, twice := out[src]; src != "" && v.ID != "" && !twice {
			out[src] = v
		}
	}
	return out, rows.Err()
}

// NameApart makes the title, sort title and year the item is handed over with
// what it is called apart from its details files, in q, where the catalog keeps
// that (migration 071), in place of its file's name or an old match's: it is
// searched by them, and has them back when its details file goes. A year of nil
// takes the one kept away only when drop says so.
func (s *Store) NameApart(ctx context.Context, q Querier, id, title, sortTitle string, year *int32, drop bool) error {
	if ready, err := s.SidecarFilesReady(ctx, q); err != nil || !ready {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE `+beforeFilesTable+` SET title = $2, sorttitle = $3,
		year = CASE WHEN $5 THEN $4 ELSE COALESCE($4, year) END WHERE item_id = $1`, id, title, sortTitle, year, drop)
	return err
}

// DropFileMatch takes the ids its file's name was matched to from the item id,
// in q, as it is handed over as another title. A film stays in its series of
// films, and that this is the one of the film it was is noted (NoteOtherFilm):
// the reference database has not said yet what the new one belongs to. It needs
// migration 073.
func DropFileMatch(ctx context.Context, q Querier, id string) error {
	if _, err := q.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND setby = 'file' AND source <> $2`,
		id, FilmSeriesSource); err != nil {
		return err
	}
	return noteOtherFilm(ctx, q, id)
}

// HandExternalIDs makes the ids given (each source to its id, as the catalog
// keeps them) the item's as handed over, in q: each takes the place of the one
// the item holds of its source. One an admin describes by hand gets none
// (described.go). It needs migration 073.
func HandExternalIDs(ctx context.Context, q Querier, id string, given map[string]string) error {
	if described, err := DescribedByHand(ctx, q, id); err != nil || described {
		return err
	}
	for src, ext := range given {
		if ext == "" {
			continue
		}
		if _, err := q.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND lower(btrim(source)) = $2`,
			id, src); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, 'handover')`, id, src, ext); err != nil {
			return err
		}
	}
	return nil
}
