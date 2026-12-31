package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// TMDB bases. API uses the v4 bearer token; images come off the CDN.
const (
	defaultAPIBase   = "https://api.themoviedb.org/3"
	defaultImageBase = "https://image.tmdb.org/t/p"
)

// client is the minimal TMDB v3 HTTP client (ported from TmdbClient.java). The
// api key is resolved per call via `key` (a settings-backed resolver → the
// `tmdb.api_key` setting overrides the env/build default) so an operator can
// change it at runtime without a restart. A blank key disables the client: every
// call returns a zero result so the caller can treat enrichment as a no-op.
type client struct {
	key      func() string
	language string
	http     *http.Client
	// apiBase and imageBase are TMDB's API and image hosts; a test points
	// them at a fake.
	apiBase, imageBase string
	retryUnit          time.Duration // 0: one second
	checkWait          time.Duration // how long checkToken waits; 0: TokenCheckTimeout
}

func newClient(key func() string, language string) *client {
	return &client{
		key:      key,
		language: language,
		// connect timeout 10s folds into the per-call request timeout.
		http:      &http.Client{Timeout: 30 * time.Second},
		apiBase:   defaultAPIBase,
		imageBase: defaultImageBase,
	}
}

// statusError is an answer other than 200 OK.
type statusError struct{ code int }

func (e *statusError) Error() string { return "tmdb: HTTP " + strconv.Itoa(e.code) }

// isNotFound reports whether err is TMDB saying it does not know what was asked
// for: a definite answer, unlike a failure, which may pass.
func isNotFound(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusNotFound
}

func (c *client) apiKey() string { return strings.TrimSpace(c.key()) }

func (c *client) enabled() bool { return c.apiKey() != "" }

// --- detail structs (only the parsed fields) ---

type tmdbMovie struct {
	OriginalLanguage string // ISO 639-1, TMDB's "cn" and "xx"
	ID               int64
	Title            string
	OriginalTitle    string // in the language the film was made in
	Tagline          string
	Overview         string
	ReleaseDate      string
	Runtime          int
	VoteAverage      float64
	PosterPath       string
	BackdropPath     string
	ImdbID           string
	Genres           []string
	InSeries         inFilmSeries
}

type tmdbTv struct {
	OriginalLanguage string // ISO 639-1, TMDB's "cn" and "xx"
	ID               int64
	Name             string
	OriginalName     string // in the language the series was made in
	Tagline          string
	Overview         string
	FirstAirDate     string
	EpisodeRunTime   int
	VoteAverage      float64
	PosterPath       string
	BackdropPath     string
	Genres           []string
	List             tvList // what it says of its list of episodes
}

type tmdbEpisode struct {
	ID          int64
	Name        string
	Overview    string
	AirDate     string
	Runtime     int
	VoteAverage float64
	StillPath   string
}

type tmdbVideo struct {
	ExternalID  string // YouTube video id / Vimeo numeric id
	Site        string // "YouTube" | "Vimeo"
	URL         string
	Name        string
	PublishedAt string // ISO-8601
}

// --- search ---
//
// Ranking, not "first hit". TMDB search is ordered by popularity, so blindly
// taking results[0] mis-identifies an obscure title that shares a name with a
// famous film ("Spring" -> Spring Breakers, "Hero" -> a popular Hero). Instead we
// fetch the candidate list query-only (no year filter — that filter can drop the
// real match entirely) and pick the best with pickBest: a candidate must have a
// TITLE relation (exact normalised match, or a substring either way), and the
// release year — when known — disambiguates among those. A pure year coincidence
// with no title relation never matches, so we degrade to not-found rather than
// attach a wrong-but-popular film.

type searchCandidate struct {
	ID    int64
	Title string
	Year  int // 0 when unknown
}

// searchMovie finds the film of the title and year; answered false: TMDB did not
// answer in full, so that finding none says nothing.
func (c *client) searchMovie(ctx context.Context, title string, year *int) (id int64, ok, answered bool) {
	cands, _, answered := c.candidates(ctx, true, title, year)
	id, ok = pickBest(cands, title, year)
	return id, ok, answered
}

