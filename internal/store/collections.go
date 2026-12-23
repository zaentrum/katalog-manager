package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/model"
)

// The catalog's collections (migration 070, change L.C12 of the
// specification): sets of movies and series that belong together, in an order.
// An admin makes and changes them here; the catalog makes its own of series of
// films (filmseries.go, change L.C13).

// MaxCollectionTitles is the most titles a collection holds.
const MaxCollectionTitles = 500

// Who made a collection.
const (
	CollectionByCatalog = "catalog"
	CollectionByHand    = "hand"
)

// The codes an operation on collections is refused with (the specification's
// section Words, and COLLECTION_CHANGED as LIBRARY_CHANGED is for a library).
const (
	RefusedCollectionName        = "COLLECTION_NAME"
	RefusedCollectionNameTaken   = "COLLECTION_NAME_TAKEN"
	RefusedCollectionDescription = "COLLECTION_DESCRIPTION"
	RefusedCollectionTitleKind   = "COLLECTION_TITLE_KIND"
	RefusedCollectionLimit       = "COLLECTION_LIMIT"
	RefusedCollectionNoSeries    = "COLLECTION_NO_SERIES"
	RefusedCollectionChanged     = "COLLECTION_CHANGED"
)

// CollectionRefused is an operation on collections refused, nothing changed:
// its code, and with NOT_FOUND what was not found.
type CollectionRefused struct{ Code, What string }

func (e *CollectionRefused) Error() string {
	if e.What != "" {
		return e.Code + ": " + e.What
	}
	return e.Code
}

func refusedCollection(code string) error { return &CollectionRefused{Code: code} }

func noCollection(what string) error { return &CollectionRefused{Code: RefusedNotFound, What: what} }

// ErrNoCollections is a catalog without migration 070, which keeps none.
var ErrNoCollections = errors.New("migration 070 (db/migrations/070_collections.sql) is not applied")

// Collection is a collection as one statement read it, with its titles and
// whether it has each picture.
type Collection struct {
	ID, Name    string
	Description *string
	// MadeBy is CollectionByCatalog or CollectionByHand.
	MadeBy string
	// FilmSeries is the id of the series of films it was made of, nil for one
	// an admin made.
	FilmSeries *string
	ModifiedAt time.Time
	// TitleIDs are its titles in its order, and Titles how many they are.
	TitleIDs         []string
	Titles           int32
	Poster, Backdrop bool
	// Added is how many titles AddToCollection added, in its answer alone.
	Added *int32
}

// Fingerprint names what a collection is: its name, its description, who made
// it and its titles in their order. It is another once one of them changes.
func (c *Collection) Fingerprint() string {
	return fingerprint([]any{c.ID, c.Name, c.Description, c.MadeBy, append([]string{}, c.TitleIDs...)})
}

// collectionCols hold all a collection answers, its titles too: read by one
// statement, so that an answer, and its fingerprint, is of one moment.
const collectionCols = `c.id, c.name, c.description, c.madeby, c.filmseries, c.modifiedat,
	ARRAY(SELECT n.item_id FROM com_nalet_katalog_collectionitems n WHERE n.collection_id = c.id
		ORDER BY n.position, n.item_id),
	EXISTS (SELECT 1 FROM com_nalet_katalog_collectionartwork a WHERE a.collection_id = c.id AND a.kind = 'poster'),
	EXISTS (SELECT 1 FROM com_nalet_katalog_collectionartwork a WHERE a.collection_id = c.id AND a.kind = 'backdrop')`

// scanCollection reads a row of collectionCols, and the columns after them into
// more.
func scanCollection(row pgx.Row, more ...any) (*Collection, error) {
	c := &Collection{}
	to := []any{&c.ID, &c.Name, &c.Description, &c.MadeBy, &c.FilmSeries, &c.ModifiedAt, &c.TitleIDs, &c.Poster,
		&c.Backdrop}
	if err := row.Scan(append(to, more...)...); err != nil {
		return nil, err
	}
	c.Titles = int32(len(c.TitleIDs))
	return c, nil
}

// collectionName is the order of the names: that of the titles' list.
const collectionName = `c.name COLLATE ` + TitleCollation

// CollectionsReady reports whether migration 070 is in place.
func (s *Store) CollectionsReady(ctx context.Context) (bool, error) {
	if s.collections.Load() {
		return true, nil
	}
	ok, err := collectionsReady(ctx, s.pool)
	if ok {
		s.collections.Store(true)
	}
	return ok, err
}

