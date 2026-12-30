package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The collections the catalog makes of series of films (change L.C13 of the
// specification). A film's series is one of its reference ids, under the
// source FilmSeriesSource; the films that share one are the collection's. What
// is there follows from the catalog alone (SettleFilmSeries): the reference
// database gives a collection its name, its description and its pictures, and
// while it does not answer, films still join and leave.

// FilmSeriesSource is the source a film's series of films is kept under among
// its reference ids. It names no title.
const FilmSeriesSource = "tmdb-collection"

// madeByEnrichment is who the catalog's own collections say made and changed
// them.
const madeByEnrichment = "katalog-manager/enrichment"

const (
	// filmSeriesAgain is how long the reference database is left alone about a
	// film, or a series, it did not answer for.
	filmSeriesAgain = `interval '1 hour'`
	// filmSeriesOld is how long a series' name, description and pictures are
	// not asked for again as its films are enriched.
	filmSeriesOld = `interval '1 day'`
)

// seriesFilms are the films that belong to a series of films, whatever library
// they are in: film is which film a title is, the same for two copies of one.
const seriesFilms = `SELECT e.externalid AS series, i.id, i.year, i.title,
		CASE WHEN i.year IS NOT NULL THEN r.releasedate END AS released,
		COALESCE((SELECT min(btrim(x.externalid)) FROM com_nalet_katalog_itemexternalids x
			WHERE x.item_id = i.id AND x.source = 'tmdb'), i.id) AS film
	FROM com_nalet_katalog_itemexternalids e
	JOIN com_nalet_katalog_items i ON i.id = e.item_id AND lower(btrim(i.type)) = 'movie'
	LEFT JOIN com_nalet_katalog_filmseriesreads r ON r.item_id = i.id
	WHERE e.source = '` + FilmSeriesSource + `'`

// byRelease is the order of a series' films f: by year, those of one year by
// the day of their release, a film without a year last, by title.
const byRelease = `f.year NULLS LAST, f.released NULLS LAST, f.title COLLATE ` + TitleCollation + `, f.id`

// EnsureFilmSeries applies db/migrations/072_film_series.sql when it is
// missing, waiting for the items as EnsureCollections does. Without it a film's
// series is kept with its ids, and no collection is made of one.
func (s *Store) EnsureFilmSeries(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, filmSeriesReady, migrations.FilmSeries)
}

// FilmSeriesReady reports whether the catalog can make collections of series of
// films: migrations 070 and 072 are in place.
func (s *Store) FilmSeriesReady(ctx context.Context) (bool, error) {
	if s.filmSeries.Load() {
		return true, nil
	}
	ok, err := s.CollectionsReady(ctx)
	if err != nil || !ok {
		return false, err
	}
	if ok, err = filmSeriesReady(ctx, s.pool); ok {
		s.filmSeries.Store(true)
	}
	return ok, err
}

func filmSeriesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_filmseriesreads') IS NOT NULL
		AND to_regclass('com_nalet_katalog_filmseries') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// ---- a film's series ----

// KeepFilmSeries keeps what the reference database says of the film item, asked
// for by its id tmdbID: the series of films it belongs to, "" for none, and the
// day it was released, if it says. It answers the series the film had before.
// kept false: nothing was written, as the item is gone, no film any more, or
// matched to another film meanwhile. A locked title's is kept too, as its other
// ids are.
func (s *Store) KeepFilmSeries(ctx context.Context, item string, tmdbID int64, series string,
	released *time.Time) (before string, kept bool, err error) {
	err = Again(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
			before, kept, err = KeepFilmSeriesIn(ctx, tx, item, tmdbID, series, released)
			return err
		})
	})
	if err != nil {
		return "", false, err
	}
	return before, kept, nil
}

