// Package tmdb ports the CAP EnrichmentService — per-item TMDB metadata
// enrichment for movies and series (+ child episodes). It implements
// graph.Enricher. All writes go through st.Pool() (bespoke SQL); identifiers
// are lowercase. A blank TMDB key disables the client: enrichment becomes a
// no-op that still reports a non-error 'skipped' status. See SPEC §30/1.
package tmdb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/chaptersdb"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Status values returned by EnrichOne (lowercase, matching Result.toMap()).
const (
	statusDone     = "done"
	statusNotFound = "not_found"
	statusFailed   = "failed"
	statusSkipped  = "skipped"
)

// SettingLookup resolves a runtime setting value by key (the katalog settings
// table). ok=false when the setting is absent. Passing nil disables the DB
// override so only env/build defaults apply.
type SettingLookup func(ctx context.Context, key string) (value string, ok bool)

// Service is the TMDB enrichment service.
type Service struct {
	pool   *pgxpool.Pool
	cfg    config.Config
	steps  *processing.Steps
	ch     *chaptersdb.Client
	lookup SettingLookup
	// settings reads a setting and says when it could not be read, which
	// lookup does not (HasKey); nil: there are none.
	settings interface {
		GetSettingByKey(context.Context, string) (*model.Setting, error)
	}
	// sidecars knows what a title's details file gives (beside.go); nil: no
	// file beside a title gives anything.
	sidecars sidecarStore
	// afterFile has the look-ups a scan asks for, over the whole catalog, go
	// one at a time (EnrichAfterFile).
	afterFile sync.Mutex
	// films keeps the series films belong to and makes the collections of them
	// (filmseries.go); nil: none is kept.
	films filmSeriesStore
	// lists keeps the episode lists of the series (episodelists.go); nil: none
	// is kept.
	lists episodeListStore
	// matches keeps what each match of a title was made by (matches.go); nil:
	// none is kept.
	matches matchStore
	// whole puts a match in place whole (whole.go); nil: it is written piece by
	// piece.
	whole wholeStore
	// runBehind runs what comes after an answer; nil: beside it. A test runs it
	// at once.
	runBehind func(func())
	// lengthsWait is how long the lengths of the titles to choose among are waited
	// for; 0: lengthsWait (candidates.go). A test shortens it.
	lengthsWait time.Duration
	// candidatesWait is how long all of those titles are; 0: candidatesWait.
	candidatesWait time.Duration
	// filmsAgain is when a pass looks for films to ask about again, as Unix
	// nanoseconds (FilmSeriesPass).
	filmsAgain atomic.Int64

	tmdb   *client
	fanart *fanartClient // artwork-only fallback for poster/backdrop TMDB is missing
	omdb   *omdbClient   // metadata fallback (description/rating/poster + title-match)

	// roles are the roles a title's credits follow TMDB in
	// (KATALOG_CREDIT_ROLES): TMDB's credits in any other are not read, and a
	// title's credits in them go.
	roles map[string]bool

	// peopleCheck reports whether migration 030 is in place; peopleOK
	// remembers once it is (a migration is not undone under a running service).
	// detailsCheck and detailsOK are the same for migration 032.
	peopleCheck  func(context.Context) (bool, error)
	peopleOK     atomic.Bool
	detailsCheck func(context.Context) (bool, error)
	detailsOK    atomic.Bool
	// ratingsCheck and ratingsOK are the same for migration 036.
	ratingsCheck       func(context.Context) (bool, error)
	ratingsOK          atomic.Bool
	handedOK           atomic.Bool // migration 073 is in place
	refreshing         atomic.Bool // a RefreshPeople run is under way
	backfillingRatings atomic.Bool // a BackfillRatings run is under way

	maxChangePages int // 0: TMDB's, maxChangePages; a test lowers it
}

// New builds the enrichment Service. API keys are resolved per call via the
// settings table (lookup) → env/build defaults, so the TMDB / OMDb / fanart keys
// can be edited at runtime without a restart. A blank effective TMDB key disables
// the client (every call no-ops; EnrichOne reports 'skipped').
func New(st storePool, cfg config.Config, steps *processing.Steps, ch *chaptersdb.Client, lookup SettingLookup) *Service {
	s := &Service{
		pool:   st.Pool(),
		cfg:    cfg,
		steps:  steps,
		ch:     ch,
		lookup: lookup,
	}
	if pc, ok := st.(interface {
		PeopleReady(context.Context) (bool, error)
	}); ok {
		s.peopleCheck = pc.PeopleReady
	}
	if dc, ok := st.(interface {
		CreditDetailsReady(context.Context) (bool, error)
	}); ok {
		s.detailsCheck = dc.CreditDetailsReady
	}
	if rc, ok := st.(interface {
		ItemRatingsReady(context.Context) (bool, error)
	}); ok {
		s.ratingsCheck = rc.ItemRatingsReady
	}
	if sr, ok := st.(interface {
		GetSettingByKey(context.Context, string) (*model.Setting, error)
	}); ok {
		s.settings = sr
	}
	if sc, ok := st.(sidecarStore); ok {
		s.sidecars = sc
	}
	if fs, ok := st.(filmSeriesStore); ok {
		s.films = fs
	}
	if ls, ok := st.(episodeListStore); ok {
		s.lists = ls
	}
	if ms, ok := st.(matchStore); ok {
		s.matches = ms
	}
	if ws, ok := st.(wholeStore); ok {
		s.whole = ws
	}
	roles := cfg.CreditRoles
	if len(roles) == 0 {
		roles = model.CreditRoles
	}
	s.roles = map[string]bool{}
	for _, r := range roles {
		s.roles[r] = true
	}
	s.tmdb = newClient(s.keyFor("tmdb.api_key", cfg.TMDBAPIKey), cfg.TMDBLanguage)
	s.fanart = newFanartClient(
		s.keyFor("fanart.api_key", cfg.FanartAPIKey),
		s.keyFor("fanart.client_key", cfg.FanartClientKey),
	)
	s.omdb = newOMDbClient(s.keyFor("omdb.api_key", cfg.OMDBAPIKey))
	return s
}

// keyFor returns a resolver for an API key: the DB setting (when present and
// non-blank) overrides the config/env fallback. Resolved on each call so a
// settings edit takes effect on the next enrichment.
func (s *Service) keyFor(settingKey, fallback string) func() string {
	fallback = strings.TrimSpace(fallback)
	return func() string {
		if s.lookup != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if v, ok := s.lookup(ctx, settingKey); ok {
				if v = strings.TrimSpace(v); v != "" {
					return v
				}
			}
		}
		return fallback
	}
}

