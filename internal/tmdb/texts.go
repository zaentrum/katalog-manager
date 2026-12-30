package tmdb

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// matchTexts is what a match says of a title. A value of nil is one it does not
// say, and leaves the title's as it is.
type matchTexts struct {
	title, sorttitle, description *string
	year                          *int
	rating                        *float64
	duration                      *int64
	// taglines: the title gets the tagline, none where the match has none.
	taglines bool
	tagline  *string
	// retitles: the title gets the original title, none where the match has
	// none that is another than its title.
	retitles bool
	original string
	// fill: the description, the rating and the year go only where the title
	// has none.
	fill bool
	// whole: they are another match's, whose rating and runtime a lock keeps not.
	whole bool
}

// writeTexts gives the item, through q, what the match says (t) and the title
// does not keep (keep), while it is named as it was when it was looked up
// (asNamed), and notes that those fields are enrichment's (migration 076). A
// lock keeps the rating and the runtime, and the texts as fields set by hand;
// without migration 076 it keeps all of them, and no original title is written.
func writeTexts(ctx context.Context, q writer, itemID string, keep keeps, t matchTexts) {
	if err := putTexts(ctx, q, itemID, keep, t); err != nil {
		log.Printf("tmdb: the texts of %s's match could not be written: %v", itemID, err)
	}
}

// putTexts is writeTexts answering why they could not be written.
func putTexts(ctx context.Context, q dbtx, itemID string, keep keeps, t matchTexts) error {
	args := []any{itemID}
	var sets, was, now []string
	source := `COALESCE(fieldsources, '{}')`
	put := func(column, value, typ string, v any) {
		args = append(args, v)
		value = fmt.Sprintf(value, fmt.Sprintf("$%d::%s", len(args), typ))
		sets, was, now = append(sets, column+" = "+value), append(was, column), append(now, value)
	}
	note := func(field, when string) {
		if !keep.fields {
			return
		}
		args = append(args, field, string(store.SourceEnrichment))
		source += fmt.Sprintf(` || CASE WHEN %s THEN jsonb_build_object($%d::text, $%d::text) ELSE '{}'::jsonb END`,
			when, len(args)-1, len(args))
	}
	keepsLocked := keep.fields && keep.locked && !t.whole
	if t.title != nil && !keep.title {
		put("title", "%s", "text", *t.title)
		note(details.Title, "true")
	}
	if t.sorttitle != nil && !keep.sorttitle {
		put("sorttitle", "%s", "text", *t.sorttitle)
		note(store.HandSortTitle, "true")
	}
	if t.description != nil && !keep.description {
		value, when := "%s", "true"
		if t.fill {
			when = "COALESCE(description, '') = ''"
			value = "CASE WHEN " + when + " THEN %s ELSE description END"
		}
		put("description", value, "text", *t.description)
		note(details.Description, when)
	}
	if t.year != nil && !keep.year {
		value, when := "%s", "true"
		if t.fill {
			value, when = "COALESCE(year, %s)", "year IS NULL"
		}
		put("year", value, "int", *t.year)
		note(details.Year, when)
	}
	if t.rating != nil && !keep.rating && !keepsLocked {
		value := "%s"
		if t.fill {
			value = "COALESCE(rating, %s)"
		}
		put("rating", value, "numeric(3,1)", *t.rating)
	}
	if t.duration != nil && !keepsLocked {
		put("durationms", "%s", "bigint", *t.duration)
	}
	if t.taglines && !keep.tagline {
		put("tagline", "%s", "text", t.tagline)
		note(store.FieldTagline, "true")
	}
	if t.retitles && keep.fields && !keep.original {
		original := clip(strings.TrimSpace(t.original), 255)
		if t.title != nil && original == strings.TrimSpace(*t.title) {
			original = ""
		}
		value := "NULLIF(%s, '')"
		if t.title == nil || keep.title {
			value = "NULLIF(NULLIF(%s, ''), title)" // the title it stays with
		}
		put("originaltitle", value, "text", original)
		note(details.OriginalTitle, "true")
	}
	if len(sets) == 0 {
		return nil
	}
	where := asNamed(ctx)
	switch {
	case !keep.fields:
		where += ` AND NOT metadatalocked`
	case keep.locked:
		// A locked title is written, and is a changed one, only for what changes.
		where += ` AND (` + strings.Join(was, ", ") + `) IS DISTINCT FROM (` + strings.Join(now, ", ") + `)`
	}
	if keep.fields {
		sets = append(sets, "fieldsources = "+source)
	}
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items SET `+strings.Join(sets, ", ")+`, modifiedat = now()
		WHERE id = $1`+where, args...)
	return err
}

// putGenres is matchGenres in tx, all of them or an error.
func putGenres(ctx context.Context, tx pgx.Tx, itemID string, keep keeps, genres []string, replace bool) (replaced bool, err error) {
	if keep.genres {
		return false, nil
	}
	if replace {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, itemID); err != nil {
			return false, err
		}
	}
	names := uniqueGenres(genres)
	for _, name := range names {
		if err := addGenre(ctx, tx, itemID, name); err != nil {
			return false, err
		}
	}
	if keep.fields && len(names) > 0 {
		err = store.NoteFieldSources(ctx, tx, itemID, map[string]store.FieldSource{details.Genres: store.SourceEnrichment})
	}
	return replace, err
}

// matchGenres gives the item, through q, its match's genres (setGenres), unless
// it keeps its own, and notes them as enrichment's. It reports whether they took
// the place of the item's.
func matchGenres(ctx context.Context, q writer, itemID string, keep keeps, genres []string, replace bool) bool {
	if keep.genres {
		return false
	}
	replaced := setGenres(ctx, q, itemID, genres, replace)
	if keep.fields && len(uniqueGenres(genres)) > 0 {
		if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
			return store.NoteFieldSources(ctx, tx, itemID, map[string]store.FieldSource{details.Genres: store.SourceEnrichment})
		}); err != nil {
			log.Printf("tmdb: where the genres of %s come from could not be noted: %v", itemID, err)
		}
	}
	return replaced
}

// settleSources notes where the title's fields come from as it stands, before a
// look-up gives it a match (store.SettleFieldSources).
func (s *Service) settleSources(ctx context.Context, itemID string) {
	if s.sidecars == nil {
		return
	}
	if err := store.Again(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return s.sidecars.SettleFieldSources(ctx, tx, itemID) })
	}); err != nil {
		log.Printf("tmdb: where the fields of %s come from could not be noted: %v", itemID, err)
	}
}
