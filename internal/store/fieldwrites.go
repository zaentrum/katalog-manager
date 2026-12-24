package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
)

// The write of a title's fields one by one (change K.C6): a field it names is
// set by hand, emptied or given back, and no other changes.

// FieldsWrite is what an admin changes of a title's fields: Set are the fields
// it gives a value, each also in the value's place below, where an empty one
// empties the field; Back are the fields given back to the files and
// enrichment. No field is in both.
type FieldsWrite struct {
	Set, Back []string

	Title, SortTitle, OriginalTitle, Tagline, Description string
	Year, MinAge                                          *int32
	Genres, Tags                                          []string
	// By is who writes.
	By string
}

// MatchFields is what enrichment gives of a title's fields, asked now; the zero
// value of a title it knows nothing of. Of is the title's match it was asked
// by (MatchOf).
type MatchFields struct {
	Of                                         string
	Title, OriginalTitle, Tagline, Description string
	Year                                       *int32
	Genres                                     []string
}

// NameFields is what the scanner reads in the name of a title's file: "" and nil
// where it reads none.
type NameFields struct {
	Title string
	Year  *int32
}

// ErrAskEnrichment says that a field given back is enrichment's now, which has
// not been asked by the title's match as it is: nothing was written.
var ErrAskEnrichment = errors.New("a field given back is enrichment's, which was not asked")

// ErrEnrichmentUnavailable says that enrichment could not be asked.
var ErrEnrichmentUnavailable = errors.New("enrichment gives no answer")

// matchOfSQL is, in SQL, what enrichment finds the item i by: its ids, and of an
// episode its number and the ids of the series it is in.
const matchOfSQL = `concat_ws('|', COALESCE(i.seasonnumber, -1), COALESCE(i.episodenumber, -1), COALESCE(i.parent_id, ''),
	(SELECT string_agg(e.source || ' ' || e.externalid, ',' ORDER BY e.source, e.externalid)
		FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = i.id),
	(SELECT string_agg(e.source || ' ' || e.externalid, ',' ORDER BY e.source, e.externalid)
		FROM com_nalet_katalog_items p LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		JOIN com_nalet_katalog_itemexternalids e ON e.item_id IN (p.id, g.id) WHERE i.type = 'episode' AND p.id = i.parent_id))`

// MatchOf reads, in q, what enrichment finds the item by; "" for no item.
func MatchOf(ctx context.Context, q Querier, itemID string) (string, error) {
	var of string
	err := q.QueryRow(ctx, `SELECT `+matchOfSQL+` FROM com_nalet_katalog_items i WHERE i.id = $1`, itemID).Scan(&of)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return of, err
}

// enriched reports whether enrichment gives the field at all.
func enriched(field string) bool { return slices.Contains(notedFields, field) }

// WriteFields writes w to the item in one transaction with its row held, so
// that no scan and no refresh writes between, and answers whether there is such
// an item. A field given back takes the value of the next source: a details
// file's, where files says that they are read, then match's, enrichment's as it
// was just asked, then for a title and a year name's, the file's name's. Where
// one is enrichment's and match is nil, or was asked by another match than the
// title has now, nothing is written: ErrAskEnrichment. A title no source names
// keeps the one it has.
//
// It does not mark the title as a person's (ByHand): a refresh under way, and a
// hand-over, still write the fields it does not name. It needs migration 076.
func (s *Store) WriteFields(ctx context.Context, itemID string, w FieldsWrite, files bool, name NameFields, match *MatchFields) (found bool, err error) {
	err = Again(func() error {
		found, err = s.writeFields(ctx, itemID, w, files, name, match)
		return err
	})
	return found, err
}

