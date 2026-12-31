package tmdb

// A movie's or a series' match is put in place whole (change K.C49): everything
// of it that says what the title is changes in one transaction, its age rating
// first, and everything the match before it left goes with it, also from the
// seasons and episodes of a series (wholeseries.go). What is needed for that is
// asked before, so that no title is held while the reference database answers,
// and no answer leaves the title as it was. What belongs to the match beside it
// (its pictures, credits, trailers and chapters) is fetched after, and noted as
// due until it is there (matchparts.go).
//
// What was asked for one match is written for no other: a look-up compares the
// title's match and identity with those it began with once it holds the title. A
// match by hand compares nothing: of two at once the last to commit is the
// title's.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/ratings"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// wholeStore is what the store keeps of a match put in place whole.
type wholeStore interface {
	MatchWholeReady(context.Context) (bool, error)
	KeepMatchIn(ctx context.Context, tx pgx.Tx, itemID, tmdbID string, m store.MatchFacts) error
	DropRating(ctx context.Context, q store.Querier, id string) error
	TakeDueMatches(ctx context.Context, limit int) ([]store.DueMatch, error)
	MatchNotFetched(ctx context.Context, itemID string, revision int32) (tries int, next time.Time, err error)
	LookUpAgain(ctx context.Context) (int64, error)
	MatchStillFetched(ctx context.Context, itemID string, revision int32) error
	DropEpisodeList(ctx context.Context, tx pgx.Tx, series string) error
}

// wholeReady reports whether the catalog can put a match in place whole.
func (s *Service) wholeReady(ctx context.Context) bool {
	if s.whole == nil || s.sidecars == nil || s.matches == nil {
		return false
	}
	ok, err := s.whole.MatchWholeReady(ctx)
	if err != nil {
		log.Printf("tmdb: whether a match can be put in place whole could not be read: %v", err)
	}
	return ok
}

var (
	// errAnotherMatch says that the title has another match, or another
	// identity, than the one something was read for.
	errAnotherMatch = errors.New("the title has another match by now")
	// errNoTitle says that the title went, or is of its kind no more.
	errNoTitle = errors.New("item not found")
)

// ---- the match a title has ----

// titleMark is, in a context, the match of the title item that what is written
// in it was read for.
type titleMark struct {
	item string
	mark store.MatchMark
}

type titleMarkKey struct{}

// markedAs is ctx for writing what is asked for the title id by its TMDB id; ok
// false: the title has another by now, and nothing is to be asked for this one.
func (s *Service) markedAs(ctx context.Context, id string, tmdbID int64) (marked context.Context, ok bool, err error) {
	if !s.wholeReady(ctx) {
		return ctx, true, nil
	}
	mark, err := store.MatchMarkOf(ctx, s.pool, id)
	if err != nil {
		return ctx, false, err
	}
	if mark.TmdbID != strconv.FormatInt(tmdbID, 10) {
		return ctx, false, nil
	}
	return context.WithValue(ctx, titleMarkKey{}, titleMark{id, mark}), true, nil
}

// stillMarked is errAnotherMatch where the title id, whose row tx holds, has
// another match than ctx says it was read for.
func stillMarked(ctx context.Context, tx pgx.Tx, id string) error {
	m, ok := ctx.Value(titleMarkKey{}).(titleMark)
	if !ok || m.item != id {
		return nil
	}
	now, err := store.MatchMarkOf(ctx, tx, id)
	if err == nil && !now.Same(m.mark) {
		err = errAnotherMatch
	}
	return err
}

// ---- what is asked before anything is written ----

// newMatch is a title's match as it is put in place, with what was asked for it.
type newMatch struct {
	id, typ string // movie or series
	hand    bool   // by an admin or an automation
	// ask is what whoever matches it by hand says of the match before.
	ask    store.MatchAsk
	tmdbID int64
	// movie is what TMDB says of the title, a series too (asTitle), credits and
	// list what its details say of a series' credits, nil for nothing, and of its
	// episodes.
	movie   *tmdbMovie
	credits *tmdbCredits
	list    *tvList
	// omdb is the match where OMDb alone knows the movie, fill what it says of
	// one TMDB leaves something blank of.
	omdb, fill *omdbResult
	certs      map[string][]string // nil: they were not read
	countries  []string
	files      bool // the details files beside titles are read

	// Of a look-up: what the title was as it began, who gave the id that found
	// the match, and the swap it puts in place.
	was   standing
	mark  store.MatchMark
	maker string
	swap  *swap

	kind matchKind // told as the match is put in place

	// What putting it in place left.
	left  string // the series of films the movie is in no more
	kept  bool   // its own series of films is kept
	due   []string
	after store.MatchMark
	// resumes says that what is due of it was begun before: episodes that have
	// all of the match are left out.
	resumes bool
}

// matchKind is what a match is beside the one the title had.
type matchKind struct {
	had, same bool
	// again says that the title was given another identity since its last match.
	again bool
	// rated says that its certifications were read before.
	rated bool
	// whole says that everything a match gives is this one's alone, and what it
	// has none of is empty.
	whole bool
}

// first says that nothing was fetched for the title's match before.
func (k matchKind) first() bool { return !k.had || !k.rated }

// drops says that what the match before left goes at once.
func (k matchKind) drops() bool { return k.had && (!k.same || k.again) }