// collectionColumns are what migration 070 makes and the catalog reads or
// writes: each table's columns.
var collectionColumns = map[string][]string{
	"com_nalet_katalog_collections": {"id", "name", "description", "madeby", "filmseries", "createdat", "createdby",
		"modifiedat", "modifiedby"},
	"com_nalet_katalog_collectionitems":    {"collection_id", "item_id", "position"},
	"com_nalet_katalog_collectionartwork":  {"collection_id", "kind", "contenttype", "bytes", "url", "fetchedat"},
	"com_nalet_katalog_collectionsdeleted": {"filmseries", "deletedat", "deletedby"},
}

// collectionsReady reports whether all of migration 070 is in place: every
// column of its tables, its indexes and its trigger on the items.
func collectionsReady(ctx context.Context, q querier) (ok bool, err error) {
	var tables, columns []string
	for table, of := range collectionColumns {
		for _, column := range of {
			tables, columns = append(tables, table), append(columns, column)
		}
	}
	err = q.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM unnest($1::text[], $2::text[]) AS want(rel, col)
			WHERE NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = to_regclass(want.rel)
				AND a.attname = want.col AND NOT a.attisdropped))
		AND to_regclass('idx_collections_name') IS NOT NULL AND to_regclass('idx_collections_filmseries') IS NOT NULL
		AND to_regclass('idx_collectionitems_item') IS NOT NULL AND to_regclass('idx_collectionitems_order') IS NOT NULL
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'item_leaves_collections'
			AND tgrelid = to_regclass('com_nalet_katalog_items'))`, tables, columns).Scan(&ok)
	return ok, err
}

// EnsureCollections applies db/migrations/070_collections.sql when any of it is
// missing (collectionsReady), waiting for the items a few seconds at a time, as
// their writers wait behind it (applyLockedInTurns): still in use at the end,
// the next start tries. Without it the catalog keeps no collection. It fails
// too where the migration ran and something is still missing: a table that is
// there without one of its columns is made no second time.
func (s *Store) EnsureCollections(ctx context.Context) error {
	if err := s.applyLockedInTurns(ctx, collectionsReady, migrations.Collections); err != nil {
		return err
	}
	ok, err := collectionsReady(ctx, s.pool)
	if err != nil || ok {
		return err
	}
	return errors.New("a table of migration 070 is there without one of its columns")
}

// ---- reading ----

// Collection is the collection id; nil when there is none.
func (s *Store) Collection(ctx context.Context, id string) (*Collection, error) {
	if ok, err := s.CollectionsReady(ctx); err != nil || !ok {
		return nil, err
	}
	return collectionIn(ctx, s.pool, id)
}

func collectionIn(ctx context.Context, q querier, id string) (*Collection, error) {
	c, err := scanCollection(q.QueryRow(ctx, `SELECT `+collectionCols+`
		FROM com_nalet_katalog_collections c WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// CollectionTitles are the titles ids, a collection's TitleIDs, in that order;
