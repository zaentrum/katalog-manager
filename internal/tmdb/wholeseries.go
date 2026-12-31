package tmdb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A series' match is put in place as a movie's is (whole.go), and what the match
// before gave its seasons and episodes goes in the same transaction: an episode
// is called what its file says until the new match's name is there. The episodes
// are asked for after it, one by one, and are due with the match until all are
// there (change K.C49).
//
// Whoever writes an episode by its series' match holds the episode's row and
// then compares the match: the transaction that changes the match holds the
// series and then every episode, so one of the two comes after the other.

// asTitle is what TMDB says of a series, as it says it of a movie.
func (t *tmdbTv) asTitle() *tmdbMovie {
	return &tmdbMovie{ID: t.ID, Title: t.Name, OriginalTitle: t.OriginalName, Tagline: t.Tagline, Overview: t.Overview,
		ReleaseDate: t.FirstAirDate, Runtime: t.EpisodeRunTime, VoteAverage: t.VoteAverage, PosterPath: t.PosterPath,
		BackdropPath: t.BackdropPath, Genres: t.Genres, OriginalLanguage: t.OriginalLanguage}
}

// under is an episode or a season of a series.
type under struct {
	id, typ         string
	season, episode *int
	fileName        string // the episode's own name, as its file says it
	settled         bool   // where its title came from is noted
}

// settleUnder notes where the fields of the seasons and episodes of the match's
// series come from, before the transaction that needs it: there is nothing left
// to note in it but of what came since.
func (s *Service) settleUnder(ctx context.Context, m *newMatch) {
	if m.typ != "series" {
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT e.id FROM com_nalet_katalog_items e
		WHERE e.id IN (`+store.RemovedWithSQL("$1")+`) AND NOT COALESCE(e.fieldsources ? 'title', false)`, m.id)
	if err == nil {
		var ids []string
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err == nil {
			for _, id := range ids {
				s.settleSources(ctx, id)
			}
		}
	}
	if err != nil {
		log.Printf("tmdb: the episodes of %s could not be read: %v", m.id, err)
	}
}

// holdUnder holds the rows of the seasons and episodes of the series in tx, which
// holds the series', in the order a delete holds them.
func holdUnder(ctx context.Context, tx pgx.Tx, series string) ([]under, error) {
	rows, err := tx.Query(ctx, `SELECT e.id, lower(btrim(e.type)), e.seasonnumber, e.episodenumber, COALESCE(`+fileOfSQL("e")+`, ''),
			COALESCE(e.fieldsources ? 'title', false)
		FROM com_nalet_katalog_items e WHERE e.id IN (`+store.RemovedWithSQL("$1")+`)
		ORDER BY CASE lower(btrim(e.type)) WHEN 'season' THEN 1 WHEN 'episode' THEN 2 ELSE 0 END, e.id FOR UPDATE OF e`, series)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (u under, err error) {
		var file string
		if err = r.Scan(&u.id, &u.typ, &u.season, &u.episode, &file, &u.settled); err != nil {
			return u, err
		}
		u.fileName = episodeName(file, u.season, u.episode)
		return u, nil
	})
}

// episodeName is what the file at the path says the episode is called; its
// numbers, S01E04, where the file's name says nothing after them.
func episodeName(file string, season, episode *int) string {
	if file != "" {
		if name := scanner.EpisodeName(path.Base(file)); name != "" {
			return name
		}
	}
	if season == nil || episode == nil {
		return ""
	}
	return fmt.Sprintf("S%02dE%02d", *season, *episode)
}

// fileOfSQL is the path of the file of the episode of the row at alias, NULL without
// one: its own, or the one of the episode whose file covers it.
func fileOfSQL(alias string) string {
	return `(SELECT a.path FROM com_nalet_katalog_playbackassets a WHERE a.item_id IN (` + alias + `.id, to_jsonb(` + alias + `)->>'coveredby')
		ORDER BY a.item_id = ` + alias + `.id DESC, a.isprimary DESC, a.id LIMIT 1)`
}

// dropUnder takes from the seasons and episodes of the match's series, in tx,
// which holds its row, what the match before gave them, and its list of episodes.
func (s *Service) dropUnder(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	all, err := holdUnder(ctx, tx, m.id)
	if err != nil {
		return err
	}
	ids := make([]string, len(all))
	for i, u := range all {
		ids[i] = u.id
		if !u.settled {
			if err := s.sidecars.SettleFieldSources(ctx, tx, u.id); err != nil {
				return err
			}
		}
	}
	if err := s.whole.DropEpisodeList(ctx, tx, m.id); err != nil || len(all) == 0 {
		return err
	}
	if err := emptyUnder(ctx, tx, all, m.files); err != nil {
		return err
	}
	keeps := `'handover', 'person', 'details', 'details-unknown'`
	if m.hand {
		keeps = `'details', 'details-unknown'`
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = ANY($1)
		AND COALESCE(setby, '') NOT IN (`+keeps+`)`, ids); err != nil {
		return err
	}
	if err := dropParts(ctx, tx, ids...); err != nil {
		return err
	}
	return library.LookMarksUp(ctx, tx, s.steps.Legacy(), ids...)
}