// Enrichment is now event-driven: the scanner emits stube.catalog.item.discovered
// on each new item and the discovered-consumer (wired in main) calls EnrichOne
// then emits stube.catalog.item.enriched. The old 60s RunPoller ticker is gone —
// items are enriched the instant they are discovered, not on a poll interval.
// The manual "enrich pending" operator action (EnrichPending -> sweepPending)
// remains for backfilling items that predate the event flow.

// storePool is the subset of *store.Store the service needs. The concrete
// *store.Store satisfies it; declaring it locally keeps the dependency narrow.
type storePool interface {
	Pool() *pgxpool.Pool
}

var titleYearRE = regexp.MustCompile(`\((19\d{2}|20\d{2})\)`)

// ===================== graph.Enricher =====================

// EnrichOne synchronously enriches a single item. Item-missing maps to 'failed'
// (still a non-error return); a disabled client maps to 'skipped'. Returns
// (status, message, nil) — the error channel is only for unexpected DB faults.
func (s *Service) EnrichOne(ctx context.Context, id string) (string, string, error) {
	typ, title, year, found, err := s.loadItem(ctx, id)
	if err != nil {
		return "", "", err
	}
	if !found {
		return statusFailed, "item not found", nil
	}
	status, msg := s.enrichRow(ctx, id, typ, title, year)
	return status, msg, nil
}

// IdentifyOne re-enriches an item from an operator-supplied match: a corrected
// title to re-search and/or a specific TMDB id to pin. A pinned id wins (skips
// the search); otherwise the existing tmdb link is dropped so the (override)
// title re-resolves from scratch. On success it overwrites the metadata +
// artwork (applyMovie/applyTv set the title from TMDB, so the name is corrected too).
//
// An identify is a re-match: the item's genres, trailers and artwork are the
// ones of the match it lands on, and what its old match left goes (see
// rematch), also when the match is the one it had. One that finds no match
// changes none of them. A movie's or a series' is put in place whole (whole.go).
func (s *Service) IdentifyOne(ctx context.Context, id, titleOverride string, tmdbID *int64) (string, string, error) {
	return s.IdentifyAsked(ctx, id, titleOverride, tmdbID, store.MatchAsk{})
}

// IdentifyAsked is IdentifyOne of a movie or a series with what the caller says
// of the match it has (asked.go): refused with a store.MatchRefused, nothing
// changes.
func (s *Service) IdentifyAsked(ctx context.Context, id, titleOverride string, tmdbID *int64, ask store.MatchAsk) (string, string, error) {
	typ, title, year, found, err := s.loadItem(ctx, id)
	if err != nil {
		return "", "", err
	}
	if !found {
		return statusFailed, "item not found", nil
	}
	if err := s.refusesNow(ctx, id, typ, ask); err != nil {
		return "", "", err
	}
	// Words an admin typed are searched as typed; a title sent back as a
	// details file gave it is none (beside.go).
	typed, err := s.typedTitle(ctx, id, titleOverride)
	if err != nil {
		return "", "", err
	}
	if typed != "" {
		title = typed
	}
	if (typ == "movie" || typ == "series") && s.wholeReady(ctx) {
		return s.identifyWhole(calledBy(ctx), id, typ, title, year, tmdbID, ask)
	}
	s.settleSources(ctx, id)
	if ctx, err = s.identifying(calledBy(ctx), id, tmdbID); err != nil {
		return "", "", fmt.Errorf("match item %s: %w", id, err)
	}
	// A person's match: the ids of its details file have no say in it.
	status, msg := s.enrich(context.WithValue(ctx, handMatch{}, true), id, typ, title, year, rematch)
	s.identified(ctx, id)
	s.settleMatch(context.WithoutCancel(ctx), id)
	return status, msg, nil
}

// How an enrichment treats what an earlier match left of the item: a refresh
// (EnrichOne, the sweep, the change lists) keeps it and adds the match's, as a
// title's match is the one it had; a re-match (IdentifyOne) replaces it with
// the match's:
//   - genres: the match's replace the item's, none when the match has none;
//   - trailers: TMDB's, without a local copy, go even when the match has none
//     or TMDB could not be asked (a refresh keeps them then); a trailer added
//     by hand or with a local copy (downloadedat or localpath) stays;
//   - artwork: every image row of a poster or backdrop goes but the marker of
//     a keyframe the analyzer extracted from the item's own file, and the
//     image of a kind the match gives none of goes unless it is that keyframe.
const (
	refresh = false
	rematch = true
)

// EnrichPending queues up to limit items whose tmdb step is pending or absent
// (ORDER BY createdat ASC) and runs the sweep asynchronously. It returns the
// clamped queue size immediately (matching the CAP controller's 202 {queued}).
func (s *Service) EnrichPending(ctx context.Context, limit int32, typ string) (int32, error) {
	lim := limit
	if lim <= 0 || lim > 1000 {
		lim = 50
	}
	go s.sweepPending(int(lim), typ)
	return lim, nil
}

// sweepPending runs the background enrichment sweep on its own context (the
// request context is gone by the time this runs).
func (s *Service) sweepPending(limit int, typ string) {
	ctx := context.Background()
	rows, err := s.pendingQueue(ctx, limit, typ)
	if err != nil {
		log.Printf("tmdb: enrich pending queue failed: %v", err)
		return
	}
	considered, enriched, failed := len(rows), 0, 0
	for _, r := range rows {
		status, _ := s.enrichRow(ctx, r.id, r.typ, r.title, r.year)
		switch status {
		case statusDone:
			enriched++
		case statusFailed:
			failed++
		}
	}
	t := typ
	if strings.TrimSpace(t) == "" {
		t = "movie+series"
	}
	log.Printf("tmdb: enrich pending type=%s considered=%d enriched=%d failed=%d", t, considered, enriched, failed)
}

type queueRow struct {
	id, typ, title string
	year           *int
}

