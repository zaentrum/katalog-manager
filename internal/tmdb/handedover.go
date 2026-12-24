package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title's identity can change while it is looked up: a file a scan took first
// is handed over with its ids (POST /api/ingest, migration 073), or a person
// matches it. An enrichment writes what it found by the identity the title has:
//   - an id it matched by the title's name is the title's only while nobody
//     else gave it one (claim), and it never writes over an id that was handed
//     over or set by a person;
//   - a title handed over with an IMDb or TheTVDB id alone is asked for by that
//     id, and never by its name;
//   - what the title's identity was as the enrichment began is what it is at its
//     end, else it is looked up again (enrich).

// setByOthers is, in SQL, whether the id row e is one enrichment leaves alone.
// The id of a film's series of films says who set the film's match, but names no
// title: enrichment itself writes it.
const setByOthers = `(COALESCE(to_jsonb(e)->>'setby', '') IN ('handover', 'person') AND e.source <> '` + store.FilmSeriesSource + `')`

// standingSQL is, in SQL, what of the item i's identity an enrichment follows:
// its place, its numbers and the ids handed over or set by a person.
const standingSQL = `concat_ws('|', COALESCE(i.parent_id, ''), COALESCE(i.seasonnumber, -1), COALESCE(i.episodenumber, -1),
	(SELECT string_agg(e.source || ' ' || e.externalid, ',' ORDER BY e.source, e.externalid)
		FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = i.id AND ` + setByOthers + `))`

// standing is a title's identity as an enrichment follows it, whether what an
// old match left of the title is to be replaced, where the title's name comes
// from, and the ids its details files give.
type standing struct {
	identity string
	rematch  bool
	namedBy  string
	files    string
}

// namedKey marks a context an enrichment writes a title's texts with: where the
// title's name came from as it began.
type namedKey struct{}

// asNamed is, in SQL, the condition that nobody has named the title since the
// enrichment began, by handing it over or by hand: whoever did has the last word
// on its texts.
func asNamed(ctx context.Context) string {
	by, ok := ctx.Value(namedKey{}).(string)
	if !ok || !slices.Contains([]string{"", store.ByFile, store.ByHandOver, store.ByPerson}, by) {
		return ""
	}
	return ` AND COALESCE(namedby, '') = '` + by + `'`
}

// handedSince reports whether the title id was handed over since the enrichment
// began (asNamed): the name of the match it goes on with is not the title's then.
func handedSince(ctx context.Context, q dbtx, id string) (since bool, err error) {
	if asNamed(ctx) == "" {
		return false, nil
	}
	by, _ := ctx.Value(namedKey{}).(string)
	err = q.QueryRow(ctx, `SELECT COALESCE(namedby, '') = 'handover' FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&since)
	return since && by != store.ByHandOver, err
}

// renamed reports whether a title was handed over between was and now, so that
// the texts written meanwhile were not kept (asNamed). One a person named keeps
// theirs.
func renamed(was, now string) bool { return was != now && now != store.ByPerson }

func (s *Service) standingOf(ctx context.Context, id string) (standing, error) {
	var st standing
	err := s.pool.QueryRow(ctx, `SELECT `+standingSQL+`, COALESCE((to_jsonb(i)->>'rematch')::boolean, false),
			COALESCE(to_jsonb(i)->>'namedby', '')
		FROM com_nalet_katalog_items i WHERE i.id = $1`, id).Scan(&st.identity, &st.rematch, &st.namedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil // removed meanwhile
	}
	if err != nil {
		return st, err
	}
	st.files, err = s.filesIDs(ctx, id)
	return st, err
}

// handedReady reports whether migration 073 is in place, remembered once it is.
func (s *Service) handedReady(ctx context.Context) bool {
	if s.handedOK.Load() {
		return true
	}
	ok, err := store.HandedOverReady(ctx, s.pool)
	if err != nil || !ok {
		return false
	}
	s.handedOK.Store(true)
	return true
}

// statusAgain is what a lookup answers that found the title with another
// identity than it began with.
const statusAgain = "again"

// enrich is enrichRow, a refresh or a re-match (replace). A title that has
// another identity once it is through than when it began is looked up again, by
// that one, and what the first lookup wrote of it is replaced.
func (s *Service) enrich(ctx context.Context, id, typ, title string, year *int, replace bool) (status, message string) {
	s.settleSources(ctx, id)
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			s.dropNameIDs(ctx, id)
		}
		// The ids of its details file, before anything else is asked of it.
		filed, status, message := s.followFiles(ctx, id, typ)
		if status != "" {
			return status, message
		}
		was, err := s.standingOf(ctx, id)
		if err != nil {
			return statusFailed, "its identity could not be read"
		}
		replace = replace || was.rematch
		status, message = s.match(s.named(filed, was.namedBy), id, typ, title, year, replace)
		if was.rematch && status == statusNotFound {
			s.dropOldMatch(ctx, id)
		}
		ends := status == statusDone || status == statusNotFound
		if was.rematch && ends {
			if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_items i SET rematch = false WHERE i.id = $1 AND i.rematch AND `+
				standingSQL+` = $2`, id, was.identity); err != nil {
				log.Printf("tmdb: that the old match of %s is replaced could not be kept: %v", id, err)
			}
		}
		now, err := s.standingOf(ctx, id)
		if err != nil || status != statusAgain && (status == statusSkipped ||
			now.identity == was.identity && now.files == was.files && !renamed(was.namedBy, now.namedBy)) {
			return status, message
		}
		if attempt == 4 {
			msg := "its identity kept changing while it was looked up"
			s.markStatus(ctx, id, "failed", &msg)
			return statusFailed, msg
		}
		replace = true
	}
}