func (s *Store) writeFields(ctx context.Context, itemID string, w FieldsWrite, files bool, name NameFields, match *MatchFields) (bool, error) {
	if ready, err := s.TitleFieldsReady(ctx, s.pool); err != nil {
		return false, err
	} else if !ready {
		return false, errors.New("the title fields migration (db/migrations/076_title_fields.sql) is not applied")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	t, err := titleFieldsOf(ctx, tx, itemID, true)
	if err != nil || t == nil {
		return false, err
	}
	gave := t.gave
	if !files {
		gave = details.Gave{}
	}
	given := gave.Fields()
	given[HandSortTitle] = given[details.Title]
	// A sort title no admin holds goes with a title given back, as it does with
	// a file's and a match's.
	back := slices.Clone(w.Back)
	if slices.Contains(back, details.Title) && !t.hand[HandSortTitle] && !slices.Contains(w.Set, HandSortTitle) &&
		!slices.Contains(back, HandSortTitle) {
		back = append(back, HandSortTitle)
	}
	for _, f := range back {
		if !enriched(f) || given[f] {
			continue
		}
		if match == nil {
			return false, ErrAskEnrichment
		}
		if of, err := MatchOf(ctx, tx, itemID); err != nil {
			return false, err
		} else if of != match.Of {
			return false, ErrAskEnrichment
		}
	}
	if match == nil {
		match = &MatchFields{}
	}
	if err := settle(ctx, tx, itemID, t); err != nil {
		return false, err
	}
	// A show is found again by the name it was made under.
	names := func(f string) bool { return f == details.Title || f == HandSortTitle }
	if t.typ == "series" && (slices.ContainsFunc(w.Set, names) || slices.ContainsFunc(back, names)) {
		if err := keepScanTitle(ctx, tx, itemID, map[string]bool{}); err != nil {
			return false, err
		}
	}
	// The hand's hold first: what it lets go of below is written by the next
	// source, and what it takes is written by nobody else.
	if _, err := tx.Exec(ctx, `DELETE FROM `+handFieldsTable+` WHERE item_id = $1 AND field = ANY($2)`,
		itemID, append(slices.Clone(back), FieldMinAge)); err != nil {
		return false, err
	}
	hold := slices.DeleteFunc(slices.Clone(w.Set), func(f string) bool { return f == FieldMinAge && w.MinAge != nil })
	if t.hand[FieldMinAge] && !slices.Contains(w.Set, FieldMinAge) && !slices.Contains(back, FieldMinAge) {
		hold = append(hold, FieldMinAge)
	}
	if err := setHandFields(ctx, tx, itemID, hold); err != nil {
		return false, err
	}

	now := t.after(w, back, gave, name, *match)
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = $2, sorttitle = NULLIF($3, ''), originaltitle = NULLIF($4, ''),
			year = $5, tagline = NULLIF($6, ''), description = NULLIF($7, ''), modifiedat = now(), modifiedby = $8 WHERE id = $1`,
		itemID, now.title, now.sorttitle, now.original, now.year, now.tagline, now.summary, clipBytes(w.By, 255)); err != nil {
		return false, err
	}
	if slices.Contains(w.Set, FieldMinAge) || slices.Contains(back, FieldMinAge) {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET min_age_override = $2::smallint WHERE id = $1`, itemID, w.MinAge); err != nil {
			return false, err
		}
	}
	if !sameNames(now.genres, t.genres) {
		if err := putGenres(ctx, tx, itemID, now.genres); err != nil {
			return false, err
		}
	}
	if slices.Contains(w.Set, details.Genres) || slices.Contains(back, details.Genres) {
		if err := forgetGenresGone(ctx, tx, itemID); err != nil {
			return false, err
		}
	}
	if slices.Contains(w.Set, FieldTags) || slices.Contains(back, FieldTags) {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemtags WHERE item_id = $1`, itemID); err != nil {
			return false, err
		}
		for _, tag := range w.Tags {
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemtags (id, item_id, tag)
				VALUES (gen_random_uuid()::varchar, $1, $2)`, itemID, tag); err != nil {
				return false, err
			}
		}
	}
	if err := NoteFieldSources(ctx, tx, itemID, now.noted); err != nil {
		return false, err
	}
	was := strings.Fields(string(t.noted[backOfLockedKey]))
	if err := noteBackOfLocked(ctx, tx, itemID, slices.DeleteFunc(slices.Clone(backOfLocked), func(f string) bool {
		return !t.locked || slices.Contains(w.Set, f) || !slices.Contains(was, f) && !slices.Contains(back, f)
	})); err != nil {
		return false, err
	}
	// What a file gives it gives as a scan does, which keeps what the title is
	// called apart from it.
	if err := giveFromFile(ctx, tx, itemID, gave, back); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// after is what the title holds once w is written: the fields w sets, and those