func (s *Service) pendingQueue(ctx context.Context, limit int, typ string) ([]queueRow, error) {
	var rows pgx.Rows
	var err error
	join, title, year, err := s.searchNameSQL(ctx)
	if err != nil {
		return nil, err
	}
	base := `SELECT i.id, i.type, ` + title + `, ` + year + ` FROM com_nalet_katalog_items i ` + join + ` WHERE `
	tail := ` AND (
		  EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s
		          WHERE s.item_id = i.id AND s.step = 'tmdb' AND s.status = 'pending')
		  OR NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s
		                 WHERE s.item_id = i.id AND s.step = 'tmdb')
		) ORDER BY i.createdat ASC LIMIT $1`
	if strings.TrimSpace(typ) == "" {
		rows, err = s.pool.Query(ctx, base+`type IN ('movie','series')`+tail, limit)
	} else {
		rows, err = s.pool.Query(ctx, base+`type = $2`+tail, limit, typ)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []queueRow
	for rows.Next() {
		var qr queueRow
		if err := rows.Scan(&qr.id, &qr.typ, &qr.title, &qr.year); err != nil {
			return nil, err
		}
		out = append(out, qr)
	}
	return out, rows.Err()
}

// BackfillEpisodeBackdrops clones every episode poster artwork row into a
// backdrop row (both byte and URL tables), idempotently. Returns
// (artworkData rows, artwork rows) inserted.
func (s *Service) BackfillEpisodeBackdrops(ctx context.Context) (int32, int32, error) {
	dataTag, err := s.pool.Exec(ctx, `INSERT INTO com_nalet_katalog_itemartworkdata
		  (id, item_id, kind, contenttype, bytes, fetchedat)
		SELECT gen_random_uuid()::text, p.item_id, 'backdrop',
		       p.contenttype, p.bytes, p.fetchedat
		FROM com_nalet_katalog_itemartworkdata p
		JOIN com_nalet_katalog_items i ON i.id = p.item_id
		WHERE p.kind = 'poster' AND i.type = 'episode'
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemartworkdata b
		                  WHERE b.item_id = p.item_id AND b.kind = 'backdrop')`)
	if err != nil {
		return 0, 0, err
	}
	urlTag, err := s.pool.Exec(ctx, `INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url)
		SELECT gen_random_uuid()::text, a.item_id, 'backdrop', a.url
		FROM com_nalet_katalog_itemartwork a
		JOIN com_nalet_katalog_items i ON i.id = a.item_id
		WHERE a.kind = 'poster' AND i.type = 'episode'
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemartwork b
		                  WHERE b.item_id = a.item_id AND b.kind = 'backdrop')`)
	if err != nil {
		return 0, 0, err
	}
	return int32(dataTag.RowsAffected()), int32(urlTag.RowsAffected()), nil
}

// RetryNotFound flips every tmdb step in status 'skipped' back to 'pending'
// (optionally narrowed by item type). Returns the number of rows reset.
func (s *Service) RetryNotFound(ctx context.Context, typ string) (int32, error) {
	if strings.TrimSpace(typ) == "" {
		tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET
			status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now()
			WHERE step = 'tmdb' AND status = 'skipped'`)
		if err != nil {
			return 0, err
		}
		return int32(tag.RowsAffected()), nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps s SET
		status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now()
		FROM com_nalet_katalog_items i
		WHERE s.step = 'tmdb' AND s.status = 'skipped'
		  AND s.item_id = i.id AND i.type = $1`, typ)
	if err != nil {
		return 0, err
	}
	return int32(tag.RowsAffected()), nil
}

// ===================== enrichment core =====================

// loadItem reads the item id, with the name and year it is searched by
// (searchNameSQL); found false without an error says there is none.
func (s *Service) loadItem(ctx context.Context, id string) (typ, title string, year *int, found bool, err error) {
	join, name, dated, err := s.searchNameSQL(ctx)
	if err != nil {
		return "", "", nil, false, fmt.Errorf("read item %s: %w", id, err)
	}
	err = s.pool.QueryRow(ctx,
		`SELECT i.type, `+name+`, `+dated+` FROM com_nalet_katalog_items i `+join+` WHERE i.id = $1`, id).
		Scan(&typ, &title, &year)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", nil, false, nil
	case err != nil:
		return "", "", nil, false, fmt.Errorf("read item %s: %w", id, err)
	}
	return typ, title, year, true, nil
}

// enrichRow dispatches by type. Mirrors EnrichmentService.enrichRow including
// the in-title year fallback and the disabled-client short-circuit. It
// refreshes the item from its match.
func (s *Service) enrichRow(ctx context.Context, id, typ, title string, year *int) (status, message string) {
	return s.enrich(ctx, id, typ, title, year, refresh)
}

// match looks the item up once, a refresh or a re-match (replace); enrich does
// until its identity stands (handedover.go).
func (s *Service) match(ctx context.Context, id, typ, title string, year *int, replace bool) (status, message string) {
	if year == nil && title != "" {
		if m := titleYearRE.FindStringSubmatch(title); m != nil {
			if y, err := strconv.Atoi(m[1]); err == nil {
				year = &y
			}
		}
	}
	if !s.tmdb.enabled() {
		return statusSkipped, noKey
	}
	switch typ {
	case "movie":
		return s.enrichMovie(ctx, id, title, year, replace)
	case "series":
		return s.enrichSeries(ctx, id, title, year, replace)
	case "episode":
		return s.enrichEpisode(ctx, id, replace)
	default:
		return statusSkipped, "type '" + typ + "' not implemented yet"
	}
}

// enrichEpisode enriches a single episode from its series' TMDB match, the
// series it is under or under a season of. This is the discovered-event path;
// the series' enrichSeries also sweeps its episodes via enrichEpisodesOf, and
// the two converge idempotently (applyEpisode is a keyed upsert). When the
// series is not yet matched — or the episode is an orphan with no
// series/coords — it returns not_found (mapped to a 'skipped' step) so the
// pipeline still ADVANCES to analyze; the series' later match backfills the
// metadata. Returns done once the episode metadata is applied.
func (s *Service) enrichEpisode(ctx context.Context, id string, replace bool) (string, string) {
	// Validate the episode's linkage before marking in_progress, so an orphan
	// (no series / coords) goes straight to not_found without a spurious
	// in_progress churn on every redelivery.
	var seriesID *string
	var season, episode *int
	if err := s.pool.QueryRow(ctx,
		`SELECT `+store.SeriesOfSQL("p", "g")+`, e.seasonnumber, e.episodenumber
		 FROM com_nalet_katalog_items e
		 LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id
		 LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		 WHERE e.id = $1`, id).
		Scan(&seriesID, &season, &episode); err != nil {
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, "episode row not found"
	}
	if seriesID == nil || season == nil || episode == nil {
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, "episode has no series parent"
	}

	s.markStatus(ctx, id, "in_progress", nil)
	if s.wholeReady(ctx) {
		return s.lookEpisodeUp(ctx, id, *seriesID, *season, *episode, replace)
	}

	tmdbTvID, ok := s.existingTmdbID(ctx, *seriesID)
	if !ok {
		// Series not matched yet; its enrichEpisodesOf will fill this
		// episode once it resolves. Advance the pipeline in the meantime.
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, "series parent not yet matched"
	}

	epd, ok := s.tmdb.getTvEpisode(ctx, tmdbTvID, *season, *episode)
	if !ok || strings.TrimSpace(epd.Name) == "" {
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, ""
	}
	s.applyEpisode(ctx, id, epd, replace) // metadata + still artwork + marks the tmdb step done
	return statusDone, ""
}