func (m *newMatch) imdbID() string {
	if m.omdb != nil {
		return strings.TrimSpace(m.omdb.ImdbID)
	}
	return strings.TrimSpace(m.movie.ImdbID)
}

func (m *newMatch) tmdbExt() string {
	if m.tmdbID == 0 {
		return ""
	}
	return strconv.FormatInt(m.tmdbID, 10)
}

// kindOf reads, through q, what m is beside the match the title has.
func (m *newMatch) kindOf(ctx context.Context, q dbtx) (k matchKind, err error) {
	var tmdb, imdb string
	var revision int32
	err = q.QueryRow(ctx, `SELECT COALESCE((SELECT revision FROM com_nalet_katalog_matches WHERE item_id = i.id), 0),
			COALESCE((SELECT btrim(e.externalid) FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = i.id AND e.source = 'tmdb' ORDER BY e.id LIMIT 1), ''),
			COALESCE((SELECT btrim(e.externalid) FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = i.id AND e.source = 'imdb' AND COALESCE(e.setby, '') IN ('', 'file', 'person') ORDER BY e.id LIMIT 1), ''),
			i.rematch, to_jsonb(i)->>'certification_fetched_at' IS NOT NULL
		FROM com_nalet_katalog_items i WHERE i.id = $1`, m.id).Scan(&revision, &tmdb, &imdb, &k.again, &k.rated)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, errNoTitle
	}
	if err != nil {
		return k, err
	}
	k.had = revision > 0 || tmdb != "" || imdb != ""
	// A film OMDb alone finds is the one of its IMDb id.
	k.same = tmdb == m.tmdbExt()
	if m.tmdbID == 0 {
		k.same = imdb != "" && imdb == m.imdbID()
	}
	k.whole = m.hand || k.again || m.swap != nil || k.had && !k.same
	return k, nil
}

// noAnswer is what a look-up's step says of an answer that did not come: such a
// title is looked up again however often it failed (store.LookUpAgain).
func noAnswer(what string, err error) string {
	return store.NoAnswer + ": " + what + ": " + err.Error()
}

var errWrongAnswer = errors.New("tmdb: the answer does not say which title it is about")

// askDetails asks TMDB for the match's details: not found is isNotFound's.
func (s *Service) askDetails(ctx context.Context, m *newMatch) (err error) {
	if m.typ == "series" {
		t, credits, err := s.tmdb.tv(ctx, m.tmdbID)
		if err != nil {
			return err
		}
		m.movie, m.credits, m.list = t.asTitle(), credits, &t.List
	} else if m.movie, err = s.tmdb.movie(ctx, m.tmdbID); err != nil {
		return err
	}
	if m.movie.ID != 0 && m.movie.ID != m.tmdbID || strings.TrimSpace(m.movie.Title) == "" {
		return errWrongAnswer
	}
	return nil
}

// askRating asks TMDB for the match's certifications; that it knows of none is an
// answer, but takes no rating from the title of a match that is only read again.
func (s *Service) askRating(ctx context.Context, m *newMatch, refresh bool) error {
	if m.tmdbID == 0 || !s.ratingsReady(ctx) {
		return nil
	}
	certs, err := s.tmdb.getCertifications(ctx, m.typ, m.tmdbID)
	if err != nil && (refresh || !isNotFound(err)) {
		return err
	}
	if certs == nil {
		certs = map[string][]string{}
	}
	m.certs, m.countries = certs, s.ratingCountries(ctx)
	return nil
}

// askFill asks OMDb for what TMDB leaves blank of the match. No answer leaves it
// blank.
func (s *Service) askFill(ctx context.Context, m *newMatch) {
	if m.movie == nil || m.movie.Overview != "" && m.movie.VoteAverage > 0 && m.movie.PosterPath != "" || !s.omdb.enabled() {
		return
	}
	imdb := m.imdbID()
	if m.typ == "series" {
		imdb, _, _ = s.tmdb.tvExternalIDs(ctx, m.tmdbID)
	}
	if imdb = strings.TrimSpace(imdb); imdb != "" {
		m.fill, _ = s.omdb.byIMDb(ctx, imdb)
	}
}

// searchFor searches TMDB for a title of the type; answered: it said what it knows.
func (s *Service) searchFor(ctx context.Context, typ, title string, year *int) (id int64, ok, answered bool) {
	if typ == "series" {
		return s.tmdb.searchTv(ctx, title, year)
	}
	return s.tmdb.searchMovie(ctx, title, year)
}

// ---- a match by hand ----