// named is ctx for writing the texts of a title whose name comes from by.
func (s *Service) named(ctx context.Context, by string) context.Context {
	if !s.handedReady(ctx) {
		return ctx
	}
	return context.WithValue(ctx, namedKey{}, by)
}

// dropNameIDs takes away the ids a lookup by the title's name left beside those
// it was handed over with, and those of an episode that has another place than
// its file's name gave it. A film stays in its series of films until TMDB says
// what it belongs to now.
func (s *Service) dropNameIDs(ctx context.Context, id string) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids d WHERE d.item_id = $1
		AND to_jsonb(d)->>'setby' = 'file' AND d.source <> '`+store.FilmSeriesSource+`'
		AND (EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1 AND `+setByOthers+`)
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = $1 AND i.type = 'episode' AND to_jsonb(i)->>'namedby' <> 'file'))`,
		id); err != nil {
		log.Printf("tmdb: the ids %s was matched to by its name could not be dropped: %v", id, err)
	}
}

// dropOldMatch drops what an old match left of a title that has no match now:
// its ids, original title, genres, credits, trailers, images, certification and
// language. Its other texts are those it was handed over with, and genres of its details file stay.
// Of a title whose details file named another id, the old match's description,
// tagline and rating go too: no hand-over wrote over them.
func (s *Service) dropOldMatch(ctx context.Context, id string) {
	s.dropNameIDs(ctx, id)
	s.writeBeside(ctx, id, func(q writer, keep keeps) bool {
		writeTexts(ctx, q, id, keep, matchTexts{retitles: true})
		if keep.fields {
			dropMatchTexts(ctx, q, id, keep)
		}
		return !keep.genres && replaceGenres(ctx, q, id, nil)
	})
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_items SET certification = NULL, certification_country = NULL,
			min_age = NULL, certification_fetched_at = NULL WHERE id = $1`, id); err != nil {
		log.Printf("tmdb: the age rating of the old match of %s could not be dropped: %v", id, err)
	}
	s.setOriginalLanguage(ctx, id, nil)
	if s.peopleReady(ctx) {
		s.applyCredits(ctx, id, &tmdbCredits{})
	}
	s.applyTrailerLinks(ctx, id, nil, false, rematch)
	s.applyArtwork(ctx, id, "", "", rematch)
}