// KeepFilmSeriesIn is KeepFilmSeries in tx.
func KeepFilmSeriesIn(ctx context.Context, tx pgx.Tx, item string, tmdbID int64, series string,
	released *time.Time) (before string, kept bool, err error) {
	asked := strconv.FormatInt(tmdbID, 10)
	var typ string
	err = tx.QueryRow(ctx, `SELECT lower(btrim(type)) FROM com_nalet_katalog_items WHERE id = $1
		FOR NO KEY UPDATE`, item).Scan(&typ)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && typ != "movie" {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	// setby is migration 073's, and says nothing before it: the series is
	// told by the film's match, and so comes from where that came from.
	var same, saysBy bool
	var setBy *string
	err = tx.QueryRow(ctx, `SELECT btrim(e.externalid) = $2, to_jsonb(e) ? 'setby', to_jsonb(e)->>'setby'
		FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1 AND e.source = 'tmdb'
		ORDER BY e.id LIMIT 1`, item, asked).Scan(&same, &saysBy, &setBy)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !same {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if before, err = filmSeriesIn(ctx, tx, item); err != nil {
		return "", false, err
	}
	if before != series {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids
			WHERE item_id = $1 AND source = $2`, item, FilmSeriesSource); err != nil {
			return "", false, err
		}
		if series != "" {
			cols, values, args := "", "", []any{item, FilmSeriesSource, series}
			if setBy != nil {
				cols, values, args = ", setby", ", $4", append(args, *setBy)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid`+cols+`)
				VALUES (gen_random_uuid()::varchar, $1, $2, $3`+values+`)`, args...); err != nil {
				return "", false, err
			}
		}
	} else if series != "" && saysBy {
		// Whoever set the match since set this too.
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
			WHERE item_id = $1 AND source = $2 AND setby IS DISTINCT FROM $3`, item, FilmSeriesSource, setBy); err != nil {
			return "", false, err
		}
	}
	ready, err := filmSeriesReady(ctx, tx)
	if err != nil || !ready {
		return before, err == nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_filmseriesreads (item_id, tmdbid, readat, releasedate)
		VALUES ($1, $2, now(), $3) ON CONFLICT (item_id) DO UPDATE SET tmdbid = excluded.tmdbid,
		readat = excluded.readat, triedat = now(), releasedate = excluded.releasedate, otherfilm = false`,
		item, asked, released)
	return before, err == nil, err
}

// filmSeriesIn is the series of films the film item belongs to, "" for none.
func filmSeriesIn(ctx context.Context, q querier, item string) (series string, err error) {
	err = q.QueryRow(ctx, `SELECT externalid FROM com_nalet_katalog_itemexternalids
		WHERE item_id = $1 AND source = $2 ORDER BY id LIMIT 1`, item, FilmSeriesSource).Scan(&series)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return series, err
}

// LeaveFilmSeriesIn takes the film item, in tx, which holds its row, out of the
// series of films of the match it had, and out of the collection the catalog
// makes of it: at once, and not when the collection is settled, which puts the
// others in order. One of the new match (series), "" for none or not known, it
// keeps. It answers the series it left.
func LeaveFilmSeriesIn(ctx context.Context, tx pgx.Tx, item, series string) (left string, err error) {
	if left, err = filmSeriesIn(ctx, tx, item); err != nil || left == series {
		return "", err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = $2`,
		item, FilmSeriesSource); err != nil {
		return "", err
	}
	ready, err := filmSeriesReady(ctx, tx)
	if err != nil || !ready {
		return left, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_filmseriesreads WHERE item_id = $1`, item); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `DELETE FROM com_nalet_katalog_collectionitems n USING com_nalet_katalog_collections c
		WHERE c.id = n.collection_id AND n.item_id = $1 AND c.madeby = 'catalog' AND c.filmseries = $2`, item, left)
	return left, err
}

