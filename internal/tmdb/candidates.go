package tmdb

// The titles an admin may choose a match among (change K.C8). Nothing is written
// and no row is held.
//
// Left without words, a title is searched by the name its file gave as well, as
// far as that is kept (matches.go). That name goes into the question to the
// reference database and nowhere else: no answer, error or log line holds it.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
)

const (
	candidatesMost   = 10
	candidateLetters = 200 // of a description
	// The lengths are no search's: each is asked for by its id, so many at once
	// and for so long in all. One that has not come by then is not known.
	lengthsAtOnce = 5
	lengthsWait   = 5 * time.Second
	// All that is asked of the metadata service for one list, the searches and the
	// lengths: an admin waits for the answer.
	candidatesWait = 20 * time.Second
)

// wanted is a name and a year searched for.
type wanted struct {
	title string
	year  *int
}

// MatchCandidates are the titles the movie or series id may be matched to, at
// most ten, the best first in the order a match is picked in (rankTitles), then
// the others found: by the words, a title or an id, or, without words, by the
// name kept of the title's file and by the title it has. year takes the place of
// the years of either. Searches that take longer than candidatesWait in all are
// an enrichment that could not be asked.
func (s *Service) MatchCandidates(ctx context.Context, id, words string, year *int) ([]graph.MatchCandidate, error) {
	var typ, title string
	var its *int
	err := s.pool.QueryRow(ctx, `SELECT lower(btrim(type)), COALESCE(title, ''), year FROM com_nalet_katalog_items WHERE id = $1`, id).
		Scan(&typ, &title, &its)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, refusedMissing(id)
	}
	if err != nil {
		return nil, err
	}
	if typ != "movie" && typ != "series" {
		return nil, refusedType(id)
	}
	if !s.tmdb.enabled() {
		return nil, graph.Refused(http.StatusConflict, "NO_KEY", "There is no key for the reference database (tmdb.api_key)")
	}
	words = strings.TrimSpace(words)
	var searches []wanted
	var typed *int64
	if words != "" {
		searches = []wanted{{cleanTitle(words), yearIn(words, year)}}
		if n, err := strconv.ParseInt(words, 10, 32); err == nil && n > 0 {
			typed = &n
		}
	} else {
		kept, err := s.keptName(ctx, id)
		if err != nil {
			return nil, err
		}
		if kept.title != "" {
			searches = append(searches, kept)
		}
		if title = strings.TrimSpace(title); title != "" {
			searches = append(searches, wanted{cleanTitle(title), yearIn(title, its)})
		}
		for i := range searches {
			if year != nil {
				searches[i].year = year
			}
		}
		if len(searches) == 2 && searches[0].same(searches[1]) {
			searches = searches[:1]
		}
	}
	wait := candidatesWait
	if s.candidatesWait > 0 {
		wait = s.candidatesWait
	}
	asking, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	found, err := s.findCandidates(asking, typ == "movie", searches, typed)
	if err != nil {
		return nil, err
	}
	s.askLengths(asking, typ, found)
	return found, s.markInLibrary(ctx, id, typ, found)
}

func (w wanted) same(o wanted) bool {
	return w.title == o.title && (w.year == nil) == (o.year == nil) && (w.year == nil || *w.year == *o.year)
}

// keptName is the name and year the title was searched by, as far as they are
// kept; of one that had no match yet, those it would be.
func (s *Service) keptName(ctx context.Context, id string) (w wanted, err error) {
	if !s.matchesReady(ctx) {
		return w, nil
	}
	var settled bool
	var name store.SearchedName
	err = s.pool.QueryRow(ctx, `SELECT searched, searchname, searchyear FROM com_nalet_katalog_matches WHERE item_id = $1`, id).
		Scan(&settled, &name.Name, &name.Year)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return w, err
	}
	if !settled {
		read, err := s.matches.SearchedAs(ctx, s.pool, id)
		if err != nil {
			return w, err
		}
		name = keptSearch(read)
	}
	if name.Name != nil {
		w.title = *name.Name
	}
	if name.Year != nil {
		y := int(*name.Year)
		w.year = &y
	}
	return w, nil
}