// one deleted since that read is left out.
func (s *Store) CollectionTitles(ctx context.Context, ids []string) ([]*model.ItemRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+itemBaseCols+` FROM com_nalet_katalog_items i
		JOIN unnest($1::text[]) WITH ORDINALITY AS x(held, place) ON x.held = i.id ORDER BY x.place`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.ItemRow
	for rows.Next() {
		var r model.ItemRow
		if err := scanItemBase(rows, &r.Item); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// CollectionsOf are the collections each of the items ids is in, by item, each
// item's by name; an item in none has no entry. A collection that holds several
// of them is read once.
func (s *Store) CollectionsOf(ctx context.Context, ids []string) (map[string][]*Collection, error) {
	out := map[string][]*Collection{}
	if ok, err := s.CollectionsReady(ctx); err != nil || !ok {
		return out, err
	}
	rows, err := s.pool.Query(ctx, `SELECT collection_id, item_id FROM com_nalet_katalog_collectionitems
		WHERE item_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	of := map[string][]string{}
	var collections []string
	for rows.Next() {
		var collection, item string
		if err := rows.Scan(&collection, &item); err != nil {
			return nil, err
		}
		if of[collection] == nil {
			collections = append(collections, collection)
		}
		of[collection] = append(of[collection], item)
	}
	if err := rows.Err(); err != nil || len(collections) == 0 {
		return out, err
	}
	rows, err = s.pool.Query(ctx, `SELECT `+collectionCols+` FROM com_nalet_katalog_collections c WHERE c.id = ANY($1)
		ORDER BY `+collectionName+`, c.id`, collections)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCollection(rows)
		if err != nil {
			return nil, err
		}
		for _, item := range of[c.ID] {
			out[item] = append(out[item], c)
		}
	}
	return out, rows.Err()
}

// CollectionFilter is which collections a page holds and in which order: with
// Search those whose name holds every word of it, with By those it made; Sort
// is name (""), titles or changed.
type CollectionFilter struct {
	Search, By, Sort string
	Descending       bool
	First            int32
	After            string
}

// Collections is a page of the collections of f, at most First (1 to 200, else
// 50) after the cursor After, with how many f picks in all and the cursor of
// the next page, nil on the last; none on a catalog without migration 070.
// Collections equal in the order stand by name.
func (s *Store) Collections(ctx context.Context, f CollectionFilter) (out []*Collection, total int32, next *string, err error) {
	if ok, err := s.CollectionsReady(ctx); err != nil || !ok {
		return nil, 0, nil, err
	}
	// key is what a sort orders by before the name, "" for the name itself.
	var key, join string
	switch f.Sort {
	case "", "name":
		f.Sort = "name"
	case "titles":
		key = `COALESCE(n.n, 0)::float8`
		join = ` LEFT JOIN (SELECT collection_id, count(*) AS n FROM com_nalet_katalog_collectionitems
			GROUP BY collection_id) n ON n.collection_id = c.id`
	case "changed":
		key = `extract(epoch FROM c.modifiedat)::float8`
	default:
		return nil, 0, nil, errors.New("collections are not ordered by " + strconv.Quote(f.Sort))
	}
	order := "collections/" + f.Sort + "/" + strconv.FormatBool(f.Descending)
	after, err := readCursor(f.After, order)
	if err != nil {
		return nil, 0, nil, err
	}

	where, args := []string{`($1 = '' OR c.madeby = $1)`}, []any{f.By}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	for _, word := range strings.Fields(f.Search) {
		// strpos, not LIKE: every character is taken as it is.
		where = append(where, "strpos("+searchForm("c.name")+", "+searchForm(arg(word)+"::text")+") > 0")
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM com_nalet_katalog_collections c WHERE `+
		strings.Join(where, " AND "), args...).Scan(&total); err != nil {
		return nil, 0, nil, err
	}

	way, past := "ASC", ">"
	if f.Descending {
		way, past = "DESC", "<"
	}
	k, orderBy, outer := "0::float8", collectionName+" "+way+", c.id "+way, "p.name "+way+", p.id "+way
	if key != "" {
		k = key
		orderBy = "k " + way + ", " + collectionName + " ASC, c.id ASC"
		outer = "p.k " + way + ", p.name ASC, p.id ASC"
	}
	if after != nil {
		if key == "" {
			where = append(where, "("+collectionName+", c.id) "+past+" ("+arg(after.Text)+"::text, "+arg(after.ID)+"::text)")
		} else {
			value := arg(after.Value) + "::float8"
			where = append(where, "("+key+" "+past+" "+value+" OR ("+key+" = "+value+" AND ("+collectionName+
				", c.id) > ("+arg(after.Text)+"::text, "+arg(after.ID)+"::text)))")
		}
	}
	size := pageSize(f.First)
	// The page is picked first, and what each row says is read for it alone.
	rows, err := s.pool.Query(ctx, `SELECT `+collectionCols+`, p.k FROM (SELECT c.id, `+collectionName+` AS name, `+k+` AS k
			FROM com_nalet_katalog_collections c`+join+` WHERE `+strings.Join(where, " AND ")+`
			ORDER BY `+orderBy+` LIMIT `+arg(size+1)+`) p
		JOIN com_nalet_katalog_collections c ON c.id = p.id ORDER BY `+outer, args...)
	if err != nil {
		return nil, 0, nil, err
	}
	defer rows.Close()
	var values []float64
	for rows.Next() {
		v := 0.0
		c, err := scanCollection(rows, &v)
		if err != nil {
			return nil, 0, nil, err
		}
		out, values = append(out, c), append(values, v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, nil, err
	}
	if len(out) > int(size) {
		out = out[:size]
		last := out[size-1]
		c := pageCursor{Order: order, Value: values[size-1], Text: last.Name, ID: last.ID}.String()
		next = &c
	}
	return out, total, next, nil
}

// CollectionPicture is the picture of the kind of the collection id, nil bytes
// when there is none.
func (s *Store) CollectionPicture(ctx context.Context, id, kind string) (contentType string, bytes []byte, err error) {
	if ok, err := s.CollectionsReady(ctx); err != nil || !ok {
		return "", nil, err
	}
	err = s.pool.QueryRow(ctx, `SELECT contenttype, bytes FROM com_nalet_katalog_collectionartwork
		WHERE collection_id = $1 AND kind = $2`, id, kind).Scan(&contentType, &bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	return contentType, bytes, err
}

// CollectionVisibleTo reports whether a viewer held to l is given the
// collection id: it may be served two or more of its titles (VisibleTo).
func (s *Store) CollectionVisibleTo(ctx context.Context, id string, l ViewerLimits) (bool, error) {
	if ok, err := s.CollectionsReady(ctx); err != nil || !ok {
		return false, err
	}
	where, args := viewerWhere(l, []any{id})
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM (SELECT 1 FROM com_nalet_katalog_collectionitems ci
		JOIN com_nalet_katalog_items i ON i.id = ci.item_id `+ParentJoinSQL+`
		WHERE ci.collection_id = $1`+where+` LIMIT 2) two`, args...).Scan(&n)
	if undefinedColumn(err) {
		return false, nil
	}
	return n == 2, err
}

// ---- changing ----

// nameOfCollection is a name as an admin gives it, trimmed: 1 to 120
// characters.
func nameOfCollection(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 120 || strings.ContainsRune(name, 0) {
		return "", refusedCollection(RefusedCollectionName)
	}
	return name, nil
}

// descriptionOfCollection is a description as an admin gives it, trimmed: up to
// 2,000 characters; nil for none.
func descriptionOfCollection(text *string) (*string, error) {
	if text == nil {
		return nil, nil
	}
	d := strings.TrimSpace(*text)
	if !utf8.ValidString(d) || utf8.RuneCountInString(d) > 2000 || strings.ContainsRune(d, 0) {
		return nil, refusedCollection(RefusedCollectionDescription)
	}
	if d == "" {
		return nil, nil
	}
	return &d, nil
}

// nameTaken is err, and a name another collection has as its refusal: the
// index says so of one made at the same moment too.
func nameTaken(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "idx_collections_name" {
		return refusedCollection(RefusedCollectionNameTaken)
	}
	return err
}

// inCollections runs f in a transaction of a catalog that keeps collections.
// One the database gives up as a deadlock runs again (Again): f sets what it
// answers anew each time.
func (s *Store) inCollections(ctx context.Context, f func(tx pgx.Tx) error) error {
	if ok, err := s.CollectionsReady(ctx); err != nil {
		return err
	} else if !ok {
		return ErrNoCollections
	}
	return Again(func() error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// lockCollection locks the collection id for a change of it: of two at once the
// second waits, and sees what the first did.
func lockCollection(ctx context.Context, tx pgx.Tx, id string) error {
	var found string
	err := tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_collections WHERE id = $1 FOR UPDATE`, id).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return noCollection("unknown collection: " + id)
	}
	return err
}

// readLocked is the collection id as tx, which locked it, reads it, refused
// where it has not the fingerprint seen.
func readLocked(ctx context.Context, tx pgx.Tx, id string, seen *string) (*Collection, error) {
	c, err := collectionIn(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if seen != nil && *seen != c.Fingerprint() {
		return nil, refusedCollection(RefusedCollectionChanged)
	}
	return c, nil
}

// onCollection is an admin's change of the collection id, by by, while it is as
// seen (nil: not compared). change answers who made the collection once it is
// made, "" where nothing changed: a collection the catalog made becomes one made
// by hand at an admin's first change of it. The records of a series' films name
// its collection, so they are marked where its name or its titles changed; the
// titles are held before the collection's rows, as a deletion holds them.
func (s *Store) onCollection(ctx context.Context, id, by string, seen *string,
	change func(tx pgx.Tx, c *Collection, ids []string) (madeBy string, err error)) (out *Collection, err error) {
	err = s.inCollections(ctx, func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, id); err != nil {
			return err
		}
		c, err := readLocked(ctx, tx, id, seen)
		if err != nil {
			return err
		}
		if c.FilmSeries != nil {
			if err := holdTitles(ctx, tx, c.TitleIDs); err != nil {
				return err
			}
		}
		madeBy, err := change(tx, c, c.TitleIDs)
		if err != nil {
			return err
		}
		if madeBy != "" {
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_collections SET madeby = $2, modifiedat = now(),
				modifiedby = $3 WHERE id = $1`, id, madeBy, by); err != nil {
				return err
			}
		}
		if out, err = collectionIn(ctx, tx, id); err != nil {
			return err
		}
		if c.FilmSeries != nil && (out.Name != c.Name || !slices.Equal(out.TitleIDs, c.TitleIDs)) {
			return recordsBehind(ctx, tx, append(slices.Clone(c.TitleIDs), out.TitleIDs...))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CreateCollection makes a collection by hand, by by, with no title.
func (s *Store) CreateCollection(ctx context.Context, name string, description *string, by string) (out *Collection, err error) {
	if name, err = nameOfCollection(name); err != nil {
		return nil, err
	}
	d, err := descriptionOfCollection(description)
	if err != nil {
		return nil, err
	}
	err = s.inCollections(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_collections (id, name, description, createdby, modifiedby)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, $3) RETURNING id`, name, d, by).Scan(&id); err != nil {
			return nameTaken(err)
		}
		out, err = collectionIn(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateCollection changes the name or the description of the collection id:
// what is not nil. An empty description takes it away.
func (s *Store) UpdateCollection(ctx context.Context, id string, name, description *string, by string,
	seen *string) (*Collection, error) {
	return s.onCollection(ctx, id, by, seen, func(tx pgx.Tx, c *Collection, _ []string) (string, error) {
		newName, newDescription := c.Name, c.Description
		if name != nil {
			n, err := nameOfCollection(*name)
			if err != nil {
				return "", err
			}
			newName = n
		}
		if description != nil {
			d, err := descriptionOfCollection(description)
			if err != nil {
				return "", err
			}
			newDescription = d
		}
		if newName == c.Name && equalText(newDescription, c.Description) {
			return "", nil
		}
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_collections SET name = $2, description = $3 WHERE id = $1`,
			id, newName, newDescription); err != nil {
			return "", nameTaken(err)
		}
		return CollectionByHand, nil
	})
}

func equalText(a, b *string) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// AddToCollection puts the titles itemIDs, movies and series, at the end of the
// collection's order, in the order given, all or nothing. One that is in it
// already stays where it is.
func (s *Store) AddToCollection(ctx context.Context, id string, itemIDs []string, by string, seen *string) (*Collection, error) {
	var asked []string
	named := map[string]bool{}
	for _, item := range itemIDs {
		if !named[item] {
			asked, named[item] = append(asked, item), true
		}
	}
	// More than it holds at most can't all be in it.
	if len(asked) > MaxCollectionTitles {
		return nil, refusedCollection(RefusedCollectionLimit)
	}
	var added int32
	out, err := s.onCollection(ctx, id, by, seen, func(tx pgx.Tx, _ *Collection, ids []string) (string, error) {
		// Until this is committed none of them is deleted, or given another type.
		rows, err := tx.Query(ctx, `SELECT id, lower(btrim(type)) FROM com_nalet_katalog_items WHERE id = ANY($1)
			ORDER BY id FOR SHARE`, asked)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		types := map[string]string{}
		for rows.Next() {
			var item, typ string
			if err := rows.Scan(&item, &typ); err != nil {
				return "", err
			}
			types[item] = typ
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		var fresh []string
		for _, item := range asked {
			switch typ, ok := types[item]; {
			case !ok:
				return "", noCollection("unknown item: " + item)
			case typ != "movie" && typ != "series":
				return "", refusedCollection(RefusedCollectionTitleKind)
			case !slices.Contains(ids, item):
				fresh = append(fresh, item)
			}
		}
		added = int32(len(fresh))
		if len(fresh) == 0 {
			return "", nil
		}
		if len(ids)+len(fresh) > MaxCollectionTitles {
			return "", refusedCollection(RefusedCollectionLimit)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
			SELECT $1::varchar, x.id, COALESCE((SELECT max(position) FROM com_nalet_katalog_collectionitems
				WHERE collection_id = $1::varchar), 0) + x.n
			FROM unnest($2::text[]) WITH ORDINALITY AS x(id, n)`, id, fresh); err != nil {
			return "", err
		}
		return CollectionByHand, nil
	})
	if err != nil {
		return nil, err
	}
	out.Added = &added
	return out, nil
}

// RemoveFromCollection takes the title itemID out of the collection id; the
// title stays in the catalog.
func (s *Store) RemoveFromCollection(ctx context.Context, id, itemID, by string, seen *string) (*Collection, error) {
	return s.onCollection(ctx, id, by, seen, func(tx pgx.Tx, _ *Collection, _ []string) (string, error) {
		tag, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_collectionitems WHERE collection_id = $1 AND item_id = $2`,
			id, itemID)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 0 {
			return "", noCollection("unknown title of the collection " + id + ": " + itemID)
		}
		return CollectionByHand, nil
	})
}

// MoveInCollection puts the title itemID at the place position of the
// collection id, 1 for the first; a place past an end is that end.
func (s *Store) MoveInCollection(ctx context.Context, id, itemID string, position int32, by string,
	seen *string) (*Collection, error) {
	return s.onCollection(ctx, id, by, seen, func(tx pgx.Tx, _ *Collection, ids []string) (string, error) {
		from := slices.Index(ids, itemID)
		if from < 0 {
			return "", noCollection("unknown title of the collection " + id + ": " + itemID)
		}
		to := min(max(int(position), 1), len(ids)) - 1
		if to == from {
			return "", nil
		}
		ordered := slices.Insert(slices.Delete(slices.Clone(ids), from, from+1), to, itemID)
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_collectionitems ci SET position = x.n
			FROM unnest($2::text[]) WITH ORDINALITY AS x(id, n)
			WHERE ci.collection_id = $1 AND ci.item_id = x.id AND ci.position IS DISTINCT FROM x.n`, id, ordered); err != nil {
			return "", err
		}
		return CollectionByHand, nil
	})
}

// ReleaseCollection hands a collection the catalog made of a series of films,
// and an admin changed, back to it: it is made by the catalog again, which sets
// its films, its name and its description anew at its next look (UnsettledSeries).
func (s *Store) ReleaseCollection(ctx context.Context, id, by string, seen *string) (*Collection, error) {
	return s.onCollection(ctx, id, by, seen, func(tx pgx.Tx, c *Collection, _ []string) (string, error) {
		switch {
		case c.FilmSeries == nil:
			return "", refusedCollection(RefusedCollectionNoSeries)
		case c.MadeBy == CollectionByCatalog:
			return "", nil
		}
		return CollectionByCatalog, detailsUnread(ctx, tx, *c.FilmSeries)
	})
}

// DeleteCollection is an admin's deletion, by by, of the collection id, with
// its pictures; its titles stay. Of one of a series of films the catalog keeps
// that an admin deleted it (MayMakeCollection): it is not made again. What the
// catalog itself removes (settleFilmSeries) does not go through here.
func (s *Store) DeleteCollection(ctx context.Context, id, by string, seen *string) error {
	return s.inCollections(ctx, func(tx pgx.Tx) error {
		if err := lockCollection(ctx, tx, id); err != nil {
			return err
		}
		c, err := readLocked(ctx, tx, id, seen)
		if err != nil {
			return err
		}
		if c.FilmSeries != nil {
			if err := holdTitles(ctx, tx, c.TitleIDs); err != nil {
				return err
			}
			if err := recordsBehind(ctx, tx, c.TitleIDs); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_collectionsdeleted (filmseries, deletedby)
				VALUES ($1, $2) ON CONFLICT (filmseries) DO UPDATE SET deletedat = now(), deletedby = excluded.deletedby`,
				*c.FilmSeries, by); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM com_nalet_katalog_collections WHERE id = $1`, id)
		return err
	})
}

// MayMakeCollection reports, in tx, whether the catalog may make the collection
// of the series of films filmSeries: none is there, and no admin deleted one.
// It is for what makes collections from enrichment (settleFilmSeries), asked in
// the transaction that makes one; of two making one at once,
// idx_collections_filmseries lets one.
func MayMakeCollection(ctx context.Context, tx pgx.Tx, filmSeries string) (may bool, err error) {
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM com_nalet_katalog_collectionsdeleted WHERE filmseries = $1)
		AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_collections WHERE filmseries = $1)`, filmSeries).Scan(&may)
	return may, err
}