// ForgetFilmSeries takes the film item out of its series of films: it was
// matched to a film the reference database does not know.
func (s *Store) ForgetFilmSeries(ctx context.Context, item string) error {
	if err := Again(func() error {
		_, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = $2`,
			item, FilmSeriesSource)
		return err
	}); err != nil {
		return err
	}
	if ok, err := filmSeriesReady(ctx, s.pool); err != nil || !ok {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_filmseriesreads WHERE item_id = $1`, item)
	return err
}

// NoteOtherFilm notes that the film item, which has a series of films, was
// matched to another film while the reference database did not answer. The
// series stays until it does (MatchedToOther). A film without the note, as one
// that was never read, is not told by it from any other.
func (s *Store) NoteOtherFilm(ctx context.Context, item string) error {
	return noteOtherFilm(ctx, s.pool, item)
}

func noteOtherFilm(ctx context.Context, q querier, item string) error {
	if ok, err := filmSeriesReady(ctx, q); err != nil || !ok {
		return err
	}
	_, err := q.Exec(ctx, `INSERT INTO com_nalet_katalog_filmseriesreads (item_id, tmdbid, otherfilm)
		SELECT i.id, '', true FROM com_nalet_katalog_items i WHERE i.id = $1 AND EXISTS (SELECT 1
			FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = i.id AND e.source = $2)
		ON CONFLICT (item_id) DO UPDATE SET otherfilm = true`, item, FilmSeriesSource)
	return err
}

// MatchedToOther reports whether the series of the film item is the one of a
// film it was matched to before (NoteOtherFilm).
func (s *Store) MatchedToOther(ctx context.Context, item string) (other bool, err error) {
	if ok, err := filmSeriesReady(ctx, s.pool); err != nil || !ok {
		return false, err
	}
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_filmseriesreads
		WHERE item_id = $1 AND otherfilm)`, item).Scan(&other)
	return other, err
}

// ForgetOldFilmSeries takes the series of films from every title that is no
// film any more. One matched to another film keeps its series until the
// reference database says what the new one belongs to (UnreadFilms,
// KeepFilmSeries): it may be the same.
func (s *Store) ForgetOldFilmSeries(ctx context.Context) error {
	return Again(func() error {
		if _, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids e
			USING com_nalet_katalog_items i WHERE i.id = e.item_id AND e.source = $1
				AND lower(btrim(i.type)) <> 'movie'`, FilmSeriesSource); err != nil {
			return err
		}
		_, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_filmseriesreads r USING com_nalet_katalog_items i
			WHERE i.id = r.item_id AND lower(btrim(i.type)) <> 'movie'`)
		return err
	})
}

// UnreadFilm is a film the reference database was not asked about, by its id
// there.
type UnreadFilm struct {
	ID     string
	TmdbID int64
}

// UnreadFilms are at most limit films with a match whose series of films was
// not read: never asked for, asked for by another match, or not answered an
// hour ago or longer.
func (s *Store) UnreadFilms(ctx context.Context, limit int) ([]UnreadFilm, error) {
	rows, err := s.pool.Query(ctx, `SELECT i.id, btrim(t.externalid)::bigint
		FROM com_nalet_katalog_itemexternalids t
		JOIN com_nalet_katalog_items i ON i.id = t.item_id AND lower(btrim(i.type)) = 'movie'
		LEFT JOIN com_nalet_katalog_filmseriesreads r ON r.item_id = i.id AND r.tmdbid = btrim(t.externalid)
		WHERE t.source = 'tmdb' AND btrim(t.externalid) ~ '^[1-9][0-9]{0,17}$'
			AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids x
				WHERE x.item_id = t.item_id AND x.source = 'tmdb' AND x.id < t.id)
			AND (r.item_id IS NULL OR r.readat IS NULL AND r.triedat < now() - `+filmSeriesAgain+`)
		ORDER BY i.id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[UnreadFilm])
}

