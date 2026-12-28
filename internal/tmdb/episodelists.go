package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The episode lists (K.C40): the episodes each matched series has as TMDB
// lists them, of every season of number 1 or more, each with its season,
// number, title and day. A series' list is read when it is matched and each
// time it is read anew (enrichSeries), and by a pass of its own, which reads
// what is due (store.DueEpisodeLists): one series after another, at the pace
// the catalog reads TMDB (client.get). A list is kept whole or not at all. The
// pass reads TMDB and the catalog, and no storage.

// ---- what TMDB says ----

// tvListJSON is what GET /tv/{id} says of a series' list of episodes: its
// status and its seasons.
type tvListJSON struct {
	Status  string `json:"status"`
	Seasons *[]struct {
		SeasonNumber int `json:"season_number"`
	} `json:"seasons"`
}

// tvList is tvListJSON read: whether TMDB has the series as ended or
// cancelled, its seasons of number 1 or more in order, and whether the answer
// names its seasons at all.
type tvList struct {
	ended, named bool
	seasons      []int
}

func (j tvListJSON) list() tvList {
	l := tvList{ended: strings.EqualFold(j.Status, "Ended") || strings.EqualFold(j.Status, "Canceled")}
	if j.Seasons == nil {
		return l
	}
	l.named = true
	for _, s := range *j.Seasons {
		if s.SeasonNumber >= 1 {
			l.seasons = append(l.seasons, s.SeasonNumber)
		}
	}
	slices.Sort(l.seasons)
	l.seasons = slices.Compact(l.seasons)
	return l
}