func (s *Service) enrichMovie(ctx context.Context, id, title string, year *int, replace bool) (string, string) {
	searchTitle := cleanTitle(title)
	s.markStatus(ctx, id, "in_progress", nil)

	tmdbID, st, msg := s.matchOf(ctx, id, "movie", searchTitle, year, replace)
	if st != "" {
		return st, msg
	}
	s.landed(ctx, id, tmdbID)

	m, err := s.tmdb.movie(ctx, tmdbID)
	// The match of the files' ids in place of another was answered for: no
	// answer now changes nothing of the old one.
	if isNotFound(err) && swapOf(ctx) == nil && s.fileIDUnknown(ctx, id) {
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, ""
	}
	if err != nil {
		msg := "movie detail fetch returned nothing"
		s.markStatus(ctx, id, "failed", &msg)
		return statusFailed, msg
	}
	s.fileIDKnown(ctx, id)
	if !s.applyMovie(ctx, id, m, replace) {
		return statusAgain, ""
	}
	s.noteMatch(ctx, id, tmdbID, m.Runtime, m.ReleaseDate, m.Title, m.OriginalTitle)
	s.rateEnriched(ctx, id, "movie", tmdbID)

	if c, ok := s.tmdb.getCredits(ctx, tmdbID); ok {
		s.applyCredits(ctx, id, c)
	}
	videos, answered := s.tmdb.getMovieVideos(ctx, tmdbID)
	s.applyTrailerLinks(ctx, id, videos, answered, replace)

	var dur *int64
	if m.Runtime > 0 {
		d := int64(m.Runtime) * 60_000
		dur = &d
	}
	s.applyChaptersDb(ctx, id, m.Title, year, dur)

	posterURL := s.tmdb.imageURL(m.PosterPath, "w780")
	backdropURL := s.tmdb.imageURL(m.BackdropPath, "w1280")
	// fanart.tv fallback: fill only the kind(s) TMDB left blank (keyed by TMDB id).
	if s.fanart.enabled() && (posterURL == "" || backdropURL == "") {
		fp, fb, _ := s.fanart.movieArtwork(ctx, strconv.FormatInt(tmdbID, 10))
		if posterURL == "" {
			posterURL = fp
		}
		if backdropURL == "" {
			backdropURL = fb
		}
	}
	s.applyArtwork(ctx, id, posterURL, backdropURL, replace)

	// OMDb fills description/rating/poster TMDB left blank (keyed by imdb id).
	s.omdbGapFill(ctx, id, m.ImdbID, m.Overview != "", m.VoteAverage > 0, posterURL != "")

	s.applyFilmSeries(ctx, id, tmdbID, m) // last: its collection orders the film by its year and title

	s.markStatus(ctx, id, "done", nil)
	return statusDone, ""
}

func (s *Service) enrichSeries(ctx context.Context, id, title string, year *int, replace bool) (string, string) {
	searchTitle := cleanTitle(title)
	s.markStatus(ctx, id, "in_progress", nil)

	tmdbID, st, msg := s.matchOf(ctx, id, "series", searchTitle, year, replace)
	if st != "" {
		return st, msg
	}
	s.landed(ctx, id, tmdbID)

	t, credits, err := s.tmdb.tv(ctx, tmdbID) // its credits and creators come with it
	if isNotFound(err) && swapOf(ctx) == nil && s.fileIDUnknown(ctx, id) {
		s.markStatus(ctx, id, "not_found", nil)
		return statusNotFound, ""
	}
	if err != nil {
		msg := "tv detail fetch returned nothing"
		s.markStatus(ctx, id, "failed", &msg)
		return statusFailed, msg
	}
	s.fileIDKnown(ctx, id)
	if !s.applyTv(ctx, id, t, replace) {
		return statusAgain, ""
	}
	s.noteMatch(ctx, id, tmdbID, 0, t.FirstAirDate, t.Name, t.OriginalName)
	s.rateEnriched(ctx, id, "series", tmdbID)

	if credits != nil {
		s.applyCredits(ctx, id, credits)
	}
	videos, answered := s.tmdb.getTvVideos(ctx, tmdbID)
	s.applyTrailerLinks(ctx, id, videos, answered, replace)

	posterURL := s.tmdb.imageURL(t.PosterPath, "w780")
	backdropURL := s.tmdb.imageURL(t.BackdropPath, "w1280")
	// External IDs (imdb for OMDb, tvdb for fanart) — fetched once, only when a
	// fallback actually needs them.
	var imdbID, tvdbID string
	needFanart := s.fanart.enabled() && (posterURL == "" || backdropURL == "")
	needOMDb := s.omdb.enabled() && (t.Overview == "" || t.VoteAverage <= 0 || posterURL == "")
	if needFanart || needOMDb {
		imdbID, tvdbID = s.tmdb.getTvExternalIDs(ctx, tmdbID)
	}
	// fanart.tv fallback: keyed by TheTVDB id.
	if needFanart && tvdbID != "" {
		fp, fb, _ := s.fanart.tvArtwork(ctx, tvdbID)
		if posterURL == "" {
			posterURL = fp
		}
		if backdropURL == "" {
			backdropURL = fb
		}
	}
	s.applyArtwork(ctx, id, posterURL, backdropURL, replace)

	// OMDb fills description/rating/poster TMDB left blank (keyed by imdb id).
	s.omdbGapFill(ctx, id, imdbID, t.Overview != "", t.VoteAverage > 0, posterURL != "")

	s.enrichEpisodesOf(ctx, id, tmdbID, replace)

	// The list of the match's episodes, after the episodes were read. It
	// failing fails nothing of the enrichment: the pass tries again.
	if err := s.readEpisodeList(ctx, id, strconv.FormatInt(tmdbID, 10), tmdbID, &t.List); err != nil {
		log.Printf("tmdb: the episode list of series %s (TMDB %d) could not be read: %v", id, tmdbID, err)
	}

	s.markStatus(ctx, id, "done", nil)
	return statusDone, ""
}

