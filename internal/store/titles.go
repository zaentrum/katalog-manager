package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/model"
)

// The list of the catalog's titles: filtered, counted, sorted and read a page
// at a time after a cursor (GraphQL titles), or whole, row by row
// (GET /api/manage/titles.csv). Both are one WHERE and one ORDER BY over
// com_nalet_katalog_items i, so that the CSV holds what the pages show.

// The orders of the list.
const (
	TitlesByAdded        = "ADDED"         // when the catalog first listed it
	TitlesByTitle        = "TITLE"         // its sort title, else its title
	TitlesByYear         = "YEAR"          // its year
	TitlesByOriginalSize = "ORIGINAL_SIZE" // Item.originalBytes
	TitlesByPackageSize  = "PACKAGE_SIZE"  // Item.packageBytes
)

// A title's match. A movie and a series have one, an episode its series'.
const (
	MatchMatched    = "MATCHED"     // it has the metadata service's id
	MatchNotMatched = "NOT_MATCHED" // it has none
	MatchByHand     = "BY_HAND"     // an admin describes it by hand (described.go)
)

// The number of titles of a page: what is asked, 1 to 200, else 50.
const (
	titlePageDefault = 50
	titlePageMax     = 200
)

// TitleCollation is the collation the list orders titles by and folds their
// case with for a search: ICU's root order, the same whatever the database's
// own locale, in which "Über" stands beside "U" and not after "Z". It is
// deterministic, so two titles are equal only when they are byte for byte.
const TitleCollation = `pg_catalog."und-x-icu"`

// TitleFilter picks titles of the list. A field left empty picks all. The
// cursor holds the filter it was made for (its JSON): a field added here has
// to be omitted when empty, or every cursor made before is refused.
type TitleFilter struct {
	// Search is held by the title, the sort title or the original title,
	// whatever the case.
	Search string `json:"q,omitempty"`
	Type   string `json:"t,omitempty"`
	Genre  string `json:"g,omitempty"` // a genre's name
	Year   *int32 `json:"y,omitempty"`
	// HasOriginal as ItemFilter's: of the items that may have a file.
	HasOriginal *bool  `json:"o,omitempty"`
	Library     string `json:"l,omitempty"` // a library's id
	Match       string `json:"m,omitempty"` // MatchMatched, …
	// Missing as ItemFilter's: the titles whose own file is gone
	// (missingFilter), or all but those. With ViewSeries: the series with an
	// episode whose file is gone, or those with none.
	Missing *bool `json:"f,omitempty"`
	// View is one of the console's views (ViewMovies, …), "" every item. It
	// narrows together with Type.
	View string `json:"w,omitempty"`
	// Gaps picks series by their missing episodes (GapsSome, GapsNone,
	// GapsUnknown). With ViewSeries alone.
	Gaps string `json:"gp,omitempty"`
	// Check picks titles by the last check of their files: CheckFailed, those
	// with a failed check of a version or of an original that is kept.
	Check string `json:"ck,omitempty"`
}

// CheckFailed picks the titles of which the last check of a file failed.
const CheckFailed = "FAILED"

// failedTitles are the titles with a failed check: of a complete version, or of
// an original that is kept.
const failedTitles = `SELECT item_id FROM com_nalet_katalog_itemversions WHERE state = 'complete' AND failedat IS NOT NULL
	UNION ALL SELECT item_id FROM com_nalet_katalog_itemsources
	WHERE state IN ('present', 'superseded', 'retiring') AND failedat IS NOT NULL`

// TitleOrder is the list's order. Sort "" is TitlesByAdded. Without
// Descending the newest, the largest and A come first.
type TitleOrder struct {
	Sort       string
	Descending *bool
}

// TitleRefused is a filter, an order or a cursor the list does not take, with
// why, in a sentence. Code is its GraphQL code: titleBadCursor for a cursor,
// none for the others.
type TitleRefused struct{ Code, Reason string }

func (e *TitleRefused) Error() string { return e.Reason }

// Extensions are the GraphQL error's extensions: its code, where it has one.
func (e *TitleRefused) Extensions() map[string]any {
	if e.Code == "" {
		return nil
	}
	return map[string]any{"code": e.Code}
}

// titleBadCursor is the code of a cursor the list does not take.
const titleBadCursor = "BAD_CURSOR"

