package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/languages"
)

// A title's original language (migration 069): the one it was made in, as
// TMDB's original_language says. Enrichment keeps it with a movie's and a
// series' other details, under the same lock; an episode was made in its
// series' language and keeps none. The titles matched before the column are
// read once, in the background.

// originalLanguageOf spells TMDB's original_language as the catalog spells a
// language. TMDB gives ISO 639-1 codes and two of its own: "cn" for Cantonese
// and "xx" for no language. An empty or unknown code is und.
func originalLanguageOf(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "cn":
		return "yue"
	case "xx":
		return languages.NoDialogue
	}
	return languages.ISO6392(code)
}

// setOriginalLanguage keeps what a title's match says it was made in; nil
// forgets it, for a match that does not say. A locked title is left alone. It
// failing (a catalog without 069) fails nothing else of an enrichment.
func (s *Service) setOriginalLanguage(ctx context.Context, itemID string, language *string) {
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_items SET originallanguage = $2
		WHERE id = $1 AND NOT metadatalocked`, itemID, language); err != nil {
		log.Printf("tmdb: the original language of item %s could not be kept: %v", itemID, err)
	}
}

// RunOriginalLanguageBackfill reads the original language of the movies and
// series that have a TMDB id and were never read, once: it waits a minute
// after startup, checks back every hour while there is no TMDB key, and
// again an hour after a run that left a title unread, until one leaves none.
func (s *Service) RunOriginalLanguageBackfill(ctx context.Context) {
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		if !s.tmdb.enabled() {
			continue
		}
		read, failed, err := s.backfillOriginalLanguages(ctx)
		if err != nil {
			log.Printf("tmdb: original languages: %v", err)
			continue
		}
		if read+failed > 0 {
			log.Printf("tmdb: original languages: %d titles read, %d failed", read, failed)
		}
		if failed == 0 {
			return
		}
	}
}

// backfillOriginalLanguages reads TMDB's original language of every movie and
// series that has a TMDB id, no original language yet and no lock. It writes
// nothing else of a title. A title TMDB no longer knows is kept as und, so it
// is not asked about again.
func (s *Service) backfillOriginalLanguages(ctx context.Context) (read, failed int, err error) {
	rows, err := s.pool.Query(ctx, `SELECT i.id, i.type, e.externalid
		FROM com_nalet_katalog_items i
		JOIN com_nalet_katalog_itemexternalids e ON e.item_id = i.id AND e.source = 'tmdb'
		WHERE i.type IN ('movie', 'series') AND i.originallanguage IS NULL AND NOT i.metadatalocked
		ORDER BY i.type, i.id`)
	if err != nil {
		return 0, 0, fmt.Errorf("list the titles: %w", err)
	}
	var titles []titleRef
	for rows.Next() {
		var t titleRef
		var ext string
		if err := rows.Scan(&t.id, &t.typ, &ext); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if t.tmdbID, err = strconv.ParseInt(strings.TrimSpace(ext), 10, 64); err == nil {
			titles = append(titles, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	for _, t := range titles {
		if ctx.Err() != nil {
			return read, failed, ctx.Err()
		}
		language, err := s.tmdb.originalLanguage(ctx, t.typ, t.tmdbID)
		if err == nil {
			// Not over what an enrichment wrote meanwhile, nor to a title that has
			// another match by now.
			err = s.inTxOf(ctx, t.id, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET originallanguage = $2
					WHERE id = $1 AND originallanguage IS NULL AND NOT metadatalocked AND EXISTS (
						SELECT 1 FROM com_nalet_katalog_itemexternalids e
						WHERE e.item_id = $1 AND e.source = 'tmdb' AND btrim(e.externalid) = $3)`,
					t.id, language, strconv.FormatInt(t.tmdbID, 10))
				return err
			})
		}
		if err != nil {
			failed++
			log.Printf("tmdb: original languages: %s %s (TMDB %d): %v", t.typ, t.id, t.tmdbID, err)
			continue
		}
		read++
	}
	return read, failed, nil
}

// originalLanguage asks TMDB what the movie or series id was made in, as the
// catalog spells it; und for one TMDB does not know.
func (c *client) originalLanguage(ctx context.Context, typ string, id int64) (string, error) {
	kind := "movie"
	if typ == "series" {
		kind = "tv"
	}
	body, err := c.get(ctx, c.apiBase+"/"+kind+"/"+strconv.FormatInt(id, 10))
	if isNotFound(err) {
		return languages.Unknown, nil
	}
	if err != nil {
		return "", err
	}
	var n struct {
		OriginalLanguage string `json:"original_language"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return "", err
	}
	return originalLanguageOf(n.OriginalLanguage), nil
}