// identifyWhole matches the title id, of the type typ, by hand: to the TMDB id
// given, or to what the title and year are found to be. Nothing of the title
// changes unless the match is found and all that is needed for it was answered:
// an error that is store.ErrEnrichmentUnavailable says that it was not. It
// answers once the match is in place; what belongs to it beside is fetched after.
//
// ask is what is said of the match the title has: refused, nothing changes.
func (s *Service) identifyWhole(ctx context.Context, id, typ, title string, year *int, tmdbID *int64, ask store.MatchAsk) (string, string, error) {
	if !s.tmdb.enabled() {
		return "", "", unavailable(errNoKey)
	}
	m := &newMatch{id: id, typ: typ, hand: true, ask: ask}
	if tmdbID != nil {
		m.tmdbID = *tmdbID
	} else {
		year = yearIn(title, year)
		words := cleanTitle(title)
		found, ok, answered := s.searchFor(ctx, typ, words, year)
		switch {
		case strings.TrimSpace(words) == "":
			return statusNotFound, "", nil
		case !answered:
			return "", "", unavailable(errors.New("tmdb: the search got no answer"))
		case ok:
			m.tmdbID = found
		case !s.omdb.enabled():
			return statusNotFound, "", nil
		default:
			res, err := s.omdb.askTitle(ctx, words, year, typ)
			if err != nil {
				return "", "", unavailable(err)
			}
			if res == nil {
				return statusNotFound, "", nil
			}
			m.omdb = res
		}
	}
	if m.tmdbID != 0 {
		if err := s.askDetails(ctx, m); isNotFound(err) {
			return statusNotFound, "", nil
		} else if err != nil {
			return "", "", unavailable(err)
		}
		if err := s.askRating(ctx, m, false); err != nil {
			return "", "", unavailable(err)
		}
		s.askFill(ctx, m)
	}
	m.files = s.filesOn(ctx)
	s.settleUnder(ctx, m)
	var refused *store.MatchRefused
	if err := s.putMatch(ctx, m); errors.Is(err, errNoTitle) {
		return statusFailed, err.Error(), nil
	} else if errors.As(err, &refused) {
		return "", "", refused
	} else if err != nil {
		return "", "", fmt.Errorf("match item %s: %w", id, err)
	}
	after := context.WithoutCancel(ctx)
	s.behind(func() { s.fetchMatch(after, m, year) })
	if m.omdb != nil {
		return statusDone, "matched via OMDb", nil
	}
	return statusDone, "", nil
}

// behind runs what comes after an answer.
func (s *Service) behind(do func()) {
	if s.runBehind != nil {
		s.runBehind(do)
		return
	}
	go do()
}

func yearIn(title string, year *int) *int {
	if year == nil {
		if m := titleYearRE.FindStringSubmatch(title); m != nil {
			if y, err := strconv.Atoi(m[1]); err == nil {
				return &y
			}
		}
	}
	return year
}

// ---- a look-up ----

// lookUpWhole looks the title id, of the type typ, up and puts what it finds in
// place, again where the title was given another identity or match meanwhile.
//
// One an admin describes by hand is left (describe.go), also where that began
// while it was looked up: its step says so, whatever the look-up said last.
func (s *Service) lookUpWhole(ctx context.Context, id, typ, title string, year *int) (status, message string) {
	if left, err := s.leftDescribed(ctx, id); err != nil {
		return statusFailed, "whether it is described by hand could not be read"
	} else if left {
		return statusSkipped, describedByHand
	}
	status, message = s.lookUpAsItStands(ctx, id, typ, title, year)
	if left, err := s.leftDescribed(ctx, id); err != nil {
		log.Printf("tmdb: whether %s is described by hand could not be read: %v", id, err)
	} else if left {
		return statusSkipped, describedByHand
	}
	return status, message
}

// lookUpAsItStands is lookUpWhole of a title nobody describes by hand.
func (s *Service) lookUpAsItStands(ctx context.Context, id, typ, title string, year *int) (status, message string) {
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			now, name, dated, found, err := s.loadItem(ctx, id)
			if err != nil || !found || now != typ {
				return statusFailed, errNoTitle.Error()
			}
			title, year = name, dated
		}
		// The ids of its details file, before anything else is asked of it.
		files, status, message := s.followFiles(ctx, id, typ)
		if status != "" {
			return status, message
		}
		if !s.tmdb.enabled() {
			return statusSkipped, noKey
		}
		status, message = s.lookOnce(files.ctx, id, typ, title, yearIn(title, year))
		if status != statusAgain {
			if files.note != "" {
				s.noteStep(ctx, id, files.note)
				if message == "" {
					message = files.note
				}
			}
			return status, message
		}
		if attempt == 4 {
			msg := "its identity kept changing while it was looked up"
			s.markStatus(ctx, id, "failed", &msg)
			return statusFailed, msg
		}
	}
}

