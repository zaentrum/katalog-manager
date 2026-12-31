package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// ItemWrite carries item fields for create/update. Nil = unset (left unchanged
// on update; defaulted on create).
type ItemWrite struct {
	Type           *string
	Title          *string
	SortTitle      *string
	Year           *int32
	Description    *string
	Rating         *float64
	DurationMs     *int64
	ParentID       *string
	SeasonNumber   *int32
	EpisodeNumber  *int32
	Tagline        *string
	MetadataLocked *bool // true = manual edit; the enricher leaves metadata alone
	// LibraryID is the library whose folder holds the file of a title an ingest
	// makes; nil: the catalog places the title. Only InsertIngested reads it.
	LibraryID *string
}

// CreateItem inserts a new item. type and title are required, and a parent the
// catalog does not have is ErrNoParent.
func (s *Store) CreateItem(ctx context.Context, w ItemWrite) (*model.Item, error) {
	if w.Type == nil || *w.Type == "" || w.Title == nil || *w.Title == "" {
		return nil, errors.New("type and title are required")
	}
	var i model.Item
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := HoldParent(ctx, tx, w.ParentID); err != nil {
			return err
		}
		if err := scanItemBase(tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_items
			(id, createdat, modifiedat, type, title, sorttitle, year, description, rating, durationms,
			 parent_id, seasonnumber, episodenumber, tagline)
			VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			RETURNING `+itemBaseCols,
			*w.Type, *w.Title, w.SortTitle, w.Year, w.Description, w.Rating, w.DurationMs,
			w.ParentID, w.SeasonNumber, w.EpisodeNumber, w.Tagline), &i); err != nil {
			return err
		}
		return s.onNewTitlesStorage(ctx, tx, i.ID)
	})
	if err != nil {
		return nil, err
	}
	return &i, nil
}

// IngestExternalFile registers a file that appeared in the library at absPath
// as a new item with a primary playback asset — the same shape the scanner
// creates (com_nalet_katalog_items + a primary playbackasset), so the file
// flows the normal enrich→analyze→transcode→package pipeline. Idempotent on the
// asset path: if the path already maps to an item, that item id is returned and
// created=false (a re-ingest is a no-op). The caller seeds the scan step +
// emits discovered exactly as the scanner does on a fresh insert.
//
// Neutral: this is "register an external file into the catalog", identical to
// what the scanner does for the media root — it knows nothing of where the file
// came from.
func (s *Store) IngestExternalFile(ctx context.Context, w ItemWrite, absPath string, sizeBytes int64) (itemID string, created bool, err error) {
	return IngestFile(ctx, s.pool, w, absPath, sizeBytes)
}

// IngestFile is IngestExternalFile in q: a transaction takes the file in with
// whatever else the ingest writes, all or nothing.
func IngestFile(ctx context.Context, q Querier, w ItemWrite, absPath string, sizeBytes int64) (itemID string, created bool, err error) {
	if w.Type == nil || *w.Type == "" || w.Title == nil || *w.Title == "" {
		return "", false, errors.New("type and title are required")
	}
	if absPath == "" {
		return "", false, errors.New("path is required")
	}
	// Already ingested at this path? Return the existing item (idempotent).
	var existing *string
	if err := q.QueryRow(ctx,
		`SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1 LIMIT 1`, absPath).
		Scan(&existing); err != nil && err != pgx.ErrNoRows {
		return "", false, err
	}
	if existing != nil {
		return *existing, false, nil
	}
	if itemID, err = InsertIngested(ctx, q, w); err != nil {
		return "", false, err
	}
	if _, err = q.Exec(ctx,
		`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary)
		 VALUES (gen_random_uuid()::varchar, $1, $2, $3, true)`,
		itemID, absPath, sizeBytes); err != nil {
		return "", false, err
	}
	return itemID, true, nil
}

// InsertIngested inserts the item w, in q, as an ingest makes one: its sort
// title the one given or its title, its metadata unlocked unless w locks it,
// and no file; IngestFile gives it its file. It answers its id.
func InsertIngested(ctx context.Context, q Querier, w ItemWrite) (string, error) {
	if w.Type == nil || *w.Type == "" || w.Title == nil || *w.Title == "" {
		return "", errors.New("type and title are required")
	}
	sort := ""
	if w.SortTitle != nil {
		sort = *w.SortTitle
	} else {
		sort = *w.Title
	}
	// metadatalocked is NOT NULL — default a nil pointer to false (unlocked: let
	// the enricher fill artwork/metadata from TMDB).
	locked := false
	if w.MetadataLocked != nil {
		locked = *w.MetadataLocked
	}
	args := []any{*w.Type, *w.Title, sort, w.Year, w.Description, w.Rating, w.DurationMs,
		w.ParentID, w.SeasonNumber, w.EpisodeNumber, w.Tagline, locked}
	col, value := "", ""
	if w.LibraryID != nil {
		col, value, args = ", library_id", ", $13", append(args, *w.LibraryID)
	}
	var itemID string
	err := q.QueryRow(ctx, `INSERT INTO com_nalet_katalog_items
		(id, createdat, modifiedat, type, title, sorttitle, year, description, rating, durationms,
		 parent_id, seasonnumber, episodenumber, tagline, metadatalocked`+col+`)
		VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12`+value+`)
		RETURNING id`, args...).Scan(&itemID)
	return itemID, err
}

// ErrRecordedIdentity refuses a change of a recorded item's type or parent
// (platform-library/1, 2.1): its item.json, written once, holds them, and
// its folder in the library is placed by them. An episode is renumbered in
// its metadata instead (library.numbering of metadata.json).
var ErrRecordedIdentity = errors.New("a recorded item keeps its identity")

// ErrNoParent refuses to put an item under a parent the catalog does not have:
// a hand-over can have removed the series a form was opened with.
var ErrNoParent = errors.New("the parent is no item of the catalog")

// HoldParent holds in tx the parent an item is to get, until it is under it:
// ErrNoParent when the catalog does not have it. nil and "" name none.
func HoldParent(ctx context.Context, tx pgx.Tx, parent *string) error {
	if parent == nil || *parent == "" {
		return nil
	}
	var is bool
	err := tx.QueryRow(ctx, `SELECT true FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE`, *parent).Scan(&is)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNoParent, *parent)
	}
	return err
}

// parentThere holds in tx the parent the item id is to get, so that it does not
// go before the item is under it; ErrNoParent when it is not there. One that is
// not there and is the item's already changes nothing: nil.
func parentThere(ctx context.Context, tx pgx.Tx, id, parent string) (*string, error) {
	err := HoldParent(ctx, tx, &parent)
	if err == nil {
		return &parent, nil
	}
	if !errors.Is(err, ErrNoParent) {
		return nil, err
	}
	var is bool
	err = tx.QueryRow(ctx, `SELECT true FROM com_nalet_katalog_items WHERE id = $1 AND parent_id = $2 FOR NO KEY UPDATE`, id, parent).Scan(&is)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNoParent, parent)
	}
	return nil, err
}

// UpdateItem updates the provided (non-nil) fields and bumps modifiedat. A
// recorded item (its item.json written) keeps its type and its parent:
// ErrRecordedIdentity. A parent the catalog does not have is ErrNoParent. One
// the database gives up three times as a deadlock is ErrBusy.
func (s *Store) UpdateItem(ctx context.Context, id string, w ItemWrite) (i *model.Item, err error) {
	err = Again(func() error {
		i, err = s.updateItem(ctx, id, w)
		return err
	})
	return i, err
}

func (s *Store) updateItem(ctx context.Context, id string, w ItemWrite) (*model.Item, error) {
	if w.Type != nil || w.ParentID != nil {
		var typ string
		var parent, recorded *string
		// The column of migration 040 read by name, so that a catalog
		// without it reads none.
		err := s.pool.QueryRow(ctx, `SELECT type, parent_id, to_jsonb(i)->>'recordedat' FROM com_nalet_katalog_items i
			WHERE id = $1`, id).Scan(&typ, &parent, &recorded)
		if err != nil && err != pgx.ErrNoRows {
			return nil, err
		}
		if recorded != nil {
			switch {
			case w.Type != nil && *w.Type != typ:
				return nil, fmt.Errorf("%w: item %s was recorded with the type %s, which its item.json says", ErrRecordedIdentity, id, typ)
			case w.ParentID != nil && (parent == nil || *w.ParentID != *parent):
				return nil, fmt.Errorf("%w: item %s was recorded under %s, which its item.json says; renumber it in its metadata",
					ErrRecordedIdentity, id, derefOr(parent, "no parent"))
			}
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if w.ParentID != nil {
		if w.ParentID, err = parentThere(ctx, tx, id, *w.ParentID); err != nil {
			return nil, err
		}
	}
	// Refused by nothing any more, it is a person's.
	if err := byHand(ctx, tx, id); err != nil {
		return nil, err
	}
	// With the files beside titles (migration 071) the fields an admin sets
	// are noted, so that a title's details file does not change them.
	sidecars, err := s.SidecarFilesReady(ctx, tx)
	if err != nil {
		return nil, err
	}
	var was itemTexts
	if sidecars {
		err = tx.QueryRow(ctx, `SELECT title, sorttitle, year, description, tagline, rating, COALESCE(metadatalocked, false)
			FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, id).
			Scan(&was.title, &was.sorttitle, &was.year, &was.description, &was.tagline, &was.rating, &was.locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var i model.Item
	err = scanItemBase(tx.QueryRow(ctx, `UPDATE com_nalet_katalog_items SET
		type          = COALESCE($2, type),
		title         = COALESCE($3, title),
		sorttitle     = COALESCE($4, sorttitle),
		year          = COALESCE($5, year),
		description   = COALESCE($6, description),
		rating        = COALESCE($7, rating),
		durationms    = COALESCE($8, durationms),
		parent_id     = COALESCE($9, parent_id),
		seasonnumber  = COALESCE($10, seasonnumber),
		episodenumber = COALESCE($11, episodenumber),
		tagline       = COALESCE($12, tagline),
		metadatalocked = COALESCE($13, metadatalocked),
		modifiedat    = now()
		WHERE id = $1 RETURNING `+itemBaseCols,
		id, w.Type, w.Title, w.SortTitle, w.Year, w.Description, w.Rating, w.DurationMs,
		w.ParentID, w.SeasonNumber, w.EpisodeNumber, w.Tagline, w.MetadataLocked), &i)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sidecars {
		fields, err := s.TitleFieldsReady(ctx, tx)
		if err != nil {
			return nil, err
		}
		// A title given back: its files are read again and give their values.
		// Its tags and an age emptied by hand stay an admin's, as nothing
		// else gives them.
		if was.locked && w.MetadataLocked != nil && !*w.MetadataLocked {
			if err := s.SettleFieldSources(ctx, tx, id); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM `+handFieldsTable+` WHERE item_id = $1 AND field NOT IN ('`+FieldTags+`', '`+FieldMinAge+`')`,
				id); err != nil {
				return nil, err
			}
			if err := s.ReadSidecarsAgain(ctx, tx, id); err != nil {
				return nil, err
			}
		}
		changed := was.changedBy(w)
		if fields {
			// What was typed is no source's any more, also once it is given back.
			if err := NoteFieldSources(ctx, tx, id, allFrom(SourceFileName, changed...)); err != nil {
				return nil, err
			}
			// Locked again, a title keeps what was given back since.
			if w.MetadataLocked != nil {
				if err := noteBackOfLocked(ctx, tx, id, nil); err != nil {
					return nil, err
				}
				if *w.MetadataLocked {
					changed = append(changed, lockKeeps...)
				}
			}
		}
		if err := setHandFields(ctx, tx, id, changed); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &i, nil
}

// itemTexts is what an item holds of the fields a details file can give, its
// sort title, which a file's title brings along, and its tagline, as it was
// before a write.
type itemTexts struct {
	title, sorttitle, description, tagline *string
	year                                   *int32
	rating                                 *float64
	locked                                 bool
}

// changedBy are the fields w gives another value than the item had: what an
// admin set, as against what a form sends back unchanged.
func (t itemTexts) changedBy(w ItemWrite) []string {
	var out []string
	if w.Title != nil && (t.title == nil || *w.Title != *t.title) {
		out = append(out, details.Title)
	}
	if w.SortTitle != nil && *w.SortTitle != derefOr(t.sorttitle, "") {
		out = append(out, HandSortTitle)
	}
	if w.Year != nil && (t.year == nil || *w.Year != *t.year) {
		out = append(out, details.Year)
	}
	if w.Description != nil && *w.Description != derefOr(t.description, "") {
		out = append(out, details.Description)
	}
	if w.Tagline != nil && *w.Tagline != derefOr(t.tagline, "") {
		out = append(out, FieldTagline)
	}
	if w.Rating != nil && (t.rating == nil || math.Abs(*w.Rating-*t.rating) >= 0.05) {
		out = append(out, details.Rating)
	}
	return out
}

// itemChildTables hold rows keyed by item_id that must be removed with the item
// (the CAP compositions). Ordered children-first. The tables of a migration
// that may not be applied go with them where they exist (trackTables, the
// fonts of migration 053, the extras, the originals and versions of migration
// 040).
var itemChildTables = []string{
	"com_nalet_katalog_itemgenres",
	"com_nalet_katalog_itempeople",
	"com_nalet_katalog_itemtags",
	"com_nalet_katalog_itemexternalids",
	"com_nalet_katalog_itemartwork",
	"com_nalet_katalog_itemartworkdata",
	"com_nalet_katalog_playbackassets",
	"com_nalet_katalog_subtitleassets",
	"com_nalet_katalog_mediasegments",
	"com_nalet_katalog_itemchapters",
	"com_nalet_katalog_itemtrailerlinks",
	"com_nalet_katalog_itemdiagnostics",
	"com_nalet_katalog_itemprocessingsteps",
}

// deleteAndRecordItems removes items and writes one deletion-log row for each
// item it removed — one statement, so the log holds exactly the rows that went.
// now() is the transaction's start: everything one delete removes shares one
// deletedat. An id deleted before (and re-created since) has its row replaced
// by this, its latest, deletion.
const deleteAndRecordItems = `
	WITH gone AS (
		DELETE FROM com_nalet_katalog_items WHERE id = ANY($1)
		RETURNING id, type, title
	)
	INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedat, deletedby, reason)
	SELECT id, left(COALESCE(type, ''), 20), left(COALESCE(title, ''), 255),
	       now() AT TIME ZONE 'utc', $2, $3
	FROM gone
	ON CONFLICT (id) DO UPDATE SET
		type = EXCLUDED.type, title = EXCLUDED.title, deletedat = EXCLUDED.deletedat,
		deletedby = EXCLUDED.deletedby, reason = EXCLUDED.reason`

// DeleteItems removes the given items and all their facet rows (their extras
// too) in ONE transaction (the remover takes a series and its episodes
// together), and in that same transaction records every item it removes in
// the deletion log, attributed to d. A person the items credited whom no
// other title credits goes with them, recorded in the log too
// (DeleteUncreditedPeople). If the log cannot be written, nothing is deleted.
// Returns the number of items removed; an id that does not exist is skipped
// and leaves no row.
func (s *Store) DeleteItems(ctx context.Context, ids []string, d Deletion) (int64, error) {
	n, _, err := s.DeleteItemsAndUnlink(ctx, ids, d)
	return n, err
}

// DeleteItemsAndUnlink is DeleteItems, and it answers the episodes it kept:
// those the file of an item it removed covered besides it (migration 045),
// which are no items of ids. Each stays an item of its own, unlinked, with no
// file now, its steps saying so; one the delete removes takes its link with
// it, and its holder, kept, is marked changed (its file covers one episode
// fewer). One the database gives up three times as a deadlock is ErrBusy.
func (s *Store) DeleteItemsAndUnlink(ctx context.Context, ids []string, d Deletion) (n int64, unlinked []string, err error) {
	err = Again(func() error {
		n, unlinked, err = s.deleteItemsAndUnlink(ctx, ids, d)
		return err
	})
	return n, unlinked, err
}

func (s *Store) deleteItemsAndUnlink(ctx context.Context, ids []string, d Deletion) (int64, []string, error) {
	if len(ids) == 0 {
		return 0, nil, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	n, unlinked, err := DeleteItemsIn(ctx, tx, ids, d)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return n, unlinked, nil
}

// holdSeriesOf holds, in tx, the series the episodes among ids are of, before
// their rows: their delete marks the series changed (migration 041), and whoever
// changes a series' match holds the series before its episodes. A removal of a
// title with its files holds the episode's row long before, while it looks at its
// storage, and keeps no series waiting for that: it and a match may be a
// deadlock here, before a file of it is gone, which the database ends and both
// try again (Again).
func holdSeriesOf(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE type = 'series' AND NOT (id = ANY($1)) AND id IN (
			SELECT CASE WHEN p.type = 'series' THEN p.id ELSE p.parent_id END FROM com_nalet_katalog_items e
			JOIN com_nalet_katalog_items p ON p.id = e.parent_id WHERE e.id = ANY($1) AND e.type = 'episode')
		ORDER BY id FOR NO KEY UPDATE`, ids)
	return err
}

