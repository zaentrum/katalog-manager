package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/model"
)

// What a match of a movie or a series was made by, and what speaks against it
// (migration 090, change K.C48). The database keeps a row's revision and id
// right (a trigger on the reference ids); the service adds what only it knows.
//
// The name a title was searched by came from a file. It stays in this table: no
// answer, error, log line, record or event holds it.
const matchesTable = "com_nalet_katalog_matches"

// Who a match is made by.
const (
	MatchedByAdmin      = "ADMIN"
	MatchedByAutomation = "AUTOMATION"
	MatchedByEnrichment = "ENRICHMENT"
)

func matchChecksReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND (SELECT count(*) = 3 FROM pg_trigger
		WHERE tgrelid = to_regclass('com_nalet_katalog_itemexternalids')
			AND tgname IN ('katalog_match_added', 'katalog_match_changed', 'katalog_match_gone'))`, matchesTable).Scan(&ok)
	return ok, err
}

// MatchChecksReady reports whether migration 090 is in place, remembered once
// it is.
func (s *Store) MatchChecksReady(ctx context.Context, q Querier) (bool, error) {
	if s.matches.Load() {
		return true, nil
	}
	ok, err := matchChecksReady(ctx, q)
	if ok {
		s.matches.Store(true)
	}
	return ok, err
}

func matchTableReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, matchesTable).Scan(&ok)
	return ok, err
}

// EnsureMatchChecks applies db/migrations/090_match_checks.sql,
// 090_match_checks_count.sql and 090_match_checks_rows.sql when they are
// missing, once 040, 071, 073 and 076 are there, giving way to the readers and
// writers of the titles in turns (applyLockedInTurns). Without them nothing is
// kept of a match, and the list of the matches to check is empty.
//
// The rows of the titles that have an id and none are made every time, as the
// service starts: the statement inserts nothing where nothing is missing, one
// server at a time, beside writes.
func (s *Store) EnsureMatchChecks(ctx context.Context) error {
	if err := s.applyMatchChecks(ctx); err != nil {
		return err
	}
	always := func(context.Context, querier) (bool, error) { return false, nil }
	return s.applyLockedInTurns(ctx, always, migrations.MatchCheckRows)
}

func (s *Store) applyMatchChecks(ctx context.Context) error {
	if ok, err := matchChecksReady(ctx, s.pool); err != nil || ok {
		return err
	}
	var sources bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, VersionsTable).Scan(&sources); err != nil {
		return err
	}
	handed, err := HandedOverReady(ctx, s.pool)
	if err != nil {
		return err
	}
	fields, err := titleFieldsReady(ctx, s.pool)
	if err != nil {
		return err
	}
	if !sources || !handed || !fields {
		return errors.New("migrations 040, 071, 073 and 076 come first, and one is missing")
	}
	// Two transactions: the one that makes the table locks the titles' table,
	// the one that fills it the ids' table. One for both would hold the first
	// while it waits for the second, and a writer of titles holds them the other
	// way round.
	if err := s.applyLockedInTurns(ctx, matchTableReady, migrations.MatchChecks); err != nil {
		return err
	}
	// The rows with the trigger, under its lock: no id of a title from before
	// is written between the two and counted as a match made now.
	return s.applyLockedInTurns(ctx, matchChecksReady, migrations.MatchCheckCount+migrations.MatchCheckRows)
}

// SearchedName is the name and the year a title is searched by as far as they
// are its file's side: nil for one that is not, or not known.
type SearchedName struct {
	Name *string
	Year *int32
	// YearByHand says that an admin set or emptied the title's year.
	YearByHand bool
}

// SearchedAs reads, through q, what the item is searched by from its file's
// side, the name and the year each for themselves: its own, where their source
// is the file's name; the ones from before its details file, where that gave
// what it holds and no match wrote the title before. What a match or an admin
// wrote is neither.
func (s *Store) SearchedAs(ctx context.Context, q Querier, itemID string) (SearchedName, error) {
	var out SearchedName
	t, err := titleFieldsOf(ctx, q, itemID, false)
	if err != nil || t == nil {
		return out, err
	}
	var before *string
	var beforeYear *int32
	if !t.matched {
		err := q.QueryRow(ctx, `SELECT title, year FROM `+beforeFilesTable+` WHERE item_id = $1`, itemID).
			Scan(&before, &beforeYear)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
	}
	switch t.source(details.Title) {
	case SourceFileName:
		out.Name = &t.title
	case SourceFiles:
		out.Name = before
	}
	switch t.source(details.Year) {
	case SourceManual:
		out.YearByHand = true
	case SourceFileName:
		out.Year = t.year
	case SourceFiles:
		out.Year = beforeYear
	}
	return out, nil
}

// NameSettled reports whether the name and year the item was searched by are
// kept, or settled as not known: a later match keeps them.
func (s *Store) NameSettled(ctx context.Context, itemID string) (settled bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT searched FROM `+matchesTable+` WHERE item_id = $1`, itemID).Scan(&settled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return settled, err
}

