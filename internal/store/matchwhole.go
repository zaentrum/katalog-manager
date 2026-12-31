package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// What a title's match leaves to be done, and where a chapter came from
// (migration 092, change K.C49).

// Where a chapter came from. One from before migration 092, or of a server of
// an older release, has no source: nobody can tell, and it is taken for the
// file's.
const (
	ChaptersOfFile   = "file"
	ChaptersOfLookup = "lookup"
)

// KeyframeMarker is the address of a picture that is a frame of the title's own
// file, and no match's.
const KeyframeMarker = "extracted:keyframe"

const framesTable = "com_nalet_katalog_itemframes"

func matchWholeReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT count(*) = 7 AND to_regprocedure('fact_item_matched(text, jsonb, text)') IS NOT NULL
			AND to_regclass('com_nalet_katalog_itemframes') IS NOT NULL
		FROM pg_attribute WHERE NOT attisdropped AND (
			attrelid = to_regclass($1::text) AND attname IN ('ids', 'due', 'duefor', 'duetries', 'duenext', 'tmdbid')
			OR attrelid = to_regclass('com_nalet_katalog_itemchapters') AND attname = 'source')`, matchesTable).Scan(&ok)
	return ok, err
}

// MatchWholeReady reports whether migration 092 is in place, with 090,
// remembered once it is.
func (s *Store) MatchWholeReady(ctx context.Context) (bool, error) {
	return s.matchWholeReadyOn(ctx, s.pool)
}

// matchWholeReadyOn is MatchWholeReady read through q. A match is put in place
// with what 071 and 076 keep of the files beside a title and of its fields.
func (s *Store) matchWholeReadyOn(ctx context.Context, q Querier) (bool, error) {
	if s.wholeMatches.Load() {
		return true, nil
	}
	ok, err := matchWholeReady(ctx, q)
	for _, ready := range []func(context.Context, Querier) (bool, error){s.MatchChecksReady, s.SidecarFilesReady, s.TitleFieldsReady} {
		if err == nil && ok {
			ok, err = ready(ctx, q)
		}
	}
	if err == nil && ok {
		s.wholeMatches.Store(true)
	}
	return ok && err == nil, err
}

// EnsureMatchWhole applies db/migrations/092_match_whole.sql when it is missing,
// once 090 is there, giving way to the readers and writers of the titles in
// turns (applyLockedInTurns).
func (s *Store) EnsureMatchWhole(ctx context.Context) error {
	if ok, err := matchWholeReady(ctx, s.pool); err != nil || ok {
		return err
	}
	if ok, err := matchChecksReady(ctx, s.pool); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 090 comes first, and is missing")
	}
	return s.applyLockedInTurns(ctx, matchWholeReady, migrations.MatchWhole)
}

// NoAnswer begins the error of a tmdb step whose match waits for an answer of
// the reference database.
const NoAnswer = "TMDB did not answer"

// LookUpAgain has the retries take the movies and series again, an hour after
// their last run, whose look-up failed as often as a step is run in a row and
// that are without a match, or without all of it, for want of an answer, and the
// episodes that got none. It answers how many. A step reads so until it is run.
func (s *Store) LookUpAgain(ctx context.Context) (int64, error) {
	if ok, err := s.StepRetriesReady(ctx); err != nil || !ok {
		return 0, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps s SET nextretryat = now()
		FROM com_nalet_katalog_items i
		WHERE i.id = s.item_id AND i.type IN ('movie', 'series', 'episode') AND s.step = 'tmdb' AND s.status = 'failed'
			AND s.nextretryat IS NULL AND s.finishedat < localtimestamp - interval '1 hour'
			AND (starts_with(s.error, '`+NoAnswer+`') OR i.type <> 'episode' AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = i.id AND e.source = 'tmdb'))`)
	return tag.RowsAffected(), err
}

// ---- which match ----

// MatchMark says which match a title has: how many it had, and the ids of the
// one it has. What is read for a match is written only while the title's mark is
// the one it was read under. A title without a match has the zero mark.
type MatchMark struct {
	Revision       int32
	TmdbID, ImdbID string
}

// Same reports whether m and o are of one match. A title of two looks between
// which it got its IMDb id has the same all the same.
func (m MatchMark) Same(o MatchMark) bool {
	return m.Revision == o.Revision && m.TmdbID == o.TmdbID && (m.TmdbID != "" || m.ImdbID == o.ImdbID)
}

// MatchMarkOf reads the mark of the title itemID through q. Within a transaction
// that changed the title's ids it is the one the title will have once they are
// counted (CountMatch).
func MatchMarkOf(ctx context.Context, q Querier, itemID string) (m MatchMark, err error) {
	err = q.QueryRow(ctx, `SELECT COALESCE((SELECT revision FROM `+matchesTable+` WHERE item_id = $1), 0),
			COALESCE((SELECT btrim(externalid) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'
				ORDER BY id LIMIT 1), ''),
			COALESCE((SELECT btrim(externalid) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'imdb'
				ORDER BY id LIMIT 1), '')`, itemID).Scan(&m.Revision, &m.TmdbID, &m.ImdbID)
	return m, err
}