// FilmNotRead notes that the reference database was asked about the film and did
// not answer: not of one matched to another film meanwhile, nor over an answer
// about the film that an enrichment had meanwhile.
func (s *Store) FilmNotRead(ctx context.Context, f UnreadFilm) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO com_nalet_katalog_filmseriesreads AS r (item_id, tmdbid)
		SELECT i.id, $2::varchar FROM com_nalet_katalog_items i WHERE i.id = $1 AND $2 = (SELECT btrim(t.externalid)
			FROM com_nalet_katalog_itemexternalids t WHERE t.item_id = i.id AND t.source = 'tmdb' ORDER BY t.id LIMIT 1)
		ON CONFLICT (item_id) DO UPDATE SET tmdbid = excluded.tmdbid, readat = NULL, triedat = now(), releasedate = NULL
			WHERE r.readat IS NULL OR r.tmdbid <> excluded.tmdbid`,
		f.ID, strconv.FormatInt(f.TmdbID, 10))
	return err
}

// ---- a series' collection ----

// FilmSeriesDetails is what the reference database says of a series of films.
// Description nil: it does not say; "": it has none.
type FilmSeriesDetails struct {
	Name        string
	Description *string
}

// SettledSeries is what SettleFilmSeries left: the catalog's collection of the
// series ("": there is none), and what it did. NameTaken: it is not made, or
// keeps the name it has, as another collection has the series' name.
type SettledSeries struct {
	Collection             string
	Made, Changed, Removed bool
	NameTaken              bool
}

// SettleFilmSeries brings the catalog's collection of the series of films into
// line with the films that belong to it: makes it of two or more, with details
// alone, puts them in the order of their release, 500 at most, and removes it
// when fewer than two are left. Two copies of a film are one film, and both in
// it. details nil leaves a collection's name and description. One made by hand
// is left alone, and one an admin deleted is not made again.
func (s *Store) SettleFilmSeries(ctx context.Context, series string, details *FilmSeriesDetails) (out SettledSeries, err error) {
	err = s.inCollections(ctx, func(tx pgx.Tx) error {
		out, err = settleFilmSeries(ctx, tx, series, details)
		return err
	})
	if err != nil {
		return SettledSeries{}, err
	}
	return out, nil
}

func settleFilmSeries(ctx context.Context, tx pgx.Tx, series string, details *FilmSeriesDetails) (out SettledSeries, err error) {
	// One at a time for a series: the second of two sees what the first made,
	// and what an admin did with it since.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('film-series/' || current_schema()), hashtext($1))`,
		series); err != nil {
		return out, err
	}
	c, err := scanCollection(tx.QueryRow(ctx, `SELECT `+collectionCols+` FROM com_nalet_katalog_collections c
		WHERE c.filmseries = $1 FOR UPDATE`, series))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		c = &Collection{}
		if may, err := MayMakeCollection(ctx, tx, series); err != nil || !may {
			return out, err
		}
	case err != nil:
		return out, err
	case c.MadeBy != CollectionByCatalog:
		return out, nil
	default:
		// Read again: an admin's change the lock waited for is in it.
		if c, err = collectionIn(ctx, tx, c.ID); err != nil {
			return out, err
		}
	}
	out.Collection = c.ID

	films, two, err := filmsOfSeries(ctx, tx, series, nil)
	if err != nil {
		return out, err
	}
	if c.ID == "" && (!two || details == nil) {
		return out, nil
	}
	name, description := c.Name, c.Description
	if details != nil {
		if n := lineOf(details.Name, 120); n != "" {
			name = n
		}
		if details.Description != nil {
			description = nil
			if d := textOf(*details.Description, 2000); d != "" {
				description = &d
			}
		}
	}
	if name == "" {
		return out, nil // made of nothing, it would have no name
	}
	if c.ID != "" && two && slices.Equal(films, c.TitleIDs) && name == c.Name && equalText(description, c.Description) {
		return out, nil
	}

	// The titles first, as whoever deletes one holds them first. None of them is
	// deleted, or given another type, until this is committed.
	titles := append(slices.Clone(c.TitleIDs), films...)
	if err := holdTitles(ctx, tx, titles); err != nil {
		return out, err
	}
	if films, two, err = filmsOfSeries(ctx, tx, series, titles); err != nil {
		return out, err
	}
	if !two {
		if c.ID == "" {
			return out, nil
		}
		if err := recordsBehind(ctx, tx, c.TitleIDs); err != nil {
			return out, err
		}
		// Not DeleteCollection: no admin deleted it, and it is made again once
		// there are two.
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_collections WHERE id = $1`, c.ID); err != nil {
			return out, err
		}
		return SettledSeries{Removed: true}, detailsUnread(ctx, tx, series)
	}

	if c.ID == "" {
		err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_collections (id, name, description, madeby, filmseries,
				createdby, modifiedby) VALUES (gen_random_uuid()::varchar, $1, $2, 'catalog', $3, $4, $4)
			ON CONFLICT DO NOTHING RETURNING id`, name, description, series, madeByEnrichment).Scan(&out.Collection)
		if errors.Is(err, pgx.ErrNoRows) {
			return SettledSeries{NameTaken: true}, nil
		}
		if err != nil {
			return out, err
		}
		out.Made = true
	} else {
		err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_collections SET name = $2 WHERE id = $1`, c.ID, name)
			return nameTaken(err)
		})
		var no *CollectionRefused
		if errors.As(err, &no) {
			name, out.NameTaken = c.Name, true
		} else if err != nil {
			return out, err
		}
		if slices.Equal(films, c.TitleIDs) && name == c.Name && equalText(description, c.Description) {
			return out, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_collections SET description = $2, modifiedat = now(),
			modifiedby = $3 WHERE id = $1`, c.ID, description, madeByEnrichment); err != nil {
			return out, err
		}
		out.Changed = true
	}
	if slices.Equal(films, c.TitleIDs) && name == c.Name {
		return out, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_collectionitems WHERE collection_id = $1
		AND NOT (item_id = ANY($2))`, out.Collection, films); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_collectionitems AS ci (collection_id, item_id, position)
		SELECT $1::varchar, x.id, x.n FROM unnest($2::text[]) WITH ORDINALITY AS x(id, n)
		ON CONFLICT (collection_id, item_id) DO UPDATE SET position = excluded.position
			WHERE ci.position <> excluded.position`, out.Collection, films); err != nil {
		return out, err
	}
	return out, recordsBehind(ctx, tx, titles)
}

