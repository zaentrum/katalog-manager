package tmdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// enrichedFieldsTimeout bounds EnrichedFields: an admin waits for the answer.
const enrichedFieldsTimeout = 20 * time.Second

// EnrichedFields asks what enrichment gives of the item's fields now, for those
// of fields an admin gives back, and writes nothing. The title is asked for by
// the match it has, never searched by its name: one without a match has no
// fields of enrichment, and nothing is asked. An error that is
// store.ErrEnrichmentUnavailable says that no answer came: there is no key, or
// the service did not answer; any other, that the catalog could not be read.
func (s *Service) EnrichedFields(ctx context.Context, id string, fields []string) (store.MatchFields, error) {
	ctx, cancel := context.WithTimeout(ctx, enrichedFieldsTimeout)
	defer cancel()
	// First, so that a match made meanwhile is another than the one asked by.
	of, err := store.MatchOf(ctx, s.pool, id)
	if err != nil {
		return store.MatchFields{}, fmt.Errorf("read the match of item %s: %w", id, err)
	}
	m, err := s.fieldsOf(ctx, id, fields)
	if err != nil {
		return store.MatchFields{}, err
	}
	m.Of = of
	m.Title = clip(strings.TrimSpace(m.Title), 255)
	m.Tagline = clip(strings.TrimSpace(m.Tagline), 500)
	if m.OriginalTitle = clip(strings.TrimSpace(m.OriginalTitle), 255); m.OriginalTitle == m.Title {
		m.OriginalTitle = ""
	}
	m.Genres = uniqueGenres(m.Genres)
	return m, nil
}

// unavailable is an enrichment that could not be asked, for the reason why.
func unavailable(why error) error {
	return fmt.Errorf("%w: %w", store.ErrEnrichmentUnavailable, why)
}

func (s *Service) fieldsOf(ctx context.Context, id string, fields []string) (m store.MatchFields, err error) {
	var typ string
	var season, episode *int
	var seriesID *string
	err = s.pool.QueryRow(ctx, `SELECT e.type, e.seasonnumber, e.episodenumber, `+store.SeriesOfSQL("p", "g")+`
		FROM com_nalet_katalog_items e
		LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		WHERE e.id = $1`, id).Scan(&typ, &season, &episode, &seriesID)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("read item %s: %w", id, err)
	}
	switch typ {
	case "movie", "series":
		return s.titleFields(ctx, id, typ, fields)
	case "episode":
		if seriesID == nil || season == nil || episode == nil {
			return m, nil
		}
		tvID, err := s.idOf(ctx, *seriesID, "tmdb")
		if err != nil || tvID == "" {
			return m, err
		}
		n, err := strconv.ParseInt(tvID, 10, 64)
		if err != nil {
			return m, nil // no id TMDB gives
		}
		ep, err := s.tmdb.tvEpisode(ctx, n, *season, *episode)
		if isNotFound(err) || err == nil && strings.TrimSpace(ep.Name) == "" {
			return m, nil // as a look-up takes it
		}
		if err != nil {
			return m, unavailable(err)
		}
		m.Title, m.Description, m.Year = ep.Name, ep.Overview, year32(parseYear(ep.AirDate))
	}
	return m, nil
}

// titleFields is fieldsOf a movie or a series (kind). One an admin describes by
// hand has none, whatever ids stand beside it.
func (s *Service) titleFields(ctx context.Context, id, kind string, fields []string) (m store.MatchFields, err error) {
	if described, err := store.DescribedByHand(ctx, s.pool, id); err != nil || described {
		return m, err
	}
	var tmdbID int64
	ext, err := s.idOf(ctx, id, "tmdb")
	if err != nil {
		return m, err
	}
	if ext != "" {
		if tmdbID, err = strconv.ParseInt(ext, 10, 64); err != nil {
			return m, nil
		}
	}
	imdbID, err := s.idOf(ctx, id, "imdb")
	if err != nil {
		return m, err
	}
	if tmdbID == 0 {
		// By an id it was handed over with, or its details file gave.
		by := s.byHandedID(ctx, id, kind)
		if by.err != nil {
			return m, unavailable(by.err)
		}
		if tmdbID = by.tmdbID; tmdbID == 0 {
			// Matched through OMDb, or by an id TMDB does not know.
			if imdbID == "" || by.by && !s.omdb.enabled() {
				return m, nil
			}
			if !s.omdb.enabled() {
				return m, unavailable(errors.New("OMDb API key not configured"))
			}
			return s.omdbFields(ctx, imdbID)
		}
	}
	if kind == "movie" {
		var f *tmdbMovie
		if f, err = s.tmdb.movie(ctx, tmdbID); err == nil {
			m = store.MatchFields{Title: f.Title, OriginalTitle: f.OriginalTitle, Tagline: f.Tagline,
				Description: f.Overview, Year: year32(parseYear(f.ReleaseDate)), Genres: f.Genres}
			if strings.TrimSpace(f.ImdbID) != "" {
				imdbID = f.ImdbID
			}
		}
	} else {
		var t *tmdbTv
		if t, _, err = s.tmdb.tv(ctx, tmdbID); err == nil {
			m = store.MatchFields{Title: t.Name, OriginalTitle: t.OriginalName, Tagline: t.Tagline,
				Description: t.Overview, Year: year32(parseYear(t.FirstAirDate)), Genres: t.Genres}
		}
	}
	if isNotFound(err) {
		return store.MatchFields{}, nil
	}
	if err != nil {
		return m, unavailable(err)
	}
	// OMDb fills what TMDB leaves blank, as a look-up has it do.
	lacks := m.Description == "" && slices.Contains(fields, details.Description) || m.Year == nil && slices.Contains(fields, details.Year)
	if !lacks || !s.omdb.enabled() {
		return m, nil
	}
	if imdbID == "" && kind == "series" {
		if imdbID, _, err = s.tmdb.tvExternalIDs(ctx, tmdbID); err != nil && !isNotFound(err) {
			return m, unavailable(err)
		}
	}
	if imdbID == "" {
		return m, nil
	}
	o, err := s.omdbFields(ctx, imdbID)
	if err != nil {
		return m, err
	}
	if m.Description == "" {
		m.Description = o.Description
	}
	if m.Year == nil {
		m.Year = o.Year
	}
	return m, nil
}

// omdbFields are OMDb's of the title with the IMDb id.
func (s *Service) omdbFields(ctx context.Context, imdbID string) (m store.MatchFields, err error) {
	res, err := s.omdb.askIMDb(ctx, imdbID)
	if err != nil {
		return m, unavailable(err)
	}
	if res == nil {
		return m, nil
	}
	m = store.MatchFields{Title: res.Title, Description: res.Plot, Genres: res.Genres}
	if res.Year > 0 {
		m.Year = year32(&res.Year)
	}
	return m, nil
}

// idOf reads the id the item has of source, "" for none.
func (s *Service) idOf(ctx context.Context, id, source string) (string, error) {
	var ext string
	err := s.pool.QueryRow(ctx, `SELECT btrim(COALESCE(externalid, '')) FROM com_nalet_katalog_itemexternalids
		WHERE item_id = $1 AND source = $2 ORDER BY id LIMIT 1`, id, source).Scan(&ext)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the ids of item %s: %w", id, err)
	}
	return ext, nil
}

// year32 is the year y, nil for one that is none.
func year32(y *int) *int32 {
	if y == nil {
		return nil
	}
	n := *y
	if n < 1 || n > 9999 {
		return nil
	}
	year := int32(n)
	return &year
}
