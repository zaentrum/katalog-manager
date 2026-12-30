package tmdb

// What a match of a movie or a series is (change K.C48): the trigger of
// migration 090 counts the matches, and the service tells it who matches by
// hand and adds to each the match's own length and year, the name and year the
// title was searched by, and whether that name differs.
//
// That name came from a file. It goes into the match's row and nowhere else:
// no log line or error here holds it.

import (
	"context"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// matchStore keeps the matches of titles (store.Store).
type matchStore interface {
	MatchChecksReady(context.Context, store.Querier) (bool, error)
	SearchedAs(context.Context, store.Querier, string) (store.SearchedName, error)
	NameSettled(context.Context, string) (bool, error)
	KeepMatch(context.Context, string, string, store.MatchFacts) error
	SettleMatch(context.Context, string) error
}

func (s *Service) matchesReady(ctx context.Context) bool {
	if s.matches == nil {
		return false
	}
	ready, err := s.matches.MatchChecksReady(ctx, s.pool)
	if err != nil {
		log.Printf("tmdb: whether matches are kept could not be read: %v", err)
	}
	return ready
}

// matchCaller marks a context a title is matched in by hand, with who does.
type matchCaller struct{}

// calledBy is ctx for a match by hand of whoever asks in it.
func calledBy(ctx context.Context) context.Context {
	by := store.MatchedByAdmin
	if p, _ := auth.PrincipalFrom(ctx); p != nil && p.Automation != nil {
		by = store.MatchedByAutomation
	}
	return context.WithValue(ctx, matchCaller{}, by)
}

// markCall tells the trigger that counts matches, for the transaction tx alone,
// who matches by hand: an id the call clears stands until the call is through,
// and an admin's counts also when it is the one the title had.
func markCall(ctx context.Context, tx pgx.Tx) error {
	by, ok := ctx.Value(matchCaller{}).(string)
	if !ok {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT set_config('katalog.match_call', $1, true)`, by)
	return err
}

// settleMatch leaves a title that a call by hand left without an id without a
// match.
func (s *Service) settleMatch(ctx context.Context, id string) {
	if !s.matchesReady(ctx) {
		return
	}
	if err := store.Again(func() error { return s.matches.SettleMatch(ctx, id) }); err != nil {
		log.Printf("tmdb: that %s has no match any more could not be kept: %v", id, err)
	}
}

// searchedKey marks a context with what a title was searched by as its match
// began to be written, while that is not kept yet.
type searchedKey struct{}

type searchedOf struct {
	item string
	name store.SearchedName
}

// searchedFor is ctx with the name and year the movie or series id is searched
// by, as far as its file gave them, read before anything of a match is written
// to it. A title whose name is settled is not read again.
func (s *Service) searchedFor(ctx context.Context, id, typ string) context.Context {
	if typ != "movie" && typ != "series" || !s.matchesReady(ctx) {
		return ctx
	}
	if have, ok := ctx.Value(searchedKey{}).(*searchedOf); ok && have.item == id {
		return ctx
	}
	settled, err := s.matches.NameSettled(ctx, id)
	if err != nil {
		log.Printf("tmdb: the match of %s could not be read: %v", id, err)
		return ctx
	}
	if settled {
		return ctx
	}
	read, err := s.matches.SearchedAs(ctx, s.pool, id)
	if err != nil {
		log.Printf("tmdb: what %s was searched by could not be read: %v", id, err)
		return ctx
	}
	return context.WithValue(ctx, searchedKey{}, &searchedOf{id, keptSearch(read)})
}

// noteMatch adds to the match of the title id, of the TMDB id, what TMDB says
// of it: its length in minutes (0: none), the date it came out and its titles.
func (s *Service) noteMatch(ctx context.Context, id string, tmdbID int64, minutes int, date string, titles ...string) {
	if !s.matchesReady(ctx) {
		return
	}
	facts := store.MatchFacts{Year: parseYear(date), Differs: func(name string) bool { return nameDiffers(name, titles...) }}
	if minutes > 0 {
		facts.Minutes = &minutes
	}
	if have, ok := ctx.Value(searchedKey{}).(*searchedOf); ok && have.item == id {
		facts.Searched = &have.name
	}
	if err := s.matches.KeepMatch(ctx, id, strconv.FormatInt(tmdbID, 10), facts); err != nil {
		log.Printf("tmdb: what the match of %s is could not be kept: %v", id, err)
	}
}

// releaseWords are words of a release's description: those the two cleaners of
// titles take out and what else hangs on a release's end. A name that still
// holds one is not kept.
var releaseWords = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`\b(remux|(web|bd|br|dvd|hd|tv|vod|cam)[ .-]?rip|web[ .-]?dl|blu[ .-]?ray|dvdscr|hdcam|hdts|telesync|ts)\b`,
	`\b([xh][ .]?26[45]|xvid|divx|av1|vp9|hevc|avc|mpeg[24]?|(8|10|12)[ .-]?bit)\b`,
	`\b(e?ac3|dts|truehd|atmos|aac|flac|opus|ddp?[ .]?[257][ .]?[01]|[257]\.[01]|[57] 1)\b`,
	`\b(sdr|hdr|uhd|4k|imax|proper|repack|rerip|internal|limited|remastered|extended|unrated|uncut|hybrid)\b`,
	`\b(multi|multisubs?|dubbed|subbed|vostfr|german|english|french|italian|spanish|japanese|chinese|korean|dl|ml)\b`,
	`\b(nf|amzn|dsnp|hmax|atvp|yify|yts|rarbg|sample|cd[0-9]|s[0-9]{1,2}[ .]?e[0-9]{1,3}|mkv|mp4|avi|m4v)\b`,
	// A group after a dash, and one in brackets.
	`(^|\s)-[\p{L}\p{N}]+`,
	`[\[\]{}]`,
}, "|"))

// keptSearch is what of a title's searched name and year is kept: the name as it
// is cleaned for a search, without its year, and none that still holds a word of
// a release's description. A year in the name is the file's too, where the title
// has none of its own and no admin emptied or set it.
func keptSearch(read store.SearchedName) store.SearchedName {
	out := store.SearchedName{Year: read.Year}
	if read.Name == nil {
		return out
	}
	raw := *read.Name
	name := cleanTitle(raw)
	if m := titleYearRE.FindStringSubmatch(raw); m != nil {
		if y, err := strconv.ParseInt(m[1], 10, 32); err == nil && out.Year == nil && !read.YearByHand {
			year := int32(y)
			out.Year = &year
		}
		name = strings.Join(strings.Fields(titleYearRE.ReplaceAllString(raw, " ")), " ")
		name = cleanTitle(name)
	}
	name = strings.TrimSpace(name)
	spaced := strings.NewReplacer(".", " ", "_", " ").Replace(name)
	if name == "" || strings.ContainsAny(raw, "[]{}") || releaseWord(name) || releaseWord(spaced) {
		return out
	}
	out.Name = &name
	return out
}

func releaseWord(name string) bool {
	if releaseWords.MatchString(name) || resolutionRE.MatchString(name) {
		return true
	}
	for _, re := range tokenPatterns {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// leadingArticles are those of English and of the interface's other languages
// that has them.
var leadingArticles = map[string]bool{"the": true, "a": true, "an": true, "der": true, "die": true, "das": true,
	"ein": true, "eine": true}

// plainName is a name as two names are compared: without case, accents,
// punctuation, spaces and a leading article. A mark that is not an accent of
// these scripts is part of its letter and stays.
func plainName(name string) string {
	name = norm.NFKD.String(cases.Fold().String(name))
	name = strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036f {
			return -1
		}
		return r
	}, name)
	words := strings.FieldsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	if len(words) > 1 && leadingArticles[words[0]] {
		words = words[1:]
	}
	return strings.Join(words, "")
}

// nameDiffers reports whether name is none of the match's titles. Where one of
// the two says nothing as it is compared, nothing differs.
func nameDiffers(name string, titles ...string) bool {
	plain, compared := plainName(name), false
	if plain == "" {
		return false
	}
	for _, title := range titles {
		if other := plainName(title); other != "" {
			if other == plain {
				return false
			}
			compared = true
		}
	}
	return compared
}