// lookOnce is a round of lookUpWhole; statusAgain asks for another.
func (s *Service) lookOnce(ctx context.Context, id, typ, title string, year *int) (status, message string) {
	fail := func(msg string) (string, string) {
		s.markStatus(ctx, id, "failed", &msg)
		return statusFailed, msg
	}
	m := &newMatch{id: id, typ: typ, swap: swapOf(ctx), files: s.filesOn(ctx)}
	var err error
	if m.mark, err = store.MatchMarkOf(ctx, s.pool, id); err == nil {
		m.was, err = s.standingOf(ctx, id)
	}
	if err != nil {
		return statusFailed, "its identity could not be read"
	}
	s.markStatus(ctx, id, "in_progress", nil)

	if msg, err := s.find(ctx, m, cleanTitle(title), year); err != nil {
		return fail(msg)
	}
	if m.tmdbID == 0 && m.omdb == nil {
		return s.foundNothing(ctx, m)
	}
	if m.tmdbID != 0 {
		err := s.askDetails(ctx, m)
		detail := map[string]string{"movie": "movie", "series": "tv"}[typ] + " detail fetch returned nothing"
		switch {
		case isNotFound(err) && m.swap == nil && s.fileIDUnknown(ctx, id):
			s.markStatus(ctx, id, "not_found", nil)
			return statusNotFound, ""
		case isNotFound(err):
			return fail(detail)
		case err != nil:
			return fail(noAnswer(detail, err))
		}
		kind, err := m.kindOf(ctx, s.pool)
		if err != nil {
			return fail(err.Error())
		}
		needed := kind.whole || kind.first()
		if err := s.askRating(ctx, m, !needed); err != nil {
			if needed {
				// No title is shown as another film with the rating of the one it
				// was, or with none where one is to come.
				return fail(noAnswer("its age rating could not be asked for", err))
			}
			log.Printf("tmdb: the certifications of %s %s (TMDB %d) could not be read: %v", typ, id, m.tmdbID, err)
		}
		s.askFill(ctx, m)
		if kind.whole {
			s.settleUnder(ctx, m)
		}
	}
	switch err := s.putMatch(ctx, m); {
	case errors.Is(err, errAnotherMatch):
		return statusAgain, ""
	case errors.Is(err, errNoTitle):
		return statusFailed, err.Error()
	case errors.Is(err, errDescribed):
		return statusSkipped, describedByHand
	case err != nil:
		log.Printf("tmdb: the match of %s could not be kept: %v", id, err)
		return fail("its match could not be written: " + err.Error())
	}
	s.fetchMatch(ctx, m, year)
	// Given another identity while the rest was fetched, it is looked up as that.
	if now, err := s.standingOf(ctx, id); err == nil && now.rematch {
		return statusAgain, ""
	}
	if m.omdb != nil {
		return statusDone, "matched via OMDb"
	}
	return statusDone, ""
}