// dropMatchTexts takes from a title whose ids are its details file's, through
// q, the description, tagline and rating its old match gave: those noted as
// enrichment's, and the rating, which an admin and the file alone keep.
func dropMatchTexts(ctx context.Context, q writer, id string, keep keeps) {
	if _, err := q.Exec(ctx, `UPDATE com_nalet_katalog_items i SET
			description = CASE WHEN $2 AND i.fieldsources->>'description' = 'ENRICHMENT' THEN NULL ELSE i.description END,
			tagline = CASE WHEN $3 AND i.fieldsources->>'tagline' = 'ENRICHMENT' THEN NULL ELSE i.tagline END,
			rating = CASE WHEN $4 THEN NULL ELSE i.rating END,
			fieldsources = i.fieldsources - ARRAY(SELECT n.key FROM jsonb_each_text(i.fieldsources) n
				WHERE n.value = 'ENRICHMENT' AND (n.key = 'description' AND $2 OR n.key = 'tagline' AND $3)),
			modifiedat = now()
		WHERE i.id = $1 AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
			WHERE e.item_id = i.id AND e.setby IN ('details', 'details-unknown'))`,
		id, !keep.description, !keep.tagline, !keep.rating && !keep.locked); err != nil {
		log.Printf("tmdb: the texts of the old match of %s could not be dropped: %v", id, err)
	}
}

// inTxOf runs do in a transaction that holds the title id's row, as whoever
// gives the title another identity does.
func (s *Service) inTxOf(ctx context.Context, id string, do func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
			return err
		}
		return do(tx)
	})
}