// findCandidates asks for each of searches, and for the title whose id was typed,
// nil for none: first the titles a match could be, search by search, then the one
// of the id, then the others in the order they were found. It is all of the
// answers or none.
func (s *Service) findCandidates(ctx context.Context, movie bool, searches []wanted, typed *int64) ([]graph.MatchCandidate, error) {
	var best, rest []searchCandidate
	said := map[int64]foundText{}
	for _, w := range searches {
		cands, texts, answered := s.tmdb.candidates(ctx, movie, w.title, w.year)
		if !answered {
			// Not why: the error names what was asked for.
			return nil, unavailable(errors.New("tmdb: a search got no answer"))
		}
		for id, t := range texts {
			said[id] = t
		}
		best = append(best, rankTitles(cands, w.title, w.year)...)
		rest = append(rest, cands...)
	}
	minutes := map[int64]int{}
	if typed != nil {
		var m *tmdbMovie
		var err error
		if movie {
			m, err = s.tmdb.movie(ctx, *typed)
		} else {
			var t *tmdbTv
			if t, _, err = s.tmdb.tv(ctx, *typed); err == nil {
				m = t.asTitle()
				m.Runtime = 0 // an episode's
			}
		}
		if err != nil && !isNotFound(err) {
			return nil, unavailable(errors.New("tmdb: the title of an id got no answer"))
		}
		if err == nil && m.ID == *typed && strings.TrimSpace(m.Title) != "" {
			best = append(best, searchCandidate{ID: m.ID, Title: m.Title, Year: yearOf(m.ReleaseDate)})
			said[m.ID] = foundText{original: m.OriginalTitle, overview: m.Overview, poster: m.PosterPath}
			minutes[m.ID] = m.Runtime
		}
	}
	out := []graph.MatchCandidate{}
	seen := map[int64]bool{}
	for _, c := range slices.Concat(best, rest) {
		if seen[c.ID] || len(out) == candidatesMost {
			continue
		}
		seen[c.ID] = true
		t := said[c.ID]
		n := graph.MatchCandidate{TmdbID: c.ID, Title: c.Title, OriginalTitle: strings.TrimSpace(t.original),
			Description: startOf(t.overview, candidateLetters), PosterURL: s.tmdb.imageURL(t.poster, "w342")}
		if c.Year > 0 {
			n.Year = &c.Year
		}
		if m := minutes[c.ID]; m > 0 {
			n.Minutes = &m
		}
		out = append(out, n)
	}
	return out, nil
}

// startOf is the first n letters of text.
func startOf(text string, n int) string {
	r := []rune(strings.TrimSpace(text))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// askLengths gives the movies found their lengths, those that come in time. A
// series has none.
func (s *Service) askLengths(ctx context.Context, typ string, found []graph.MatchCandidate) {
	if typ != "movie" {
		return
	}
	wait := lengthsWait
	if s.lengthsWait > 0 {
		wait = s.lengthsWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	places := make(chan struct{}, lengthsAtOnce)
	var all sync.WaitGroup
	for i := range found {
		if found[i].Minutes != nil {
			continue
		}
		all.Add(1)
		go func(c *graph.MatchCandidate) {
			defer all.Done()
			select {
			case places <- struct{}{}:
				defer func() { <-places }()
			case <-ctx.Done():
				return
			}
			if m, err := s.tmdb.movie(ctx, c.TmdbID); err == nil && m.ID == c.TmdbID && m.Runtime > 0 {
				c.Minutes = &m.Runtime
			}
		}(&found[i])
	}
	all.Wait()
}

// markInLibrary says which other titles of the type have the ids found.
func (s *Service) markInLibrary(ctx context.Context, id, typ string, found []graph.MatchCandidate) error {
	ids := make([]string, len(found))
	for i, c := range found {
		ids[i] = strconv.FormatInt(c.TmdbID, 10)
	}
	have, err := store.TitlesWithTmdbIDs(ctx, s.pool, typ, id, ids)
	if err != nil {
		return err
	}
	for i := range found {
		found[i].InLibrary = have[ids[i]]
	}
	return nil
}