// emptyUnder takes the texts a match gave from the seasons and episodes, told by
// where each came from: an episode is called what its file says again. files
// says that the details files beside them are read.
func emptyUnder(ctx context.Context, tx pgx.Tx, all []under, files bool) error {
	ids, names := make([]string, len(all)), make([]string, len(all))
	for i, u := range all {
		if ids[i] = u.id; u.typ == "episode" {
			names[i] = u.fileName
		}
	}
	// A field a person holds is theirs, whatever it was before.
	const ofMatch = `(e.fieldsources->>'%[1]s' = '` + string(store.SourceEnrichment) + `' AND NOT EXISTS (
		SELECT 1 FROM com_nalet_katalog_handfields h WHERE h.item_id = e.id AND h.field = '%[1]s'))`
	var sets []string
	for _, f := range []struct{ column, field string }{
		{"description", details.Description}, {"year", details.Year}, {"tagline", store.FieldTagline}, {"originaltitle", details.OriginalTitle},
	} {
		sets = append(sets, fmt.Sprintf(`%[1]s = CASE WHEN %[2]s THEN NULL ELSE e.%[1]s END`, f.column, fmt.Sprintf(ofMatch, f.field)))
	}
	title := fmt.Sprintf(ofMatch, details.Title) + ` AND n.name <> ''`
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items e SET `+strings.Join(sets, ", ")+`,
			title = CASE WHEN `+title+` THEN n.name ELSE e.title END,
			sorttitle = CASE WHEN `+title+` THEN lower(n.name) ELSE e.sorttitle END,
			fieldsources = e.fieldsources || CASE WHEN `+title+` THEN jsonb_build_object('`+details.Title+`', '`+string(store.SourceFileName)+`',
				'`+store.HandSortTitle+`', '`+string(store.SourceFileName)+`') ELSE '{}'::jsonb END,
			rating = CASE WHEN EXISTS (SELECT 1 FROM com_nalet_katalog_handfields h WHERE h.item_id = e.id AND h.field = '`+details.Rating+`')
				OR $3 AND EXISTS (SELECT 1 FROM com_nalet_katalog_sidecarfiles f WHERE f.item_id = e.id AND f.gave->>'rating' IS NOT NULL)
				THEN e.rating END,
			durationms = NULL, originallanguage = NULL, rematch = false, modifiedat = clock_timestamp()
		FROM unnest($1::text[], $2::text[]) n(id, name) WHERE e.id = n.id`, ids, names, files)
	if err != nil {
		return err
	}
	// So is one that a details file names, once none does.
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_beforefiles b SET title = n.name, sorttitle = lower(n.name), year = NULL
		FROM unnest($1::text[], $2::text[]) n(id, name) WHERE b.item_id = n.id AND n.name <> ''`, ids, names)
	return err
}

// ---- the episodes of the match, after it ----

// episodeFailures is how many episodes in a row that can't be had end a try.
const episodeFailures = 5

// fetchEpisodes gives the series' episodes what its match says of them, and
// reads its list of episodes. One that resumes leaves out the episodes that were
// given all of it since the match was made.
func (s *Service) fetchEpisodes(ctx context.Context, m *newMatch, _ *int) error {
	rows, err := s.pool.Query(ctx, `SELECT e.id, e.seasonnumber, e.episodenumber FROM com_nalet_katalog_items e
		WHERE e.id IN (`+store.EpisodesOfSQL("$1")+`) AND e.seasonnumber IS NOT NULL AND e.episodenumber IS NOT NULL
			AND NOT ($2 AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
				JOIN com_nalet_katalog_matches x ON x.item_id = $1
				WHERE p.item_id = e.id AND p.step = 'tmdb' AND p.status IN ('done', 'skipped') AND p.finishedat::timestamptz >= x.matchedat))
		ORDER BY e.seasonnumber, e.episodenumber, e.id`, m.id, m.resumes)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (u under, err error) {
		return u, r.Scan(&u.id, &u.season, &u.episode)
	})
	if err != nil {
		return err
	}
	var failed error
	inRow := 0
	for i, u := range all {
		if i%50 == 49 {
			// It is still at it: no other server takes the match for left.
			if err := s.whole.MatchStillFetched(ctx, m.id, m.after.Revision); err != nil {
				return err
			}
		}
		err := s.fetchEpisode(ctx, m, u)
		if errors.Is(err, errAnotherMatch) {
			return err
		}
		if err == nil {
			inRow = 0
			continue
		}
		failed = fmt.Errorf("season %d, episode %d: %w", *u.season, *u.episode, err)
		if inRow++; inRow == episodeFailures || ctx.Err() != nil {
			return failed
		}
	}
	if failed != nil {
		return failed
	}
	// Its list after them. A read that fails is the list's own pass's to repeat.
	if err := s.readEpisodeList(ctx, m.id, m.tmdbExt(), m.tmdbID, m.list); err != nil {
		log.Printf("tmdb: the episode list of series %s (TMDB %d) could not be read: %v", m.id, m.tmdbID, err)
	}
	return s.ofMatch(ctx, m, []string{store.DueEpisodes}, func(pgx.Tx) error { return nil })
}

