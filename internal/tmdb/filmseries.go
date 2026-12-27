package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Series of films (change L.C13 of the specification): TMDB says of a film
// which one it belongs to, and the catalog makes a collection of the two or
// more films it holds of one, with TMDB's name, description and pictures.
//
// An enriched film is settled at once. What else moves a collection, a film
// deleted or given another type, a collection handed back, an answer that did
// not come, is found by FilmSeriesPass, once a minute, from the catalog alone.
// The same pass asks TMDB for the series of the films matched before the
// catalog kept it, and of those whose new match TMDB was not asked about,
// filmSeriesBatch of them a minute, one request each. A film matched anew stays
// in its old series until TMDB answers.

const (
	// filmSeriesInterval is how often FilmSeriesPass runs.
	filmSeriesInterval = time.Minute
	// filmSeriesBatch is how many films, and how many series, a pass asks
	// TMDB about at most.
	filmSeriesBatch = 30
	// filmSeriesPause is how long no pass looks for films to ask about once
	// there was none: the look reads every film's match.
	filmSeriesPause = 5 * time.Minute
	// filmSeriesFailures is after how many answers in a row that did not come
	// a pass asks no more.
	filmSeriesFailures = 3
	// filmSeriesLock is the advisory lock that lets one instance run a pass.
	filmSeriesLock = int32(0x6b6d6673) // "kmfs"
)

// filmSeriesStore is what the store keeps of series of films.
type filmSeriesStore interface {
	FilmSeriesReady(ctx context.Context) (bool, error)
	KeepFilmSeries(ctx context.Context, item string, tmdbID int64, series string, released *time.Time) (before string, kept bool, err error)
	ForgetFilmSeries(ctx context.Context, item string) error
	NoteOtherFilm(ctx context.Context, item string) error
	MatchedToOther(ctx context.Context, item string) (bool, error)
	ForgetOldFilmSeries(ctx context.Context) error
	UnreadFilms(ctx context.Context, limit int) ([]store.UnreadFilm, error)
	FilmNotRead(ctx context.Context, f store.UnreadFilm) error
	FilmSeriesDue(ctx context.Context, series string, refresh bool) (bool, error)
	AskedFilmSeries(ctx context.Context, series string) error
	ReadFilmSeries(ctx context.Context, series string) error
	SettleFilmSeries(ctx context.Context, series string, d *store.FilmSeriesDetails) (store.SettledSeries, error)
	UnsettledSeries(ctx context.Context) (off, due []string, err error)
	CollectionPictureURLs(ctx context.Context, id string) (map[string]string, error)
	SetCatalogsPicture(ctx context.Context, id, kind, contentType string, picture []byte, url string) error
}

// ---- what TMDB says ----

// inFilmSeries is the series of films a film belongs to, "" for none. said
// false: the answer does not tell.
type inFilmSeries struct {
	id   string
	said bool
}

// inFilmSeriesOf reads a film's belongs_to_collection: null for a film of no
// series, an object with the series' id otherwise. Anything else, and an answer
// without it, tells nothing.
func inFilmSeriesOf(raw json.RawMessage) inFilmSeries {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return inFilmSeries{said: true}
	}
	var n struct {
		ID int64 `json:"id"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil || n.ID <= 0 {
		return inFilmSeries{}
	}
	return inFilmSeries{id: strconv.FormatInt(n.ID, 10), said: true}
}

// releaseDay is a release date of TMDB's; nil for none.
func releaseDay(date string) *time.Time {
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(date))
	if err != nil {
		return nil
	}
	return &t
}

// filmSeriesOf asks TMDB which series of films the film id belongs to and when
// it was released; a film TMDB does not know belongs to none.
func (c *client) filmSeriesOf(ctx context.Context, id int64) (in inFilmSeries, released *time.Time, err error) {
	body, err := c.get(ctx, c.apiBase+"/movie/"+strconv.FormatInt(id, 10))
	if isNotFound(err) {
		return inFilmSeries{said: true}, nil, nil
	}
	if err != nil {
		return in, nil, err
	}
	var n struct {
		ID          int64           `json:"id"`
		ReleaseDate *string         `json:"release_date"`
		BelongsTo   json.RawMessage `json:"belongs_to_collection"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return in, nil, err
	}
	if n.ID != id {
		return in, nil, errors.New("tmdb: the answer is about another film")
	}
	if in = inFilmSeriesOf(n.BelongsTo); !in.said {
		return in, nil, errors.New("tmdb: the answer does not tell a series of films")
	}
	return in, releaseDay(deref(n.ReleaseDate)), nil
}

// tmdbFilmSeries is what TMDB says of a series of films. Overview nil: the
// answer does not tell; a path "" is no picture.
type tmdbFilmSeries struct {
	Name                     string
	Overview                 *string
	PosterPath, BackdropPath string
}