// find finds the title's match: the one the ids of its files put in place, the
// one it has, the one of the ids it was given, or, where it was given none, the
// one of its name. An error comes with what the title's step says.
func (s *Service) find(ctx context.Context, m *newMatch, title string, year *int) (msg string, err error) {
	if m.swap != nil {
		m.tmdbID = m.swap.to
		return "", nil
	}
	if have, err := strconv.ParseInt(m.mark.TmdbID, 10, 64); err == nil {
		// One its name found is none beside ids it was handed over with since.
		var byName bool
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(bool_or(e.source = 'tmdb' AND e.setby = 'file'), false)
				AND COALESCE(bool_or(`+setByOthers+`), false)
			FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1`, m.id).Scan(&byName); err != nil {
			return "its ids could not be read: " + err.Error(), err
		}
		if !byName {
			m.tmdbID = have
			return "", nil
		}
	}
	by := s.byHandedID(ctx, m.id, m.typ)
	if by.err != nil {
		return "TMDB could not be asked for the title of its ids: " + by.err.Error(), by.err
	}
	// A title whose details file gave an id is never searched by its name.
	given := by.by || ctx.Value(noName{}) != nil
	switch {
	case given:
		m.tmdbID, m.maker = by.tmdbID, by.maker
		if by.file {
			m.maker = store.ByDetails
		}
	case m.files && m.was.files != "":
		// Its details file gives an id it was not given, for the one it has (of
		// OMDb's match by hand, or of no known maker): no name is searched either.
		return "", nil
	default:
		var answered bool
		m.tmdbID, _, answered = s.searchFor(ctx, m.typ, title, year)
		m.maker = store.ByFile
		if m.tmdbID == 0 && !answered && strings.TrimSpace(title) != "" {
			err := errors.New("tmdb: the search got no answer") // which is not that there is none
			return noAnswer("it could not be searched for", err), err
		}
	}
	if m.tmdbID != 0 || !s.omdb.enabled() {
		return "", nil
	}
	if !given {
		m.omdb, err = s.omdb.askTitle(ctx, title, year, m.typ)
	} else if strings.TrimSpace(by.imdbID) != "" {
		m.omdb, err = s.omdb.askIMDb(ctx, by.imdbID)
	}
	if err != nil {
		return noAnswer("OMDb could not be asked for it", err), err
	}
	return "", nil
}

// foundNothing ends a look-up that found no match: what an old one left goes
// where the title was given another identity since.
func (s *Service) foundNothing(ctx context.Context, m *newMatch) (status, message string) {
	if m.was.rematch {
		err := s.steps.InTx(ctx, func(tx pgx.Tx) error { return s.dropMatch(ctx, tx, m) })
		if errors.Is(err, errAnotherMatch) {
			return statusAgain, ""
		}
		if errors.Is(err, errDescribed) {
			return statusSkipped, describedByHand
		}
		if err != nil && !errors.Is(err, errNoTitle) {
			msg := "its old match could not be taken away: " + err.Error()
			s.markStatus(ctx, m.id, "failed", &msg)
			return statusFailed, msg
		}
	} else {
		now, err := s.standingOf(ctx, m.id)
		if err == nil && (now.identity != m.was.identity || now.files != m.was.files || renamed(m.was.namedBy, now.namedBy)) {
			return statusAgain, ""
		}
		s.markStatus(ctx, m.id, "not_found", nil)
	}
	if ctx.Value(noName{}) != nil {
		s.fileIDsFoundNothing(ctx, m.id)
	}
	return statusNotFound, ""
}

// ---- the transaction ----

// putMatch puts the match in place, all of it or nothing.
func (s *Service) putMatch(ctx context.Context, m *newMatch) error {
	put := s.putMatchIn
	if !m.ask.None() {
		put = s.putAsked
	}
	return store.Again(func() error {
		return s.steps.InTx(ctx, func(tx pgx.Tx) error { return put(ctx, tx, m) })
	})
}

// heldAs holds the title's row in tx and tells what a match does not write of
// it; errAnotherMatch where a look-up finds the title another than it began
// with.
func (s *Service) heldAs(ctx context.Context, tx pgx.Tx, m *newMatch) (keep keeps, gone bool, err error) {
	if err := markCall(ctx, tx); err != nil {
		return keep, false, err
	}
	on, err := library.ScanSidecars(ctx, tx)
	if err != nil {
		return keep, false, err
	}
	keep, gone, found, err := s.keepsIn(ctx, tx, m.id, on)
	if err != nil {
		return keep, false, err
	}
	var is bool
	if found {
		if err := tx.QueryRow(ctx, `SELECT lower(btrim(type)) = $2 FROM com_nalet_katalog_items WHERE id = $1`, m.id, m.typ).
			Scan(&is); err != nil {
			return keep, false, err
		}
	}
	if !is {
		return keep, false, errNoTitle
	}
	if !on {
		if err := s.sidecars.ReadSidecarsAgain(ctx, tx, m.id); err != nil {
			return keep, false, err
		}
	}
	if m.hand {
		return keep, gone, nil
	}
	if described, err := store.DescribedByHand(ctx, tx, m.id); err != nil {
		return keep, false, err
	} else if described {
		return keep, false, errDescribed
	}
	mark, err := store.MatchMarkOf(ctx, tx, m.id)
	if err != nil {
		return keep, false, err
	}
	now, err := s.standingIn(ctx, tx, m.id)
	if err != nil {
		return keep, false, err
	}
	if !mark.Same(m.mark) || now != m.was {
		return keep, false, errAnotherMatch
	}
	return keep, gone, nil
}

func (s *Service) putMatchIn(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	m.left, m.kept, m.after = "", false, store.MatchMark{}
	keep, gone, err := s.heldAs(ctx, tx, m)
	if err != nil {
		return err
	}
	if m.kind, err = m.kindOf(ctx, tx); err != nil {
		return err
	}
	// Before a match is written: its own name is none a file gave.
	searched, err := s.matches.SearchedAs(ctx, tx, m.id)
	if err != nil {
		return err
	}
	if m.swap != nil {
		put, err := s.swapIn(ctx, tx, m.id, m.typ, m.swap, keep.locked)
		if err != nil {
			return err
		}
		if !put {
			return errAnotherMatch
		}
	}
	if err := s.putRating(ctx, tx, m); err != nil {
		return err
	}
	if err := s.putIDs(ctx, tx, m); err != nil {
		return err
	}
	if err := s.putFields(ctx, tx, m, keep, gone); err != nil {
		return err
	}
	if m.typ == "movie" {
		if err := s.putSeries(ctx, tx, m); err != nil {
			return err
		}
	}
	if m.kind.drops() {
		if err := s.dropFetched(ctx, tx, m); err != nil {
			return err
		}
		if err := library.LookMarksUp(ctx, tx, s.steps.Legacy(), m.id); err != nil {
			return err
		}
	}
	named := `rematch = false`
	if m.hand {
		named += `, namedby = 'person'`
	}
	if m.kind.whole {
		named += `, modifiedat = clock_timestamp()`
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET `+named+` WHERE id = $1`, m.id); err != nil {
		return err
	}
	if err := s.steps.UpsertIn(ctx, tx, m.id, "tmdb", processing.StatusDone, nil, nil); err != nil {
		return err
	}

	// The row of the match last, and nothing but it from here on.
	if err := store.CountMatch(ctx, tx); err != nil {
		return err
	}
	if m.after, err = store.MatchMarkOf(ctx, tx, m.id); err != nil {
		return err
	}
	due := []string{store.DuePictures}
	if m.omdb != nil {
		if err := store.LoseMatch(ctx, tx, m.id); err != nil {
			return err
		}
		// The database counts no such match, and so ends no description by hand.
		if err := store.SetDescribed(ctx, tx, m.id, false); err != nil {
			return err
		}
	} else {
		minutes := m.movie.Runtime
		if m.typ == "series" {
			minutes = 0 // an episode's, and no length of the series
		}
		facts := matchFacts(minutes, m.movie.ReleaseDate, m.movie.Title, m.movie.OriginalTitle)
		kept := keptSearch(searched)
		facts.Searched = &kept
		if err := s.whole.KeepMatchIn(ctx, tx, m.id, m.tmdbExt(), facts); err != nil {
			return err
		}
		if err := store.MatchIDsKept(ctx, tx, m.id); err != nil {
			return err
		}
		due = append(due, store.DueCredits, store.DueTrailers)
		if m.typ == "series" {
			due = append(due, store.DueEpisodes)
		} else if s.ch != nil && s.ch.Enabled() && !(m.hand && m.kind.same) {
			due = append(due, store.DueChapters)
		}
	}
	m.due = due
	if m.replaces() {
		// What another match of the same id has not fetched yet is this one's to
		// fetch: the other finds that the title was matched since.
		m.due, err = store.NoteMatchDue(ctx, tx, m.id, due, m.kind.same && !m.kind.drops())
	}
	return err
}