// searchTv is searchMovie of a series.
func (c *client) searchTv(ctx context.Context, title string, year *int) (id int64, ok, answered bool) {
	cands, _, answered := c.candidates(ctx, false, title, year)
	id, ok = pickBest(cands, title, year)
	return id, ok, answered
}

// foundText is what a search says of a title it found beside its name and year.
type foundText struct{ original, overview, poster string }

// candidates are what a search for the title and year finds, films or series, in
// the server's order, and what it says of each by its id; answered false: TMDB
// did not answer in full.
func (c *client) candidates(ctx context.Context, movie bool, title string, year *int) (cands []searchCandidate, said map[int64]foundText, answered bool) {
	if !c.enabled() || strings.TrimSpace(title) == "" {
		return nil, nil, false
	}
	path, ofYear := "/search/tv", "&first_air_date_year="
	if movie {
		path, ofYear = "/search/movie", "&year="
	}
	base := c.apiBase + path + "?language=" + url.QueryEscape(c.language) + "&query=" + url.QueryEscape(title)
	said = map[int64]foundText{}
	cands = c.searchCandidates(ctx, base, movie, said)
	answered = cands != nil
	if year != nil {
		// Also pull the year-filtered page: a correct-year match that is
		// unpopular (page 2+ of the unfiltered list, never seen) still surfaces
		// here. We rank the merged set ourselves, so the filter is a candidate
		// SOURCE — never the decider — which avoids the old "filter drops the
		// real match -> blind popularity" failure.
		of := c.searchCandidates(ctx, base+ofYear+strconv.Itoa(*year), movie, said)
		cands, answered = mergeCandidates(cands, of), answered && of != nil
	}
	return cands, said, answered
}

// mergeCandidates appends b's candidates that a doesn't already contain (by id),
// preserving a's (popularity) order first. Used to combine the plain-query and
// year-filtered result pages.
func mergeCandidates(a, b []searchCandidate) []searchCandidate {
	if len(b) == 0 {
		return a
	}
	seen := make(map[int64]bool, len(a))
	for _, c := range a {
		seen[c.ID] = true
	}
	for _, c := range b {
		if !seen[c.ID] {
			seen[c.ID] = true
			a = append(a, c)
		}
	}
	return a
}

