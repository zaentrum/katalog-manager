package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/details"
)

// The files beside a title (migration 071), and which of a title's fields an
// admin set by hand.

const (
	sidecarFilesTable = "com_nalet_katalog_sidecarfiles"
	handFieldsTable   = "com_nalet_katalog_handfields"
)

// SidecarDetails is the role of a title's details file.
const SidecarDetails = "details"

// SidecarFile is the record of a file beside a title.
type SidecarFile struct {
	ItemID, Role, Path string
	Size               int64
	// Modified is when the file was last modified as it was read; nil: it
	// is read again.
	Modified *time.Time
	ReadAt   time.Time
	Readable bool
	// Gave is what a details file gave; of one that can no longer be read,
	// what it gave before.
	Gave details.Gave
}

// EnsureSidecarFiles applies db/migrations/071_sidecar_files.sql when it is
// missing. Without it no file beside a title is read.
func (s *Store) EnsureSidecarFiles(ctx context.Context) error {
	return s.applyLocked(ctx, sidecarFilesReady, migrations.SidecarFiles)
}

// SidecarFilesReady reports whether migration 071 is in place.
func (s *Store) SidecarFilesReady(ctx context.Context, q Querier) (bool, error) {
	if s.sidecars.Load() {
		return true, nil
	}
	ok, err := sidecarFilesReady(ctx, q)
	if ok {
		s.sidecars.Store(true)
	}
	return ok, err
}

func sidecarFilesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND to_regclass($2::text) IS NOT NULL`,
		sidecarFilesTable, handFieldsTable).Scan(&ok)
	return ok, err
}

const sidecarCols = "item_id, role, path, COALESCE(sizebytes, 0), modifiedat, readat, readable, gave"

func sidecarRows(ctx context.Context, q querier, where string, args ...any) ([]SidecarFile, error) {
	rows, err := q.Query(ctx, `SELECT `+sidecarCols+` FROM `+sidecarFilesTable+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SidecarFile
	for rows.Next() {
		var f SidecarFile
		var gave []byte
		if err := rows.Scan(&f.ItemID, &f.Role, &f.Path, &f.Size, &f.Modified, &f.ReadAt, &f.Readable, &gave); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(gave, &f.Gave); err != nil {
			f.Gave, f.Modified = details.Gave{}, nil // read again
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SidecarFilesOf is the records of the files beside the item, by role and path.
func (s *Store) SidecarFilesOf(ctx context.Context, q Querier, itemID string) ([]SidecarFile, error) {
	return sidecarRows(ctx, q, `WHERE item_id = $1 ORDER BY role, path COLLATE "C"`, itemID)
}

// DetailsFileStates is the records of the details files without what they gave,
// by item: of every item, or of itemID alone. It is what tells a scan which
// files to read.
func (s *Store) DetailsFileStates(ctx context.Context, itemID string) (map[string][]SidecarFile, error) {
	rows, err := s.pool.Query(ctx, `SELECT item_id, path, COALESCE(sizebytes, 0), modifiedat, readable
		FROM `+sidecarFilesTable+` WHERE role = $1 AND ($2 = '' OR item_id = $2)`, SidecarDetails, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]SidecarFile{}
	for rows.Next() {
		f := SidecarFile{Role: SidecarDetails}
		if err := rows.Scan(&f.ItemID, &f.Path, &f.Size, &f.Modified, &f.Readable); err != nil {
			return nil, err
		}
		out[f.ItemID] = append(out[f.ItemID], f)
	}
	return out, rows.Err()
}

// DetailsGive is what the details files among records give together, the first
// by path winning where several give a field (a show in several folders).
func DetailsGive(records []SidecarFile) details.Gave {
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b SidecarFile) int { return strings.Compare(a.Path, b.Path) })
	var all []details.Gave
	for _, f := range sorted {
		if f.Role == SidecarDetails {
			all = append(all, f.Gave)
		}
	}
	return details.Merge(all...)
}

// PutDetails keeps the records put of the item's details files, forgets those
// of the paths drop, and gives the item what its files now give, in one
// transaction with the item's row locked, so that no enrichment writes
// between. A locked title is not written, nor a field an admin set by hand. It
// answers the fields the files gave before and give no more, and that nothing
// else holds: those are enrichment's again.
func (s *Store) PutDetails(ctx context.Context, itemID string, put []SidecarFile, drop []string) (lost []string, err error) {
	err = Again(func() error {
		lost, err = s.putDetails(ctx, itemID, put, drop)
		return err
	})
	return lost, err
}

func (s *Store) putDetails(ctx context.Context, itemID string, put []SidecarFile, drop []string) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	err = tx.QueryRow(ctx, `SELECT COALESCE(metadatalocked, false) FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		itemID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // the title went meanwhile
	}
	if err != nil {
		return nil, err
	}
	of := `WHERE item_id = $1 AND role = $2`
	had, err := sidecarRows(ctx, tx, of, itemID, SidecarDetails)
	if err != nil {
		return nil, err
	}
	before := DetailsGive(had).Fields()
	if len(drop) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM `+sidecarFilesTable+` WHERE item_id = $1 AND role = $2 AND path = ANY($3)`,
			itemID, SidecarDetails, drop); err != nil {
			return nil, err
		}
	}
	for _, f := range put {
		gave, err := json.Marshal(f.Gave)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+sidecarFilesTable+`
			(item_id, role, path, sizebytes, modifiedat, readat, readable, gave) VALUES ($1, $2, $3, $4, $5, now(), $6, $7::jsonb)
			ON CONFLICT (item_id, role, path) DO UPDATE SET sizebytes = excluded.sizebytes, modifiedat = excluded.modifiedat,
				readat = excluded.readat, readable = excluded.readable,
				gave = CASE WHEN excluded.readable THEN excluded.gave ELSE `+sidecarFilesTable+`.gave END`,
			itemID, SidecarDetails, f.Path, f.Size, f.Modified, f.Readable, string(gave)); err != nil {
			return nil, err
		}
	}
	has, err := sidecarRows(ctx, tx, of, itemID, SidecarDetails)
	if err != nil {
		return nil, err
	}
	gave := DetailsGive(has)
	hand, err := handFieldsOf(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	var lost []string
	if !locked {
		if err := writeDetails(ctx, tx, itemID, gave, hand); err != nil {
			return nil, err
		}
		after := gave.Fields()
		for field := range before {
			if !after[field] && !hand[field] {
				lost = append(lost, field)
			}
		}
		slices.Sort(lost)
	}
	return lost, tx.Commit(ctx)
}

// writeDetails gives the item, in tx, the fields gave gives and no admin set by
// hand. A title that has them already is not written.
func writeDetails(ctx context.Context, tx pgx.Tx, itemID string, gave details.Gave, hand map[string]bool) error {
	var title, sort, description *string
	var year *int32
	var rating *float64
	if gave.Title != "" && !hand[details.Title] {
		lower := strings.ToLower(gave.Title)
		title, sort = &gave.Title, &lower
	}
	if !hand[details.Year] {
		year = gave.Year
	}
	if gave.Description != "" && !hand[details.Description] {
		description = &gave.Description
	}
	if !hand[details.Rating] {
		rating = gave.Rating
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET
			title = COALESCE($2::text, title), sorttitle = COALESCE($3::text, sorttitle), year = COALESCE($4::int, year),
			description = COALESCE($5::text, description), rating = COALESCE($6::numeric(3,1), rating), modifiedat = now()
		WHERE id = $1 AND (title, sorttitle, year, description, rating) IS DISTINCT FROM
			(COALESCE($2::text, title), COALESCE($3::text, sorttitle), COALESCE($4::int, year),
			 COALESCE($5::text, description), COALESCE($6::numeric(3,1), rating))`,
		itemID, title, sort, year, description, rating); err != nil {
		return err
	}
	if len(gave.Genres) == 0 || hand[details.Genres] {
		return nil
	}
	have, err := genreNamesOf(ctx, tx, itemID)
	if err != nil || sameNames(have, gave.Genres) {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, itemID); err != nil {
		return err
	}
	for _, name := range gave.Genres {
		if err := addGenreIn(ctx, tx, itemID, name); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = $1`, itemID)
	return err
}

func genreNamesOf(ctx context.Context, q querier, itemID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT g.name FROM com_nalet_katalog_itemgenres x
		JOIN com_nalet_katalog_genres g ON g.id = x.genre_id WHERE x.item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// sameNames reports whether a and b name the same, whatever the order and how
// often.
func sameNames(a, b []string) bool {
	set := func(names []string) []string {
		out := slices.Clone(names)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(set(a), set(b))
}

// addGenreIn gives the item the genre of the name, found or made.
func addGenreIn(ctx context.Context, tx pgx.Tx, itemID, name string) error {
	var genreID string
	err := tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_genres WHERE name = $1 ORDER BY id LIMIT 1`, name).Scan(&genreID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_genres (id, name)
			VALUES (gen_random_uuid()::varchar, $1) RETURNING id`, name).Scan(&genreID)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		VALUES (gen_random_uuid()::varchar, $1, $2)`, itemID, genreID)
	return err
}