// tvListOf reads a series' status and seasons.
func (c *client) tvListOf(ctx context.Context, id int64) (tvList, error) {
	if !c.enabled() {
		return tvList{}, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/tv/"+strconv.FormatInt(id, 10)+"?language="+url.QueryEscape(c.language))
	if err != nil {
		return tvList{}, err
	}
	var n tvListJSON
	if err := json.Unmarshal(body, &n); err != nil {
		return tvList{}, err
	}
	return n.list(), nil
}

// tvSeason reads the episodes of a series' season: each with its number, its
// title and its day, and nothing else of it. An answer that names no list of
// episodes is an error, not a season without any.
func (c *client) tvSeason(ctx context.Context, id int64, season int) ([]store.ListedEpisode, error) {
	if !c.enabled() {
		return nil, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/tv/"+strconv.FormatInt(id, 10)+"/season/"+strconv.Itoa(season)+
		"?language="+url.QueryEscape(c.language))
	if err != nil {
		return nil, err
	}
	var n struct {
		Episodes *[]struct {
			EpisodeNumber *int32  `json:"episode_number"`
			Name          *string `json:"name"`
			AirDate       *string `json:"air_date"`
		} `json:"episodes"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	if n.Episodes == nil {
		return nil, fmt.Errorf("tmdb: season %d of series %d names no list of episodes", season, id)
	}
	out := make([]store.ListedEpisode, 0, len(*n.Episodes))
	for _, e := range *n.Episodes {
		if e.EpisodeNumber == nil {
			return nil, fmt.Errorf("tmdb: an episode of season %d of series %d has no number", season, id)
		}
		day := deref(e.AirDate)
		// The list names none, or one the database can't hold: it has no year 0.
		if d, err := time.Parse(time.DateOnly, day); err != nil || d.Year() < 1 {
			day = ""
		}
		out = append(out, store.ListedEpisode{Season: int32(season), Episode: *e.EpisodeNumber,
			Title: strings.TrimSpace(strings.ReplaceAll(deref(e.Name), "\x00", "")), AirDate: day})
	}
	return out, nil
}

// ---- reading one series' list ----

// episodeListStore keeps the episode lists (store).
type episodeListStore interface {
	EpisodeListsReady(context.Context) (bool, error)
	DueEpisodeLists(context.Context, time.Time) ([]store.DueEpisodeList, error)
	SaveEpisodeList(ctx context.Context, series, tmdbID string, ended bool, episodes []store.ListedEpisode,
		asked time.Time) error
	FailEpisodeList(ctx context.Context, series, tmdbID string, asked time.Time) error
}

// readEpisodeList reads the list of the series matched to tmdbID, whose
// external id is ext, and keeps it: head is what its details say of the list,
// nil to ask for them. A series TMDB does not know has no list. A read that
// fails leaves the list and its day as they are, and answers why.
func (s *Service) readEpisodeList(ctx context.Context, series, ext string, tmdbID int64, head *tvList) error {
	if s.lists == nil {
		return nil
	}
	if ok, err := s.lists.EpisodeListsReady(ctx); err != nil || !ok {
		return err
	}
	asked := time.Now()
	ended, episodes, err := s.fetchEpisodeList(ctx, tmdbID, head)
	if err == nil {
		err = s.lists.SaveEpisodeList(ctx, series, ext, ended, episodes, asked)
	}
	if err == nil {
		return nil
	}
	// A read the service's end broke off says nothing: it is read on.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A list the catalog can't keep has failed as one that can't be read has:
	// it waits its day, and the pass goes on to the next.
	return errors.Join(err, s.lists.FailEpisodeList(ctx, series, ext, asked))
}

// fetchEpisodeList is the list of the series tmdbID as TMDB has it, all of it.
func (s *Service) fetchEpisodeList(ctx context.Context, tmdbID int64, head *tvList) (bool, []store.ListedEpisode, error) {
	if head == nil {
		l, err := s.tmdb.tvListOf(ctx, tmdbID)
		if isNotFound(err) {
			return false, nil, nil // TMDB knows no such series: it gives no list
		}
		if err != nil {
			return false, nil, err
		}
		head = &l
	}
	if !head.named {
		return false, nil, fmt.Errorf("tmdb: series %d names no seasons", tmdbID)
	}
	var out []store.ListedEpisode
	for _, n := range head.seasons {
		episodes, err := s.tmdb.tvSeason(ctx, tmdbID, n)
		if err != nil {
			return false, nil, fmt.Errorf("season %d: %w", n, err)
		}
		out = append(out, episodes...)
	}
	return head.ended, out, nil
}

// ---- the pass ----

// episodeListFirst is how long after its start the service reads the first
// list, episodeListTick how often it looks for what is due, and
// episodeListPause how long it waits after a pass that kept failing. Tests
// shorten the first two.
var (
	episodeListFirst = time.Minute
	episodeListTick  = 5 * time.Minute
	episodeListPause = time.Hour
)

const (
	// episodeListFailures is how many reads that fail in a row end a pass: TMDB
	// is not answering, and the next pass waits episodeListPause.
	episodeListFailures = 5
	// episodeListLock is the advisory lock that lets one instance read at a
	// time, its second key the catalog's schema.
	episodeListLock = int32(0x6b6d656c) // "kmel"
)

// errListsNotAnswered ends a pass whose reads keep failing.
var errListsNotAnswered = errors.New("TMDB does not answer for the episode lists")

// RunEpisodeLists runs EpisodeListPass until ctx ends, the first a minute
// after startup and then every few minutes, as lists come due. An interval of
// 0 (TMDB_REFRESH_INTERVAL: the catalog does not follow TMDB's changes)
// disables it: a list is then read only as its series is.
func (s *Service) RunEpisodeLists(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		log.Printf("tmdb: episode lists: read only as their series are (TMDB_REFRESH_INTERVAL)")
		return
	}
	wait, said := episodeListFirst, ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = episodeListTick
		err := s.EpisodeListPass(ctx, time.Now())
		if errors.Is(err, errListsNotAnswered) {
			wait = episodeListPause
		}
		switch {
		case err == nil:
			said = ""
		case ctx.Err() == nil && err.Error() != said:
			said = err.Error() // once while it lasts
			log.Printf("tmdb: episode lists: %v", err)
		}
	}
}

// EpisodeListPass reads every list that is due at now, one after another. One
// instance of the service runs it at a time; without a TMDB key, or on a
// catalog without migration 084, it does nothing. Broken off, the next pass
// reads on with what is due still.
func (s *Service) EpisodeListPass(ctx context.Context, now time.Time) error {
	if s.lists == nil || !s.tmdb.enabled() {
		return nil
	}
	if ok, err := s.lists.EpisodeListsReady(ctx); err != nil || !ok {
		return err
	}
	// The lock is held on a connection of its own: the pass asks the pool.
	conn, err := dblock.Open(ctx, s.pool, dblock.EpisodeLists, 0)
	if errors.Is(err, dblock.ErrNoPlace) {
		return nil
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	var mine bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, hashtext(current_schema()))`, episodeListLock).
		Scan(&mine); err != nil || !mine {
		return err
	}
	ctx = dblock.Under(ctx, conn)

	due, err := s.lists.DueEpisodeLists(ctx, now)
	if err != nil {
		return err
	}
	read, failed, inRow := 0, 0, 0
	defer func() {
		if read+failed > 0 {
			log.Printf("tmdb: episode lists: %d of %d due read, %d failed", read, len(due), failed)
		}
	}()
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := dblock.Lost(ctx); err != nil {
			return err
		}
		if err := s.readDue(ctx, d); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed++
			log.Printf("tmdb: episode lists: series %s (TMDB %s), tried again in a day: %v", d.Series, d.TmdbID, err)
			if inRow++; inRow >= episodeListFailures {
				return errListsNotAnswered
			}
			continue
		}
		read, inRow = read+1, 0
	}
	return nil
}

// readDue reads a list that is due. An id that is no number of TMDB's has no
// list there.
func (s *Service) readDue(ctx context.Context, d store.DueEpisodeList) error {
	id, err := strconv.ParseInt(d.TmdbID, 10, 64)
	if err != nil || id <= 0 {
		return s.lists.SaveEpisodeList(ctx, d.Series, d.TmdbID, false, nil, time.Now())
	}
	return s.readEpisodeList(ctx, d.Series, d.TmdbID, id, nil)
}