// MatchFacts is what the service knows of a match: the match's own length, of a
// movie, and year, what the title was searched by (nil: it was not read), and
// whether a name, searched with a year (nil: none), differs from the match's.
type MatchFacts struct {
	Minutes, Year *int
	Searched      *SearchedName
	Differs       func(name string, year *int32) bool
}

// KeepMatch adds to the item's match of the TMDB id what the service knows of
// it, and settles the name and year it was searched by where they are not yet.
// It holds the match's row alone. A title that has another id by now keeps
// nothing of it.
func (s *Store) KeepMatch(ctx context.Context, itemID, tmdbID string, m MatchFacts) error {
	return Again(func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return s.KeepMatchIn(ctx, tx, itemID, tmdbID, m) })
	})
}

// KeepMatchIn is KeepMatch in tx, which locks nothing after it.
func (s *Store) KeepMatchIn(ctx context.Context, tx pgx.Tx, itemID, tmdbID string, m MatchFacts) error {
	var settled bool
	var name *string
	var year *int32
	err := tx.QueryRow(ctx, `SELECT searched, searchname, searchyear FROM `+matchesTable+`
		WHERE item_id = $1 AND tmdbid = $2 FOR UPDATE`, itemID, tmdbID).Scan(&settled, &name, &year)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !settled && m.Searched != nil {
		settled, name, year = true, m.Searched.Name, m.Searched.Year
	}
	differs := name != nil && m.Differs(*name, year)
	_, err = tx.Exec(ctx, `UPDATE `+matchesTable+` SET matchminutes = $2, matchyear = $3, searchname = $4,
		searchyear = $5, searched = $6, namediffers = $7 WHERE item_id = $1`,
		itemID, m.Minutes, m.Year, name, year, settled, differs)
	return err
}

// SettleMatch leaves the item's match with no id where the title has none: what
// a call that matched it by hand left standing while it was under way.
//
// The row is held first and the ids are read after, in a statement of its own:
// a statement that waits for the row goes on with the ids as they were when it
// began, and would take away the match of an id committed meanwhile.
func (s *Store) SettleMatch(ctx context.Context, itemID string) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM `+matchesTable+` WHERE item_id = $1 FOR UPDATE`, itemID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE `+matchesTable+` SET tmdbid = NULL, matchminutes = NULL, matchyear = NULL,
			namediffers = false
			WHERE item_id = $1 AND tmdbid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = $1 AND e.source = 'tmdb')`, itemID)
		return err
	})
}