func (s *Service) enrichEpisodesOf(ctx context.Context, seriesID string, tmdbTvID int64, replace bool) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, seasonnumber, episodenumber FROM com_nalet_katalog_items
		 WHERE id IN (`+store.EpisodesOfSQL("$1")+`)
		   AND seasonnumber IS NOT NULL AND episodenumber IS NOT NULL`, seriesID)
	if err != nil {
		return
	}
	type ep struct {
		id           string
		season, epis int
	}
	var eps []ep
	for rows.Next() {
		var e ep
		if err := rows.Scan(&e.id, &e.season, &e.epis); err != nil {
			rows.Close()
			return
		}
		eps = append(eps, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return
	}
	for _, e := range eps {
		epd, ok := s.tmdb.getTvEpisode(ctx, tmdbTvID, e.season, e.epis)
		if !ok || strings.TrimSpace(epd.Name) == "" {
			continue
		}
		s.sweptEpisode(ctx, seriesID, e.id, e.season, e.epis, epd, replace)
	}
}

// ===================== field appliers =====================

// omdbMatch gives an item of the kind (movie or series) TMDB missed entirely
// OMDb's match of it (res): it writes the OMDb metadata + imdb external id +
// poster and marks the item done. A re-match (replace) to OMDb's match replaces
// what the old match left: its genres, its TMDB trailers (OMDb lists none) and
// its artwork (OMDb gives a poster at most). A film's series of films goes only
// where TMDB answered that it knows no such film (answered; leaveFilmSeries).
func (s *Service) omdbMatch(ctx context.Context, id, kind string, res *omdbResult, replace, answered bool) (status, message string) {
	s.applyOMDb(ctx, id, res, false, replace)
	if kind == "movie" {
		s.leaveFilmSeries(ctx, id, res.ImdbID, replace, answered)
	}
	if res.ImdbID != "" {
		s.upsertExternalID(ctx, id, "imdb", res.ImdbID)
	}
	if replace {
		s.setOriginalLanguage(ctx, id, nil) // the old match's; OMDb names none
		s.applyTrailerLinks(ctx, id, nil, false, replace)
	}
	s.applyArtwork(ctx, id, res.Poster, "", replace)
	s.markStatus(ctx, id, "done", nil)
	return statusDone, "matched via OMDb"
}

// omdbGapFill fills description/rating/poster that TMDB left blank, keyed by the
// IMDb id TMDB already resolved. No-op when OMDb is disabled, no imdb id is known,
// or every field is already present.
func (s *Service) omdbGapFill(ctx context.Context, id, imdbID string, haveDesc, haveRating, havePoster bool) {
	if !s.omdb.enabled() || (haveDesc && haveRating && havePoster) {
		return
	}
	if strings.TrimSpace(imdbID) == "" {
		return
	}
	res, ok := s.omdb.byIMDb(ctx, imdbID)
	if !ok || res == nil {
		return
	}
	s.applyOMDb(ctx, id, res, true, refresh)
	if !havePoster && res.Poster != "" {
		s.persistArtwork(ctx, id, "poster", res.Poster)
	}
}

// applyOMDb writes OMDb metadata into the item. It never clobbers an existing
// description/rating/year (fill-only via COALESCE + a blank-guard). With
// fillOnly=false (OMDb is the sole source — TMDB missed) it also sets the
// canonical title; with fillOnly=true (gap-fill after a TMDB match) the title is
// left untouched. OMDb's genres add to the item's, and replace them when OMDb is
// the match of a re-match (replace).
func (s *Service) applyOMDb(ctx context.Context, itemID string, res *omdbResult, fillOnly, replace bool) {
	s.writeBeside(ctx, itemID, func(q writer, keep keeps) bool {
		t := omdbTexts(res, fillOnly)
		// OMDb names no original title: a re-match to it leaves none.
		t.retitles = replace && !fillOnly
		writeTexts(ctx, q, itemID, keep, t)
		keepMatchName(ctx, q, itemID, keep, t.title, t.sorttitle, t.year)
		return matchGenres(ctx, q, itemID, keep, res.Genres, !fillOnly && (replace || keep.genresBack))
	})
}

// omdbTexts are the texts OMDb gives: the description, the rating and the year
// where the title has none, and, unless it only fills them, its title.
func omdbTexts(res *omdbResult, fillOnly bool) matchTexts {
	var desc *string
	if res.Plot != "" {
		p := res.Plot
		desc = &p
	}
	var rating *float64
	if res.Rating > 0 {
		r := res.Rating
		rating = &r
	}
	var year *int
	if res.Year > 0 {
		y := res.Year
		year = &y
	}
	var title, sort *string
	if !fillOnly && strings.TrimSpace(res.Title) != "" {
		t := res.Title
		l := strings.ToLower(t)
		title, sort = &t, &l
	}
	return matchTexts{title: title, sorttitle: sort, description: desc, rating: rating, year: year, fill: true}
}

// applyMovie writes TMDB's movie to the title. Where it is the match of the
// title's details file in place of another (swap), its ids, age rating and
// series of films change in the transaction that writes its texts; false says
// that they could not, and nothing of it is written.
func (s *Service) applyMovie(ctx context.Context, itemID string, m *tmdbMovie, replace bool) bool {
	sw := swapOf(ctx)
	wrote := s.writeBeside(ctx, itemID, func(q writer, keep keeps) bool {
		if sw != nil && !s.putSwap(ctx, q, itemID, "movie", sw, keep.locked) {
			return false
		}
		writeTexts(ctx, q, itemID, keep, movieTexts(m))
		return matchGenres(ctx, q, itemID, keep, m.Genres, replace || keep.genresBack)
	})
	if sw != nil {
		sw.done = sw.done && wrote
		if !sw.done {
			return false
		}
	}
	language := originalLanguageOf(m.OriginalLanguage)
	s.setOriginalLanguage(ctx, itemID, &language)

	if strings.TrimSpace(m.ImdbID) != "" {
		s.upsertExternalID(ctx, itemID, "imdb", m.ImdbID)
	}
	return true
}

// movieTexts are the texts TMDB gives of a movie.
func movieTexts(m *tmdbMovie) matchTexts {
	t := matchTexts{description: nullStr(m.Overview), year: parseYear(m.ReleaseDate), taglines: true, tagline: nullStr(m.Tagline),
		retitles: true, original: m.OriginalTitle}
	if m.Runtime > 0 {
		d := int64(m.Runtime) * 60_000
		t.duration = &d
	}
	if m.VoteAverage > 0 {
		t.rating = &m.VoteAverage
	}
	if strings.TrimSpace(m.Title) != "" {
		title, sort := m.Title, strings.ToLower(m.Title)
		t.title, t.sorttitle = &title, &sort
	}
	return t
}

// applyTv is applyMovie of a series.
func (s *Service) applyTv(ctx context.Context, itemID string, t *tmdbTv, replace bool) bool {
	year := parseYear(t.FirstAirDate)
	var dur *int64
	if t.EpisodeRunTime > 0 {
		d := int64(t.EpisodeRunTime) * 60_000
		dur = &d
	}
	var rating *float64
	if t.VoteAverage > 0 {
		rating = &t.VoteAverage
	}
	var title, sort *string
	if strings.TrimSpace(t.Name) != "" {
		n := t.Name
		l := strings.ToLower(n)
		title, sort = &n, &l
	}
	sw := swapOf(ctx)
	wrote := s.writeBeside(ctx, itemID, func(q writer, keep keeps) bool {
		if sw != nil && !s.putSwap(ctx, q, itemID, "series", sw, keep.locked) {
			return false
		}
		writeTexts(ctx, q, itemID, keep, matchTexts{title: title, sorttitle: sort, description: nullStr(t.Overview), rating: rating,
			duration: dur, year: year, taglines: true, tagline: nullStr(t.Tagline), retitles: true, original: t.OriginalName})
		keepMatchName(ctx, q, itemID, keep, title, sort, year)
		return matchGenres(ctx, q, itemID, keep, t.Genres, replace || keep.genresBack)
	})
	if sw != nil {
		sw.done = sw.done && wrote
		if !sw.done {
			return false
		}
	}
	language := originalLanguageOf(t.OriginalLanguage)
	s.setOriginalLanguage(ctx, itemID, &language)
	return true
}

func (s *Service) applyEpisode(ctx context.Context, itemID string, ep *tmdbEpisode, replace bool) {
	year := parseYear(ep.AirDate)
	var dur *int64
	if ep.Runtime > 0 {
		d := int64(ep.Runtime) * 60_000
		dur = &d
	}
	var rating *float64
	if ep.VoteAverage > 0 {
		rating = &ep.VoteAverage
	}
	var title, sort *string
	if strings.TrimSpace(ep.Name) != "" {
		n := ep.Name
		l := strings.ToLower(n)
		title, sort = &n, &l
	}
	s.writeBeside(ctx, itemID, func(q writer, keep keeps) bool {
		writeTexts(ctx, q, itemID, keep, matchTexts{title: title, sorttitle: sort, description: nullStr(ep.Overview), rating: rating,
			duration: dur, year: year})
		// An episode's match has no genres: those a file gave go with it.
		return !keep.genres && keep.genresBack && setGenres(ctx, q, itemID, nil, true)
	})

	// Episode-side completion goes through the shared audit path.
	_ = s.steps.Upsert(ctx, itemID, "tmdb", processing.StatusDone, nil, nil)

	if ep.ID > 0 {
		s.upsertExternalID(ctx, itemID, "tmdb-episode", strconv.FormatInt(ep.ID, 10))
	}
	still := ""
	if strings.TrimSpace(ep.StillPath) != "" {
		still = s.tmdb.imageURL(ep.StillPath, "w500")
	}
	s.applyArtwork(ctx, itemID, still, still, replace)
}

// ===================== relation upserts =====================

func (s *Service) existingTmdbID(ctx context.Context, itemID string) (int64, bool) {
	var ext string
	err := s.pool.QueryRow(ctx,
		`SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`,
		itemID).Scan(&ext)
	if err != nil {
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimSpace(ext), 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

// clearExternalID drops an item's external-id link so enrichment re-resolves it
// from scratch (used by Identify to discard a stale/wrong match before re-search).
func (s *Service) clearExternalID(ctx context.Context, itemID, source string) {
	s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = $2`, itemID, source)
}