// searchCandidates fetches a TMDB search page and extracts id/title/year in the
// server's (popularity) order. movie selects the title/release_date fields; TV
// uses name/first_air_date. What else it says of each goes into said, by its id.
func (c *client) searchCandidates(ctx context.Context, u string, movie bool, said map[int64]foundText) []searchCandidate {
	body, ok := c.getJSON(ctx, u)
	if !ok {
		return nil
	}
	var resp struct {
		Results []struct {
			ID            int64   `json:"id"`
			Title         string  `json:"title"`
			Name          string  `json:"name"`
			OriginalTitle string  `json:"original_title"`
			OriginalName  string  `json:"original_name"`
			ReleaseDate   string  `json:"release_date"`
			FirstAirDate  string  `json:"first_air_date"`
			Overview      *string `json:"overview"`
			PosterPath    *string `json:"poster_path"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	if resp.Results == nil {
		return nil // no list of results, not an empty one: it does not say
	}
	out := make([]searchCandidate, 0, len(resp.Results))
	for _, r := range resp.Results {
		if r.ID <= 0 {
			continue
		}
		title, original, date := r.Title, r.OriginalTitle, r.ReleaseDate
		if !movie {
			title, original, date = r.Name, r.OriginalName, r.FirstAirDate
		}
		said[r.ID] = foundText{original: original, overview: deref(r.Overview), poster: deref(r.PosterPath)}
		out = append(out, searchCandidate{ID: r.ID, Title: title, Year: yearOf(date)})
	}
	return out
}

// pickBest scores candidates and returns the highest — requiring a title
// relation so a popularity-driven wrong match can't win.
//
// A candidate qualifies only via:
//   - EXACT normalised title (score 1000) — a strong signal, accepted on its own; or
//   - SUBSTRING either way (score 300) but ONLY when the shorter side is ≥4 chars
//     AND the year corroborates within ±1. A bare substring (short token like
//     "up"/"her", or a loose match with no/mismatched year) is NOT enough — it
//     would let a popular namesake win, the exact bug this guards against.
//
// Year proximity then adds (exact 500 / ±1 300 / ±2 150), with the original
// popularity order as a sub-tiebreak. No qualifier ⇒ not-found (a wrong match is
// worse than none; unmatched items stay playable and can be pinned via identify).
func pickBest(cands []searchCandidate, wantTitle string, wantYear *int) (int64, bool) {
	if best := rankTitles(cands, wantTitle, wantYear); len(best) > 0 {
		return best[0].ID, true
	}
	return 0, false
}

// rankTitles are the candidates that qualify, the highest score first: pickBest
// takes the first, and an admin who chooses is shown them in this order.
func rankTitles(cands []searchCandidate, wantTitle string, wantYear *int) []searchCandidate {
	nw := normTitle(wantTitle)
	if nw == "" {
		return nil
	}
	type scored struct {
		searchCandidate
		score float64
	}
	var out []scored
	for i, c := range cands {
		nt := normTitle(c.Title)
		if nt == "" {
			continue
		}
		yearDiff := -1 // -1 => year unknown on one side
		if wantYear != nil && c.Year != 0 {
			yearDiff = absInt(c.Year - *wantYear)
		}
		title := 0
		switch {
		case nt == nw:
			title = 1000
		case minLen(nt, nw) >= 4 && (strings.Contains(nt, nw) || strings.Contains(nw, nt)) &&
			yearDiff >= 0 && yearDiff <= 1:
			title = 300
		default:
			continue // no accepted title relation — never match on popularity alone
		}
		year := 0
		switch yearDiff {
		case 0:
			year = 500
		case 1:
			year = 300
		case 2:
			year = 150
		}
		// Popularity sub-tiebreak: earlier results rank higher, but only enough to
		// break exact score ties (never to override a better title/year match).
		out = append(out, scored{c, float64(title+year) + float64(len(cands)-i)*0.001})
	}
	slices.SortStableFunc(out, func(a, b scored) int { return cmp.Compare(b.score, a.score) })
	best := make([]searchCandidate, len(out))
	for i, o := range out {
		best[i] = o.searchCandidate
	}
	return best
}

func minLen(a, b string) int {
	if len(a) < len(b) {
		return len(a)
	}
	return len(b)
}

// normTitle lowercases and keeps only letters/digits (Unicode-aware, so non-Latin
// titles survive), dropping punctuation and spaces — "Caminandes: Llama Drama" and
// "Caminandes Llama Drama" compare equal, and a Japanese/Cyrillic title still
// normalises to itself rather than to an empty string.
func normTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// yearOf parses the leading YYYY of a TMDB date ("2019-04-04" -> 2019); 0 if absent.
func yearOf(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, err := strconv.Atoi(date[:4])
	if err != nil {
		return 0
	}
	return y
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// --- detail fetches ---

func (c *client) getMovie(ctx context.Context, id int64) (*tmdbMovie, bool) {
	m, err := c.movie(ctx, id)
	return m, err == nil
}

// movie is getMovie saying why it has none: isNotFound of one TMDB does not know.
func (c *client) movie(ctx context.Context, id int64) (*tmdbMovie, error) {
	if !c.enabled() {
		return nil, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/movie/"+strconv.FormatInt(id, 10)+"?language="+url.QueryEscape(c.language))
	if err != nil {
		return nil, err
	}
	var n struct {
		ID               int64   `json:"id"`
		Title            *string `json:"title"`
		OriginalTitle    *string `json:"original_title"`
		Tagline          *string `json:"tagline"`
		Overview         *string `json:"overview"`
		ReleaseDate      *string `json:"release_date"`
		Runtime          int     `json:"runtime"`
		VoteAverage      float64 `json:"vote_average"`
		PosterPath       *string `json:"poster_path"`
		BackdropPath     *string `json:"backdrop_path"`
		OriginalLanguage string  `json:"original_language"`
		ImdbID           *string `json:"imdb_id"`
		Genres           []struct {
			Name string `json:"name"`
		} `json:"genres"`
		BelongsTo json.RawMessage `json:"belongs_to_collection"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	return &tmdbMovie{
		InSeries:         inFilmSeriesOf(n.BelongsTo),
		OriginalLanguage: n.OriginalLanguage,
		ID:               n.ID,
		Title:            deref(n.Title),
		OriginalTitle:    deref(n.OriginalTitle),
		Tagline:          deref(n.Tagline),
		Overview:         deref(n.Overview),
		ReleaseDate:      deref(n.ReleaseDate),
		Runtime:          n.Runtime,
		VoteAverage:      n.VoteAverage,
		PosterPath:       deref(n.PosterPath),
		BackdropPath:     deref(n.BackdropPath),
		ImdbID:           deref(n.ImdbID),
		Genres:           genreNames(n.Genres),
	}, nil
}

// getTv reads a series' details and, in the same request, its credits: over
// every season (aggregate_credits), with its creators (created_by). The
// credits are nil when TMDB's answer carries none, so that a series' credits
// are left as they are rather than taken for empty. TMDB's plain credits of a
// series are its latest season's only; replacing a series' credits with them
// would drop everyone of the seasons before.
func (c *client) getTv(ctx context.Context, id int64) (*tmdbTv, *tmdbCredits, bool) {
	t, credits, err := c.tv(ctx, id)
	return t, credits, err == nil
}

// tv is getTv saying why it has none, as movie does.
func (c *client) tv(ctx context.Context, id int64) (*tmdbTv, *tmdbCredits, error) {
	if !c.enabled() {
		return nil, nil, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/tv/"+strconv.FormatInt(id, 10)+"?language="+url.QueryEscape(c.language)+
		"&append_to_response=aggregate_credits")
	if err != nil {
		return nil, nil, err
	}
	var n struct {
		ID             int64   `json:"id"`
		Name           *string `json:"name"`
		OriginalName   *string `json:"original_name"`
		Tagline        *string `json:"tagline"`
		Overview       *string `json:"overview"`
		FirstAirDate   *string `json:"first_air_date"`
		EpisodeRunTime []int   `json:"episode_run_time"`
		VoteAverage    float64 `json:"vote_average"`
		PosterPath     *string `json:"poster_path"`
		BackdropPath   *string `json:"backdrop_path"`
		Genres         []struct {
			Name string `json:"name"`
		} `json:"genres"`
		OriginalLanguage string `json:"original_language"`
		CreatedBy        []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"created_by"`
		AggregateCredits *tvAggregateJSON `json:"aggregate_credits"`
		tvListJSON
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, nil, err
	}
	runtime := 0
	if len(n.EpisodeRunTime) > 0 {
		runtime = n.EpisodeRunTime[0]
	}
	var credits *tmdbCredits
	if n.AggregateCredits != nil {
		l := newCreditList(true)
		for _, p := range n.CreatedBy {
			l.creator(p.ID, p.Name)
		}
		n.AggregateCredits.list(l)
		credits = l.credits()
	}
	return &tmdbTv{
		OriginalLanguage: n.OriginalLanguage,
		ID:               n.ID,
		Name:             deref(n.Name),
		OriginalName:     deref(n.OriginalName),
		Tagline:          deref(n.Tagline),
		Overview:         deref(n.Overview),
		FirstAirDate:     deref(n.FirstAirDate),
		EpisodeRunTime:   runtime,
		VoteAverage:      n.VoteAverage,
		PosterPath:       deref(n.PosterPath),
		BackdropPath:     deref(n.BackdropPath),
		Genres:           genreNames(n.Genres),
		List:             n.tvListJSON.list(),
	}, credits, nil
}

// getTvExternalIDs returns a series' imdb + TheTVDB ids (the latter keys fanart.tv
// TV artwork). Empty strings when absent/unavailable.
func (c *client) getTvExternalIDs(ctx context.Context, tvID int64) (imdbID, tvdbID string) {
	imdbID, tvdbID, _ = c.tvExternalIDs(ctx, tvID)
	return imdbID, tvdbID
}

// tvExternalIDs is getTvExternalIDs saying why it has none, as movie does.
func (c *client) tvExternalIDs(ctx context.Context, tvID int64) (imdbID, tvdbID string, err error) {
	if !c.enabled() {
		return "", "", errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/tv/"+strconv.FormatInt(tvID, 10)+"/external_ids?language="+url.QueryEscape(c.language))
	if err != nil {
		return "", "", err
	}
	var n struct {
		ImdbID *string `json:"imdb_id"`
		TvdbID *int64  `json:"tvdb_id"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return "", "", err
	}
	if n.TvdbID != nil && *n.TvdbID > 0 {
		tvdbID = strconv.FormatInt(*n.TvdbID, 10)
	}
	return deref(n.ImdbID), tvdbID, nil
}

func (c *client) getTvEpisode(ctx context.Context, tvID int64, season, episode int) (*tmdbEpisode, bool) {
	e, err := c.tvEpisode(ctx, tvID, season, episode)
	return e, err == nil
}

// tvEpisode is getTvEpisode saying why it has none, as movie does.
func (c *client) tvEpisode(ctx context.Context, tvID int64, season, episode int) (*tmdbEpisode, error) {
	if !c.enabled() {
		return nil, errNoKey
	}
	u := c.apiBase + "/tv/" + strconv.FormatInt(tvID, 10) +
		"/season/" + strconv.Itoa(season) + "/episode/" + strconv.Itoa(episode) +
		"?language=" + url.QueryEscape(c.language)
	body, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var n struct {
		ID          int64   `json:"id"`
		Name        *string `json:"name"`
		Overview    *string `json:"overview"`
		AirDate     *string `json:"air_date"`
		Runtime     int     `json:"runtime"`
		VoteAverage float64 `json:"vote_average"`
		StillPath   *string `json:"still_path"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	return &tmdbEpisode{
		ID:          n.ID,
		Name:        deref(n.Name),
		Overview:    deref(n.Overview),
		AirDate:     deref(n.AirDate),
		Runtime:     n.Runtime,
		VoteAverage: n.VoteAverage,
		StillPath:   deref(n.StillPath),
	}, nil
}

// --- credits ---
//
// A title's credits replace what the catalog credits it with, so each read
// must be the title's whole list as the catalog keeps it, never a part of it
// (roles.go says which credits that is). A series' credits come with its
// details (getTv).

// getCredits reads a film's credits (movieCreditsJSON.credits).
func (c *client) getCredits(ctx context.Context, id int64) (*tmdbCredits, bool) {
	credits, err := c.movieCredits(ctx, id)
	return credits, err == nil
}

// movieCredits is getCredits saying why it has none, as movie does.
func (c *client) movieCredits(ctx context.Context, id int64) (*tmdbCredits, error) {
	if !c.enabled() {
		return nil, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+"/movie/"+strconv.FormatInt(id, 10)+"/credits?language="+url.QueryEscape(c.language))
	if err != nil {
		return nil, err
	}
	var n movieCreditsJSON
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	if n.Cast == nil && n.Crew == nil {
		return nil, fmt.Errorf("tmdb: the credits of movie %d name neither cast nor crew", id)
	}
	return n.credits(), nil
}

// --- people ---

// tmdbPerson is what the catalog keeps of TMDB's details of a person.
type tmdbPerson struct {
	ID                 int64
	Name               string
	AlsoKnownAs        []string
	Biography          string // in the language asked for; "" when TMDB has none in it
	Birthday           string // YYYY-MM-DD, "" when unknown
	Deathday           string
	PlaceOfBirth       string
	KnownForDepartment string
	ImdbID             string
	ProfilePath        string // the file path of the primary profile image
}

// getPerson reads GET /person/{id} in a language; with extras it appends the
// person's external ids and images. TMDB not knowing the id is a *statusError
// 404 (isNotFound).
func (c *client) getPerson(ctx context.Context, id int64, language string, extras bool) (*tmdbPerson, error) {
	if !c.enabled() {
		return nil, errors.New("tmdb: no API key")
	}
	u := c.apiBase + "/person/" + strconv.FormatInt(id, 10) + "?language=" + url.QueryEscape(language)
	if extras {
		u += "&append_to_response=external_ids,images"
	}
	body, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var n struct {
		ID                 int64    `json:"id"`
		Name               *string  `json:"name"`
		AlsoKnownAs        []string `json:"also_known_as"`
		Biography          *string  `json:"biography"`
		Birthday           *string  `json:"birthday"`
		Deathday           *string  `json:"deathday"`
		PlaceOfBirth       *string  `json:"place_of_birth"`
		KnownForDepartment *string  `json:"known_for_department"`
		ImdbID             *string  `json:"imdb_id"`
		ProfilePath        *string  `json:"profile_path"`
		ExternalIDs        struct {
			ImdbID *string `json:"imdb_id"`
		} `json:"external_ids"`
		Images struct {
			Profiles []struct {
				FilePath string `json:"file_path"`
			} `json:"profiles"`
		} `json:"images"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, errors.New("tmdb: person " + strconv.FormatInt(id, 10) + ": " + err.Error())
	}
	p := &tmdbPerson{
		ID:                 n.ID,
		Name:               deref(n.Name),
		AlsoKnownAs:        n.AlsoKnownAs,
		Biography:          deref(n.Biography),
		Birthday:           deref(n.Birthday),
		Deathday:           deref(n.Deathday),
		PlaceOfBirth:       deref(n.PlaceOfBirth),
		KnownForDepartment: deref(n.KnownForDepartment),
		ImdbID:             deref(n.ImdbID),
		ProfilePath:        deref(n.ProfilePath),
	}
	if p.ImdbID == "" {
		p.ImdbID = deref(n.ExternalIDs.ImdbID)
	}
	if p.ProfilePath == "" && len(n.Images.Profiles) > 0 {
		p.ProfilePath = n.Images.Profiles[0].FilePath
	}
	return p, nil
}

// getChanges reads one page of TMDB's change list of kind (person, movie or
// tv): the ids of what changed from start to end (days, UTC). TMDB serves at
// most 14 days per call.
func (c *client) getChanges(ctx context.Context, kind string, start, end time.Time, page int) (ids []int64, totalPages int, err error) {
	if !c.enabled() {
		return nil, 0, errors.New("tmdb: no API key")
	}
	u := c.apiBase + "/" + kind + "/changes?start_date=" + start.Format(time.DateOnly) +
		"&end_date=" + end.Format(time.DateOnly) + "&page=" + strconv.Itoa(page)
	body, err := c.get(ctx, u)
	if err != nil {
		return nil, 0, err
	}
	var n struct {
		Results []struct {
			ID int64 `json:"id"`
		} `json:"results"`
		TotalPages int `json:"total_pages"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, 0, errors.New("tmdb: " + kind + " changes: " + err.Error())
	}
	for _, r := range n.Results {
		if r.ID > 0 {
			ids = append(ids, r.ID)
		}
	}
	return ids, n.TotalPages, nil
}

// lang is the language the catalog reads TMDB in (TMDB_LANGUAGE).
func (c *client) lang() string {
	if l := strings.TrimSpace(c.language); l != "" {
		return l
	}
	return "en-US"
}

// --- videos / trailers ---

// getMovieVideos reads a film's trailers and teasers; ok is false when TMDB
// could not be asked or did not answer, as opposed to answering none.
func (c *client) getMovieVideos(ctx context.Context, id int64) (videos []tmdbVideo, ok bool) {
	return c.getVideos(ctx, "/movie/"+strconv.FormatInt(id, 10)+"/videos")
}

// getTvVideos is getMovieVideos for a series.
func (c *client) getTvVideos(ctx context.Context, id int64) (videos []tmdbVideo, ok bool) {
	return c.getVideos(ctx, "/tv/"+strconv.FormatInt(id, 10)+"/videos")
}

func (c *client) getVideos(ctx context.Context, pathSuffix string) ([]tmdbVideo, bool) {
	videos, err := c.videos(ctx, pathSuffix)
	return videos, err == nil
}

// videosOf reads the trailers and teasers of the movie or series (kind) id,
// saying why it has none, as movie does.
func (c *client) videosOf(ctx context.Context, kind string, id int64) ([]tmdbVideo, error) {
	of := "/movie/"
	if kind == "series" {
		of = "/tv/"
	}
	return c.videos(ctx, of+strconv.FormatInt(id, 10)+"/videos")
}

func (c *client) videos(ctx context.Context, pathSuffix string) ([]tmdbVideo, error) {
	if !c.enabled() {
		return nil, errNoKey
	}
	body, err := c.get(ctx, c.apiBase+pathSuffix+"?language="+url.QueryEscape(c.language))
	if err != nil {
		return nil, err
	}
	var n struct {
		Results []struct {
			Type        string `json:"type"`
			Site        string `json:"site"`
			Key         string `json:"key"`
			Name        string `json:"name"`
			PublishedAt string `json:"published_at"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return nil, err
	}
	out := []tmdbVideo{}
	for _, v := range n.Results {
		if !strings.EqualFold(v.Type, "Trailer") && !strings.EqualFold(v.Type, "Teaser") {
			continue
		}
		if !strings.EqualFold(v.Site, "YouTube") && !strings.EqualFold(v.Site, "Vimeo") {
			continue
		}
		if strings.TrimSpace(v.Key) == "" {
			continue
		}
		var canonical string
		if strings.EqualFold(v.Site, "YouTube") {
			canonical = "https://www.youtube.com/watch?v=" + v.Key
		} else {
			canonical = "https://vimeo.com/" + v.Key
		}
		out = append(out, tmdbVideo{
			ExternalID:  v.Key,
			Site:        v.Site,
			URL:         canonical,
			Name:        v.Name,
			PublishedAt: v.PublishedAt,
		})
	}
	return out, nil
}

// --- images ---

// imageURL builds the absolute CDN URL for a TMDB path at the given size.
// Empty path => "".
func (c *client) imageURL(path, size string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	sz := size
	if strings.TrimSpace(sz) == "" {
		sz = "original"
	}
	return c.imageBase + "/" + sz + path
}

// fetchImage downloads raw image bytes; only HTTP 200 yields bytes.
func (c *client) fetchImage(ctx context.Context, absoluteURL string) ([]byte, bool) {
	b, err := c.download(ctx, absoluteURL)
	return b, err == nil
}

// download fetches raw bytes from the image CDN: the body of a 200, or a
// *statusError for any other answer.
func (c *client) download(ctx context.Context, absoluteURL string) ([]byte, error) {
	if strings.TrimSpace(absoluteURL) == "" {
		return nil, errors.New("tmdb: no image url")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, absoluteURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, &statusError{code: resp.StatusCode}
	}
	return io.ReadAll(resp.Body)
}

// getJSON performs an authorized GET; returns the body only on HTTP 200.
func (c *client) getJSON(ctx context.Context, rawURL string) ([]byte, bool) {
	b, err := c.get(ctx, rawURL)
	return b, err == nil
}

// answerMost is how much of an answer is read, in bytes: far more than the
// longest there is, and no more than the memory can hold. A longer one is none.
const answerMost = 8 << 20

var errAnswerTooLong = errors.New("tmdb: the answer is too long")

// get does an authenticated GET, retrying on TMDB rate-limit (429) with the
// server's Retry-After (capped) then exponential backoff. GET is idempotent so
// retry is safe. Returns the body of a 200, a *statusError for any other final
// answer, or the transport's error. A shared/bundled token hits the rate limit
// sooner, so this pacing keeps the sweep from failing under load.
func (c *client) get(ctx context.Context, rawURL string) ([]byte, error) {
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.apiKey())
		resp, err := c.http.Do(req)
		if err != nil {
			cancel()
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			b, rerr := io.ReadAll(io.LimitReader(resp.Body, answerMost+1))
			resp.Body.Close()
			cancel()
			if rerr != nil {
				return nil, rerr
			}
			if len(b) > answerMost {
				return nil, errAnswerTooLong
			}
			return b, nil
		}
		rateLimited := resp.StatusCode == http.StatusTooManyRequests
		wait := parseRetryAfter(resp.Header.Get("Retry-After"))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		cancel()
		if !rateLimited || attempt == maxAttempts-1 {
			return nil, &statusError{code: resp.StatusCode}
		}
		if wait <= 0 {
			wait = time.Duration(1<<attempt) * c.backoffUnit() // 1s, 2s, 4s
		}
		if wait > 10*time.Second {
			wait = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	return nil, errors.New("tmdb: no attempt left")
}

// backoffUnit is the first wait after a 429 without Retry-After; a test
// shortens it.
func (c *client) backoffUnit() time.Duration {
	if c.retryUnit > 0 {
		return c.retryUnit
	}
	return time.Second
}

// parseRetryAfter reads a delta-seconds Retry-After header; 0 if absent/invalid.
func parseRetryAfter(h string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func genreNames(gs []struct {
	Name string `json:"name"`
}) []string {
	var out []string
	for _, g := range gs {
		if strings.TrimSpace(g.Name) != "" {
			out = append(out, g.Name)
		}
	}
	return out
}