// MatchLookedUpBy is, through q, the revision of the match the item's marks are
// looked up by, its own or, of an episode, its series', and when that match was
// made, where known; nil of an item without one, and without migration 092.
func (s *Store) MatchLookedUpBy(ctx context.Context, q Querier, itemID string) (revision *int32, at *time.Time, err error) {
	if ok, err := s.matchWholeReadyOn(ctx, q); err != nil || !ok {
		return nil, nil, err
	}
	err = q.QueryRow(ctx, `SELECT m.revision, m.matchedat FROM com_nalet_katalog_items i
			LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
			LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
			JOIN `+matchesTable+` m ON m.item_id = COALESCE(`+SeriesOfSQL("p", "g")+`, i.id) AND m.tmdbid IS NOT NULL
		WHERE i.id = $1`, itemID).Scan(&revision, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return revision, at, err
}

// CountMatch has the ids tx wrote counted now and not at its commit: the row of
// the title's match is held from here on. No id is written after it.
func CountMatch(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET CONSTRAINTS katalog_match_added, katalog_match_changed, katalog_match_gone IMMEDIATE`)
	return err
}

// ---- what is still to be fetched ----

// What a match may still have to fetch.
const (
	DuePictures = "pictures"
	DueCredits  = "credits"
	DueTrailers = "trailers"
	DueChapters = "chapters"
	// DueEpisodes is what a series' match says of its episodes, and its list of
	// them.
	DueEpisodes = "episodes"
)

const (
	// matchDueFirst is how long the server that made a match has to fetch what
	// belongs to it before another takes it for left.
	matchDueFirst = `interval '3 minutes'`
	// matchDueLease is the same for one that took it.
	matchDueLease = `interval '10 minutes'`
	// matchDueTries is after how many tries a match is tried once an hour.
	matchDueTries = 10
)

// NoteMatchDue notes in tx, which holds the title's row and has its match
// counted, what is still to be fetched for the match, in place of what was for
// the one before; nothing where due is empty. same says that it is the match the
// title had: what was still due for it is due on, and among what is answered;
// tx may have counted it once more, as an admin's. A title matched without an id
// of the reference database has a row for it all the same.
func NoteMatchDue(ctx context.Context, tx pgx.Tx, itemID string, due []string, same bool) (all []string, err error) {
	if len(due) == 0 {
		_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` SET due = NULL, duefor = NULL, duetries = 0, duenext = NULL
			WHERE item_id = $1 AND due IS NOT NULL`, itemID)
		return nil, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO `+matchesTable+` AS m (item_id, due, duefor, duetries, duenext)
		VALUES ($1, $2, 0, 0, clock_timestamp() + `+matchDueFirst+`)
		ON CONFLICT (item_id) DO UPDATE SET due = CASE
				WHEN $3 AND m.duefor = m.revision - CASE WHEN m.countedin = txid_current() THEN 1 ELSE 0 END
				THEN ARRAY(SELECT DISTINCT u FROM unnest(m.due || excluded.due) u ORDER BY u) ELSE excluded.due END,
			duefor = m.revision, duetries = 0, duenext = excluded.duenext
		RETURNING due`, itemID, due, same).Scan(&all)
	return all, err
}

// MatchIDsKept keeps the reference ids the title has as its match's, in tx,
// which holds the title's row: what the fact of its next match says it was. A
// match an admin or an automation left without an id has none from here on.
func MatchIDsKept(ctx context.Context, tx pgx.Tx, itemID string) error {
	_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` m SET ids = katalog_match_ids(m.item_id) WHERE m.item_id = $1
		AND m.tmdbid IS NOT NULL AND m.ids IS DISTINCT FROM katalog_match_ids(m.item_id)
		AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1 AND e.source = 'tmdb')`, itemID)
	return err
}

// LoseMatch leaves the title without a match in tx, which holds its row: one
// that is matched by an IMDb id alone.
func LoseMatch(ctx context.Context, tx pgx.Tx, itemID string) error {
	_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` SET tmdbid = NULL, matchminutes = NULL, matchyear = NULL,
		namediffers = false WHERE item_id = $1 AND tmdbid IS NOT NULL`, itemID)
	return err
}

// MatchFetched takes part from what is still to be fetched for the title's
// match, in the transaction that wrote it. It locks nothing after it.
func MatchFetched(ctx context.Context, tx pgx.Tx, itemID, part string) error {
	_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` SET due = NULLIF(array_remove(due, $2::text), '{}'),
		duenext = CASE WHEN due <@ ARRAY[$2::text] THEN NULL ELSE duenext END
		WHERE item_id = $1 AND $2::text = ANY(due)`, itemID, part)
	return err
}