func (s *Service) upsertExternalID(ctx context.Context, itemID, source, externalID string) {
	if s.handedReady(ctx) {
		s.keepExternalID(ctx, itemID, source, externalID)
		return
	}
	var n int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = $2`,
		itemID, source).Scan(&n); err != nil {
		return
	}
	if n > 0 {
		s.pool.Exec(ctx,
			`UPDATE com_nalet_katalog_itemexternalids SET externalid = $1 WHERE item_id = $2 AND source = $3`,
			externalID, itemID, source)
		return
	}
	s.pool.Exec(ctx,
		`INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES (gen_random_uuid()::varchar, $1, $2, $3)`,
		itemID, source, externalID)
}

// setGenres gives the item the match's genres through q: they replace the
// item's on a re-match (replace), so the item has none when the match has
// none, and add to them otherwise. It reports whether it replaced them.
func setGenres(ctx context.Context, q writer, itemID string, genres []string, replace bool) bool {
	if replace {
		return replaceGenres(ctx, q, itemID, genres)
	}
	upsertGenres(ctx, q, itemID, genres)
	return false
}

// upsertGenres adds the genres the item lacks of genres, each as well as it
// can: one that fails leaves the transaction q may be as it was.
func upsertGenres(ctx context.Context, q writer, itemID string, genres []string) {
	for _, name := range uniqueGenres(genres) {
		_ = pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error { return addGenre(ctx, tx, itemID, name) })
	}
}

// replaceGenres makes genres the item's genres, in one transaction: the
// genres it had go, all of them when genres is empty. It reports whether they
// were replaced.
func replaceGenres(ctx context.Context, q writer, itemID string, genres []string) bool {
	err := func() error {
		tx, err := q.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, itemID); err != nil {
			return err
		}
		for _, name := range uniqueGenres(genres) {
			if err := addGenre(ctx, tx, itemID, name); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		log.Printf("tmdb: the genres of %s could not be replaced with its match's: %v", itemID, err)
	}
	return err == nil
}

// uniqueGenres are the names of genres that are not blank, each once.
func uniqueGenres(genres []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range genres {
		if strings.TrimSpace(name) == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// dbtx is what the genre writes need of a pool or a transaction.
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// addGenre links the item to the genre named name, creating the genre when
// the catalog has none of that name, unless the item has one of it: two servers
// that create it at once leave two.
func addGenre(ctx context.Context, q dbtx, itemID, name string) error {
	var genreID string
	err := q.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_genres WHERE name = $1`, name).Scan(&genreID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = q.QueryRow(ctx,
			`INSERT INTO com_nalet_katalog_genres (id, name) VALUES (gen_random_uuid()::varchar, $1) RETURNING id`,
			name).Scan(&genreID)
	}
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		SELECT gen_random_uuid()::varchar, $1::varchar, $2::varchar
		WHERE NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id
			WHERE ig.item_id = $1::varchar AND g.name = $3)`,
		itemID, genreID, name)
	return err
}

// applyTrailerLinks makes the item's TMDB trailers the videos TMDB lists for
// its match, in one transaction: the TMDB rows without a local copy (no
// downloadedat, no localpath) are replaced by videos, also when TMDB lists
// none. A trailer added by hand and one with a local copy stay, and a video
// that is one of them is not linked again. When TMDB could not be asked
// (answered false) a refresh keeps the trailers the item has; a re-match
// (replace) drops them all the same, as they are its old match's.
func (s *Service) applyTrailerLinks(ctx context.Context, itemID string, videos []tmdbVideo, answered, replace bool) {
	if !answered && !replace {
		return
	}
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return trailersIn(ctx, tx, itemID, videos) }); err != nil {
		log.Printf("tmdb: the trailers of %s could not be replaced with its match's: %v", itemID, err)
	}
}

// trailersIn is applyTrailerLinks' transaction, of an answer.
func trailersIn(ctx context.Context, tx pgx.Tx, itemID string, videos []tmdbVideo) error {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemtrailerlinks
		WHERE item_id = $1 AND source = 'tmdb' AND downloadedat IS NULL AND localpath IS NULL`, itemID); err != nil {
		return err
	}
	for _, v := range videos {
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemtrailerlinks
			(id, createdat, modifiedat, item_id, source, site, externalid, url, title, publishedat)
			SELECT gen_random_uuid()::varchar, now(), now(), $1::varchar, 'tmdb', $2::varchar, $3::varchar, $4::varchar,
			       $5::varchar, $6::timestamp
			WHERE NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemtrailerlinks
				WHERE item_id = $1::varchar AND source = 'tmdb' AND externalid = $3::varchar AND COALESCE(site, '') = $2::varchar)`,
			itemID, v.Site, v.ExternalID, v.URL, v.Name, parseTmdbTs(v.PublishedAt)); err != nil {
			return err
		}
	}
	return nil
}

// keyframeMarker is the URL of the row the analyzer's keyframe upload leaves
// (PUT /api/artwork/{itemId}/{kind}): the image of its kind is a frame of the
// item's own file, no match's.
const keyframeMarker = "extracted:keyframe"

// applyArtwork stores the item's poster and backdrop from the match it was
// enriched from, a URL each, "" for a kind the match has no image of. A
// re-match (replace) first drops what the item's old match left of each kind:
// every URL row but the keyframe's marker, and the image of a kind the new
// match gives none of, or one that could not be fetched, unless the image is
// that keyframe.
func (s *Service) applyArtwork(ctx context.Context, itemID, posterURL, backdropURL string, replace bool) {
	for _, a := range []struct{ kind, url string }{{"poster", posterURL}, {"backdrop", backdropURL}} {
		if replace {
			if _, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemartwork
				WHERE item_id = $1 AND kind = $2 AND url <> $3`, itemID, a.kind, keyframeMarker); err != nil {
				log.Printf("tmdb: the %s rows of %s's old match could not be dropped: %v", a.kind, itemID, err)
			}
		}
		fetched := a.url != "" && s.persistArtwork(ctx, itemID, a.kind, a.url)
		if replace && !fetched {
			if _, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemartworkdata
				WHERE item_id = $1 AND kind = $2 AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemartwork
					WHERE item_id = $1 AND kind = $2 AND url = $3)`, itemID, a.kind, keyframeMarker); err != nil {
				log.Printf("tmdb: the %s of %s's old match could not be dropped: %v", a.kind, itemID, err)
			}
		}
	}
}

// persistArtwork stores the URL row + fetched bytes for an item/kind, keyed so a
// re-run updates rather than duplicates. It reports whether it stored the
// image; one it stores is no keyframe of the item's file any more, so the
// kind's keyframe marker goes.
func (s *Service) persistArtwork(ctx context.Context, itemID, kind, url string) bool {
	var linked int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = $2 AND url = $3`,
		itemID, kind, url).Scan(&linked); err == nil && linked == 0 {
		s.pool.Exec(ctx,
			`INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url) VALUES (gen_random_uuid()::varchar, $1, $2, $3)`,
			itemID, kind, url)
	}

	bytes, ok := s.tmdb.fetchImage(ctx, url)
	if !ok || len(bytes) == 0 {
		return false
	}
	contentType := "image/jpeg"
	if strings.HasSuffix(url, ".png") {
		contentType = "image/png"
	}

	var existing int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM com_nalet_katalog_itemartworkdata WHERE item_id = $1 AND kind = $2`,
		itemID, kind).Scan(&existing); err != nil {
		return false
	}
	var err error
	if existing > 0 {
		_, err = s.pool.Exec(ctx,
			`UPDATE com_nalet_katalog_itemartworkdata SET contenttype = $1, bytes = $2, fetchedat = now() WHERE item_id = $3 AND kind = $4`,
			contentType, bytes, itemID, kind)
	} else {
		_, err = s.pool.Exec(ctx,
			`INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes, fetchedat) VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, now())`,
			itemID, kind, contentType, bytes)
	}
	if err != nil {
		return false
	}
	s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = $2 AND url = $3`,
		itemID, kind, keyframeMarker)
	return true
}