// putRating gives the title the match's age rating, or none.
func (s *Service) putRating(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	if m.certs != nil {
		return rateIn(ctx, tx, m.id, m.countries, m.certs)
	}
	if !m.kind.whole {
		return nil
	}
	return s.whole.DropRating(ctx, tx, m.id)
}

// rateIn keeps in tx the rating the certifications give the title: the first of
// countries that rates it wins, and none does where none rates it.
func rateIn(ctx context.Context, tx pgx.Tx, id string, countries []string, certs map[string][]string) error {
	r, rated := ratings.Choose(countries, certs)
	var cert, country *string
	var age *int32
	if rated {
		a := int32(r.MinAge)
		cert, country, age = &r.Certification, &r.Country, &a
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET
			certification = $2::varchar, certification_country = $3::varchar, min_age = $4::smallint,
			certification_fetched_at = now(),
			modifiedat = CASE WHEN (certification, certification_country, min_age)
				IS DISTINCT FROM ($2::varchar, $3::varchar, $4::smallint) THEN now() ELSE modifiedat END,
			modifiedby = CASE WHEN (certification, certification_country, min_age)
				IS DISTINCT FROM ($2::varchar, $3::varchar, $4::smallint) THEN $5 ELSE modifiedby END
		WHERE id = $1`, id, cert, country, age, clip(auth.Actor(ctx, "katalog-manager/tmdb"), 255))
	return err
}

// putIDs makes the match's ids the title's: one the match before had, and this
// one lacks, goes.
func (s *Service) putIDs(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	exec := func(sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, append([]any{m.id}, args...)...)
		return err
	}
	const ofFiles = `COALESCE(setby, '') IN ('details', 'details-unknown')`
	const insert = `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4)`
	tmdb, imdb := m.tmdbExt(), m.imdbID()
	if m.hand {
		// An id of a file beside the video stays, as far as the match has none of
		// its own: it moves no match by hand.
		if err := exec(`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source <> $2
				AND NOT (lower(btrim(source)) IN ('imdb', 'tvdb') AND `+ofFiles+` AND NOT (lower(btrim(source)) = 'imdb' AND $3::text <> ''))`,
			store.FilmSeriesSource, imdb); err != nil {
			return err
		}
		if tmdb != "" {
			if err := exec(insert, "tmdb", tmdb, store.ByPerson); err != nil {
				return err
			}
		}
		if imdb == "" {
			return nil
		}
		return exec(insert, "imdb", imdb, nil)
	}
	switch {
	case m.swap != nil: // written by swapIn
	case !m.kind.same || tmdb == "":
		if err := exec(`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source <> $2
				AND COALESCE(setby, '') NOT IN ('handover', 'person', 'details', 'details-unknown')`, store.FilmSeriesSource); err != nil {
			return err
		}
		if tmdb != "" {
			var maker *string
			if m.maker != "" {
				maker = &m.maker
			}
			// One of its files that TMDB knew no title of gives way to the one it does.
			if err := exec(`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`); err != nil {
				return err
			}
			if err := exec(insert, "tmdb", tmdb, maker); err != nil {
				return err
			}
		}
	default:
		if err := exec(`UPDATE com_nalet_katalog_itemexternalids SET setby = 'details'
			WHERE item_id = $1 AND source = 'tmdb' AND setby = 'details-unknown'`); err != nil {
			return err
		}
		if m.kind.whole {
			if err := exec(`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'imdb'
				AND COALESCE(setby, '') NOT IN ('handover', 'person', 'details', 'details-unknown')`); err != nil {
				return err
			}
		}
	}
	if imdb == "" {
		return nil
	}
	return keepExternalIDIn(ctx, tx, m.id, "imdb", imdb, m.was.namedBy, m.files)
}

// putFields gives the title the match's texts, genres, rating, length and
// language, and empties what a match before gave and this one does not.
func (s *Service) putFields(ctx context.Context, tx pgx.Tx, m *newMatch, keep keeps, gone bool) error {
	whole := m.kind.whole
	if whole {
		if err := emptyFields(ctx, tx, m.id, keep); err != nil {
			return err
		}
	}
	var t matchTexts
	var genres []string
	var language *string
	if m.omdb != nil {
		t = omdbTexts(m.omdb, false)
		t.fill, t.retitles = !whole, whole
		genres = m.omdb.Genres
	} else {
		t = movieTexts(m.movie)
		genres = m.movie.Genres
		of := originalLanguageOf(m.movie.OriginalLanguage)
		language = &of
	}
	t.whole = whole
	if err := putTexts(ctx, tx, m.id, keep, t); err != nil {
		return err
	}
	if keep.names && t.title != nil {
		// What it is called apart from its files.
		var err error
		if whole {
			err = store.KeepWholeMatchName(ctx, tx, m.id, *t.title, *t.sorttitle, t.year)
		} else { // of a series only
			err = store.KeepMatchName(ctx, tx, m.id, *t.title, *t.sorttitle, t.year)
		}
		if err != nil {
			return err
		}
	}
	replaced, err := putGenres(ctx, tx, m.id, keep, genres, whole || keep.genresBack)
	if err != nil {
		return err
	}
	if replaced && gone {
		if err := s.sidecars.ForgetGenresGone(ctx, tx, m.id); err != nil {
			return err
		}
	}
	if m.fill != nil {
		if err := putTexts(ctx, tx, m.id, keep, omdbTexts(m.fill, true)); err != nil {
			return err
		}
		if _, err := putGenres(ctx, tx, m.id, keep, m.fill.Genres, false); err != nil {
			return err
		}
	}
	if m.omdb != nil && !whole {
		return nil // OMDb names no language, and a refresh takes none away
	}
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET originallanguage = $2
		WHERE id = $1 AND ($3 OR NOT COALESCE(metadatalocked, false))`, m.id, language, whole)
	return err
}