// ForgetSearched empties, in q, the name and year kept of the item's match,
// which were those of a file it has no more: they stay empty. It takes the
// match's row, so it is the last thing its transaction does.
func (s *Store) ForgetSearched(ctx context.Context, q Querier, itemID string) error {
	if ok, err := s.MatchChecksReady(ctx, q); err != nil || !ok {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE `+matchesTable+` SET searchname = NULL, searchyear = NULL, searched = true,
		namediffers = false WHERE item_id = $1`, itemID)
	return err
}

// MatchCheck is a title's match and what speaks against it.
type MatchCheck struct {
	ItemID   string
	Revision int32
	By       *string
	At       *time.Time
	// FileMinutes is the length of a movie's file, MatchMinutes the match's.
	FileMinutes, MatchMinutes, SearchedYear, MatchYear *int32
	// The signs: the length, the year and the name.
	Length, Year, Name bool
	// Viewers is how many people say that the title is the wrong one, since the
	// last answer to this match (wrongcounts.go).
	Viewers int32
	// Answer is an admin's to this match and this file (matchanswers.go).
	Answer *MatchAnswer
	// Seen is one digest of all an admin who looks at it decides by
	// (katalog_match_seen): another one once any of it is another. "" without
	// migration 094.
	Seen string
}

// matchChecksSQL is, in SQL, the entries of a WITH clause whose last, s, is each
// title's match with its signs: of the titles $1 alone when asked for some.
//
// The title's id is read from its ids, so that a row that lags behind says
// nothing. A movie's file is as long as its one file; without one, without its
// length, and where it has several, which may be parts or copies, as long as its
// package, but for a package made of a file the title has no more.
func matchChecksSQL(some bool) string {
	ofAsset, ofMatch := "", ""
	if some {
		ofAsset, ofMatch = ` WHERE a.item_id = ANY($1::text[])`, ` AND m.item_id = ANY($1::text[])`
	}
	const file = `a.isprimary = true AND COALESCE(a.kind, 'primary') = 'primary'`
	return `f AS (SELECT a.item_id,
			count(*) FILTER (WHERE ` + file + `) AS files,
			max(a.durationms) FILTER (WHERE ` + file + ` AND a.durationms > 0) AS file,
			max(a.durationms) FILTER (WHERE a.kind = 'packaged' AND a.durationms > 0) AS package,
			bool_or(a.sourceid IS NOT NULL AND EXISTS (SELECT 1 FROM ` + VersionsTable + ` v
					WHERE v.item_id = a.item_id AND v.state = 'complete' AND NOT a.sourceid = ANY(v.sourceids)))
				FILTER (WHERE ` + file + ` AND COALESCE(a.durationms, 0) <= 0) AS replaced
		FROM com_nalet_katalog_playbackassets a` + ofAsset + ` GROUP BY a.item_id),
	l AS (SELECT m.item_id, m.revision, m.matchedby, m.matchedat, m.matchyear, m.searchyear, m.namediffers,
			CASE WHEN lower(btrim(i.type)) = 'movie' THEN m.matchminutes END AS matchminutes,
			CASE WHEN lower(btrim(i.type)) <> 'movie' THEN NULL
				WHEN f.files = 1 AND f.file IS NOT NULL THEN f.file
				WHEN f.replaced THEN NULL ELSE f.package END AS ms
		FROM ` + matchesTable + ` m
		JOIN com_nalet_katalog_items i ON i.id = m.item_id
		LEFT JOIN f ON f.item_id = m.item_id
		WHERE m.tmdbid IS NOT NULL AND lower(btrim(i.type)) IN ('movie', 'series') AND EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemexternalids e
			WHERE e.item_id = m.item_id AND e.source = 'tmdb' AND btrim(e.externalid) = m.tmdbid)` + ofMatch + `),
	g AS (SELECT l.*,
			COALESCE(abs((ms + 500) / 1000 - matchminutes * 60) > 300
				AND abs((ms + 500) / 1000 - matchminutes * 60) * 10 > matchminutes * 60, false) AS bylength,
			COALESCE(abs(searchyear - matchyear) > 1, false) AS byyear
		FROM l),
	s AS (SELECT g.*, namediffers AND (matchedby IS DISTINCT FROM 'ADMIN' OR bylength OR byyear) AS byname FROM g)`
}

// matchCheckColumns are a MatchCheck's, of the rows of s.
const matchCheckColumns = `item_id, revision, matchedby, matchedat, ((ms + 30000) / 60000)::int, matchminutes, searchyear,
	matchyear, bylength, byyear, byname`

func (c *MatchCheck) columns() []any {
	return []any{&c.ItemID, &c.Revision, &c.By, &c.At, &c.FileMinutes, &c.MatchMinutes, &c.SearchedYear, &c.MatchYear,
		&c.Length, &c.Year, &c.Name}
}

// MatchChecksOf is the match of each of the items with what speaks against it,
// by its id: none for a title without a match, and none without migration 090. An
// episode's is its series', of which nothing is said here but which one it is:
// what speaks against that match is the series'. Each has its answer.
func (s *Store) MatchChecksOf(ctx context.Context, itemIDs []string) (map[string]*MatchCheck, error) {
	if ok, err := s.MatchChecksReady(ctx, s.pool); err != nil || !ok {
		return nil, err
	}
	answered, err := s.MatchAnswersReady(ctx)
	if err != nil {
		return nil, err
	}
	// First: what is shown is what was seen, or newer, and then refused as changed.
	seen := map[string]string{}
	if answered {
		if seen, err = matchesSeen(ctx, s.pool, itemIDs); err != nil {
			return nil, err
		}
	}
	rows, err := s.pool.Query(ctx, `WITH `+matchChecksSQL(true)+` SELECT `+matchCheckColumns+` FROM s`, itemIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*MatchCheck{}
	for rows.Next() {
		var c MatchCheck
		if err := rows.Scan(c.columns()...); err != nil {
			return nil, err
		}
		out[c.ItemID] = &c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !answered {
		return out, nil
	}
	if rows, err = s.pool.Query(ctx, `SELECT i.id, m.revision, m.matchedby, m.matchedat FROM com_nalet_katalog_items i
			JOIN com_nalet_katalog_items p ON p.id = i.parent_id LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
			JOIN `+matchesTable+` m ON m.item_id = CASE WHEN lower(btrim(p.type)) = 'series' THEN p.id
				WHEN lower(btrim(g.type)) = 'series' THEN g.id END
		WHERE i.id = ANY($1::text[]) AND lower(btrim(i.type)) = 'episode' AND m.tmdbid IS NOT NULL AND EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemexternalids e
			WHERE e.item_id = m.item_id AND e.source = 'tmdb' AND btrim(e.externalid) = m.tmdbid)`, itemIDs); err != nil {
		return nil, err
	}
	var of MatchCheck
	if _, err := pgx.ForEachRow(rows, []any{&of.ItemID, &of.Revision, &of.By, &of.At}, func() error {
		c := of
		out[c.ItemID] = &c
		return nil
	}); err != nil {
		return nil, err
	}
	answers, err := MatchAnswersOf(ctx, s.pool, itemIDs)
	if err != nil {
		return nil, err
	}
	for id, a := range answers {
		if c := out[id]; c != nil {
			c.Answer = &a
		}
	}
	viewers, err := s.viewersOf(ctx, s.pool, itemIDs)
	for id, c := range out {
		c.Seen, c.Viewers = seen[id], viewers[id]
	}
	return out, err
}

// matchesSeen are, through q, the MatchCheck.Seen of the titles, by the title. It
// needs migration 094.
func matchesSeen(ctx context.Context, q Querier, itemIDs []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT i.id, katalog_match_seen(i.id) FROM com_nalet_katalog_items i WHERE i.id = ANY($1::text[])`, itemIDs)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var id, seen string
	_, err = pgx.ForEachRow(rows, []any{&id, &seen}, func() error {
		out[id] = seen
		return nil
	})
	return out, err
}