// ===================== chaptersdb sidecar (movies only, opt-in) =====================

var (
	creditsNameRE = regexp.MustCompile(`(?i)\b(end credits|closing credits|credits)\b`)
	introNameRE   = regexp.MustCompile(`(?i)\b(opening credits|opening titles|main titles|intro(?:duction)?|title sequence)\b`)
	recapNameRE   = regexp.MustCompile(`(?i)\b(recap|previously on)\b`)
)

func classifyChapterName(name string) string {
	if name == "" {
		return ""
	}
	if creditsNameRE.MatchString(name) {
		return "credits"
	}
	if introNameRE.MatchString(name) {
		return "intro"
	}
	if recapNameRE.MatchString(name) {
		return "recap"
	}
	return ""
}

func (s *Service) applyChaptersDb(ctx context.Context, itemID, title string, year *int, durationMs *int64) {
	if s.ch == nil || !s.ch.Enabled() {
		return
	}
	show, err := s.ch.FindShow(ctx, "movie", year, title)
	if err != nil || show == nil {
		return
	}
	entries, err := s.ch.GetMovieChapters(ctx, show.ID)
	if err != nil || len(entries) == 0 {
		return
	}

	s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source = 'chaptersdb'`, itemID)
	s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, itemID)
	// the chapters database's are of no original: the title misses its
	// original's until a read of it agrees (migration 055)
	_ = store.ChaptersOfNoRead(ctx, s.pool, itemID)

	for _, c := range foundChapters(entries, durationMs) {
		if c.kind != "" {
			_ = s.addChapterMark(ctx, itemID, c.kind, c.start, c.end, c.label)
		} else {
			s.pool.Exec(ctx,
				`INSERT INTO com_nalet_katalog_itemchapters
				 (id, createdat, modifiedat, item_id, startms, endms, title, ordinal)
				 VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, $4, $5)`,
				itemID, c.start, c.end, c.label, c.ordinal)
		}
	}
}

// foundChapter is a chapter of the chapters database: a mark where its name
// says so (kind), a chapter otherwise.
type foundChapter struct {
	kind       string
	start, end int64
	label      *string
	ordinal    int
}

func foundChapters(entries []chaptersdb.ChapterEntry, durationMs *int64) (out []foundChapter) {
	for i, e := range entries {
		c := foundChapter{kind: classifyChapterName(e.Name), start: e.StartMs, ordinal: i + 1}
		if i+1 < len(entries) {
			c.end = entries[i+1].StartMs
		} else if durationMs != nil && *durationMs > c.start {
			c.end = *durationMs
		} else {
			c.end = c.start + 1000
		}
		if c.end <= c.start {
			continue
		}
		if label := e.Name; label != "" {
			for len(label) > 120 {
				_, size := utf8.DecodeLastRuneInString(label)
				label = label[:len(label)-size]
			}
			c.label = &label
		}
		out = append(out, c)
	}
	return out
}

// chaptersIn gives the title, in tx, which holds its row, the chapters and marks
// the chapters database has of its match, in place of those it found before. One
// that has chapters of its own file, or some nobody can tell the origin of,
// keeps them alone.
func chaptersIn(ctx context.Context, tx pgx.Tx, itemID string, entries []chaptersdb.ChapterEntry, durationMs *int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source = 'chaptersdb'`,
		itemID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = $1 AND source = $2`,
		itemID, store.ChaptersOfLookup); err != nil {
		return err
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemchapters WHERE item_id = $1)`, itemID).
		Scan(&own); err != nil {
		return err
	}
	wrote := false
	for _, c := range foundChapters(entries, durationMs) {
		if c.kind != "" {
			if err := markIn(ctx, tx, itemID, c.kind, c.start, c.end, c.label); err != nil {
				return err
			}
			continue
		}
		if own {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemchapters
				(id, createdat, modifiedat, item_id, startms, endms, title, ordinal, source)
			VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, $4, $5, $6)`,
			itemID, c.start, c.end, c.label, c.ordinal, store.ChaptersOfLookup); err != nil {
			return err
		}
		wrote = true
	}
	if !wrote {
		return nil
	}
	// They are of no original: the title misses its original's until a read of
	// it agrees (migration 055).
	return store.ChaptersOfNoRead(ctx, tx, itemID)
}

// addChapterMark adds the chapters database's mark of a kind, unless a person
// set the kind by hand: a mark of it, which is its kind's mark, or that there
// is none.
func (s *Service) addChapterMark(ctx context.Context, itemID, kind string, startMs, endMs int64, label *string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if found, err := store.LockMarks(ctx, tx, itemID); err != nil || !found {
		return err
	}
	if err := markIn(ctx, tx, itemID, kind, startMs, endMs, label); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// markIn is addChapterMark in tx, which holds the title's row.
func markIn(ctx context.Context, tx pgx.Tx, itemID, kind string, startMs, endMs int64, label *string) error {
	removed, _, err := store.RemovedMarkKinds(ctx, tx, itemID)
	if err != nil || removed[kind] {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO com_nalet_katalog_mediasegments
		 (id, createdat, modifiedat, item_id, kind, startms, endms, source, confidence, label)
		 SELECT gen_random_uuid()::varchar, now(), now(), $1::varchar, $2::varchar, $3, $4, 'chaptersdb', $5, $6
		 WHERE NOT EXISTS (SELECT 1 FROM com_nalet_katalog_mediasegments
		   WHERE item_id = $1::varchar AND kind = $2::varchar AND source = 'manual')`,
		itemID, kind, startMs, endMs, 0.95, label)
	return err
}

