package tmdb

import (
	"context"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// What belongs to a title's match beside what says which movie or series it is:
// its pictures, credits, trailers and chapters, and a series' episodes
// (wholeseries.go). Each is asked for once the match is
// in place and written in a transaction of its own, only while the title still
// has that match, and is due until it is there: an answer that there is none is
// one, no answer is not (change K.C49).

// fetchMatch fetches all that belongs to the match m put in place. year is the
// one the title was searched by.
func (s *Service) fetchMatch(ctx context.Context, m *newMatch, year *int) {
	s.settleSeriesOf(ctx, m)
	s.sayDue(ctx, m, s.fetchParts(ctx, m, year, m.due))
}

// settleSeriesOf settles the collections of the series of films the match took
// the movie out of and put it in. A pass finds what fails.
func (s *Service) settleSeriesOf(ctx context.Context, m *newMatch) {
	if s.films == nil {
		return
	}
	if ok, err := s.films.FilmSeriesReady(ctx); err != nil || !ok {
		return
	}
	if m.left != "" {
		s.settleFilmSeries(ctx, m.left, false)
	}
	if m.kept && m.movie.InSeries.id != "" {
		series := m.movie.InSeries.id
		due, err := s.films.FilmSeriesDue(ctx, series, true)
		if err != nil {
			log.Printf("tmdb: the series of films %s could not be read: %v", series, err)
		}
		s.settleFilmSeries(ctx, series, due)
	}
}

// fetchParts fetches the parts of the match and answers those it did not get. A
// title that got another match meanwhile needs none of them.
func (s *Service) fetchParts(ctx context.Context, m *newMatch, year *int, parts []string) (left []string) {
	for _, p := range []struct {
		part  string
		fetch func(context.Context, *newMatch, *int) error
	}{
		{store.DuePictures, s.fetchPictures},
		{store.DueCredits, s.fetchCredits},
		{store.DueTrailers, s.fetchTrailers},
		{store.DueChapters, s.fetchChapters},
		{store.DueEpisodes, s.fetchEpisodes},
	} {
		if !slices.Contains(parts, p.part) {
			continue
		}
		err := p.fetch(ctx, m, year)
		if errors.Is(err, errAnotherMatch) || errors.Is(err, errNoTitle) {
			return nil
		}
		if err != nil {
			log.Printf("tmdb: the %s of the match of %s could not be had: %v", p.part, m.id, err)
			left = append(left, p.part)
		}
	}
	return left
}

// ofMatch runs do in a transaction that holds the title of the match m, while it
// is the title's, and takes the parts from what is due for it.
func (s *Service) ofMatch(ctx context.Context, m *newMatch, parts []string, do func(tx pgx.Tx) error) error {
	return store.Again(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, m.id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errNoTitle
			}
			now, err := store.MatchMarkOf(ctx, tx, m.id)
			if err != nil {
				return err
			}
			if !now.Same(m.after) {
				return errAnotherMatch
			}
			if err := do(tx); err != nil {
				return err
			}
			if m.replaces() {
				if err := changed(ctx, tx, m.id); err != nil {
					return err
				}
			}
			for _, part := range parts {
				if err := store.MatchFetched(ctx, tx, m.id, part); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// changed has the title's record in its folder written again, once tx is in.
func changed(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = clock_timestamp() WHERE id = $1`, id)
	return err
}

// replaces reports whether a part of the match takes the place of all the title
// has of it, and none is none: of a match that is not a refresh.
func (m *newMatch) replaces() bool { return m.kind.whole || m.kind.first() }

// picture is a match's picture of a kind.
type picture struct {
	kind, url, contentType string
	bytes                  []byte
	none                   bool // there is none, as an answer
}

// fetchPictures gives the title its match's poster and backdrop. Each stays as
// it is until the new one is there; where the match has none, the frame of the
// title's file stands in.
func (s *Service) fetchPictures(ctx context.Context, m *newMatch, _ *int) error {
	var posterURL, backdropURL string
	var failed error
	if m.movie != nil {
		posterURL = s.tmdb.imageURL(m.movie.PosterPath, "w780")
		backdropURL = s.tmdb.imageURL(m.movie.BackdropPath, "w1280")
		// fanart.tv has what TMDB left blank.
		if s.fanart.enabled() && (posterURL == "" || backdropURL == "") {
			fp, fb, err := s.fanartOf(ctx, m)
			failed = err
			if posterURL == "" {
				posterURL = fp
			}
			if backdropURL == "" {
				backdropURL = fb
			}
		}
		if posterURL == "" && m.fill != nil {
			posterURL = m.fill.Poster
		}
	} else {
		posterURL = m.omdb.Poster
	}
	var got []picture
	for _, p := range []picture{{kind: "poster", url: posterURL}, {kind: "backdrop", url: backdropURL}} {
		if p.url == "" {
			p.none = failed == nil
			got = append(got, p)
			continue
		}
		b, err := s.tmdb.download(ctx, p.url)
		switch {
		case isNotFound(err):
			p.none = true
		case err != nil:
			failed = err
		case len(b) == 0:
			failed = errors.New("an empty picture")
		default:
			p.bytes, p.contentType = b, "image/jpeg"
			if strings.HasSuffix(p.url, ".png") {
				p.contentType = "image/png"
			}
		}
		got = append(got, p)
	}
	var parts []string
	if failed == nil {
		parts = []string{store.DuePictures}
	}
	err := s.ofMatch(ctx, m, parts, func(tx pgx.Tx) error {
		for _, p := range got {
			if err := putPicture(ctx, tx, m, p); err != nil {
				return err
			}
		}
		if !m.replaces() && slices.ContainsFunc(got, func(p picture) bool { return p.bytes != nil }) {
			return changed(ctx, tx, m.id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return failed
}

// fanartOf asks fanart.tv for the pictures of the match: a movie's by its TMDB
// id, a series' by the TheTVDB id TMDB names; none where it names none.
func (s *Service) fanartOf(ctx context.Context, m *newMatch) (poster, backdrop string, err error) {
	if m.typ != "series" {
		return s.fanart.movieArtwork(ctx, strconv.FormatInt(m.tmdbID, 10))
	}
	_, tvdb, err := s.tmdb.tvExternalIDs(ctx, m.tmdbID)
	if isNotFound(err) || err == nil && tvdb == "" {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return s.fanart.tvArtwork(ctx, tvdb)
}

func putPicture(ctx context.Context, tx pgx.Tx, m *newMatch, p picture) error {
	switch {
	case p.bytes != nil:
		if m.replaces() {
			if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = $2
				AND url NOT IN ($3, $4)`, m.id, p.kind, p.url, store.KeyframeMarker); err != nil {
				return err
			}
		}
		return store.PutPicture(ctx, tx, m.id, p.kind, p.contentType, p.bytes, p.url)
	case p.none && m.replaces():
		if err := store.FrameStandsIn(ctx, tx, []string{m.id}, p.kind); err != nil {
			return err
		}
	}
	if p.url == "" {
		return nil
	}
	return store.LinkPicture(ctx, tx, m.id, p.kind, p.url)
}