// emptyFields takes from the title, in tx, what a match gave it: told by where
// each field came from, never by its value.
func emptyFields(ctx context.Context, tx pgx.Tx, id string, keep keeps) error {
	sets := []string{"durationms = NULL", "originallanguage = NULL"}
	if !keep.rating {
		sets = append(sets, "rating = NULL")
	}
	for _, f := range []struct {
		column, field string
		kept          bool
	}{
		{"description", details.Description, keep.description},
		{"year", details.Year, keep.year},
		{"tagline", store.FieldTagline, keep.tagline},
		{"originaltitle", details.OriginalTitle, keep.original},
	} {
		if !f.kept {
			sets = append(sets, fmt.Sprintf("%s = CASE WHEN fieldsources->>'%s' = '%s' THEN NULL ELSE %s END",
				f.column, f.field, store.SourceEnrichment, f.column))
		}
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET `+strings.Join(sets, ", ")+` WHERE id = $1`, id)
	return err
}

// putSeries keeps the series of films the match says the movie belongs to, and
// takes it out of the one of the match before.
func (s *Service) putSeries(ctx context.Context, tx pgx.Tx, m *newMatch) (err error) {
	said := m.movie != nil && m.movie.InSeries.said && m.movie.ID == m.tmdbID
	series := ""
	if said {
		series = m.movie.InSeries.id
	}
	if m.kind.drops() || said && m.kind.whole {
		if m.left, err = store.LeaveFilmSeriesIn(ctx, tx, m.id, series); err != nil {
			return err
		}
	}
	if !said || s.films == nil {
		return nil
	}
	before, kept, err := store.KeepFilmSeriesIn(ctx, tx, m.id, m.tmdbID, series, releaseDay(m.movie.ReleaseDate))
	if err != nil {
		return err
	}
	if m.kept = kept; kept && before != "" && before != series {
		m.left = before
	}
	return nil
}

// dropMatch leaves the title without a match in tx: a look-up found none for the
// identity it was given since its last.
func (s *Service) dropMatch(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	keep, gone, err := s.heldAs(ctx, tx, m)
	if err != nil {
		return err
	}
	if err := s.whole.DropRating(ctx, tx, m.id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source <> $2
		AND COALESCE(setby, '') NOT IN ('handover', 'person', 'details', 'details-unknown')`, m.id, store.FilmSeriesSource); err != nil {
		return err
	}
	// Its series of films it stays in until TMDB says what it belongs to.
	if err := s.takeAwayIn(ctx, tx, m, keep, gone); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET rematch = false, modifiedat = clock_timestamp() WHERE id = $1`,
		m.id); err != nil {
		return err
	}
	if err := s.steps.UpsertIn(ctx, tx, m.id, "tmdb", processing.StatusSkipped, nil, nil); err != nil {
		return err
	}
	if err := store.CountMatch(ctx, tx); err != nil {
		return err
	}
	_, err = store.NoteMatchDue(ctx, tx, m.id, nil, false)
	return err
}

// takeAwayIn takes from the title in tx, which holds it (heldAs), what its match
// gave it, but for its age rating, its ids and its series of films.
func (s *Service) takeAwayIn(ctx context.Context, tx pgx.Tx, m *newMatch, keep keeps, gone bool) error {
	if err := emptyFields(ctx, tx, m.id, keep); err != nil {
		return err
	}
	replaced, err := putGenres(ctx, tx, m.id, keep, nil, true)
	if err != nil {
		return err
	}
	if replaced && gone {
		if err := s.sidecars.ForgetGenresGone(ctx, tx, m.id); err != nil {
			return err
		}
	}
	return s.dropFetched(ctx, tx, m)
}

// dropFetched takes in tx what was fetched for the match before of the title, and
// of a series all that match gave its seasons and episodes.
func (s *Service) dropFetched(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	if err := dropParts(ctx, tx, m.id); err != nil || m.typ != "series" {
		return err
	}
	return s.dropUnder(ctx, tx, m)
}

// dropParts takes from the titles, in tx, which holds them, what was fetched for
// their match: their credits, unless they are locked, their trailers, those with
// a copy too, their pictures, for which the frame of a title's own file stands
// in, and the marks and chapters looked up by it. A trailer an addon gave, and
// what a title's own file gave, stay.
func dropParts(ctx context.Context, tx pgx.Tx, ids ...string) error {
	rows, err := tx.Query(ctx, `SELECT i.id, to_jsonb(i)->'lockedfields' FROM com_nalet_katalog_items i WHERE i.id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	var id string
	var lockedRaw []byte
	credited := []string{} // whose credits are not locked
	if _, err := pgx.ForEachRow(rows, []any{&id, &lockedRaw}, func() error {
		if lk := (locks{fields: jsonStrings(lockedRaw)}); !lk.has(fieldCredits) && !lk.has(fieldPeople) {
			credited = append(credited, id)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, drop := range []struct {
		sql string
		of  []string
	}{
		{`DELETE FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = ANY($1) AND source = 'tmdb'`, ids},
		{`DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = ANY($1) AND source IN ('chaptersdb', 'tidb')`, ids},
		{`DELETE FROM com_nalet_katalog_itempeople WHERE item_id = ANY($1)`, credited},
	} {
		if _, err := tx.Exec(ctx, drop.sql, drop.of); err != nil {
			return err
		}
	}
	if err := store.FrameStandsIn(ctx, tx, ids, "poster", "backdrop", "logo"); err != nil {
		return err
	}
	if rows, err = tx.Query(ctx, `WITH gone AS (DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = ANY($1) AND source = $2
			RETURNING item_id) SELECT DISTINCT item_id FROM gone`, ids, store.ChaptersOfLookup); err != nil {
		return err
	}
	looked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range looked {
		if err := store.ChaptersOfNoRead(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// ---- what is still to be fetched ----

const (
	matchDueInterval = time.Minute
	matchDueBatch    = 20
)

// RunDueMatches runs DueMatchesPass every minute until ctx ends.
func (s *Service) RunDueMatches(ctx context.Context) {
	t := time.NewTicker(matchDueInterval)
	defer t.Stop()
	said := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := s.DueMatchesPass(ctx)
		if err == nil {
			said = ""
		} else if ctx.Err() == nil && err.Error() != said {
			said = err.Error() // once while it lasts
			log.Printf("tmdb: matches still to be fetched: %v", err)
		}
	}
}

// DueMatchesPass fetches what is still to be fetched for the matches of at most
// matchDueBatch titles, and has the titles looked up again that wait for an
// answer. Without a key it leaves them all for later.
func (s *Service) DueMatchesPass(ctx context.Context) error {
	if !s.tmdb.enabled() || !s.wholeReady(ctx) {
		return nil
	}
	if n, err := s.whole.LookUpAgain(ctx); err != nil {
		return err
	} else if n > 0 {
		log.Printf("tmdb: %d titles without an answer are looked up again", n)
	}
	due, err := s.whole.TakeDueMatches(ctx, matchDueBatch)
	if err != nil {
		return err
	}
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err() // the lease runs out, and another pass takes them
		}
		s.fetchDue(ctx, d)
	}
	return nil
}

// fetchDue asks for a match again and fetches the parts of it that are due.
func (s *Service) fetchDue(ctx context.Context, d store.DueMatch) {
	m := &newMatch{id: d.ItemID, typ: d.Type, hand: d.ByHand, after: d.Mark, kind: matchKind{whole: true}, resumes: true}
	var err error
	if m.tmdbID, err = strconv.ParseInt(d.Mark.TmdbID, 10, 64); err == nil {
		if err = s.askDetails(ctx, m); err == nil {
			s.askFill(ctx, m)
		}
	} else if err = nil; d.Mark.ImdbID != "" && s.omdb.enabled() {
		m.omdb, err = s.omdb.askIMDb(ctx, d.Mark.ImdbID)
	}
	if m.movie == nil && m.omdb == nil && (err == nil || isNotFound(err)) {
		// It is known no more: nothing is left to fetch for it.
		if err := s.ofMatch(ctx, m, d.Parts, func(pgx.Tx) error { return nil }); err != nil {
			log.Printf("tmdb: what is still to be fetched for the match of %s could not be noted: %v", d.ItemID, err)
		}
		return
	}
	left := d.Parts
	if err == nil {
		left = s.fetchParts(ctx, m, nil, d.Parts)
	}
	s.sayDue(ctx, m, left)
}

// sayDue notes a try after which the parts left are still to be fetched, and has
// the title's step say so; or, where none is, that nothing is any more.
func (s *Service) sayDue(ctx context.Context, m *newMatch, left []string) {
	const begins = "still to be fetched for its match: "
	said := ""
	if len(left) > 0 {
		tries, next, err := s.whole.MatchNotFetched(ctx, m.id, m.after.Revision)
		if err != nil {
			log.Printf("tmdb: what is still to be fetched for the match of %s could not be noted: %v", m.id, err)
			return
		}
		if tries == 0 {
			return // nothing is due for it, or it has another match
		}
		slices.Sort(left)
		said = fmt.Sprintf("%s%s; tried %d times, next at %s", begins, strings.Join(left, ", "), tries, next.UTC().Format(time.RFC3339))
	}
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = NULLIF($2, ''), modifiedat = now()
		WHERE item_id = $1 AND step = 'tmdb' AND status = 'done' AND COALESCE(details, '') <> $2
			AND ($2 <> '' OR starts_with(details, $3))`, m.id, said, begins); err != nil {
		log.Printf("tmdb: what is still to be fetched for the match of %s could not be said: %v", m.id, err)
	}
}