// fetchEpisode asks for an episode and gives the item what it says.
func (s *Service) fetchEpisode(ctx context.Context, m *newMatch, u under) error {
	epd, err := s.tmdb.tvEpisode(ctx, m.tmdbID, *u.season, *u.episode)
	switch {
	case isNotFound(err) || err == nil && strings.TrimSpace(epd.Name) == "":
		if !m.replaces() {
			return nil // a refresh keeps what it has
		}
		epd = nil
	case err != nil:
		return err
	}
	_, err = s.putEpisode(ctx, m, u, epd)
	return err
}

// putEpisode gives the episode u what the match m of its series says of it, all
// in one transaction, while the series has that match and the episode its place
// in it; epd nil: the match knows no such episode. It reports whether it wrote.
func (s *Service) putEpisode(ctx context.Context, m *newMatch, u under, epd *tmdbEpisode) (wrote bool, err error) {
	still := picture{none: true}
	var failed error
	if epd != nil && strings.TrimSpace(epd.StillPath) != "" {
		still = picture{url: s.tmdb.imageURL(epd.StillPath, "w500"), contentType: "image/jpeg"}
		b, err := s.tmdb.download(ctx, still.url)
		switch {
		case isNotFound(err):
			still.none = true
		case err != nil:
			failed = err
		case len(b) == 0:
			failed = errors.New("an empty picture")
		default:
			still.bytes = b
			if strings.HasSuffix(still.url, ".png") {
				still.contentType = "image/png"
			}
		}
	}
	missing := false // its picture is still to come
	err = store.Again(func() error {
		wrote, missing = false, false
		return s.steps.InTx(ctx, func(tx pgx.Tx) error {
			on, err := library.ScanSidecars(ctx, tx)
			if err != nil {
				return err
			}
			keep, gone, found, err := s.keepsIn(ctx, tx, u.id, on)
			if err != nil || !found {
				return err
			}
			if !on {
				if err := s.sidecars.ReadSidecarsAgain(ctx, tx, u.id); err != nil {
					return err
				}
			}
			// Its place and its series' match, once its row is held.
			var ours, rematch, due bool
			var namedBy, file string
			if err := tx.QueryRow(ctx, `SELECT COALESCE(i.id IN (`+store.EpisodesOfSQL("$2")+`) AND i.seasonnumber = $3 AND i.episodenumber = $4, false),
					i.rematch, COALESCE(i.namedby, ''), COALESCE(`+fileOfSQL("i")+`, ''),
					EXISTS (SELECT 1 FROM com_nalet_katalog_matches x WHERE x.item_id = $2 AND '`+store.DueEpisodes+`' = ANY(x.due))
				FROM com_nalet_katalog_items i WHERE i.id = $1`, u.id, m.id, u.season, u.episode).Scan(&ours, &rematch, &namedBy, &file, &due); err != nil {
				return err
			}
			if !ours {
				return nil // whoever gave it another place has it looked up
			}
			now, err := store.MatchMarkOf(ctx, tx, m.id)
			if err != nil {
				return err
			}
			if !now.Same(m.after) {
				return errAnotherMatch
			}
			if epd == nil && !m.replaces() {
				wrote = true // it keeps what it has
				return s.steps.UpsertIn(ctx, tx, u.id, "tmdb", processing.StatusSkipped, nil, nil)
			}
			whole := m.kind.whole || rematch
			if whole {
				of := under{id: u.id, typ: "episode", fileName: episodeName(file, u.season, u.episode)}
				if err := emptyUnder(ctx, tx, []under{of}, on); err != nil {
					return err
				}
			}
			if epd != nil {
				t := episodeTexts(epd, whole)
				if err := putTexts(ctx, tx, u.id, keep, t); err != nil {
					return err
				}
				if whole && keep.names {
					if err := store.KeepWholeMatchName(ctx, tx, u.id, *t.title, *t.sorttitle, t.year); err != nil {
						return err
					}
				}
			}
			// An episode's match has no genres: those a file gave go with it.
			if !keep.genres && keep.genresBack {
				if _, err := putGenres(ctx, tx, u.id, keep, nil, true); err != nil {
					return err
				}
				if gone {
					if err := s.sidecars.ForgetGenresGone(ctx, tx, u.id); err != nil {
						return err
					}
				}
			}
			switch {
			case epd != nil && epd.ID > 0:
				if err := keepExternalIDIn(ctx, tx, u.id, "tmdb-episode", strconv.FormatInt(epd.ID, 10), namedBy, on); err != nil {
					return err
				}
			case whole:
				if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb-episode'
					AND COALESCE(setby, '') NOT IN ('handover', 'person', 'details', 'details-unknown')`, u.id); err != nil {
					return err
				}
			}
			of := &newMatch{id: u.id, kind: matchKind{whole: whole, had: true, rated: true}}
			for _, kind := range []string{"poster", "backdrop"} {
				p := still
				p.kind = kind
				if err := putPicture(ctx, tx, of, p); err != nil {
					return err
				}
			}
			if err := changed(ctx, tx, u.id); err != nil {
				return err
			}
			wrote = true
			if missing = failed != nil && (m.replaces() || due); missing {
				return nil // its picture is still to come: its step ends with it
			}
			if retried, err := s.leftToItsRetry(ctx, tx, u.id); err != nil || retried {
				return err
			}
			status := processing.StatusDone
			if epd == nil {
				status = processing.StatusSkipped
			}
			return s.steps.UpsertIn(ctx, tx, u.id, "tmdb", status, nil, nil)
		})
	})
	if err == nil && missing {
		err = failed
	}
	return wrote, err
}

// leftToItsRetry leaves the step of an episode that was looked up by itself, and
// got no answer, to its retry, due now: that sends the episode on to the
// analyzer, which its series' look-up does not.
func (s *Service) leftToItsRetry(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	if s.steps.Legacy() {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now()
		WHERE item_id = $1 AND step = 'tmdb' AND status = 'failed' AND starts_with(error, $2)`, id, store.NoAnswer)
	return tag.RowsAffected() > 0, err
}

// episodeTexts are the texts TMDB gives of an episode.
func episodeTexts(ep *tmdbEpisode, whole bool) matchTexts {
	name, sort := ep.Name, strings.ToLower(ep.Name)
	t := matchTexts{title: &name, sorttitle: &sort, description: nullStr(ep.Overview), year: parseYear(ep.AirDate), whole: whole}
	if ep.Runtime > 0 {
		d := int64(ep.Runtime) * 60_000
		t.duration = &d
	}
	if ep.VoteAverage > 0 {
		t.rating = &ep.VoteAverage
	}
	return t
}

// lookEpisodeUp gives an episode by itself what its series' match says of it,
// where the catalog puts matches in place whole.
func (s *Service) lookEpisodeUp(ctx context.Context, id, series string, season, episode int, replace bool) (status, message string) {
	failed := func(msg string) (string, string) {
		s.markStatus(ctx, id, "failed", &msg)
		return statusFailed, msg
	}
	m := &newMatch{id: series, typ: "series", kind: matchKind{whole: replace, had: true, rated: true}}
	var err error
	if m.after, err = store.MatchMarkOf(ctx, s.pool, series); err != nil {
		return failed("its series' match could not be read")
	}
	var epd *tmdbEpisode
	notFound := ""
	if m.tmdbID, err = strconv.ParseInt(m.after.TmdbID, 10, 64); err != nil {
		notFound = "series parent not yet matched" // whose match fills it once there is one
	} else if epd, err = s.tmdb.tvEpisode(ctx, m.tmdbID, season, episode); err != nil && !isNotFound(err) {
		return failed(noAnswer("its episode", err))
	} else if err != nil || strings.TrimSpace(epd.Name) == "" {
		epd = nil
	}
	if epd == nil {
		m.kind.whole = false // it keeps what it has
	}
	switch wrote, err := s.putEpisode(ctx, m, under{id: id, season: &season, episode: &episode}, epd); {
	case errors.Is(err, errAnotherMatch) || err == nil && !wrote:
		return statusAgain, ""
	case err != nil && wrote:
		return failed(noAnswer("its picture", err))
	case err != nil:
		return failed("its match could not be written: " + err.Error())
	case epd == nil:
		return statusNotFound, notFound
	}
	return statusDone, ""
}