// fetchCredits makes the title's credits the match's.
func (s *Service) fetchCredits(ctx context.Context, m *newMatch, _ *int) error {
	c, err := m.credits, error(nil) // a series' came with its details
	if m.typ != "series" {
		c, err = s.tmdb.movieCredits(ctx, m.tmdbID)
	}
	switch {
	case m.typ == "series" && c == nil && !m.replaces():
		return nil
	case m.typ == "series" && c == nil:
		return errors.New("tmdb: its details name no credits")
	case isNotFound(err) && !m.replaces():
		return nil // a refresh keeps what the title has
	case isNotFound(err):
		c = &tmdbCredits{}
	case err != nil:
		return err
	}
	parts := []string{store.DueCredits}
	if !s.peopleReady(ctx) {
		s.applyCredits(ctx, m.id, c)
		return s.ofMatch(ctx, m, parts, func(pgx.Tx) error { return nil })
	}
	// The credits of the match before went from a locked title too.
	how := crediting{detailed: s.creditDetailsReady(ctx), overLock: m.hand || m.kind.whole, keepPeople: m.kind.whole}
	var ch creditChange
	if err := s.ofMatch(ctx, m, parts, func(tx pgx.Tx) (err error) {
		ch, err = s.creditsIn(ctx, tx, m.id, c, how)
		return err
	}); err != nil {
		return err
	}
	if ch.added+ch.updated+ch.dropped+ch.relinked+ch.deleted > 0 {
		log.Printf("tmdb: credits of item %s follow TMDB: %d added, %d updated, %d dropped, %d moved off a namesake; "+
			"%d people no title credits any more deleted", m.id, ch.added, ch.updated, ch.dropped, ch.relinked, ch.deleted)
	}
	s.fetchUnreadPeople(ctx, ch.people)
	return nil
}

// fetchTrailers makes the title's trailers of TMDB those of the match.
func (s *Service) fetchTrailers(ctx context.Context, m *newMatch, _ *int) error {
	videos, err := s.tmdb.videosOf(ctx, m.typ, m.tmdbID)
	if isNotFound(err) {
		if !m.replaces() {
			return nil
		}
		err = nil
	}
	if err != nil {
		return err
	}
	return s.ofMatch(ctx, m, []string{store.DueTrailers}, func(tx pgx.Tx) error {
		if m.kind.whole {
			// A copy of one the match does not list was of another, or is no more.
			listed := make([]string, len(videos))
			for i, v := range videos {
				listed[i] = v.Site + "\x01" + v.ExternalID
			}
			if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = $1 AND source = 'tmdb'
				AND NOT COALESCE(site, '') || chr(1) || externalid = ANY($2::text[])`, m.id, listed); err != nil {
				return err
			}
		}
		return trailersIn(ctx, tx, m.id, videos)
	})
}

// fetchChapters looks the match's chapters up, where the catalog looks chapters
// up. They stand beside no chapter of the title's own file.
func (s *Service) fetchChapters(ctx context.Context, m *newMatch, year *int) error {
	parts := []string{store.DueChapters}
	none := func() error { return s.ofMatch(ctx, m, parts, func(pgx.Tx) error { return nil }) }
	if s.ch == nil || !s.ch.Enabled() {
		return none()
	}
	if of := parseYear(m.movie.ReleaseDate); of != nil {
		year = of
	}
	show, err := s.ch.FindShow(ctx, "movie", year, m.movie.Title)
	if err != nil {
		return err
	}
	if show == nil {
		return none()
	}
	entries, err := s.ch.GetMovieChapters(ctx, show.ID)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return none()
	}
	var length *int64
	if m.movie.Runtime > 0 {
		ms := int64(m.movie.Runtime) * 60_000
		length = &ms
	}
	return s.ofMatch(ctx, m, parts, func(tx pgx.Tx) error {
		return chaptersIn(ctx, tx, m.id, entries, length)
	})
}