// MatchCheckPage is a page of the matches to check: its titles, each with its
// check, how many there are in all, and the cursor of the next page, nil on the
// last.
type MatchCheckPage struct {
	Rows       []MatchCheckRow
	Total      int32
	NextCursor *string
}

// MatchCheckRow is a title to check.
type MatchCheckRow struct {
	Item  *model.ItemRow
	Check MatchCheck
}

// matchCursor is where a page of the matches to check ended: how many people said
// it of the last title, left out for nobody, as in a cursor from before they were
// counted, how much spoke against it, when its match was made, "" for no time, and
// its id.
type matchCursor struct {
	List    string `json:"l"`
	V       int    `json:"v"`
	Viewers int32  `json:"w,omitempty"`
	Lines   int    `json:"n"`
	At      string `json:"a,omitempty"`
	ID      string `json:"i"`
}

const matchCursorList = "matchChecks"

// String is the cursor as a page answers it.
func (c matchCursor) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func matchCursorOf(cursor string) (matchCursor, error) {
	var c matchCursor
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	ok := err == nil && json.Unmarshal(b, &c) == nil && c.List == matchCursorList && c.V == 1 &&
		c.Viewers >= 0 && c.Lines >= 0 && c.Lines <= 3 && (c.Lines > 0 || c.Viewers > 0) && c.ID != "" && !strings.ContainsRune(c.ID, 0)
	if ok && c.At != "" {
		// Only as it is written: the database reads other times than we do.
		at, err := time.Parse(time.RFC3339Nano, c.At)
		ok = err == nil && at.Year() >= 1 && at.UTC().Format(time.RFC3339Nano) == c.At
	}
	// And the whole of it as it is written.
	if !ok || c.String() != cursor {
		return c, &TitleRefused{Code: titleBadCursor,
			Reason: "after is no cursor of the list of matches to check: pass the nextCursor of a page"}
	}
	return c, nil
}

