package rest

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/ratings"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A viewer capped at an age (auth.Principal.MaxRating: the max_rating claim
// of the bearer, or the cap of the stream token) is served nothing of a title
// rated above the cap, nor of an unrated one unless the setting
// ratings.unrated_for_capped says show: the artwork, playback and subtitle
// routes answer it as they answer for a title there is not, so the answer
// does not say the title exists. A viewer limited to some libraries
// (auth.Principal.Libraries: the libraries claim of the bearer, or the ones
// the stream token carries) is answered the same for a title of any other
// library. Everyone else is served as before.

// unratedEvery is how long the setting ratings.unrated_for_capped is kept
// before it is read again.
const unratedEvery = 30 * time.Second

// unratedPolicy is ratings.unrated_for_capped as last read.
type unratedPolicy struct {
	mu    sync.Mutex
	show  bool
	until time.Time
}

// hiddenFrom reports whether the caller of r is capped, or limited to some
// libraries, and may not be served the item itemID: one there is not, one
// rated above the cap, an unrated one while ratings.unrated_for_capped does
// not say show, or one of a library that is not theirs.
func (h *Handlers) hiddenFrom(r *http.Request, itemID string) (bool, error) {
	limits, held := h.limitsOf(r)
	if !held {
		return false, nil
	}
	visible, err := h.d.Store.VisibleTo(reqCtx(r), itemID, limits)
	return !visible, err
}

// limitsOf is what the caller of r is held to, and whether to anything: capped
// at an age, or limited to some libraries.
func (h *Handlers) limitsOf(r *http.Request) (limits store.ViewerLimits, held bool) {
	p, _ := auth.PrincipalFrom(r.Context())
	age, capped := p.MaxRating()
	if capped {
		limits.MaxRating, limits.ShowUnrated = &age, h.showUnrated(reqCtx(r))
	}
	limits.Libraries, limits.InLibraries = p.Libraries()
	return limits, capped || limits.InLibraries
}

// perCaller says that the answer depends on who asks, so that a cache keeps it
// apart for each bearer: a viewer hiddenFrom holds to a part of the catalog is
// never given what the cache kept of another caller. (A stream token is part
// of the URL, which a cache keeps apart as it is.)
func perCaller(w http.ResponseWriter) { w.Header().Add("Vary", "Authorization") }

// showUnrated is the setting ratings.unrated_for_capped, read at most every
// unratedEvery: true when it says show. Unset, unreadable or anything else,
// it hides, so a capped viewer is never served more than the setting allows.
func (h *Handlers) showUnrated(ctx context.Context) bool {
	h.unrated.mu.Lock()
	defer h.unrated.mu.Unlock()
	if time.Now().Before(h.unrated.until) {
		return h.unrated.show
	}
	show := false
	if s, err := h.d.Store.GetSettingByKey(ctx, ratings.UnratedSetting); err != nil {
		log.Printf("ratings: %s could not be read, so unrated titles are hidden from capped viewers: %v", ratings.UnratedSetting, err)
	} else if s != nil {
		show = ratings.ShowUnrated(s.ValueText)
	}
	h.unrated.show, h.unrated.until = show, time.Now().Add(unratedEvery)
	return show
}