// DeleteItemsIn is DeleteItemsAndUnlink in tx, the caller's to commit: a
// removal deletes the items' files before it does. The items are locked first:
// a step reported of one meanwhile (processing.Steps) either is written before,
// and goes with it, or finds it gone after.
func DeleteItemsIn(ctx context.Context, tx pgx.Tx, ids []string, d Deletion) (int64, []string, error) {
	if len(ids) == 0 {
		return 0, nil, nil
	}
	by, reason, err := d.values()
	if err != nil {
		return 0, nil, err
	}
	// a series before its seasons and episodes, as whoever moves or adds one
	if err := holdSeriesOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = ANY($1)
		ORDER BY CASE lower(btrim(type)) WHEN 'season' THEN 1 WHEN 'episode' THEN 2 ELSE 0 END, id FOR UPDATE`, ids); err != nil {
		return 0, nil, err
	}
	credited, err := personIDs(ctx, tx, `SELECT DISTINCT person_id FROM com_nalet_katalog_itempeople
		WHERE item_id = ANY($1)`, ids)
	if err != nil {
		return 0, nil, err
	}
	unlinked, err := uncover(ctx, tx, ids)
	if err != nil {
		return 0, nil, err
	}
	for _, t := range itemChildTables {
		if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE item_id = ANY($1)`, ids); err != nil {
			return 0, nil, err
		}
	}
	if err := deleteTracksOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if err := deleteFontsOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if err := deleteRemovedMarksOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if err := notePackagesAsked(ctx, tx, ids, d.Packages); err != nil { // while the extras are there
		return 0, nil, err
	}
	if err := deleteExtrasOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if err := deleteLibraryOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	if err := deleteSidecarsOf(ctx, tx, ids); err != nil {
		return 0, nil, err
	}
	ct, err := tx.Exec(ctx, deleteAndRecordItems, ids, by, reason)
	if err != nil {
		return 0, nil, fmt.Errorf("delete items and record them in the deletion log: %w", err)
	}
	if _, err := DeleteUncreditedPeople(ctx, tx, credited, Deletion{By: by,
		Reason: "no title credits them any more: the title that did was deleted"}); err != nil {
		return 0, nil, err
	}
	return ct.RowsAffected(), unlinked, nil
}