func refusedTitles(format string, args ...any) error {
	return &TitleRefused{Reason: fmt.Sprintf(format, args...)}
}

func refusedCursor(reason string) error {
	return &TitleRefused{Code: titleBadCursor, Reason: reason}
}

// searchForm is the SQL of the text expr as a search compares it: lowercase
// whatever the database's locale, and one sigma, since a capital sigma becomes
// another one at the end of a word than inside it.
func searchForm(expr string) string {
	return "translate(lower(" + expr + " COLLATE " + TitleCollation + "), 'ς', 'σ')"
}

// titleSearchColumns are what a search reads; with migration 076 the original
// title joins them.
var titleSearchColumns = []string{"title", "sorttitle"}

// titleSortKey is what a sort orders by: its SQL over the item i, the type a
// cursor's value of it is read as, and what stands for a title without a
// value when the order ascends and when it descends, so that it comes last
// either way ("" for a key that every title has). summed is a key read from
// other tables, which a query works out once a title, however often it
// compares it; a key of a series' number is read from with, a query's WITH
// entry, joined by join.
type titleSortKey struct {
	expr, typ, last, lastDescending string
	summed                          bool
	with, join                      string
}

// titleKey is the SQL a title is ordered by: its sort title, else its title,
// in TitleCollation. idx_items_title_order (migration 067) indexes it as it
// is written here.
const titleKey = `(COALESCE(NULLIF(i.sorttitle, ''), i.title) COLLATE ` + TitleCollation + `)`

// titleSortKeyOf is the key of the sort; sources says whether the catalog
// keeps sources (migration 040).
func titleSortKeyOf(sort string, sources bool) (titleSortKey, bool) {
	size := func(of string) titleSortKey {
		// -1 is below every size.
		return titleSortKey{expr: "CASE WHEN " + mayHaveFile("i") + " THEN " + of + " END", typ: "bigint",
			last: "'9223372036854775807'::bigint", lastDescending: "'-1'::bigint", summed: true}
	}
	switch sort {
	case TitlesByAdded:
		return titleSortKey{expr: "i.createdat", typ: "timestamp", last: "'infinity'::timestamp",
			lastDescending: "'-infinity'::timestamp"}, true
	case TitlesByTitle:
		return titleSortKey{expr: titleKey, typ: "text"}, true
	case TitlesByYear:
		return titleSortKey{expr: "i.year", typ: "integer", last: "'2147483647'::integer",
			lastDescending: "'-2147483648'::integer"}, true
	case TitlesByOriginalSize:
		return size(originalBytesOf("i.id", sources)), true
	case TitlesByPackageSize:
		return size(packageBytesOf("i.id")), true
	}
	return titleSortKey{}, false
}

// The match of the item i is that of the title matchOwner names: its own for
// a movie and a series, its series' for an episode; null for anything else,
// and for an episode of no series. titleMatchJoins joins the episode's parent
// (mp) and that one's (mg), which matchOwner reads.
const (
	titleMatchJoins = ` LEFT JOIN com_nalet_katalog_items mp ON mp.id = i.parent_id AND i.type = 'episode'
		LEFT JOIN com_nalet_katalog_items mg ON mg.id = mp.parent_id`
	matchOwner = `(CASE i.type WHEN 'movie' THEN i.id WHEN 'series' THEN i.id WHEN 'episode' THEN
		CASE WHEN mp.type = 'series' THEN mp.id WHEN mp.type = 'season' AND mg.type = 'series' THEN mg.id END END)`
	// hasMetadataID is that the owner has the metadata service's id, and not
	// one of its details file the service knows no title of (change L.C11).
	hasMetadataID = `EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids x
		WHERE x.item_id = ` + matchOwner + ` AND x.source = 'tmdb'
		AND COALESCE(to_jsonb(x)->>'setby', '') <> '` + ByDetailsUnknown + `')`
)

// matchValue is the match of i, null where it has none. A title described by
// hand has no id of the metadata service, but for one a server of an older
// release gave it: it is described all the same. described is whether the
// catalog can say so (describedKnown).
func matchValue(described bool) string {
	return `CASE WHEN ` + matchOwner + ` IS NULL THEN NULL WHEN ` + describedSQL(matchOwner, described) + ` THEN '` + MatchByHand +
		`' WHEN ` + hasMetadataID + ` THEN '` + MatchMatched + `' ELSE '` + MatchNotMatched + `' END`
}