// filmSeries asks TMDB about the series of films id. An answer that is not
// about it, or names it nothing, is an error.
func (c *client) filmSeries(ctx context.Context, id string) (*tmdbFilmSeries, error) {
	body, err := c.get(ctx, c.apiBase+"/collection/"+url.PathEscape(id)+"?language="+url.QueryEscape(c.language))
	if err != nil {
		return nil, err
	}
	var n struct {
		ID           int64   `json:"id"`
		Name         string  `json:"name"`
		Overview     *string `json:"overview"`
		PosterPath   *string `json:"poster_path"`
		BackdropPath *string `json:"backdrop_path"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	if strconv.FormatInt(n.ID, 10) != id || strings.TrimSpace(n.Name) == "" {
		return nil, errors.New("tmdb: the answer does not name the series of films")
	}
	return &tmdbFilmSeries{Name: n.Name, Overview: n.Overview, PosterPath: deref(n.PosterPath),
		BackdropPath: deref(n.BackdropPath)}, nil
}

// ---- a film enriched ----

// applyFilmSeries keeps the series of films an enriched film belongs to, as its
// match tmdbID tells, and settles the collection of it, and that of the one it
// belonged to before. An answer that does not tell, or is about another film,
// changes nothing. It failing fails nothing else of an enrichment: a pass finds
// what is left.
func (s *Service) applyFilmSeries(ctx context.Context, itemID string, tmdbID int64, m *tmdbMovie) {
	if s.films == nil || !m.InSeries.said || m.ID != tmdbID {
		return
	}
	before, kept, err := s.films.KeepFilmSeries(ctx, itemID, tmdbID, m.InSeries.id, releaseDay(m.ReleaseDate))
	if err != nil {
		log.Printf("tmdb: the series of films of item %s could not be kept: %v", itemID, err)
		return
	}
	if !kept {
		return
	}
	if ok, err := s.films.FilmSeriesReady(ctx); err != nil || !ok {
		return
	}
	if before != "" && before != m.InSeries.id {
		s.settleFilmSeries(ctx, before, false)
	}
	if m.InSeries.id != "" {
		due, err := s.films.FilmSeriesDue(ctx, m.InSeries.id, true)
		if err != nil {
			log.Printf("tmdb: the series of films %s could not be read: %v", m.InSeries.id, err)
		}
		s.settleFilmSeries(ctx, m.InSeries.id, due)
	}
}

// leaveFilmSeries takes a film that OMDb alone matched, by imdbID, out of its
// series of films where it is another film than the one it was: matched anew
// (replace) by another IMDb id than it has. Where TMDB did not answer
// (answered) that it knows none, the film stays, and that it is another one is
// noted: the next match of OMDb's takes it out once TMDB has answered so, a
// refresh too. A pass settles the collection.
func (s *Service) leaveFilmSeries(ctx context.Context, itemID, imdbID string, replace, answered bool) {
	if s.films == nil {
		return
	}
	other := false
	var err error
	if replace {
		err = s.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids
			WHERE item_id = $1 AND source = 'imdb' AND btrim(externalid) = $2)`, itemID, imdbID).Scan(&other)
	}
	if err == nil && answered && !other {
		other, err = s.films.MatchedToOther(ctx, itemID)
	}
	switch {
	case err != nil || !other:
	case answered:
		err = s.films.ForgetFilmSeries(ctx, itemID)
	default:
		err = s.films.NoteOtherFilm(ctx, itemID)
	}
	if err != nil {
		log.Printf("tmdb: the series of films of item %s could not be taken away: %v", itemID, err)
	}
}

// settleFilmSeries settles the collection of the series, and asks TMDB about it
// first where ask says so. answered false: TMDB was asked and did not answer,
// or not in full; what the collection has stays, its films follow all the same.
func (s *Service) settleFilmSeries(ctx context.Context, series string, ask bool) (answered bool) {
	fail := func(what string, err error) {
		log.Printf("tmdb: the series of films %s: %s: %v", series, what, err)
	}
	answered = true
	var said *tmdbFilmSeries
	unknown := false
	if ask {
		if err := s.films.AskedFilmSeries(ctx, series); err != nil {
			fail("it could not be noted that it is asked for", err)
			ask = false
		} else if said, err = s.tmdb.filmSeries(ctx, series); isNotFound(err) {
			unknown = true
		} else if err != nil {
			fail("TMDB could not be asked, tried again in an hour", err)
			answered = false
		}
	}
	var d *store.FilmSeriesDetails
	if said != nil {
		d = &store.FilmSeriesDetails{Name: said.Name, Description: said.Overview}
	}
	done, err := s.films.SettleFilmSeries(ctx, series, d)
	if err != nil {
		fail("its collection could not be settled", err)
		return answered
	}
	switch {
	case done.Made:
		log.Printf("tmdb: the collection %s is made of the series of films %s", done.Collection, series)
	case done.Removed:
		log.Printf("tmdb: the collection of the series of films %s is gone: fewer than two of its films are left", series)
	case done.NameTaken && done.Collection == "":
		fail("no collection is made of it, tried again in an hour", errors.New("another collection has its name"))
		return answered
	}
	switch {
	case unknown: // TMDB answered: it says no more of it
	case said == nil || done.Collection == "":
		return answered
	default:
		if err := s.filmSeriesPictures(ctx, done.Collection, said); err != nil {
			fail("a picture could not be fetched, tried again in an hour", err)
			return false
		}
	}
	if err := s.films.ReadFilmSeries(ctx, series); err != nil {
		fail("it could not be noted that it was read", err)
	}
	return answered
}