// given back (back), from its match or the name of its file. Those a details
// file gives (gave) are written after it (giveFromFile); noted are the sources
// of the others.
func (t *titleFields) after(w FieldsWrite, back []string, gave details.Gave, name NameFields, match MatchFields) *titleFields {
	now := *t
	now.noted = allFrom(SourceFileName, w.Set...)
	takes := func(field string, has bool) FieldSource {
		if has {
			now.noted[field] = SourceEnrichment
		} else {
			now.noted[field] = SourceFileName
		}
		return now.noted[field]
	}
	for _, f := range w.Set {
		switch f {
		case details.Title:
			now.title = w.Title
		case HandSortTitle:
			now.sorttitle = w.SortTitle
		case details.OriginalTitle:
			now.original = w.OriginalTitle
		case details.Year:
			now.year = w.Year
		case FieldTagline:
			now.tagline = w.Tagline
		case details.Description:
			now.summary = w.Description
		case details.Genres:
			now.genres = w.Genres
		}
	}
	// The name of the next source, which a sort title follows. A file's stands
	// in for what the title is called apart from it until it is given.
	named, src := match.Title, SourceEnrichment
	if named == "" {
		named, src = name.Title, SourceFileName
	}
	if named == "" {
		named = now.title
	}
	for _, f := range back {
		switch f {
		case details.Title:
			now.title, now.noted[f] = named, src
		case HandSortTitle:
			now.sorttitle, now.noted[f] = strings.ToLower(named), src
		case details.Year:
			if takes(f, match.Year != nil); match.Year != nil {
				now.year = match.Year
			} else {
				now.year = name.Year
			}
		case FieldTagline:
			takes(f, true)
			now.tagline = match.Tagline
		case details.Description:
			takes(f, true)
			now.summary = match.Description
		case details.Genres:
			if takes(f, true); len(gave.Genres) == 0 {
				now.genres = match.Genres
			}
		}
	}
	if slices.Contains(back, details.OriginalTitle) {
		title := now.title
		if slices.Contains(back, details.Title) && gave.Title != "" {
			title = gave.Title
		}
		takes(details.OriginalTitle, true)
		if now.original = match.OriginalTitle; now.original == title {
			now.original = ""
		}
	}
	return &now
}

// giveFromFile gives the item, in tx, those of the fields back that its details
// files give (gave), and notes them as the files'.
func giveFromFile(ctx context.Context, tx pgx.Tx, itemID string, gave details.Gave, back []string) error {
	var g details.Gave
	hand := map[string]bool{HandSortTitle: true}
	now := map[string]FieldSource{}
	given := gave.Fields()
	for _, f := range back {
		if !given[f] && !(f == HandSortTitle && gave.Title != "") {
			continue
		}
		now[f] = SourceFiles
		switch f {
		case details.Title:
			g.Title = gave.Title
		case HandSortTitle:
			hand[HandSortTitle] = false
		case details.OriginalTitle:
			g.OriginalTitle = gave.OriginalTitle
		case details.Year:
			g.Year = gave.Year
		case details.Description:
			g.Description = gave.Description
		case details.Genres:
			g.Genres = gave.Genres
		}
	}
	if len(now) == 0 {
		return nil
	}
	if err := writeDetails(ctx, tx, itemID, g, hand); err != nil {
		return err
	}
	if g.OriginalTitle != "" {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET originaltitle = $2 WHERE id = $1`, itemID, g.OriginalTitle); err != nil {
			return err
		}
	}
	// A sort title given back beside a title that is not: writeDetails gives one
	// with a title alone.
	if g.Title == "" && !hand[HandSortTitle] {
		sort := strings.ToLower(gave.Title)
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET sorttitle = $2 WHERE id = $1`, itemID, sort); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE `+beforeFilesTable+` SET filesorttitle = $2 WHERE item_id = $1`, itemID, sort); err != nil {
			return err
		}
	}
	return NoteFieldSources(ctx, tx, itemID, now)
}

// putGenres makes names the item's genres, in tx.
func putGenres(ctx context.Context, tx pgx.Tx, itemID string, names []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, itemID); err != nil {
		return err
	}
	for _, name := range names {
		if err := addGenreIn(ctx, tx, itemID, name); err != nil {
			return err
		}
	}
	return nil
}

func clipBytes(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}