// titleQuery is a filter and an order of the list as SQL over the item i.
type titleQuery struct {
	sources, covers, libraries, described bool
	// parts is what a view's titles are read from (titleParts).
	parts titleParts
	// gaps is what the series' missing episodes are worked out from, picked
	// the parameter of the series TitleFilter.Gaps picks, 0 for none, and
	// numbers the WITH entry of the CSV's numbers of them (readGaps).
	gaps    gapParts
	picked  int
	numbers string

	sort       string
	descending bool
	filter     TitleFilter

	from  string
	where []string
	args  []any

	// key orders the list, never null; tie orders the titles equal by it,
	// the one added first first, "" where the key is when it was added.
	key, keyType, tie string
	// once is the join a summed key is worked out in, which key then names.
	// The count does without it.
	once string
	// with is the WITH entry once reads from, "" for none.
	with string
}

// arg adds v to the query's arguments and answers its parameter.
func (q *titleQuery) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

// whereSQL is the WHERE clause of the conditions, "" for none.
func (q *titleQuery) whereSQL() string {
	if len(q.where) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(q.where, " AND ")
}

// orderSQL is the ORDER BY clause over key, tie and id as they are named.
func (q *titleQuery) orderSQL(key, tie, id string) string {
	dir := "ASC"
	if q.descending {
		dir = "DESC"
	}
	by := key + " " + dir
	if q.tie != "" {
		by += ", " + tie + " ASC"
	}
	return " ORDER BY " + by + ", " + id + " ASC"
}

// titleText checks a filter's words: what the database can't hold, no title
// can.
func titleText(name, v string) error {
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return refusedTitles("%s holds a character that no title can hold", name)
	}
	return nil
}