// filmSeriesPictures gives the collection the pictures TMDB has of its series.
// One it has from the same address is not fetched again, and one TMDB names no
// other for stays.
func (s *Service) filmSeriesPictures(ctx context.Context, collection string, said *tmdbFilmSeries) error {
	have, err := s.films.CollectionPictureURLs(ctx, collection)
	if err != nil {
		return err
	}
	var failed error
	for _, p := range []struct{ kind, url string }{
		{"poster", s.tmdb.imageURL(said.PosterPath, "w780")},
		{"backdrop", s.tmdb.imageURL(said.BackdropPath, "w1280")},
	} {
		if p.url == "" || p.url == have[p.kind] {
			continue
		}
		picture, err := s.tmdb.download(ctx, p.url)
		if isNotFound(err) {
			continue // there is none
		}
		if err == nil && len(picture) == 0 {
			err = errors.New("tmdb: an empty picture")
		}
		if err == nil {
			contentType := "image/jpeg"
			if strings.HasSuffix(p.url, ".png") {
				contentType = "image/png"
			}
			err = s.films.SetCatalogsPicture(ctx, collection, p.kind, contentType, picture, p.url)
		}
		if err != nil {
			failed = fmt.Errorf("%s: %w", p.kind, err)
		}
	}
	return failed
}

// ---- the pass ----

// RunFilmSeries runs FilmSeriesPass every filmSeriesInterval until ctx ends.
func (s *Service) RunFilmSeries(ctx context.Context) {
	t := time.NewTicker(filmSeriesInterval)
	defer t.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := s.FilmSeriesPass(ctx)
		if err == nil {
			said = ""
		} else if ctx.Err() == nil && err.Error() != said {
			said = err.Error() // once while it lasts
			log.Printf("tmdb: series of films: %v", err)
		}
	}
}

// FilmSeriesPass brings every collection of a series of films into line with
// the catalog, and asks TMDB what is still to be read: the series of at most
// filmSeriesBatch films, and the details of at most as many series. While TMDB
// does not answer, or there is no key, the collections there are follow their
// films all the same. One instance runs it at a time; on a catalog without
// migrations 070 and 072 it does nothing.
func (s *Service) FilmSeriesPass(ctx context.Context) error {
	if s.films == nil {
		return nil
	}
	if ok, err := s.films.FilmSeriesReady(ctx); err != nil || !ok {
		return err
	}
	// The lock is held on a connection of its own: the pass asks the pool.
	conn, err := dblock.Open(ctx, s.pool, dblock.FilmSeries, 0)
	if errors.Is(err, dblock.ErrNoPlace) {
		return nil
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	var mine bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, hashtext(current_schema()))`, filmSeriesLock).
		Scan(&mine); err != nil || !mine {
		return err
	}
	// The pass asks between two films, or series, whether the lock is held
	// still.
	ctx = dblock.Under(ctx, conn)

	if err := s.films.ForgetOldFilmSeries(ctx); err != nil {
		return err
	}
	failures := 0
	asks := func() bool { return s.tmdb.enabled() && failures < filmSeriesFailures && ctx.Err() == nil }
	if asks() && time.Now().UnixNano() >= s.filmsAgain.Load() {
		films, err := s.films.UnreadFilms(ctx, filmSeriesBatch)
		if err != nil {
			return err
		}
		if len(films) == 0 {
			s.filmsAgain.Store(time.Now().Add(filmSeriesPause).UnixNano())
		}
		read := 0
		for _, f := range films {
			if !asks() || dblock.Lost(ctx) != nil {
				break
			}
			in, released, err := s.tmdb.filmSeriesOf(ctx, f.TmdbID)
			if err != nil {
				failures++
				log.Printf("tmdb: series of films: item %s (TMDB %d), tried again in an hour: %v", f.ID, f.TmdbID, err)
				if err := s.films.FilmNotRead(ctx, f); err != nil {
					return err
				}
				continue
			}
			failures = 0
			if _, _, err := s.films.KeepFilmSeries(ctx, f.ID, f.TmdbID, in.id, released); err != nil {
				return err
			}
			read++
		}
		if read > 0 {
			log.Printf("tmdb: series of films: %d films matched before were asked for theirs", read)
		}
	}
	off, due, err := s.films.UnsettledSeries(ctx)
	if err != nil {
		return err
	}
	for _, series := range off {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := dblock.Lost(ctx); err != nil {
			return err
		}
		s.settleFilmSeries(ctx, series, false)
	}
	for i, series := range due {
		if i == filmSeriesBatch || !asks() {
			break
		}
		if err := dblock.Lost(ctx); err != nil {
			return err
		}
		if s.settleFilmSeries(ctx, series, true) {
			failures = 0
		} else {
			failures++
		}
	}
	return ctx.Err()
}