// claim makes tmdbID the title's TMDB id, found by its name (byName) or by an id
// it was handed over with, unless it was given another since, or, found by the
// name, any: it answers false then. One a person's words found takes the place of
// what the title was handed over as since (overrule).
func (s *Service) claim(ctx context.Context, id string, tmdbID int64, byName bool) bool {
	ext := strconv.FormatInt(tmdbID, 10)
	if !s.handedReady(ctx) {
		s.upsertExternalID(ctx, id, "tmdb", ext)
		return true
	}
	person := byName && byWords(ctx)
	var by *string
	if byName {
		from := store.ByFile
		if person {
			from = store.ByPerson
		}
		by = &from
	}
	ok := false
	files := s.filesOn(ctx) // no name finds a title whose file gave an id
	if err := s.inTxOf(ctx, id, func(tx pgx.Tx) error {
		if person {
			if err := overrule(ctx, tx, id, ext); err != nil {
				return err
			}
		}
		var have *string
		var others bool
		if err := tx.QueryRow(ctx, `SELECT (array_agg(e.externalid ORDER BY e.id) FILTER (WHERE e.source = 'tmdb'))[1],
				COALESCE(bool_or(`+setByOthers+` OR $2 AND to_jsonb(e)->>'setby' = 'details'), false)
			FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1`, id, files).Scan(&have, &others); err != nil {
			return err
		}
		if have != nil {
			ok = strings.TrimSpace(*have) == ext
			return nil
		}
		if byName && others {
			return nil
		}
		ok = true
		_, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2, $3)`, id, ext, by)
		return err
	}); err != nil {
		log.Printf("tmdb: the match of %s could not be kept: %v", id, err)
		return true // as before: the title's texts are its match's
	}
	return ok
}

// overrule has a match a person's words found, of the TMDB id ext, "" for none,
// count for more in tx than the ids the title id was handed over with, or its
// details file gave, while it was searched: another TMDB id goes, and the other
// ids give way to the match's.
func overrule(ctx context.Context, tx pgx.Tx, id, ext string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids
		WHERE item_id = $1 AND setby IN ('handover', 'details', 'details-unknown') AND source = 'tmdb' AND btrim(externalid) <> $2`,
		id, ext); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = CASE WHEN source = 'tmdb' THEN 'person' END
		WHERE item_id = $1 AND setby IN ('handover', 'details', 'details-unknown')`, id)
	return err
}

// keepExternalID keeps an id a title's match names (its IMDb id, an episode's
// own TMDB id) as the title's, in place of the one it holds of the source,
// unless that was handed over or set by a person, or its details file gave it
// while the files are read. One of a match made by the file's name is of the
// file's name too, until the title is looked up as another's; so is one of a
// look-up by that name that the title was named during (dropNameIDs).
func (s *Service) keepExternalID(ctx context.Context, id, source, ext string) {
	began, _ := ctx.Value(namedKey{}).(string)
	const of = `CASE
		WHEN $4 = 'file' AND i.namedby IS DISTINCT FROM 'file' THEN 'file'
		WHEN i.type = 'episode' THEN CASE WHEN i.namedby = 'file' THEN 'file' END
		WHEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = i.id
			AND (` + setByOthers + ` OR e.source = 'tmdb' AND e.setby IS NULL)) THEN 'file' END`
	files := s.filesOn(ctx)
	const kept = setByOthers + ` OR $5 AND COALESCE(e.setby, '') IN ('details', 'details-unknown')`
	if err := s.inTxOf(ctx, id, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids e SET
				externalid = CASE WHEN `+kept+` THEN e.externalid ELSE $3 END,
				setby = CASE WHEN e.setby = 'file'
					OR NOT $5 AND e.setby IN ('details', 'details-unknown') AND btrim(e.externalid) <> $3::text THEN `+of+`
					ELSE e.setby END
			FROM com_nalet_katalog_items i
			WHERE i.id = e.item_id AND e.item_id = $1 AND e.source = $2`, id, source, ext, began, files)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			SELECT gen_random_uuid()::varchar, i.id, $2::varchar, $3::varchar, `+of+`
			FROM com_nalet_katalog_items i WHERE i.id = $1`, id, source, ext, began)
		return err
	}); err != nil {
		log.Printf("tmdb: the %s id of %s could not be kept: %v", source, id, err)
	}
}

// handedMatch is what a title that was handed over without a TMDB id is matched to
// by the ids it was.
type handedMatch struct {
	// by says that it is matched by them, and by nothing else.
	by     bool
	tmdbID int64 // 0: TMDB knows no title of them
	imdbID string
	file   bool  // the ids are a details file's
	err    error // TMDB could not be asked
}

// byHandedID asks TMDB which title of the kind (movie or series) has the IMDb or
// TheTVDB id the title id was handed over with, or matched to by a person, or
// given by its details file while the files are read, whose come first.
func (s *Service) byHandedID(ctx context.Context, id, kind string) handedMatch {
	var m handedMatch
	rows, err := s.pool.Query(ctx, `SELECT e.source, e.externalid, COALESCE(to_jsonb(e)->>'setby', '') = 'details'
		FROM com_nalet_katalog_itemexternalids e
		WHERE e.item_id = $1 AND e.source IN ('imdb', 'tvdb') AND (`+setByOthers+` OR $2 AND to_jsonb(e)->>'setby' = 'details')
		ORDER BY 3 DESC NULLS LAST, e.source DESC`, id, s.filesOn(ctx))
	if err != nil {
		return handedMatch{by: true, err: err}
	}
	type given struct {
		source, id string
		file       bool
	}
	ids, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (v given, err error) {
		err = r.Scan(&v.source, &v.id, &v.file)
		return v, err
	})
	if err != nil {
		return handedMatch{by: true, err: err}
	}
	for _, g := range ids {
		m.by, m.file = true, m.file || g.file
		if g.source == "imdb" {
			m.imdbID = g.id
		}
		if m.tmdbID == 0 {
			if m.tmdbID, err = s.tmdb.find(ctx, g.source, g.id, kind); err != nil {
				m.err = err
				return m
			}
		}
	}
	return m
}

// find asks TMDB for the title of the kind (movie or series) that has the id ext
// in the reference database source (imdb or tvdb); 0 when it knows none.
func (c *client) find(ctx context.Context, source, ext, kind string) (int64, error) {
	found, _, err := c.findOf(ctx, source, ext, kind)
	return found, err
}

// findOf is find saying, too, whether a title of the other kind has the id.
func (c *client) findOf(ctx context.Context, source, ext, kind string) (id int64, otherKind bool, err error) {
	body, err := c.get(ctx, c.apiBase+"/find/"+url.PathEscape(ext)+"?external_source="+source+"_id&language="+url.QueryEscape(c.language))
	if isNotFound(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	type found []struct {
		ID int64 `json:"id"`
	}
	var n struct {
		Movies found `json:"movie_results"`
		Series found `json:"tv_results"`
	}
	if err := json.Unmarshal(body, &n); err != nil {
		return 0, false, err
	}
	of, others := n.Movies, n.Series
	if kind == "series" {
		of, others = n.Series, n.Movies
	}
	if of == nil {
		return 0, false, errors.New("tmdb: the answer does not say which titles have the id")
	}
	if len(of) == 0 {
		return 0, len(others) > 0, nil
	}
	return of[0].ID, len(others) > 0, nil
}

// matchOf finds the TMDB id a movie or a series (kind) is looked up by: the one
// it has, the one of the ids it was handed over with, or, when it was handed
// over with none, the one its name finds. Without one it answers how the lookup
// ends. A person's words are searched whatever it is handed over with
// meanwhile, and that is what it is only when they find nothing.
func (s *Service) matchOf(ctx context.Context, id, kind, title string, year *int, replace bool) (tmdbID int64, status, message string) {
	search := s.tmdb.searchMovie
	if kind != "movie" {
		search = func(ctx context.Context, title string, year *int) (id int64, ok, answered bool) {
			id, ok = s.tmdb.searchTv(ctx, title, year)
			return id, ok, false // a film alone leaves a series of films
		}
	}
	words := byWords(ctx) && !s.matched(ctx, id)
	if words {
		found, ok, answered := search(ctx, title, year)
		if ok {
			if !s.claim(ctx, id, found, true) {
				return 0, statusAgain, ""
			}
			return found, "", ""
		}
		if s.omdb.enabled() {
			if res, _ := s.omdb.byTitle(ctx, title, year, kind); res != nil {
				if s.handedReady(ctx) {
					if err := s.inTxOf(ctx, id, func(tx pgx.Tx) error { return overrule(ctx, tx, id, "") }); err != nil {
						log.Printf("tmdb: that %s is matched by hand could not be kept: %v", id, err)
					}
				}
				status, message = s.omdbMatch(ctx, id, kind, res, replace, answered)
				return 0, status, message
			}
		}
	}
	tmdbID, ok := s.existingTmdbID(ctx, id)
	if ok {
		return tmdbID, "", ""
	}
	by := s.byHandedID(ctx, id, kind)
	answered := by.by // TMDB was asked, and answered
	// A title whose details file gave an id is never searched by its name.
	by.by = by.by || ctx.Value(noName{}) != nil
	switch {
	case by.err != nil:
		msg := "TMDB could not be asked for the title of its ids: " + by.err.Error()
		s.markStatus(ctx, id, "failed", &msg)
		return 0, statusFailed, msg
	case by.by:
		tmdbID, ok = by.tmdbID, by.tmdbID != 0
	case words: // searched already
		s.markStatus(ctx, id, "not_found", nil)
		return 0, statusNotFound, ""
	default:
		tmdbID, ok, answered = search(ctx, title, year)
	}
	if ok {
		if !s.claim(ctx, id, tmdbID, !by.by) {
			return 0, statusAgain, ""
		}
		if by.file {
			s.claimedByFile(ctx, id, tmdbID)
		}
		return tmdbID, "", ""
	}
	// TMDB missed the title entirely: OMDb is asked, by its IMDb id when it was
	// handed over with ids, else by its title and year, before giving up. The
	// episodes of a series stay as their files name them, as OMDb's match has no
	// TMDB id to list them by.
	if s.omdb.enabled() {
		var res *omdbResult
		if by.by {
			res, _ = s.omdb.byIMDb(ctx, by.imdbID)
		} else {
			res, _ = s.omdb.byTitle(ctx, title, year, kind)
		}
		if res != nil {
			status, message = s.omdbMatch(ctx, id, kind, res, replace, answered)
			return 0, status, message
		}
	}
	s.markStatus(ctx, id, "not_found", nil)
	return 0, statusNotFound, ""
}

// byPerson marks a context a title is searched in by a person's words.
type byPerson struct{}

func byWords(ctx context.Context) bool { return ctx.Value(byPerson{}) != nil }

// matched reports whether the title has a TMDB id that is not one it was handed
// over with: of a title a person's words are searched for, what they found.
func (s *Service) matched(ctx context.Context, id string) (is bool) {
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
		WHERE e.item_id = $1 AND e.source = 'tmdb' AND COALESCE(to_jsonb(e)->>'setby', '') <> 'handover')`, id).Scan(&is); err != nil {
		log.Printf("tmdb: whether %s has a match could not be read: %v", id, err)
	}
	return is
}