// titleQueryOf is the query of the filter f in the order o.
func (s *Store) titleQueryOf(ctx context.Context, f TitleFilter, o TitleOrder) (*titleQuery, error) {
	f.Search = strings.TrimSpace(f.Search)
	for _, t := range []struct{ name, v string }{
		{"search", f.Search}, {"type", f.Type}, {"genre", f.Genre}, {"library", f.Library},
	} {
		if err := titleText(t.name, t.v); err != nil {
			return nil, err
		}
	}
	q := &titleQuery{sort: o.Sort, filter: f, from: " FROM com_nalet_katalog_items i"}
	if q.sort == "" {
		q.sort = TitlesByAdded
	}
	// Left out: A first by title, else the newest and the largest first.
	q.descending = q.sort != TitlesByTitle
	if o.Descending != nil {
		q.descending = *o.Descending
	}
	view, ok := viewWhere(f.View)
	if !ok {
		return nil, refusedTitles("view is %q: MOVIES, SERIES or OTHER", f.View)
	}
	q.where = append(q.where, view...)
	var err error
	if q.sources, q.covers, err = s.originalsReady(ctx); err != nil {
		return nil, err
	}
	if q.libraries, err = librariesReady(ctx, s.pool); err != nil {
		return nil, err
	}
	if q.described, err = s.describedKnown(ctx); err != nil {
		return nil, err
	}
	if f.View != "" {
		if q.parts, err = s.titleParts(ctx); err != nil {
			return nil, err
		}
	}

	// What the series' gaps are worked out from: the view of the series has
	// them in its CSV.
	if f.View == ViewSeries || f.Gaps != "" || q.sort == TitlesByGaps {
		if q.gaps, err = s.gapParts(ctx); err != nil {
			return nil, err
		}
	}

	key, ok := titleSortKeyOf(q.sort, q.sources)
	if !ok {
		var number bool
		if q.sort == TitlesByGaps {
			key, number = gapsSortKey, true
		} else {
			key, number = seriesSortKey(q.sort, q.parts)
		}
		switch {
		case number && f.View != ViewSeries:
			return nil, refusedTitles("sort is %q: an order of the series, with view SERIES alone", q.sort)
		case !number && f.View == ViewSeries:
			return nil, refusedTitles("sort is %q: ADDED, TITLE, YEAR, ORIGINAL_SIZE, PACKAGE_SIZE, SEASONS, EPISODES, "+
				"READY_EPISODES, GONE_EPISODES, EPISODES_SIZE or GAPS", q.sort)
		case !number:
			return nil, refusedTitles("sort is %q: ADDED, TITLE, YEAR, ORIGINAL_SIZE or PACKAGE_SIZE", q.sort)
		}
	}
	q.key, q.keyType = key.expr, key.typ
	last := key.last
	if q.descending {
		last = key.lastDescending
	}
	if last != "" {
		q.key = "COALESCE(" + key.expr + ", " + last + ")"
	}
	if key.summed {
		// OFFSET 0 keeps the planner from writing the sum out again wherever
		// the key is named: a page after a cursor would sum three times.
		q.once, q.key = " CROSS JOIN LATERAL (SELECT "+q.key+" AS k OFFSET 0) sk", "sk.k"
	}
	if key.join != "" {
		q.once, q.with = key.join, key.with
	}
	if q.sort != TitlesByAdded {
		q.tie = "COALESCE(i.createdat, 'infinity'::timestamp)"
	}

	if f.Search != "" {
		p := q.arg(f.Search)
		columns := titleSearchColumns
		if ready, err := s.TitleFieldsReady(ctx, s.pool); err != nil {
			return nil, err
		} else if ready {
			columns = append(slices.Clone(columns), "originaltitle")
		}
		if f.View == ViewSeries {
			q.where = append(q.where, seriesHeldSQL(columns, p))
		} else {
			q.where = append(q.where, holdsTextSQL(columns, "i", p))
		}
	}
	if f.Type != "" {
		q.where = append(q.where, "i.type = "+q.arg(f.Type))
	}
	if f.Year != nil {
		q.where = append(q.where, "i.year = "+q.arg(*f.Year))
	}
	if f.Genre != "" {
		q.where = append(q.where, `i.id IN (SELECT ig.item_id FROM com_nalet_katalog_itemgenres ig
			JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE g.name = `+q.arg(f.Genre)+`)`)
	}
	if f.HasOriginal != nil {
		has := hasOriginalOf("i", q.sources, q.covers)
		if !*f.HasOriginal {
			has = "NOT " + has
		}
		q.where = append(q.where, mayHaveFile("i"), has)
	}
	if f.Missing != nil {
		cond, err := s.missingWhere(ctx, "i.id", *f.Missing)
		if err != nil {
			return nil, err
		}
		if f.View == ViewSeries {
			cond = q.parts.seriesGoneSQL(*f.Missing)
		}
		if cond != "" {
			q.where = append(q.where, cond)
		}
	}
	if f.Library != "" {
		if !q.libraries {
			return nil, refusedTitles("the catalog has no libraries yet, so no title can be picked by one")
		}
		q.where = append(q.where, "i.library_id = "+q.arg(f.Library))
	}
	ownerDescribed := describedSQL(matchOwner, q.described)
	switch f.Match {
	case "":
	case MatchMatched:
		q.from += titleMatchJoins
		q.where = append(q.where, matchOwner+" IS NOT NULL", hasMetadataID, "NOT "+ownerDescribed)
	case MatchNotMatched:
		q.from += titleMatchJoins
		q.where = append(q.where, matchOwner+" IS NOT NULL", "NOT "+hasMetadataID, "NOT "+ownerDescribed)
	case MatchByHand:
		q.from += titleMatchJoins
		q.where = append(q.where, ownerDescribed)
	default:
		return nil, refusedTitles("match is %q: MATCHED, NOT_MATCHED or BY_HAND", f.Match)
	}
	switch f.Check {
	case "":
	case CheckFailed:
		title := "i.id"
		if q.covers { // an episode another's file covers has that one's files
			title = "COALESCE(i.coveredby, i.id)"
		}
		q.where = append(q.where, title+" IN ("+failedTitles+")")
	default:
		return nil, refusedTitles("check is %q: FAILED", f.Check)
	}
	if f.Gaps != "" {
		if _, ok := gapsPicked[f.Gaps]; !ok {
			return nil, refusedTitles("gaps is %q: SOME, NONE or UNKNOWN", f.Gaps)
		}
		if f.View != ViewSeries {
			return nil, refusedTitles("gaps is %q: with view SERIES alone", f.Gaps)
		}
		q.where = append(q.where, "i.id = ANY("+q.arg([]string{})+"::text[])")
		q.picked = len(q.args)
	}
	return q, nil
}

// ---- the cursor ----