// handFieldsOf are the fields of the item an admin set by hand.
func handFieldsOf(ctx context.Context, q querier, itemID string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `SELECT field FROM `+handFieldsTable+` WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	fields, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range fields {
		out[f] = true
	}
	return out, nil
}

// setHandFields records, in tx, that an admin set the fields of the item.
func setHandFields(ctx context.Context, tx pgx.Tx, itemID string, fields []string) error {
	for _, f := range fields {
		if _, err := tx.Exec(ctx, `INSERT INTO `+handFieldsTable+` (item_id, field) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, itemID, f); err != nil {
			return err
		}
	}
	return nil
}

// ReadSidecarsAgain has the item's files beside it read again at the next scan
// that meets them, whether they changed or not.
func (s *Store) ReadSidecarsAgain(ctx context.Context, q Querier, itemID string) error {
	_, err := q.Exec(ctx, `UPDATE `+sidecarFilesTable+` SET modifiedat = NULL WHERE item_id = $1 AND modifiedat IS NOT NULL`, itemID)
	return err
}

// deleteSidecarsOf removes, in tx, what is kept of the items' files beside them
// and of the fields set by hand, on a catalog that has the tables (071).
func deleteSidecarsOf(ctx context.Context, tx pgx.Tx, ids []string) error {
	ready, err := sidecarFilesReady(ctx, tx)
	if err != nil || !ready {
		return err
	}
	for _, t := range []string{sidecarFilesTable, handFieldsTable} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE item_id = ANY($1)`, ids); err != nil {
			return err
		}
	}
	return nil
}
