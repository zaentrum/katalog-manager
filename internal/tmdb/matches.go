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

	"github.com/jackc/pgx/v5"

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

// matchCaller marks a context a title is matched in by hand, with the call.
type matchCaller struct{}

// handCall is a match by hand under way: who matches, and whether the call has
// written the title's TMDB id, which counts its match.
type handCall struct {
	by      string
	counted bool
}

func handCallOf(ctx context.Context) *handCall {
	call, _ := ctx.Value(matchCaller{}).(*handCall)
	return call
}

// calledBy is ctx for a match by hand of whoever asks in it.
func calledBy(ctx context.Context) context.Context {
	by := store.MatchedByAdmin
	if p, _ := auth.PrincipalFrom(ctx); p != nil && p.Automation != nil {
		by = store.MatchedByAutomation
	}
	return context.WithValue(ctx, matchCaller{}, &handCall{by: by})
}

// markCall tells the trigger that counts matches, for the transaction tx alone,
// who matches by hand: an id the call clears stands until the call is through,
// and an admin's counts also when it is the one the title had.
func markCall(ctx context.Context, tx pgx.Tx) error {
	call := handCallOf(ctx)
	if call == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT set_config('katalog.match_call', $1, true)`, call.by)
	return err
}

// counted notes that the call in ctx wrote the title's TMDB id.
func counted(ctx context.Context) {
	if call := handCallOf(ctx); call != nil {
		call.counted = true
	}
}

// landed counts an admin's match of the TMDB id the call goes on with and did
// not write itself: one the title was handed over with a moment before is the
// admin's match all the same. The id is written over itself, which the trigger
// counts.
func (s *Service) landed(ctx context.Context, id string, tmdbID int64) {
	call := handCallOf(ctx)
	if call == nil || call.by != store.MatchedByAdmin || call.counted || !s.matchesReady(ctx) {
		return
	}
	if err := s.inTxOf(ctx, id, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET externalid = externalid
			WHERE item_id = $1 AND source = 'tmdb' AND btrim(externalid) = $2`, id, strconv.FormatInt(tmdbID, 10))
		return err
	}); err != nil {
		log.Printf("tmdb: that %s is matched by hand could not be kept: %v", id, err)
		return
	}
	call.counted = true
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
// by, as far as its file gave them: the sources of its fields are noted before a
// match by hand or a look-up writes to it (settleSources), and are what tells. A
// title whose name is settled is not read again.
func (s *Service) searchedFor(ctx context.Context, id, typ string) context.Context {
	if typ != "movie" && typ != "series" || !s.matchesReady(ctx) {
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
	facts := matchFacts(minutes, date, titles...)
	if have, ok := ctx.Value(searchedKey{}).(*searchedOf); ok && have.item == id {
		facts.Searched = &have.name
	}
	if err := s.matches.KeepMatch(ctx, id, strconv.FormatInt(tmdbID, 10), facts); err != nil {
		log.Printf("tmdb: what the match of %s is could not be kept: %v", id, err)
	}
}

// matchFacts are what TMDB says of a match: its length in minutes (0: none), the
// date it came out and its titles.
func matchFacts(minutes int, date string, titles ...string) store.MatchFacts {
	year := parseYear(date)
	facts := store.MatchFacts{Year: year, Differs: func(name string, searched *int32) bool {
		var years []int
		if searched != nil {
			years = append(years, int(*searched))
		}
		if year != nil {
			years = append(years, *year)
		}
		return nameDiffers(name, years, titles...)
	}}
	if minutes > 0 {
		facts.Minutes = &minutes
	}
	return facts
}

// releaseWords are words of a release's description: those the two cleaners of
// titles take out and what else hangs on a release's end. A name that still
// holds one is not kept (ordinaryWords are the others).
var releaseWords = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`\b(remux|(web|bd|br|dvd|hd|tv|vod|cam)[ .-]?rip|web[ .-]?dl|blu[ .-]?ray|dvdscr|hdcam|hdts|telesync|ts)\b`,
	`\b([xh][ .]?26[45]|xvid|divx|av1|vp9|hevc|avc|mpeg[24]?|(8|10|12)[ .-]?bit)\b`,
	`\b(e?ac3|dts|truehd|atmos|aac|flac|opus|ddp?[ .]?[257][ .]?[01]|[257]\.[01]|[57] 1)\b`,
	`\b(sdr|hdr|uhd|4k|imax|proper|repack|rerip|internal|limited|remastered|extended|unrated|uncut|hybrid)\b`,
	`\b(multi|multisubs?|dubbed|subbed|vostfr|german|english|french|italian|spanish|japanese|chinese|korean|dl|ml)\b`,
	`\b(truefrench|dovi|h[ .-]?sbs|ntsc)\b`,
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
	spaced := strings.NewReplacer(".", " ", "_", " ")
	if name == "" || strings.ContainsAny(raw, "[]{}") || releaseWord(name) || releaseWord(spaced.Replace(name)) ||
		// The word beside an ordinary one may be one the cleaning took.
		besideRelease(raw) || besideRelease(spaced.Replace(raw)) {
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

// ordinaryWords are words of a release's description that are words of titles
// too: one counts only where another word of a release stands beside it.
var ordinaryWords = regexp.MustCompile(`(?i)\b(complete|criterion|theatrical|3d|pal|nordic|russian|hindi|arabic|` +
	`bengali|bulgarian|cantonese|castellano|croatian|czech|danish|dutch|estonian|finnish|flemish|greek|hebrew|` +
	`hungarian|icelandic|indonesian|kannada|latino|latvian|lithuanian|malay|malayalam|mandarin|marathi|norwegian|` +
	`persian|polish|portuguese|punjabi|romanian|serbian|slovak|slovenian|swedish|swiss|tamil|telugu|thai|turkish|` +
	`ukrainian|urdu|vietnamese)\b`)

// besideRelease reports whether raw holds one of the ordinary words with
// another word of a release beside it.
func besideRelease(raw string) bool {
	var release [][]int
	for _, re := range append([]*regexp.Regexp{releaseWords, resolutionRE}, tokenPatterns...) {
		release = append(release, re.FindAllStringIndex(raw, -1)...)
	}
	beside := func(from, to int) bool { return from <= to && strings.Trim(raw[from:to], " ._-+") == "" }
	for _, word := range ordinaryWords.FindAllStringIndex(raw, -1) {
		for _, r := range release {
			if beside(r[1], word[0]) || beside(word[1], r[0]) {
				return true
			}
		}
	}
	return false
}