// identifying makes the title id the one a person matches it to, before it is
// looked up: the TMDB id given, or, with none, the one the person's words find
// (the context answered says so). What it was handed over with or matched to by
// its name stands in the way of nothing any more. It is one transaction, so
// that a hand-over at the same time comes before it, and gives way, or after
// it, and finds a person's match.
func (s *Service) identifying(ctx context.Context, id string, tmdbID *int64) (context.Context, error) {
	searched := ctx
	if tmdbID == nil {
		searched = context.WithValue(ctx, byPerson{}, true)
	}
	if !s.handedReady(ctx) {
		if tmdbID != nil {
			s.upsertExternalID(ctx, id, "tmdb", strconv.FormatInt(*tmdbID, 10))
		} else {
			s.clearExternalID(ctx, id, "tmdb")
		}
		return searched, nil
	}
	return searched, s.inTxOf(ctx, id, func(tx pgx.Tx) error {
		for _, sql := range []string{
			`UPDATE com_nalet_katalog_items SET namedby = 'person', rematch = false WHERE id = $1`,
			`UPDATE com_nalet_katalog_itemexternalids SET setby = NULL WHERE item_id = $1 AND setby IS NOT NULL`,
			`DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`,
		} {
			if _, err := tx.Exec(ctx, sql, id); err != nil {
				return err
			}
		}
		if tmdbID == nil {
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
			VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2, 'person')`, id, strconv.FormatInt(*tmdbID, 10))
		return err
	})
}

// identified notes that the title's TMDB id is the one a person matched it to,
// unless it was handed over with it since.
func (s *Service) identified(ctx context.Context, id string) {
	if !s.handedReady(ctx) {
		return
	}
	if err := store.Again(func() error {
		_, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = 'person'
			WHERE item_id = $1 AND (source = 'tmdb' AND setby IS DISTINCT FROM 'handover' OR setby = 'file')`, id)
		return err
	}); err != nil {
		log.Printf("tmdb: that %s was matched by hand could not be kept: %v", id, err)
	}
}

// sweptEpisode gives an episode of the series what TMDB says of it (epd), as the
// sweep of the series' episodes found it: only while it is that series' episode
// of those numbers. One that is not any more once it was written is looked up
// as what it is.
func (s *Service) sweptEpisode(ctx context.Context, series, id string, season, number int, epd *tmdbEpisode, replace bool) {
	is := func() (ours, old bool, by string) {
		err := s.pool.QueryRow(ctx, `SELECT i.id IN (`+store.EpisodesOfSQL("$2")+`) AND i.seasonnumber = $3 AND i.episodenumber = $4,
				COALESCE((to_jsonb(i)->>'rematch')::boolean, false), COALESCE(to_jsonb(i)->>'namedby', '')
			FROM com_nalet_katalog_items i WHERE i.id = $1`, id, series, season, number).Scan(&ours, &old, &by)
		return err == nil && ours, old, by
	}
	ours, old, by := is()
	if !ours {
		return
	}
	s.applyEpisode(s.named(ctx, by), id, epd, replace || old)
	if ours, _, now := is(); !ours || renamed(by, now) {
		s.dropNameIDs(ctx, id)
		s.enrich(ctx, id, "episode", "", nil, rematch)
	}
}
