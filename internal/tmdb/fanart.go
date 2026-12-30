package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// fanart.tv artwork fallback. TMDB stays the primary metadata + artwork source;
// fanartClient only fills poster/backdrop that TMDB is MISSING (community artwork,
// keyed by TMDB id for movies and TheTVDB id for series). Licensing-clean and
// free (a project api_key; an optional personal client_key returns fresher
// images). A blank api key disables it — every call returns "".
//
// It supplies artwork only, never metadata, so it can never override a TMDB match.

const fanartBase = "https://webservice.fanart.tv/v3"

// Keys are resolved per call via settings-backed resolvers (the `fanart.api_key`
// / `fanart.client_key` settings override the env/build defaults) so they can be
// changed at runtime without a restart.
type fanartClient struct {
	apiKey    func() string
	clientKey func() string
	http      *http.Client
}

func newFanartClient(apiKey, clientKey func() string) *fanartClient {
	return &fanartClient{
		apiKey:    apiKey,
		clientKey: clientKey,
		http:      &http.Client{Timeout: 20 * time.Second},
	}
}

func (f *fanartClient) enabled() bool { return strings.TrimSpace(f.apiKey()) != "" }

// fanartImage is one artwork entry. `likes` is a string in the fanart.tv JSON.
type fanartImage struct {
	URL   string `json:"url"`
	Lang  string `json:"lang"`
	Likes string `json:"likes"`
}

// movieArtwork returns the best (poster, background) URLs for a movie by TMDB id
// (fanart.tv also accepts an imdb id here). Empty strings when it has none; an
// error when it gave no answer.
func (f *fanartClient) movieArtwork(ctx context.Context, id string) (poster, background string, err error) {
	var r struct {
		MoviePoster     []fanartImage `json:"movieposter"`
		MovieBackground []fanartImage `json:"moviebackground"`
	}
	if err := f.get(ctx, "/movies/"+url.PathEscape(id), &r); err != nil {
		return "", "", err
	}
	return bestFanart(r.MoviePoster), bestFanart(r.MovieBackground), nil
}

// tvArtwork returns the best (poster, background) URLs for a series by TheTVDB id
// (fanart.tv keys TV on TheTVDB, not TMDB — resolve it via TMDB external_ids).
func (f *fanartClient) tvArtwork(ctx context.Context, tvdbID string) (poster, background string, err error) {
	var r struct {
		TVPoster       []fanartImage `json:"tvposter"`
		ShowBackground []fanartImage `json:"showbackground"`
	}
	if err := f.get(ctx, "/tv/"+url.PathEscape(tvdbID), &r); err != nil {
		return "", "", err
	}
	return bestFanart(r.TVPoster), bestFanart(r.ShowBackground), nil
}

// bestFanart picks the highest-ranked image: prefer an English (or textless)
// entry, then most likes. Returns "" for an empty set.
func bestFanart(imgs []fanartImage) string {
	best, bestScore := "", -1
	for _, im := range imgs {
		if strings.TrimSpace(im.URL) == "" {
			continue
		}
		score := 0
		switch strings.ToLower(im.Lang) {
		case "en":
			score += 100
		case "", "00":
			score += 50
		}
		if likes, err := strconv.Atoi(strings.TrimSpace(im.Likes)); err == nil {
			if likes > 40 {
				likes = 40
			}
			score += likes
		}
		if score > bestScore {
			best, bestScore = im.URL, score
		}
	}
	return best
}

// errFanartAnswer is a fanart.tv that did not answer; the error of its request
// would carry the key in the address.
var errFanartAnswer = errors.New("fanart.tv: no answer")

// get performs an authorized fanart.tv GET into out. fanart.tv returns 404 for
// an unknown id, a normal "no artwork" miss: out stays empty then, as without a
// key.
func (f *fanartClient) get(ctx context.Context, path string, out any) error {
	if !f.enabled() {
		return nil
	}
	u := fanartBase + path + "?api_key=" + url.QueryEscape(strings.TrimSpace(f.apiKey()))
	if ck := strings.TrimSpace(f.clientKey()); ck != "" {
		u += "&client_key=" + url.QueryEscape(ck)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return errFanartAnswer
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.http.Do(req)
	if err != nil {
		return errFanartAnswer
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil
	default:
		return errFanartAnswer
	}
	if json.NewDecoder(resp.Body).Decode(out) != nil {
		return errFanartAnswer
	}
	return nil
}
