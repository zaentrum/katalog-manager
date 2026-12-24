package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/details"
)

// Where the value of each of a title's fields comes from (migration 076, change
// K.C6). A field an admin set is in com_nalet_katalog_handfields; the source of
// any other is noted as it is written, in com_nalet_katalog_items.fieldsources.

// FieldSource is where a field's value comes from, highest first: what an admin
// set wins over a file beside the title, that over enrichment, and that over
// the file's name, which also stands for what nobody can tell the source of:
// each of the others may replace it.
type FieldSource string

const (
	SourceManual     FieldSource = "MANUAL"
	SourceFiles      FieldSource = "FILES"
	SourceEnrichment FieldSource = "ENRICHMENT"
	SourceFileName   FieldSource = "FILE_NAME"
)

// The fields of a title, beside those of a details file (details.Title and the
// others) and HandSortTitle.
const (
	FieldTagline = "tagline"
	FieldTags    = "tags"
	FieldMinAge  = "minage"
)

// notedFields are the fields whose source fieldsources notes. Tags come from an
// admin alone, and the source of a minimum age is told by its columns.
var notedFields = []string{details.Title, HandSortTitle, details.OriginalTitle, details.Year, FieldTagline,
	details.Description, details.Genres}

// lockKeeps are the fields a locked title keeps as set by hand (the triggers of
// migration 076 write them too).
var lockKeeps = []string{details.Title, HandSortTitle, details.Year, FieldTagline, details.Description}

// lockKeepsAll reports whether every field a lock keeps is set by hand: of a
// locked title, whether none was given back since.
func lockKeepsAll(hand map[string]bool) bool {
	for _, f := range lockKeeps {
		if !hand[f] {
			return false
		}
	}
	return true
}

// EnsureTitleFields applies db/migrations/076_title_fields.sql when it is
// missing, once 071 is there, giving way to the readers and writers of the
// titles in turns (applyLockedInTurns). Without it no field says its source, no
// original title is kept, and a lock keeps all of a title's texts, as before.
func (s *Store) EnsureTitleFields(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, titleFieldsReady, migrations.TitleFields)
}

// TitleFieldsReady reports whether migration 076 is in place, with 071.
func (s *Store) TitleFieldsReady(ctx context.Context, q Querier) (bool, error) {
	if s.titleFields.Load() {
		return true, nil
	}
	ok, err := titleFieldsReady(ctx, q)
	if ok {
		s.titleFields.Store(true)
	}
	return ok, err
}

func titleFieldsReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND (SELECT count(*) = 2 FROM pg_attribute
		WHERE attrelid = to_regclass('com_nalet_katalog_items') AND attname IN ('originaltitle', 'fieldsources') AND NOT attisdropped)`,
		handFieldsTable).Scan(&ok)
	if err != nil || !ok {
		return false, err
	}
	return sidecarFilesReady(ctx, q)
}

// titleFields is what a title holds of its fields, and what tells the source of
// each.
type titleFields struct {
	typ                                          string
	locked                                       bool
	title, sorttitle, original, tagline, summary string
	year, minAge, override                       *int32
	genres                                       []string
	tagged                                       bool
	noted                                        map[string]FieldSource
	hand                                         map[string]bool
	matched                                      bool
	gave                                         details.Gave // what the title's details files give
}

// matchedSQL is, in SQL, whether the item i was matched: enrichment is through
// with it, or it holds an id that nobody handed over and no details file
// gave.
const matchedSQL = `(EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
		WHERE p.item_id = i.id AND p.step = 'tmdb' AND p.status = 'done')
	OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = i.id
		AND e.source IN ('tmdb', 'tmdb-episode', 'imdb')
		AND COALESCE(to_jsonb(e)->>'setby', '') NOT IN ('handover', 'details', 'details-unknown')))`

// titleFieldsOf reads the item's fields through q, holding its row when hold;
// nil when there is no such item. The columns of migration 036 are read by
// name: a catalog without it rates nothing.
func titleFieldsOf(ctx context.Context, q querier, itemID string, hold bool) (*titleFields, error) {
	if hold {
		if _, err := q.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, itemID); err != nil {
			return nil, err
		}
	}
	var t titleFields
	var noted []byte
	var hand []string
	err := q.QueryRow(ctx, `SELECT i.type, COALESCE(i.metadatalocked, false), i.title, COALESCE(i.sorttitle, ''),
			COALESCE(i.originaltitle, ''), COALESCE(i.tagline, ''), COALESCE(i.description, ''), i.year,
			(to_jsonb(i)->>'min_age')::int, (to_jsonb(i)->>'min_age_override')::int,
			ARRAY(SELECT g.name::text FROM com_nalet_katalog_itemgenres x JOIN com_nalet_katalog_genres g ON g.id = x.genre_id
				WHERE x.item_id = i.id),
			EXISTS (SELECT 1 FROM com_nalet_katalog_itemtags x WHERE x.item_id = i.id),
			COALESCE(i.fieldsources, '{}'), ARRAY(SELECT h.field::text FROM `+handFieldsTable+` h WHERE h.item_id = i.id), `+matchedSQL+`
		FROM com_nalet_katalog_items i WHERE i.id = $1`, itemID).
		Scan(&t.typ, &t.locked, &t.title, &t.sorttitle, &t.original, &t.tagline, &t.summary, &t.year, &t.minAge, &t.override,
			&t.genres, &t.tagged, &noted, &hand, &t.matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(noted, &t.noted); err != nil {
		return nil, err
	}
	t.hand = map[string]bool{}
	for _, f := range hand {
		t.hand[f] = true
	}
	files, err := sidecarRows(ctx, q, `WHERE item_id = $1 AND role = $2`, itemID, SidecarDetails)
	if err != nil {
		return nil, err
	}
	t.gave = DetailsGive(files)
	return &t, nil
}

// has reports whether the field holds a value.
func (t *titleFields) has(field string) bool {
	switch field {
	case details.Title:
		return t.title != ""
	case HandSortTitle:
		return t.sorttitle != ""
	case details.OriginalTitle:
		return t.original != ""
	case details.Year:
		return t.year != nil
	case FieldTagline:
		return t.tagline != ""
	case details.Description:
		return t.summary != ""
	case details.Genres:
		return len(t.genres) > 0
	case FieldTags:
		return t.tagged
	case FieldMinAge:
		return t.override != nil || t.minAge != nil
	}
	return false
}

// fileGave reports whether the title's details files give the field the value
// it holds.
func (t *titleFields) fileGave(field string) bool {
	switch field {
	case details.Title:
		return t.gave.Title != "" && t.title == t.gave.Title
	case HandSortTitle:
		return t.gave.Title != "" && t.sorttitle == strings.ToLower(t.gave.Title)
	case details.OriginalTitle:
		return t.gave.OriginalTitle != "" && t.original == t.gave.OriginalTitle
	case details.Year:
		return t.gave.Year != nil && t.year != nil && *t.year == *t.gave.Year
	case details.Description:
		return t.gave.Description != "" && t.summary == t.gave.Description
	case details.Genres:
		return len(t.gave.Genres) > 0 && sameNames(t.genres, t.gave.Genres)
	}
	return false
}

// beneath is the source of the field's value but for an admin: the one noted,
// else, of a title written before sources were, the rule of migration 076.
func (t *titleFields) beneath(field string) FieldSource {
	switch noted := t.noted[field]; {
	case noted != "":
		return noted
	case t.fileGave(field):
		return SourceFiles
	case t.matched:
		return SourceEnrichment
	}
	return SourceFileName
}

// source is where the field's value comes from; "" of a field without one that
// no admin emptied.
func (t *titleFields) source(field string) FieldSource {
	switch {
	case t.hand[field]:
		return SourceManual
	case !t.has(field):
		return ""
	case field == FieldTags, field == FieldMinAge && t.override != nil:
		return SourceManual
	case field == FieldMinAge:
		return SourceEnrichment
	}
	return t.beneath(field)
}

// FieldSourcesOf is the source of each field of the item that has a value or
// that an admin emptied; nil for no item, and without migration 076.
func (s *Store) FieldSourcesOf(ctx context.Context, itemID string) (map[string]FieldSource, error) {
	if ready, err := s.TitleFieldsReady(ctx, s.pool); err != nil || !ready {
		return nil, err
	}
	t, err := titleFieldsOf(ctx, s.pool, itemID, false)
	if err != nil || t == nil {
		return nil, err
	}
	out := map[string]FieldSource{}
	for _, f := range append([]string{FieldTags, FieldMinAge}, notedFields...) {
		if src := t.source(f); src != "" {
			out[f] = src
		}
	}
	return out, nil
}

// OriginalTitleOf is the item's original title, "" for none and without
// migration 076.
func (s *Store) OriginalTitleOf(ctx context.Context, itemID string) (string, error) {
	var original string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(to_jsonb(i)->>'originaltitle', '') FROM com_nalet_katalog_items i WHERE i.id = $1`,
		itemID).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return original, err
}