// uncover is what a delete of the items ids does, in tx, to the links of one
// file of several episodes (migration 045): a holder kept of a covered
// episode it removes is marked changed, and an episode kept that the file of
// a holder it removes covers is unlinked, marked changed, its steps saying it
// has no file now (processing.UncoveredReason). It answers those, by id; none
// on a catalog without the migration.
func uncover(ctx context.Context, tx pgx.Tx, ids []string) ([]string, error) {
	var ready bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'com_nalet_katalog_items'::regclass
		AND attname = 'coveredby' AND attnum > 0 AND NOT attisdropped)`).Scan(&ready); err != nil || !ready {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = now()
		WHERE NOT (id = ANY($1)) AND id IN (SELECT coveredby FROM com_nalet_katalog_items WHERE id = ANY($1) AND coveredby IS NOT NULL)`,
		ids); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH old AS (SELECT id, coveredby FROM com_nalet_katalog_items
			WHERE coveredby = ANY($1) AND NOT (id = ANY($1)) FOR UPDATE)
		UPDATE com_nalet_katalog_items i SET coveredby = NULL, modifiedat = now()
		FROM old WHERE i.id = old.id
		RETURNING i.id, old.coveredby`, ids)
	if err != nil {
		return nil, err
	}
	type kept struct{ id, holder string }
	var all []kept
	for rows.Next() {
		var k kept
		if err := rows.Scan(&k.id, &k.holder); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })
	var out []string
	for _, k := range all {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET error = $2, modifiedat = now()
			WHERE item_id = $1 AND status = 'not_applicable' AND NOT (step = ANY($3))`,
			k.id, *processing.CleanError(processing.UncoveredReason(k.holder, "that covered it was removed")),
			processing.OwnSteps); err != nil {
			return nil, err
		}
		out = append(out, k.id)
	}
	return out, nil
}

