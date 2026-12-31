package tmdb

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/processing"
)

// noKey is what a lookup says when there is no TMDB key for it.
const noKey = "TMDB API key not configured"

var errNoKey = errors.New(noKey)

// HasKey reports whether there is a TMDB key for a lookup now: the
// environment's or the bundled one, which the setting tmdb.api_key only
// overrides, else that setting. An error is no answer: the setting could not
// be read.
func (s *Service) HasKey(ctx context.Context) (bool, error) {
	if strings.TrimSpace(s.cfg.TMDBAPIKey) != "" {
		return true, nil
	}
	if s.settings == nil {
		return false, nil
	}
	row, err := s.settings.GetSettingByKey(ctx, "tmdb.api_key")
	if err != nil {
		return false, fmt.Errorf("read the setting tmdb.api_key: %w", err)
	}
	return row != nil && strings.TrimSpace(row.ValueText) != "", nil
}

// EnrichDiscovered is EnrichOne for a discovered event, sent by source. The
// event of a scan or an ingest asks for a title's first lookup, and may be
// read days after it was sent: a title whose tmdb step is done by then was
// looked up since (by hand, with its series, or by this event read before),
// and is left as it is, answered done so that its pipeline goes on. Any other
// event, a retry's, looks up whatever the step says. A title described by hand
// is answered not found, so that its pipeline goes on. An error says the title
// could not be looked up now: the database could not be read, or there is no
// key.
func (s *Service) EnrichDiscovered(ctx context.Context, id, source string) (string, string, error) {
	if source == "scan" || source == "ingest" {
		var done bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = 'tmdb' AND status = $2)`, id, processing.StatusDone).Scan(&done); err != nil {
			return "", "", fmt.Errorf("read the tmdb step of item %s: %w", id, err)
		}
		if done {
			return statusDone, "looked up already", nil
		}
	}
	status, msg, err := s.EnrichOne(ctx, id)
	if err == nil && status == statusSkipped && msg == noKey {
		return "", "", errNoKey
	}
	if err == nil && status == statusSkipped && msg == describedByHand {
		// Nothing is looked up for it, and its pipeline goes on.
		return statusNotFound, msg, nil
	}
	return status, msg, err
}