// SettleFieldSources notes, in q, which holds the item's row or is about to
// write it, the source of each field that is not noted, as it is told now:
// before a match is written, whose id would have the file's name read as
// enrichment's. The value of a field an admin holds is noted as nobody's: which
// source it had before is not known. Nothing without migration 076.
func (s *Store) SettleFieldSources(ctx context.Context, q Querier, itemID string) error {
	if ready, err := s.TitleFieldsReady(ctx, q); err != nil || !ready {
		return err
	}
	t, err := titleFieldsOf(ctx, q, itemID, true)
	if err != nil || t == nil {
		return err
	}
	return settle(ctx, q, itemID, t)
}

func settle(ctx context.Context, q querier, itemID string, t *titleFields) error {
	now := map[string]FieldSource{}
	for _, f := range notedFields {
		switch {
		case t.noted[f] != "":
		case t.hand[f]:
			now[f] = SourceFileName
		case t.has(f):
			now[f] = t.beneath(f)
		}
	}
	return NoteFieldSources(ctx, q, itemID, now)
}

// NoteFieldSources notes, in q, where the item's fields named in sources come
// from. It needs migration 076.
func NoteFieldSources(ctx context.Context, q Querier, itemID string, sources map[string]FieldSource) error {
	if len(sources) == 0 {
		return nil
	}
	js, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `UPDATE com_nalet_katalog_items SET fieldsources = COALESCE(fieldsources, '{}') || $2::jsonb
		WHERE id = $1 AND NOT COALESCE(fieldsources, '{}') @> $2::jsonb`, itemID, string(js))
	return err
}

// backOfLockedKey is the key of fieldsources, beside the fields, whose value names
// those of backOfLocked an admin gave back while the title was locked, by blanks.
const backOfLockedKey = "backoflocked"

// backOfLocked are the fields a details file gives that a locked title takes from
// none, though no lock sets them by hand: one given back since is the files'
// again, which no missing mark of a hand says, as it does of lockKeeps.
var backOfLocked = []string{details.OriginalTitle, details.Genres}

// BackOfLocked are the fields of backOfLocked given back since the item was
// locked. It needs migration 076.
func (s *Store) BackOfLocked(ctx context.Context, q Querier, itemID string) (map[string]bool, error) {
	var names string
	err := q.QueryRow(ctx, `SELECT COALESCE(fieldsources->>'`+backOfLockedKey+`', '') FROM com_nalet_katalog_items WHERE id = $1`, itemID).Scan(&names)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range strings.Fields(names) {
		out[f] = true
	}
	return out, nil
}

// noteBackOfLocked notes, in q, that fields are BackOfLocked's.
func noteBackOfLocked(ctx context.Context, q querier, itemID string, fields []string) error {
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET fieldsources = CASE WHEN $2::text = '' THEN fieldsources - '`+backOfLockedKey+`'
			ELSE COALESCE(fieldsources, '{}') || jsonb_build_object('`+backOfLockedKey+`', $2::text) END
		WHERE id = $1 AND COALESCE(fieldsources->>'`+backOfLockedKey+`', '') <> $2::text`, itemID, strings.Join(fields, " "))
	return err
}

// NoteHandedOver notes, in q, that the item's fields given are those it was
// handed over with, but for those kept: nothing else says where they come from,
// and any other source may replace them. Nothing without migration 076.
func (s *Store) NoteHandedOver(ctx context.Context, q Querier, itemID string, given, kept map[string]bool) error {
	if ready, err := s.TitleFieldsReady(ctx, q); err != nil || !ready {
		return err
	}
	var fields []string
	for f, is := range given {
		if is && !kept[f] {
			fields = append(fields, f)
		}
	}
	return NoteFieldSources(ctx, q, itemID, allFrom(SourceFileName, fields...))
}

// allFrom are the fields, each from src, but for those whose source is not
// noted.
func allFrom(src FieldSource, fields ...string) map[string]FieldSource {
	out := map[string]FieldSource{}
	for _, f := range fields {
		if slices.Contains(notedFields, f) {
			out[f] = src
		}
	}
	return out
}