// DueMatch is a title whose match is not wholly fetched.
type DueMatch struct {
	ItemID, Type string
	Parts        []string
	Mark         MatchMark
	// ByHand says that an admin or an automation made the match.
	ByHand bool
	Tries  int
}

// TakeDueMatches takes at most limit titles whose match is still to be fetched,
// for as long as a try may last; no two servers take one at once.
func (s *Store) TakeDueMatches(ctx context.Context, limit int) ([]DueMatch, error) {
	// Another match than the one it is due for has its own note, or needs none.
	rows, err := s.pool.Query(ctx, `UPDATE `+matchesTable+` m SET duenext = now() + `+matchDueLease+`
		FROM (SELECT d.item_id FROM `+matchesTable+` d
			WHERE d.due IS NOT NULL AND d.duenext <= now() AND d.duefor = d.revision
			ORDER BY d.duenext LIMIT $1 FOR UPDATE SKIP LOCKED) t, com_nalet_katalog_items i
		WHERE m.item_id = t.item_id AND i.id = m.item_id
		RETURNING m.item_id, lower(btrim(i.type)), m.due, m.revision,
			COALESCE(m.matchedby, '') IN ('`+MatchedByAdmin+`', '`+MatchedByAutomation+`'), m.duetries`, limit)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (d DueMatch, err error) {
		err = r.Scan(&d.ItemID, &d.Type, &d.Parts, &d.Mark.Revision, &d.ByHand, &d.Tries)
		return d, err
	})
	if err != nil {
		return nil, err
	}
	same := out[:0]
	for _, d := range out {
		mark, err := MatchMarkOf(ctx, s.pool, d.ItemID)
		if err != nil {
			return nil, err
		}
		if mark.Revision == d.Mark.Revision {
			d.Mark = mark
			same = append(same, d)
		}
	}
	return same, nil
}

// MatchNotFetched counts a try after which something is still to be fetched for
// the match of the revision, and says when it is tried next: a minute later,
// then twice as long each time, an hour at most, and never given up. It answers
// how often it was tried.
func (s *Store) MatchNotFetched(ctx context.Context, itemID string, revision int32) (tries int, next time.Time, err error) {
	err = s.pool.QueryRow(ctx, `UPDATE `+matchesTable+` SET duetries = duetries + 1, duenext = now() +
			CASE WHEN duetries + 1 >= $3 THEN interval '1 hour'
				ELSE least(interval '1 hour', interval '1 minute' * power(2, duetries)) END
		WHERE item_id = $1 AND revision = $2 AND due IS NOT NULL RETURNING duetries, duenext`, itemID, revision, matchDueTries).
		Scan(&tries, &next)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil // fetched, or matched anew, meanwhile
	}
	return tries, next, err
}

// MatchStillFetched says that the match of the revision is being fetched still:
// no other server takes it for left meanwhile.
func (s *Store) MatchStillFetched(ctx context.Context, itemID string, revision int32) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+matchesTable+` SET duenext = now() + `+matchDueLease+`
		WHERE item_id = $1 AND revision = $2 AND due IS NOT NULL`, itemID, revision)
	return err
}

// ---- a series ----