// personIDs runs a query that selects person ids.
func personIDs(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// DeleteItem removes one item and its facet rows, and records it in the
// deletion log, all in one transaction (see DeleteItems). It reports whether
// the item existed.
func (s *Store) DeleteItem(ctx context.Context, id string, d Deletion) (bool, error) {
	n, err := s.DeleteItems(ctx, []string{id}, d)
	return n > 0, err
}

// SetItemGenres replaces the item's genres, find-or-creating each by name.
func (s *Store) SetItemGenres(ctx context.Context, id string, names []string) error {
	if err := s.ByHand(ctx, id); err != nil {
		return err
	}
	sidecars, err := s.SidecarFilesReady(ctx, s.pool)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Genres an admin changes are the admin's: a title's details file leaves
	// them alone from now on.
	if sidecars {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, id); err != nil {
			return err
		}
		have, err := genreNamesOf(ctx, tx, id)
		if err != nil {
			return err
		}
		given := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == "" })
		if !sameNames(have, given) {
			if err := setHandFields(ctx, tx, id, []string{details.Genres}); err != nil {
				return err
			}
			if err := forgetGenresGone(ctx, tx, id); err != nil {
				return err
			}
			if ready, err := s.TitleFieldsReady(ctx, tx); err != nil {
				return err
			} else if ready {
				if err := NoteFieldSources(ctx, tx, id, allFrom(SourceFileName, details.Genres)); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, id); err != nil {
		return err
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		var genreID string
		err := tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_genres WHERE name = $1`, name).Scan(&genreID)
		if err == pgx.ErrNoRows {
			if err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_genres (id, name)
				VALUES (gen_random_uuid()::varchar, $1) RETURNING id`, name).Scan(&genreID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
			VALUES (gen_random_uuid()::varchar, $1, $2)`, id, genreID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetItemTags replaces the item's tags. Tags that change are set by hand, also
// where none is left.
func (s *Store) SetItemTags(ctx context.Context, id string, tags []string) error {
	if err := s.ByHand(ctx, id); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if ready, err := s.TitleFieldsReady(ctx, tx); err != nil {
		return err
	} else if ready {
		var is int
		err := tx.QueryRow(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, id).Scan(&is)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		have, readErr := tagsOf(ctx, tx, id)
		if readErr != nil {
			return readErr
		}
		given := slices.DeleteFunc(slices.Clone(tags), func(t string) bool { return t == "" })
		if err == nil && !sameNames(have, given) {
			if err := setHandFields(ctx, tx, id, []string{FieldTags}); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemtags WHERE item_id = $1`, id); err != nil {
		return err
	}
	for _, tag := range tags {
		if tag == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag)
			VALUES (gen_random_uuid()::varchar, $1, $2)`, id, tag); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func tagsOf(ctx context.Context, q querier, itemID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT tag FROM com_nalet_katalog_itemtags WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func derefOr(s *string, none string) string {
	if s == nil {
		return none
	}
	return *s
}