// titleCursor is where a page ended: the list and the form of the cursor,
// the filter and the order it was made for, and of the last title its key,
// when it was added (tie) and its id.
type titleCursor struct {
	List string `json:"l"`
	V    int    `json:"v"`
	Of   string `json:"f"`
	Key  string `json:"k"`
	Tie  string `json:"a,omitempty"`
	ID   string `json:"i"`
}

const (
	titleCursorList = "titles"
	titleCursorV    = 1
)

// of names the filter and the order a cursor belongs to.
func (q *titleQuery) of() string {
	b, _ := json.Marshal(struct {
		F TitleFilter `json:"f"`
		S string      `json:"s"`
		D bool        `json:"d"`
	}{q.filter, q.sort, q.descending})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func (q *titleQuery) cursor(key, tie, id string) string {
	c := titleCursor{List: titleCursorList, V: titleCursorV, Of: q.of(), Key: key, ID: id}
	if q.tie != "" {
		c.Tie = tie
	}
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// cursorTime is how a time is written in a cursor, as to_json writes one.
const cursorTime = "2006-01-02T15:04:05.999999999"

// cursorValue reports whether v is a value of the type typ, as a cursor
// holds it.
func cursorValue(v, typ string) bool {
	switch typ {
	case "text":
		return !strings.ContainsRune(v, 0)
	case "integer":
		_, err := strconv.ParseInt(v, 10, 32)
		return err == nil
	case "bigint":
		_, err := strconv.ParseInt(v, 10, 64)
		return err == nil
	case "timestamp":
		if v == "infinity" || v == "-infinity" {
			return true
		}
		// time.Parse takes a comma before the fraction and the year 0, which
		// the database does not.
		at, err := time.Parse(cursorTime, v)
		return err == nil && at.Year() >= 1 && !strings.Contains(v, ",")
	}
	return false
}

// after adds the condition that a title comes after the cursor's: none for
// "". A cursor that is none of this list's, of another form, or of another
// filter or order is refused.
func (q *titleQuery) after(cursor string) error {
	if cursor == "" {
		return nil
	}
	foreign := refusedCursor("after is no cursor of the list of titles: pass the nextCursor of a page")
	var c titleCursor
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(b, &c) != nil || c.List != titleCursorList {
		return foreign
	}
	if c.V != titleCursorV {
		return refusedCursor("after is a cursor of another version of the list of titles: start from the first page again")
	}
	if c.Of != q.of() {
		return refusedCursor("after is a cursor of other filters or another order: pass the nextCursor of a page of these")
	}
	if c.ID == "" || !cursorValue(c.ID, "text") || !cursorValue(c.Key, q.keyType) || q.tie != "" && !cursorValue(c.Tie, "timestamp") {
		return foreign
	}
	// The key's bound first, which an index reads the page from.
	past, bound := ">", ">="
	if q.descending {
		past, bound = "<", "<="
	}
	key := q.arg(c.Key) + "::text::" + q.keyType
	rest := ""
	if q.tie != "" {
		rest = "(" + q.tie + ", i.id) > (" + q.arg(c.Tie) + "::text::timestamp, " + q.arg(c.ID) + "::text)"
	} else {
		rest = "i.id > " + q.arg(c.ID) + "::text"
	}
	q.where = append(q.where, q.key+" "+bound+" "+key, "("+q.key+" "+past+" "+key+" OR "+rest+")")
	return nil
}

// ---- a page ----

// TitlePage is a page of the list: its titles, how many the filter matches in
// all, and the cursor of the next page, nil on the last.
type TitlePage struct {
	Rows       []*model.ItemRow
	Total      int32
	NextCursor *string
}

// pageSQL is the query of a page of at most limit titles: the ids are chosen
// and ordered first, their rows read after. With total each row says also how
// many titles the conditions pick, counted before the limit.
func (q *titleQuery) pageSQL(limit int, total bool) string {
	tie := q.tie
	if tie == "" {
		tie = "NULL::timestamp"
	}
	counted, said := "", ""
	if total {
		counted, said = ", count(*) OVER () AS total", ", p.total"
	}
	return withSQL(q.with) + `SELECT i.id, i.createdat, i.createdby, i.modifiedat, i.modifiedby, i.type, i.title, i.sorttitle,
			i.year, i.description, i.rating, i.durationms, i.parent_id, i.seasonnumber, i.episodenumber, i.tagline,
			to_json(p.k) #>> '{}', to_json(p.a) #>> '{}'` + said + `
		FROM (SELECT i.id, ` + q.key + ` AS k, ` + tie + ` AS a` + counted + q.from + q.once + q.whereSQL() +
		q.orderSQL(q.key, q.tie, "i.id") + ` LIMIT ` + strconv.Itoa(limit) + `) p
		JOIN com_nalet_katalog_items i ON i.id = p.id` + q.orderSQL("p.k", "p.a", "p.id")
}

// withSQL is the WITH clause of the entries, "" for none.
func withSQL(entries ...string) string {
	entries = slices.DeleteFunc(entries, func(e string) bool { return e == "" })
	if len(entries) == 0 {
		return ""
	}
	return "WITH " + strings.Join(entries, ", ") + " "
}

// noJIT turns JIT off until tx ends, for a view of the list: a sort by a
// series' number, every series' numbers and the count of other are costed above
// jit_above_cost (100,000) in a large catalog, and compiling such a query can
// take longer than running it (see readStorage).
func noJIT(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET LOCAL jit = off`)
	return err
}

// Titles is a page of the titles f picks, in the order o: at most first (1 to
// 200, else 50) after the cursor after ("" for the first page), and how many
// f picks in all, counted in the same view of the catalog.
//
// The first page of the view of the series counts in its own statement: a
// count apart reads the series' episodes again for a search or a gone file. A
// first page without a title has none to count. Past a cursor the page's
// statement picks only what is left, so the count is asked apart.
func (s *Store) Titles(ctx context.Context, f TitleFilter, o TitleOrder, first int32, after string) (TitlePage, error) {
	var out TitlePage
	q, err := s.titleQueryOf(ctx, f, o)
	if err != nil {
		return out, err
	}
	countSQL, counted := `SELECT count(*)`+q.from+q.whereSQL(), len(q.args)
	if err := q.after(after); err != nil {
		return out, err
	}
	n := int(first)
	if n <= 0 || n > titlePageMax {
		n = titlePageDefault
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if f.View != "" {
		if err := noJIT(ctx, tx); err != nil {
			return out, err
		}
	}
	if err := q.readGaps(ctx, tx, false); err != nil {
		return out, err
	}
	var total int64
	together := f.View == ViewSeries && after == ""
	if !together {
		if err := tx.QueryRow(ctx, countSQL, q.args[:counted]...).Scan(&total); err != nil {
			return out, err
		}
	}

	// One more than the page, to know whether another follows.
	rows, err := tx.Query(ctx, q.pageSQL(n+1, together), q.args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var key, tie string
	for rows.Next() {
		var r model.ItemRow
		var k string
		var a *string
		columns := []any{&r.ID, &r.CreatedAt, &r.CreatedBy, &r.ModifiedAt, &r.ModifiedBy, &r.Type, &r.Title,
			&r.SortTitle, &r.Year, &r.Description, &r.Rating, &r.DurationMs, &r.ParentID, &r.SeasonNumber,
			&r.EpisodeNumber, &r.Tagline, &k, &a}
		if together {
			columns = append(columns, &total)
		}
		if err := rows.Scan(columns...); err != nil {
			return out, err
		}
		if len(out.Rows) == n {
			last := out.Rows[n-1]
			next := q.cursor(key, tie, last.ID)
			out.NextCursor = &next
			break
		}
		key, tie = k, ""
		if a != nil {
			tie = *a
		}
		out.Rows = append(out.Rows, &r)
	}
	rows.Close()
	out.Total = int32(min(total, math.MaxInt32))
	return out, rows.Err()
}

// ---- every title ----

// TitleRecord is a title as the CSV has it. A nil field is a fact the title
// does not have.
type TitleRecord struct {
	ID, Type, Title             string
	Year                        *int32
	Library                     *string // its library's name
	Match                       *string // MatchMatched, …
	HasOriginal                 *bool
	OriginalBytes, PackageBytes *int64
	Packaged                    bool
	Status                      *string // the pipeline's status of it; with a view, the title's
	Added                       *time.Time
	// The numbers of a series (SeriesNumbers), read with ViewSeries alone.
	Seasons, Episodes, Ready, Gone *int32
	SizeBytes                      *int64
	// Gaps is how many of a series' episodes are missing, with ViewSeries
	// alone; nil where that is unknown.
	Gaps *int32
}

// recordsSQL is the query of every title of q, in its order.
func (q *titleQuery) recordsSQL() string {
	from := q.from
	if !strings.Contains(from, titleMatchJoins) {
		from += titleMatchJoins
	}
	library := "NULL::text"
	if q.libraries {
		library = "l.name"
		from += ` LEFT JOIN ` + LibrariesTable + ` l ON l.id = i.library_id AND l.deletedat IS NULL`
	}
	// With a view the status is the title's: of a series that of its numbers.
	// Those are read once, whatever the filter leaves (MATERIALIZED).
	sn, status, numbers := "", "st.overallstatus", "NULL::int, NULL::int, NULL::int, NULL::int, NULL::bigint"
	gp, missing := "", "NULL::int"
	switch q.filter.View {
	case ViewSeries:
		status, numbers = "sn.status", "sn.seasons::int, sn.episodes::int, sn.ready::int, sn.gone::int, sn.bytes"
		sn = `sn AS MATERIALIZED (` + q.parts.seriesNumbersSQL("") + `)`
		from += ` LEFT JOIN sn ON sn.id = i.id`
		gp, missing = q.numbers, "gp.n::int"
		from += ` LEFT JOIN gp ON gp.series_id = i.id`
	case ViewMovies, ViewOther:
		status = statusNameSQL(statusRankSQL("st", q.parts.goneSQL("i")))
		fallthrough
	default:
		from += ` LEFT JOIN ` + statusView + ` st ON st.item_id = i.id`
	}
	from += q.once
	file := func(of string) string { return `CASE WHEN ` + mayHaveFile("i") + ` THEN ` + of + ` END` }
	return withSQL(q.with, sn, gp) + `SELECT i.id, i.type, i.title, i.year, ` + library + `, ` + matchValue(q.described) + `, ` +
		file(hasOriginalOf("i", q.sources, q.covers)) + `, ` + file(originalBytesOf("i.id", q.sources)) + `, ` +
		file(packageBytesOf("i.id")) + `, ` + packagedSQL("i.type", "i.id") + `, ` + status + `, i.createdat, ` +
		numbers + `, ` + missing + from + q.whereSQL() + q.orderSQL(q.key, q.tie, "i.id")
}

// EachTitle reads every title f picks, in the order o, one at a time and all
// of one view of the catalog: start is called once, when the query has
// answered, then row for each. An error of either ends the read.
func (s *Store) EachTitle(ctx context.Context, f TitleFilter, o TitleOrder, start func(), row func(TitleRecord) error) error {
	q, err := s.titleQueryOf(ctx, f, o)
	if err != nil {
		return err
	}
	query := s.pool.Query
	if f.View != "" {
		// The series' numbers of missing episodes are read before the rows
		// are, both of one view of the catalog.
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := noJIT(ctx, tx); err != nil {
			return err
		}
		if err := q.readGaps(ctx, tx, f.View == ViewSeries); err != nil {
			return err
		}
		query = tx.Query
	}
	rows, err := query(ctx, q.recordsSQL(), q.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	started := false
	for rows.Next() {
		var t TitleRecord
		if err := rows.Scan(&t.ID, &t.Type, &t.Title, &t.Year, &t.Library, &t.Match, &t.HasOriginal, &t.OriginalBytes,
			&t.PackageBytes, &t.Packaged, &t.Status, &t.Added, &t.Seasons, &t.Episodes, &t.Ready, &t.Gone,
			&t.SizeBytes, &t.Gaps); err != nil {
			return err
		}
		if !started {
			start()
			started = true
		}
		if err := row(t); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !started {
		start()
	}
	return nil
}

// MatchesOf is the match of each of the items ids, read for a page of items
// at once. An item that has none is not in the map.
func (s *Store) MatchesOf(ctx context.Context, ids []string) (map[string]string, error) {
	described, err := s.describedKnown(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT i.id, `+matchValue(described)+` FROM com_nalet_katalog_items i`+titleMatchJoins+`
		WHERE i.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var match *string
		if err := rows.Scan(&id, &match); err != nil {
			return nil, err
		}
		if match != nil {
			out[id] = *match
		}
	}
	return out, rows.Err()
}