// filmsOfSeries are the films of a series in the order of their release, 500 at
// most, those among alone unless it is nil, and whether they are two films or
// more.
func filmsOfSeries(ctx context.Context, q querier, series string, among []string) (ids []string, two bool, err error) {
	rows, err := q.Query(ctx, `SELECT f.id, f.film FROM (`+seriesFilms+` AND e.externalid = $1) f
		WHERE $2::text[] IS NULL OR f.id = ANY($2) ORDER BY `+byRelease+` LIMIT $3`, series, among, MaxCollectionTitles)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	first := ""
	for rows.Next() {
		var id, film string
		if err := rows.Scan(&id, &film); err != nil {
			return nil, false, err
		}
		if len(ids) == 0 {
			first = film
		}
		ids, two = append(ids, id), two || film != first
	}
	return ids, two, rows.Err()
}

// holdTitles locks the titles ids until tx ends, in the order a deletion of
// them does.
func holdTitles(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`, ids)
	return err
}

// recordsBehind marks the films among the titles ids, which tx holds: their
// records in the library name the collection of their series and their place in
// it. The mark is of now, not of the transaction's start, which can be before
// the last time a record was written.
func recordsBehind(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = clock_timestamp()
		WHERE id = ANY($1) AND lower(btrim(type)) = 'movie'`, ids)
	return err
}

// lineOf is text on one line, at most n characters of it, and textOf the same
// with its lines: what the reference database gives is taken as far as it fits.
func lineOf(text string, n int) string { return textOf(strings.Join(strings.Fields(text), " "), n) }

func textOf(text string, n int) string {
	text = strings.Map(func(r rune) rune {
		if r == 0 {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	return strings.TrimRightFunc(clip(strings.TrimSpace(text), n), unicode.IsSpace)
}

// ---- what is to be asked ----

// detailsDue is that the name, description and pictures of the series col are
// to be asked for: never read, and not asked for within the hour, or, where the
// expression old says so, read more than a day ago.
func detailsDue(col, old string) string {
	return `NOT EXISTS (SELECT 1 FROM com_nalet_katalog_filmseries d WHERE d.id = ` + col + `
		AND (d.readat IS NULL AND d.triedat > now() - ` + filmSeriesAgain + `
			OR d.readat IS NOT NULL AND NOT (` + old + ` AND d.readat < now() - ` + filmSeriesOld + `)))`
}

// FilmSeriesDue reports whether the reference database is to be asked about the
// series of films: the catalog keeps its collection, or may make it of the two
// films or more there are, and it was not read; with refresh, not within the
// last day.
func (s *Store) FilmSeriesDue(ctx context.Context, series string, refresh bool) (due bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT (SELECT count(DISTINCT f.film) FROM (`+seriesFilms+` AND e.externalid = $1) f) >= 2
		AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_collections WHERE filmseries = $1 AND madeby <> 'catalog')
		AND (EXISTS (SELECT 1 FROM com_nalet_katalog_collections WHERE filmseries = $1)
			OR NOT EXISTS (SELECT 1 FROM com_nalet_katalog_collectionsdeleted WHERE filmseries = $1))
		AND `+detailsDue("$1", "$2::boolean"), series, refresh).Scan(&due)
	return due, err
}

// AskedFilmSeries notes that the reference database is asked about the series,
// and ReadFilmSeries that all it says of it is kept. Between them a collection
// handed back is to be read once more (ReleaseCollection).
func (s *Store) AskedFilmSeries(ctx context.Context, series string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO com_nalet_katalog_filmseries (id) VALUES ($1)
		ON CONFLICT (id) DO UPDATE SET triedat = now()`, series)
	return err
}

func (s *Store) ReadFilmSeries(ctx context.Context, series string) error {
	_, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_filmseries SET readat = now() WHERE id = $1`, series)
	return err
}

// detailsUnread has what the reference database says of the series read anew.
func detailsUnread(ctx context.Context, tx pgx.Tx, series string) error {
	ok, err := filmSeriesReady(ctx, tx)
	if err != nil || !ok {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM com_nalet_katalog_filmseries WHERE id = $1`, series)
	return err
}

