package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// What an admin says of a title's match and of its file (migration 094, change
// K.C50): that the match is right, that the file is a part of the movie or the
// episode, or, with a new match or as the title goes, that the file is another
// one. An answer is of one match and one file: whoever reads it compares both,
// and nobody takes one away that says nothing any more.
//
// Who acts on a match says what they saw (MatchCheck.Seen): the match, its answer,
// whether the title is described by hand, and its files. It is compared right
// before the first write, by who holds, in this order: the title's row (the
// series' before its episode's, but for a removal, which has the episode's long
// before), the match's id rows, the match's row (HoldMatch). The revision is raised
// under the last of them alone, whoever raises it.

const matchAnswersTable = "com_nalet_katalog_matchanswers"

// What an admin answers to a match.
const (
	AnswerRight = "RIGHT"
	AnswerPart  = "PART"
)

// What a file is that is not what it was taken for: the outcomes of the fact
// catalog.file.wrong.
const (
	FileIsOther = "other"
	FileIsPart  = "part"
)

func matchAnswersReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND to_regprocedure('katalog_item_files(text)') IS NOT NULL
		AND to_regprocedure('katalog_same_files(jsonb, jsonb)') IS NOT NULL
		AND to_regprocedure('katalog_match_seen(text)') IS NOT NULL`, matchAnswersTable).Scan(&ok)
	return ok, err
}

// MatchAnswersReady reports whether migration 094 is in place, remembered once it
// is.
func (s *Store) MatchAnswersReady(ctx context.Context) (bool, error) {
	if s.answers.Load() {
		return true, nil
	}
	ok, err := matchAnswersReady(ctx, s.pool)
	if ok {
		s.answers.Store(true)
	}
	return ok, err
}

// EnsureMatchAnswers applies db/migrations/094_match_answers.sql when it is
// missing, once 040 and 093 are there, giving way to who reads and writes the
// titles (applyLockedInTurns).
func (s *Store) EnsureMatchAnswers(ctx context.Context) error {
	if ok, err := matchAnswersReady(ctx, s.pool); err != nil || ok {
		return err
	}
	if ok, err := describedReady(ctx, s.pool); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 093 comes first, and is missing")
	}
	return s.applyLockedInTurns(ctx, matchAnswersReady, migrations.MatchAnswers)
}

// ---- what is refused ----

// MatchRefused is what is asked of a title's match refused, nothing changed. Code
// is its GraphQL code.
type MatchRefused struct {
	Status       int
	Code, Reason string
}

func (e *MatchRefused) Error() string { return e.Reason }

// Extensions are the GraphQL error's extensions.
func (e *MatchRefused) Extensions() map[string]any { return map[string]any{"code": e.Code} }

func matchRefused(status int, code, format string, args ...any) *MatchRefused {
	return &MatchRefused{Status: status, Code: code, Reason: fmt.Sprintf(format, args...)}
}

// SameMatch refuses a match by hand that says the file is another movie than the
// one it is matched to.
func SameMatch(itemID string) error {
	return matchRefused(http.StatusConflict, "SAME_MATCH",
		"%s is matched to this one already: its file can't be another one and this one. Nothing was changed.", itemID)
}

// NotForSeries refuses what is said of a file of a title that has none of its own.
func NotForSeries(itemID string) error {
	return matchRefused(http.StatusBadRequest, "NOT_FOR_SERIES",
		"%s is a series or a season and has no file of its own: say it of the episode. Nothing was changed.", itemID)
}

// MatchAsk is what a caller says of a title's match as they change or remove the
// title.
type MatchAsk struct {
	// Seen is what the caller saw (MatchCheck.Seen); nil: it is not looked at.
	Seen *string
	// FileWrong says that the title's file is another one than the match.
	FileWrong bool
}

// None reports whether nothing is said.
func (a MatchAsk) None() bool { return a.Seen == nil && !a.FileWrong }

// ---- a title's match ----

// HeldMatch is what a title is matched to: its own match, or of an episode and a
// season its series'.
type HeldMatch struct {
	ItemID, Type string
	// Owner is whose match it is, "" for an episode of no series.
	Owner           string
	Revision        int32
	Matched         bool
	Season, Episode *int32
	// Seen is the title's as MatchCheck has it.
	Seen string
	ids  map[string]string
	// files are the originals Seen is of (katalog_item_files); hasFile is whether
	// there is an original or a package.
	files   []byte
	hasFile bool
}

const heldTitleSQL = `SELECT lower(btrim(i.type)), i.seasonnumber, i.episodenumber, COALESCE(CASE lower(btrim(i.type))
			WHEN 'episode' THEN CASE WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END
			WHEN 'season' THEN CASE WHEN lower(btrim(p.type)) = 'series' THEN p.id END
			ELSE i.id END, '')
		FROM com_nalet_katalog_items i LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id WHERE i.id = $1`

// ReadMatch reads, through q, what the title is matched to; ok is false for no
// title.
func ReadMatch(ctx context.Context, q Querier, itemID string) (h HeldMatch, ok bool, err error) {
	h.ItemID = itemID
	err = q.QueryRow(ctx, heldTitleSQL, itemID).Scan(&h.Type, &h.Season, &h.Episode, &h.Owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	if err != nil {
		return h, false, err
	}
	// In one statement: an answer is kept with the files that Seen is of.
	err = q.QueryRow(ctx, `SELECT COALESCE(katalog_match_seen($1::text), ''), katalog_item_files($1::text), EXISTS (
			SELECT 1 FROM com_nalet_katalog_items i JOIN com_nalet_katalog_playbackassets a ON a.item_id = COALESCE(to_jsonb(i)->>'coveredby', i.id)
			WHERE i.id = $1::text AND COALESCE(a.kind, 'primary') IN ('primary', 'packaged'))`, itemID).Scan(&h.Seen, &h.files, &h.hasFile)
	if err != nil || h.Owner == "" {
		return h, err == nil, err
	}
	// The ids its match is known by. One of a match from before migration 092
	// keeps none: the title's are its, while it has that match.
	var ids []byte
	err = q.QueryRow(ctx, `SELECT m.revision, m.tmdbid IS NOT NULL AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = m.item_id AND e.source = 'tmdb' AND btrim(e.externalid) = m.tmdbid),
			COALESCE(m.ids, CASE WHEN katalog_match_ids(m.item_id)->>'tmdb' = m.tmdbid THEN katalog_match_ids(m.item_id) END,
				jsonb_build_object('tmdb', m.tmdbid))
		FROM `+matchesTable+` m WHERE m.item_id = $1`, h.Owner).Scan(&h.Revision, &h.Matched, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, true, nil
	}
	if err == nil && h.Matched {
		err = json.Unmarshal(ids, &h.ids)
	}
	return h, true, err
}

// HoldSeries holds in tx the row of the series whose match is the episode's or the
// season's itemID: before that one's own, as whoever matches the series does. Of
// any other title it holds nothing.
func HoldSeries(ctx context.Context, tx pgx.Tx, itemID string) error {
	h, ok, err := ReadMatch(ctx, tx, itemID)
	if err != nil || !ok || h.Owner == "" || h.Owner == itemID {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, h.Owner)
	return err
}

// HoldMatch is ReadMatch in tx, which holds the title's row, and its series'
// (HoldSeries): the match stays what it is until tx ends.
func HoldMatch(ctx context.Context, tx pgx.Tx, itemID string) (HeldMatch, error) {
	h, ok, err := ReadMatch(ctx, tx, itemID)
	if err != nil || !ok || h.Owner == "" {
		return h, err
	}
	if h.Owner != itemID {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, h.Owner); err != nil {
			return h, err
		}
	}
	for _, sql := range []string{
		`SELECT 1 FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 ORDER BY id FOR UPDATE`,
		`SELECT 1 FROM ` + matchesTable + ` WHERE item_id = $1 FOR UPDATE`,
	} {
		if _, err := tx.Exec(ctx, sql, h.Owner); err != nil {
			return h, err
		}
	}
	// Read once all is held: what was committed meanwhile is seen.
	h, _, err = ReadMatch(ctx, tx, itemID)
	return h, err
}

// Refuses is why what is said of the match is refused, nil where it is not: the
// title is no longer what was seen, or it has no file of its own, no match that
// could be missing or no file that could be wrong.
func (h HeldMatch) Refuses(a MatchAsk) error {
	if a.FileWrong && (h.Type == "series" || h.Type == "season") {
		return NotForSeries(h.ItemID)
	}
	if a.FileWrong && a.Seen == nil && h.missing() != nil {
		return matchRefused(http.StatusBadRequest, "SEEN_NEEDED",
			"fileWrong needs seen, the one of the match you saw (matchCheck.seen). Nothing was changed.")
	}
	if a.Seen != nil && *a.Seen != h.Seen {
		return matchRefused(http.StatusConflict, "MATCH_CHANGED",
			"%s changed since you looked: its match, the answer to it or its file is another one now. Nothing was changed.", h.ItemID)
	}
	if a.FileWrong && h.missing() == nil {
		return h.notMatched()
	}
	if a.FileWrong && !h.hasFile {
		return h.noFile()
	}
	return nil
}

func (h HeldMatch) noFile() error {
	return matchRefused(http.StatusConflict, "NO_FILE",
		"%s has no file that could be another one or a part. Nothing was changed.", h.ItemID)
}

func (h HeldMatch) notMatched() error {
	return matchRefused(http.StatusConflict, "NOT_MATCHED",
		"%s has no match, or is an episode without its numbers: there is nothing to answer to. Nothing was changed.", h.ItemID)
}

// Is reports whether the match is the one of the ids, "" for one there is not.
func (h HeldMatch) Is(tmdbID, imdbID string) bool {
	if !h.Matched {
		return false
	}
	if tmdbID != "" {
		return h.ids["tmdb"] == tmdbID
	}
	return imdbID != "" && h.ids["imdb"] == imdbID
}

// missing are the ids of what is no longer had where the title's file is not it:
// the movie's, or the series' with the episode's numbers. nil where nothing can be
// named.
func (h HeldMatch) missing() map[string]any {
	if !h.Matched || len(h.ids) == 0 {
		return nil
	}
	out := map[string]any{}
	for source, id := range h.ids {
		out[source] = id
	}
	switch h.Type {
	case "movie":
	case "episode":
		if h.Season == nil || h.Episode == nil {
			return nil
		}
		out["seasonNumber"], out["episodeNumber"] = *h.Season, *h.Episode
	default:
		return nil
	}
	return out
}

// ---- the fact ----

// TellFileWrong writes in tx the fact that the title's file is not what h says it
// was matched to (catalog.file.wrong): h as it was before tx changed it, sourceID
// the file's, "" where none is known, kept whether the title stays. One that can't
// be written is tx's error. A title of which nothing can be named tells nothing.
func TellFileWrong(ctx context.Context, tx pgx.Tx, h HeldMatch, outcome, sourceID string, kept bool) error {
	missing := h.missing()
	if missing == nil {
		return nil
	}
	said := map[string]any{"outcome": outcome, "missing": missing, "kept": kept, "by": "admin"}
	if sourceID != "" {
		said["sourceId"] = sourceID
	}
	raw, err := json.Marshal(said)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT fact_write('catalog.file.wrong', $1, NULL, $2::text::jsonb)`, h.ItemID, string(raw)); err != nil {
		return fmt.Errorf("that the file of %s is another one could not be told: %w", h.ItemID, err)
	}
	return nil
}