// ===================== status + parsing helpers =====================

// markStatus funnels enrichment transitions through the audit table, mapping
// not_found -> skipped (TMDB had no match; not a failure).
func (s *Service) markStatus(ctx context.Context, itemID, status string, errMsg *string) {
	mapped := status
	if status == "not_found" {
		mapped = processing.StatusSkipped
	}
	_ = s.steps.Upsert(ctx, itemID, "tmdb", mapped, errMsg, nil)
}

// parseYear extracts the year from an ISO date (YYYY-MM-DD). Returns nil on
// blank/parse error (matches LocalDate.parse(...).getYear()).
func parseYear(date string) *int {
	if strings.TrimSpace(date) == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return nil
	}
	y := t.Year()
	return &y
}

// parseTmdbTs parses an ISO-8601 timestamp; nil on blank/parse error.
func parseTmdbTs(iso string) *time.Time {
	if strings.TrimSpace(iso) == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, iso); err == nil {
		return &t
	}
	// TMDB publishedAt sometimes carries a millis fraction and/or no offset.
	for _, layout := range []string{
		"2006-01-02T15:04:05.000Z",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05.000-07:00",
	} {
		if t, err := time.Parse(layout, iso); err == nil {
			return &t
		}
	}
	return nil
}

// nullStr returns nil for an empty string so COALESCE keeps the existing value.
func nullStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