// UnsettledSeries are the series of films to settle: those whose collection, the
// catalog's, does not hold their films in their order, and as due those that
// have none though they may, or whose details were not read.
func (s *Store) UnsettledSeries(ctx context.Context) (off, due []string, err error) {
	rows, err := s.pool.Query(ctx, `WITH films AS MATERIALIZED (`+seriesFilms+`),
		want AS (SELECT f.series, (array_agg(f.id::text ORDER BY `+byRelease+`))[1:$1] AS ids,
			count(DISTINCT f.film) >= 2 AS two FROM films f GROUP BY f.series)
		SELECT c.filmseries, false FROM com_nalet_katalog_collections c LEFT JOIN want w ON w.series = c.filmseries
			WHERE c.madeby = 'catalog' AND (w.two IS NOT TRUE OR w.ids IS DISTINCT FROM
				ARRAY(SELECT n.item_id::text FROM com_nalet_katalog_collectionitems n WHERE n.collection_id = c.id
					ORDER BY n.position, n.item_id))
		UNION ALL
		SELECT w.series, true FROM want w LEFT JOIN com_nalet_katalog_collections c ON c.filmseries = w.series
			WHERE w.two AND (c.madeby = 'catalog' OR c.id IS NULL AND NOT EXISTS (
					SELECT 1 FROM com_nalet_katalog_collectionsdeleted x WHERE x.filmseries = w.series))
				AND `+detailsDue("w.series", "false")+`
		ORDER BY 1`, MaxCollectionTitles)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var series string
		var ask bool
		if err := rows.Scan(&series, &ask); err != nil {
			return nil, nil, err
		}
		if ask {
			due = append(due, series)
		} else {
			off = append(off, series)
		}
	}
	return off, due, rows.Err()
}

// ---- a collection's pictures ----

// CollectionPictureURLs are the addresses the pictures of the collection id came
// from, by kind.
func (s *Store) CollectionPictureURLs(ctx context.Context, id string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind, COALESCE(url, '') FROM com_nalet_katalog_collectionartwork
		WHERE collection_id = $1`, id)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var kind, url string
	_, err = pgx.ForEachRow(rows, []any{&kind, &url}, func() error {
		out[kind] = url
		return nil
	})
	return out, err
}

// SetCatalogsPicture gives the collection id a picture of the kind, fetched from
// url, while the catalog makes it: one an admin changed or deleted meanwhile is
// left as it is.
func (s *Store) SetCatalogsPicture(ctx context.Context, id, kind, contentType string, picture []byte, url string) error {
	return s.inCollections(ctx, func(tx pgx.Tx) error {
		var madeBy string
		err := tx.QueryRow(ctx, `SELECT madeby FROM com_nalet_katalog_collections WHERE id = $1 FOR UPDATE`, id).Scan(&madeBy)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && madeBy != CollectionByCatalog {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes, url)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (collection_id, kind) DO UPDATE SET contenttype = excluded.contenttype,
			bytes = excluded.bytes, url = excluded.url, fetchedat = now()`, id, kind, contentType, picture, url)
		return err
	})
}