// Source is the id of the title's file: "" where the catalog knows none, and where
// the title has several.
func (h HeldMatch) Source() (string, error) {
	var files []struct{ Source string }
	if err := json.Unmarshal(h.files, &files); err != nil || len(files) != 1 {
		return "", err
	}
	return files[0].Source, nil
}

// CoveredBy are, through q, the other episodes the title's file is of too, by
// their ids.
func CoveredBy(ctx context.Context, q Querier, itemID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT i.id FROM com_nalet_katalog_items i WHERE to_jsonb(i)->>'coveredby' = $1 ORDER BY i.id`, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ---- the answers ----

// MatchAnswer is an admin's answer to a title's match, and when they gave it.
type MatchAnswer struct {
	Answer string
	At     time.Time
}

// answeredSQL is, in SQL, the answers that say something still, as a row a of
// each title's; it has the title i, and m the match it was given to.
const answeredSQL = matchAnswersTable + ` a JOIN com_nalet_katalog_items i ON i.id = a.item_id
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		JOIN ` + matchesTable + ` m ON m.item_id = a.owner AND m.revision = a.revision AND m.tmdbid IS NOT NULL
			AND a.owner = CASE WHEN lower(btrim(i.type)) <> 'episode' THEN i.id WHEN lower(btrim(p.type)) = 'series' THEN p.id
				WHEN lower(btrim(g.type)) = 'series' THEN g.id END
			AND (lower(btrim(i.type)) <> 'episode' OR (a.season, a.episode) IS NOT DISTINCT FROM (i.seasonnumber, i.episodenumber))
			AND katalog_same_files(a.files, katalog_item_files(a.item_id))`

// MatchAnswersOf are, through q, the answers of the titles that say something
// still, by the title. It needs migration 094.
func MatchAnswersOf(ctx context.Context, q Querier, itemIDs []string) (map[string]MatchAnswer, error) {
	rows, err := q.Query(ctx, `SELECT a.item_id, a.answer, a.answeredat FROM `+answeredSQL+` WHERE a.item_id = ANY($1::text[])`, itemIDs)
	if err != nil {
		return nil, err
	}
	out := map[string]MatchAnswer{}
	var id string
	var a MatchAnswer
	_, err = pgx.ForEachRow(rows, []any{&id, &a.Answer, &a.At}, func() error {
		out[id] = a
		return nil
	})
	return out, err
}

// AnswerMatch keeps an admin's answer to the match of the title that they saw
// (MatchCheck.Seen): AnswerRight, or AnswerPart, which also tells that what the
// file is a part of is missing. The same answer to the same match and file changes
// nothing, but its time where people say since that the title is the wrong one
// (wrongcounts.go): each answer is later than the one before. What is refused is a
// MatchRefused, and one the database gives up as a deadlock three times ErrBusy,
// nothing changed.
func (s *Store) AnswerMatch(ctx context.Context, itemID, seen, answer string) error {
	if answer != AnswerRight && answer != AnswerPart {
		return fmt.Errorf("no answer to a match: %q", answer)
	}
	if ok, err := s.MatchAnswersReady(ctx); err != nil {
		return err
	} else if !ok {
		return errors.New("migration 094 (the answers to the matches) is not applied")
	}
	return Again(func() error {
		return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			return s.answerIn(ctx, tx, itemID, seen, answer)
		})
	})
}

func (s *Store) answerIn(ctx context.Context, tx pgx.Tx, itemID, seen, answer string) error {
	h, ok, err := ReadMatch(ctx, tx, itemID)
	if err != nil {
		return err
	}
	if ok {
		// A series before its episode, as whoever matches it.
		_, err = tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = ANY($1)
			ORDER BY CASE lower(btrim(type)) WHEN 'season' THEN 1 WHEN 'episode' THEN 2 ELSE 0 END, id FOR NO KEY UPDATE`,
			[]string{h.Owner, itemID})
		if err == nil {
			h, ok, err = ReadMatch(ctx, tx, itemID)
		}
		if err != nil {
			return err
		}
	}
	if !ok {
		return matchRefused(http.StatusNotFound, "NOT_FOUND", "there is no item %s", itemID)
	}
	if answer == AnswerPart && (h.Type == "series" || h.Type == "season") {
		return NotForSeries(itemID)
	}
	if h, err = HoldMatch(ctx, tx, itemID); err != nil {
		return err
	}
	if err := h.Refuses(MatchAsk{Seen: &seen}); err != nil {
		return err
	}
	// RIGHT names nothing that is missing: a series and an episode without its
	// numbers take it too.
	if h.missing() == nil && !(answer == AnswerRight && h.Matched && (h.Type == "series" || h.Type == "episode")) {
		return h.notMatched()
	}
	if answer == AnswerPart && !h.hasFile {
		return h.noFile()
	}
	before, err := MatchAnswersOf(ctx, tx, []string{itemID})
	if err != nil {
		return err
	}
	if before[itemID].Answer == answer {
		// Said again since: the same answer is one to those who said it, and what it
		// tells was told.
		viewers, err := s.viewersOf(ctx, tx, []string{itemID})
		if err != nil || viewers[itemID] == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE `+matchAnswersTable+` SET answeredat = GREATEST(statement_timestamp(), answeredat + interval '1 microsecond')
			WHERE item_id = $1`, itemID)
		return err
	}
	season, episode := h.Season, h.Episode
	if h.Type != "episode" {
		season, episode = nil, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+matchAnswersTable+` AS a (item_id, answer, answeredat, owner, season, episode, revision, files)
		VALUES ($1::varchar, $2, statement_timestamp(), $3, $4, $5, $6, $7::text::jsonb)
		ON CONFLICT (item_id) DO UPDATE SET answer = excluded.answer,
			answeredat = GREATEST(excluded.answeredat, a.answeredat + interval '1 microsecond'), owner = excluded.owner,
			season = excluded.season, episode = excluded.episode, revision = excluded.revision, files = excluded.files`,
		itemID, answer, h.Owner, season, episode, h.Revision, string(h.files)); err != nil {
		return err
	}
	if answer != AnswerPart {
		return nil
	}
	source, err := h.Source()
	if err != nil {
		return err
	}
	return TellFileWrong(ctx, tx, h, FileIsPart, source, true)
}