// MatchChecks is a page of the titles to check: those something speaks against,
// without those whose match an admin answered with this file, and every one people
// say is the wrong one since its last answer, an episode too. Those the most
// people say it of come first, then those with the most that speaks against them,
// then the match made last, those without a time at the end, then by id: at most
// first (1 to 200, else 50) after the cursor after ("" for the first page), and how
// many there are in all, counted in the same view.
func (s *Store) MatchChecks(ctx context.Context, first int32, after string) (MatchCheckPage, error) {
	var out MatchCheckPage
	past, args := "", []any{}
	if after != "" {
		c, err := matchCursorOf(after)
		if err != nil {
			return out, err
		}
		at := c.At
		if at == "" {
			at = "-infinity"
		}
		past = ` WHERE viewers < $4 OR viewers = $4 AND (lines < $1 OR lines = $1 AND (made < $2::text::timestamptz
			OR made = $2::text::timestamptz AND item_id > $3))`
		args = []any{c.Lines, at, c.ID, c.Viewers}
	}
	n := int(first)
	if n <= 0 || n > titlePageMax {
		n = titlePageDefault
	}
	if ok, err := s.MatchChecksReady(ctx, s.pool); err != nil || !ok {
		return out, err
	}
	// One that was answered is listed no more, while the answer says something.
	unanswered := ""
	answered, err := s.MatchAnswersReady(ctx)
	if err != nil {
		return out, err
	} else if answered {
		unanswered = ` AND NOT EXISTS (SELECT 1 FROM ` + answeredSQL + ` WHERE a.item_id = s.item_id)`
	}
	counted, err := s.WrongCountsReady(ctx)
	if err != nil {
		return out, err
	}
	// The titles people say it of, and of an episode the match that is its series'.
	viewers := `v AS (SELECT NULL::text AS item_id, 0 AS viewers WHERE false)`
	if counted {
		viewers = viewersSQL(false)
	}
	const columns = `item_id, revision, matchedby, matchedat, ms, matchminutes, searchyear, matchyear, bylength, byyear, byname, viewers`

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := noJIT(ctx, tx); err != nil {
		return out, err
	}
	with := `WITH ` + matchChecksSQL(false) + `, ` + viewers + `,
		a AS (SELECT ` + columns + ` FROM (SELECT s.*, COALESCE(v.viewers, 0) AS viewers FROM s LEFT JOIN v ON v.item_id = s.item_id) s
			WHERE viewers > 0 OR (bylength OR byyear OR byname)` + unanswered + `
			UNION ALL
			SELECT i.id, m.revision, m.matchedby, m.matchedat, NULL, NULL, NULL, NULL, false, false, false, v.viewers
			FROM v JOIN com_nalet_katalog_items i ON i.id = v.item_id AND lower(btrim(i.type)) = 'episode'
			JOIN com_nalet_katalog_items p ON p.id = i.parent_id LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
			JOIN ` + matchesTable + ` m ON m.item_id = CASE WHEN lower(btrim(p.type)) = 'series' THEN p.id
				WHEN lower(btrim(g.type)) = 'series' THEN g.id END
			WHERE m.tmdbid IS NOT NULL AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e
				WHERE e.item_id = m.item_id AND e.source = 'tmdb' AND btrim(e.externalid) = m.tmdbid)),
		c AS (SELECT a.*, bylength::int + byyear::int + byname::int AS lines,
				COALESCE(matchedat, '-infinity') AS made, count(*) OVER () AS total FROM a)`
	// One more than the page, to know whether another follows.
	rows, err := tx.Query(ctx, with+`, p AS (SELECT * FROM c`+past+fmt.Sprintf(`
			ORDER BY viewers DESC, lines DESC, made DESC, item_id LIMIT %d)
		SELECT `, n+1)+matchCheckColumns+`, viewers, lines, total, i.id, i.createdat, i.createdby, i.modifiedat, i.modifiedby,
			i.type, i.title, i.sorttitle, i.year, i.description, i.rating, i.durationms, i.parent_id, i.seasonnumber,
			i.episodenumber, i.tagline
		FROM p JOIN com_nalet_katalog_items i ON i.id = p.item_id
		ORDER BY viewers DESC, lines DESC, made DESC, item_id`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var total int64
	lines, lastLines := 0, 0
	for rows.Next() {
		var c MatchCheck
		var r model.ItemRow
		if err := rows.Scan(append(c.columns(), &c.Viewers, &lines, &total, &r.ID, &r.CreatedAt, &r.CreatedBy, &r.ModifiedAt,
			&r.ModifiedBy, &r.Type, &r.Title, &r.SortTitle, &r.Year, &r.Description, &r.Rating, &r.DurationMs,
			&r.ParentID, &r.SeasonNumber, &r.EpisodeNumber, &r.Tagline)...); err != nil {
			return out, err
		}
		if len(out.Rows) == n {
			last := out.Rows[n-1].Check
			cur := matchCursor{List: matchCursorList, V: 1, Viewers: last.Viewers, Lines: lastLines, ID: last.ItemID}
			if last.At != nil {
				cur.At = last.At.UTC().Format(time.RFC3339Nano)
			}
			next := cur.String()
			out.NextCursor = &next
			break
		}
		lastLines = lines
		out.Rows = append(out.Rows, MatchCheckRow{Item: &r, Check: c})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	// A page past the last title has no row to say how many there are.
	if len(out.Rows) == 0 && after != "" {
		if err := tx.QueryRow(ctx, with+` SELECT count(*) FROM c`).Scan(&total); err != nil {
			return out, err
		}
	}
	out.Total = int32(total)
	if !answered {
		return out, nil
	}
	ids := make([]string, len(out.Rows))
	for i, r := range out.Rows {
		ids[i] = r.Check.ItemID
	}
	seen, err := matchesSeen(ctx, tx, ids) // in the same view
	if err != nil {
		return out, err
	}
	// Only one people say it of again was answered already.
	answers, err := MatchAnswersOf(ctx, tx, ids)
	for i := range out.Rows {
		c := &out.Rows[i].Check
		c.Seen = seen[ids[i]]
		if a, ok := answers[ids[i]]; ok {
			c.Answer = &a
		}
	}
	return out, err
}