// DropEpisodeList takes the list of episodes of the series' match away, in tx,
// which holds the series' row: it is due to be read then (DueEpisodeLists).
func (s *Store) DropEpisodeList(ctx context.Context, tx pgx.Tx, series string) error {
	if ok, err := episodeListsReady(ctx, tx); err != nil || !ok {
		return err
	}
	for _, table := range []string{listedEpisodesTable, episodeListsTable} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE series_id = $1`, series); err != nil {
			return err
		}
	}
	return nil
}

// ---- the name ----

// KeepWholeMatchName keeps, in tx, the name and year of a match that takes
// another's place as what the title is called apart from its files
// (KeepMatchName), and has it back from once no file names it: a year the match
// does not have is none, and a lock keeps no name of the old one.
func KeepWholeMatchName(ctx context.Context, tx pgx.Tx, itemID, title, sortTitle string, year *int) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+beforeFilesTable+` AS b (item_id, title, sorttitle, year)
		SELECT i.id, $2::text, $3::text, $4::int FROM com_nalet_katalog_items i
		WHERE i.id = $1 AND (i.type = 'series' AND NOT COALESCE(i.metadatalocked, false)
			OR EXISTS (SELECT 1 FROM `+beforeFilesTable+` h WHERE h.item_id = i.id))
		ON CONFLICT (item_id) DO UPDATE SET title = excluded.title, sorttitle = excluded.sorttitle, year = excluded.year`,
		itemID, title, sortTitle, year)
	return err
}

// ---- the file's own picture ----

// KeepFrame keeps in tx, which holds the title's row, the frame of its own file
// that stands in for a picture of the kind.
func KeepFrame(ctx context.Context, tx pgx.Tx, itemID, kind, contentType string, picture []byte) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+framesTable+` (item_id, kind, contenttype, bytes) VALUES ($1, $2, $3, $4)
		ON CONFLICT (item_id, kind) DO UPDATE SET contenttype = excluded.contenttype, bytes = excluded.bytes, takenat = now()`,
		itemID, kind, contentType, picture)
	return err
}

// PutPicture gives the title, in tx, which holds its row, the picture of the
// kind that came from url: its only one. A frame of its file that stood there is
// kept (FrameStandsIn).
func PutPicture(ctx context.Context, tx pgx.Tx, itemID, kind, contentType string, picture []byte, url string) error {
	if url != KeyframeMarker {
		// A frame from before migration 092 is kept nowhere else.
		if _, err := tx.Exec(ctx, `INSERT INTO `+framesTable+` (item_id, kind, contenttype, bytes)
			SELECT d.item_id, d.kind, d.contenttype, d.bytes FROM com_nalet_katalog_itemartworkdata d
			WHERE d.item_id = $1 AND d.kind = $2 AND d.bytes IS NOT NULL AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemartwork a
				WHERE a.item_id = $1 AND a.kind = $2 AND a.url = $3)
			ORDER BY d.id LIMIT 1 ON CONFLICT (item_id, kind) DO NOTHING`, itemID, kind, KeyframeMarker); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemartworkdata SET contenttype = $3, bytes = $4, fetchedat = now()
		WHERE item_id = $1 AND kind = $2`, itemID, kind, contentType, picture)
	if err == nil && tag.RowsAffected() == 0 {
		_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes, fetchedat)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, now())`, itemID, kind, contentType, picture)
	}
	if err != nil {
		return err
	}
	if url != KeyframeMarker {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = $2 AND url = $3`,
			itemID, kind, KeyframeMarker); err != nil {
			return err
		}
	}
	return LinkPicture(ctx, tx, itemID, kind, url)
}

// LinkPicture notes in tx where a picture of the kind of the title is.
func LinkPicture(ctx context.Context, tx pgx.Tx, itemID, kind, url string) error {
	_, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url)
		SELECT gen_random_uuid()::varchar, $1::varchar, $2::varchar, $3::varchar WHERE NOT EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemartwork WHERE item_id = $1 AND kind = $2 AND url = $3)`, itemID, kind, url)
	return err
}

// FrameStandsIn takes a match's pictures of the kinds from the titles, in tx,
// which holds their rows, and puts the frame of its own file there, where one
// has it.
func FrameStandsIn(ctx context.Context, tx pgx.Tx, itemIDs []string, kinds ...string) error {
	for _, sql := range []string{
		`DELETE FROM com_nalet_katalog_itemartwork WHERE item_id = ANY($1) AND kind = ANY($2::text[]) AND url <> $3`,
		`DELETE FROM com_nalet_katalog_itemartworkdata d WHERE d.item_id = ANY($1) AND d.kind = ANY($2::text[]) AND NOT EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemartwork a WHERE a.item_id = d.item_id AND a.kind = d.kind AND a.url = $3)`,
		`INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes, fetchedat)
			SELECT gen_random_uuid()::varchar, f.item_id, f.kind, COALESCE(f.contenttype, 'image/jpeg'), f.bytes, now()
			FROM ` + framesTable + ` f WHERE f.item_id = ANY($1) AND f.kind = ANY($2::text[]) AND NOT EXISTS (
				SELECT 1 FROM com_nalet_katalog_itemartworkdata d WHERE d.item_id = f.item_id AND d.kind = f.kind) AND $3::text <> ''`,
		`INSERT INTO com_nalet_katalog_itemartwork (id, item_id, kind, url)
			SELECT gen_random_uuid()::varchar, f.item_id, f.kind, $3::varchar FROM ` + framesTable + ` f
			WHERE f.item_id = ANY($1) AND f.kind = ANY($2::text[]) AND NOT EXISTS (
				SELECT 1 FROM com_nalet_katalog_itemartwork a WHERE a.item_id = f.item_id AND a.kind = f.kind AND a.url = $3::varchar)`,
	} {
		if _, err := tx.Exec(ctx, sql, itemIDs, kinds, KeyframeMarker); err != nil {
			return err
		}
	}
	return nil
}

// DropFrames forgets the frames of the title's file, in tx: it has another file.
// Without migration 092 there are none.
func DropFrames(ctx context.Context, tx pgx.Tx, itemID string) error {
	var kept bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, framesTable).Scan(&kept); err != nil || !kept {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM `+framesTable+` WHERE item_id = $1`, itemID)
	return err
}
