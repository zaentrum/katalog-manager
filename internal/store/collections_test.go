package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12 of the specification: collections kept by the catalog.

// movies adds a movie of each id.
func movies(t *testing.T, st *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		storetest.AddItem(t, st, id, "movie", "The Film "+id, "")
	}
}

// made makes a collection by hand named name, with the titles ids in it.
func made(t *testing.T, st *store.Store, name string, ids ...string) *store.Collection {
	t.Helper()
	ctx := context.Background()
	c, err := st.CreateCollection(ctx, name, nil, "admin-1")
	if err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	if len(ids) > 0 {
		if c, err = st.AddToCollection(ctx, c.ID, ids, "admin-1", nil); err != nil {
			t.Fatalf("add to %s: %v", name, err)
		}
	}
	return c
}

// catalogs makes a collection the catalog made of a series of films.
func catalogs(t *testing.T, st *store.Store, id, name, series string, ids ...string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name, madeby, filmseries, modifiedat, modifiedby)
		VALUES ($1, $2, 'catalog', $3, '2026-01-02 03:04:05+00', 'catalog')`, id, name, series)
	for i, item := range ids {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
			VALUES ($1, $2, $3)`, id, item, i+1)
	}
}

// held is the ids of the titles of the collection id, in its order.
func held(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	ids, err := st.CollectionTitleIDs(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(ids, " ")
}

func read(t *testing.T, st *store.Store, id string) *store.Collection {
	t.Helper()
	c, err := st.Collection(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if c == nil {
		t.Fatalf("no collection %s", id)
	}
	return c
}

// refused fails t unless err is a refusal of code.
func refused(t *testing.T, err error, code, when string) {
	t.Helper()
	var no *store.CollectionRefused
	if !errors.As(err, &no) || no.Code != code {
		t.Errorf("%s: %v, want the refusal %s", when, err, code)
	}
}

func TestACollectionIsNamedAndDescribed_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	text := "  Films of one maker.  "
	c, err := st.CreateCollection(ctx, "  The Ünique Ones  ", &text, "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "The Ünique Ones" || c.Description == nil || *c.Description != "Films of one maker." ||
		c.MadeBy != "hand" || c.FilmSeries != nil || c.Titles != 0 || c.Poster || c.Backdrop || c.ModifiedAt.IsZero() {
		t.Errorf("made: %+v", c)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections
		WHERE createdby = 'admin-1' AND modifiedby = 'admin-1' AND createdat IS NOT NULL`); n != 1 {
		t.Error("who made it is not kept")
	}

	empty := "   "
	if c, err := st.CreateCollection(ctx, "Nothing to say", &empty, "admin-1"); err != nil || c.Description != nil {
		t.Errorf("a description of nothing: %v %v", c, err)
	}
	// 120 characters, not 120 bytes.
	if _, err := st.CreateCollection(ctx, strings.Repeat("ü", 120), nil, "admin-1"); err != nil {
		t.Errorf("a name of 120 characters: %v", err)
	}
	for _, name := range []string{"", "  \t ", strings.Repeat("x", 121), "a\x00b", "a\xffb"} {
		_, err := st.CreateCollection(ctx, name, nil, "admin-1")
		refused(t, err, store.RefusedCollectionName, "the name "+strconv.Quote(name))
	}
	long := strings.Repeat("é", 2000)
	if _, err := st.CreateCollection(ctx, "Long", &long, "admin-1"); err != nil {
		t.Errorf("a description of 2,000 characters: %v", err)
	}
	longer := long + "é"
	_, err = st.CreateCollection(ctx, "Longer", &longer, "admin-1")
	refused(t, err, store.RefusedCollectionDescription, "a description of 2,001 characters")

	// No two have the same name, whatever case its letters are.
	made(t, st, "ΟΔΟΣ")
	for i, name := range []string{"the ünique ones", "THE ÜNIQUE ONES", "οδος", "οδοσ"} {
		_, err := st.CreateCollection(ctx, name, nil, "admin-1")
		refused(t, err, store.RefusedCollectionNameTaken, name)
		_, err = st.UpdateCollection(ctx, made(t, st, "Other "+strconv.Itoa(i)).ID, &name, nil, "admin-1", nil)
		refused(t, err, store.RefusedCollectionNameTaken, "renamed "+name)
	}

	// Its own name in another case is its own.
	upper, more := "THE ÜNIQUE ONES", "More words."
	got, err := st.UpdateCollection(ctx, c.ID, &upper, nil, "admin-2", nil)
	if err != nil || got.Name != upper || got.Description == nil || *got.Description != "Films of one maker." {
		t.Errorf("renamed: %+v %v", got, err)
	}
	got, err = st.UpdateCollection(ctx, c.ID, nil, &more, "admin-2", nil)
	if err != nil || got.Name != upper || got.Description == nil || *got.Description != more {
		t.Errorf("described: %+v %v", got, err)
	}
	got, err = st.UpdateCollection(ctx, c.ID, nil, &empty, "admin-2", nil)
	if err != nil || got.Description != nil {
		t.Errorf("the description taken away: %+v %v", got, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections
		WHERE id = $1 AND createdby = 'admin-1' AND modifiedby = 'admin-2' AND modifiedat > createdat`, c.ID); n != 1 {
		t.Error("who changed it, and when, is not kept")
	}
	_, err = st.UpdateCollection(ctx, c.ID, &empty, nil, "admin-2", nil)
	refused(t, err, store.RefusedCollectionName, "renamed to nothing")
	_, err = st.UpdateCollection(ctx, c.ID, nil, &longer, "admin-2", nil)
	refused(t, err, store.RefusedCollectionDescription, "described too long")
	_, err = st.UpdateCollection(ctx, "nothing", &upper, nil, "admin-2", nil)
	refused(t, err, store.RefusedNotFound, "no such collection")
}

func TestTheTitlesOfACollectionKeepTheirOrder_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c", "d", "e")
	id := made(t, st, "In order").ID
	want := func(order string) {
		t.Helper()
		if got := held(t, st, id); got != order {
			t.Errorf("the order is %q, want %q", got, order)
		}
		rows, err := st.CollectionTitles(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if got := strings.Join(ids, " "); got != order {
			t.Errorf("the titles read are %q, want %q", got, order)
		}
	}
	add := func(added int32, ids ...string) {
		t.Helper()
		c, err := st.AddToCollection(ctx, id, ids, "admin-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.Added == nil || *c.Added != added || int(c.Titles) != len(strings.Fields(held(t, st, id))) {
			t.Errorf("adding %v: added %v, %d titles", ids, c.Added, c.Titles)
		}
	}
	move := func(item string, position int32) {
		t.Helper()
		if _, err := st.MoveInCollection(ctx, id, item, position, "admin-1", nil); err != nil {
			t.Fatal(err)
		}
	}
	add(2, "c", "a", "c")
	want("c a")
	// One that is in it stays where it is.
	add(2, "e", "a", "d")
	want("c a e d")
	add(0, "a", "c")
	want("c a e d")

	move("d", 1)
	want("d c a e")
	move("d", 3)
	want("c a d e")
	move("c", 4)
	want("a d e c")
	move("e", 99)
	want("a d c e")
	move("c", 0)
	want("c a d e")
	move("e", -5)
	want("e c a d")

	if _, err := st.RemoveFromCollection(ctx, id, "c", "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	want("e a d")
	// A place counts the titles there are, not the numbers once given.
	move("d", 2)
	want("e d a")
	add(2, "b", "c")
	want("e d a b c")

	_, err := st.MoveInCollection(ctx, id, "nothing", 1, "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "moving a title that is not in it")
	if _, err := st.RemoveFromCollection(ctx, id, "c", "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	_, err = st.RemoveFromCollection(ctx, id, "c", "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "removing it again")
	_, err = st.RemoveFromCollection(ctx, "nothing", "a", "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "no such collection")
	_, err = st.AddToCollection(ctx, "nothing", []string{"a"}, "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "adding to no collection")
	_, err = st.MoveInCollection(ctx, "nothing", "a", 1, "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "moving in no collection")

	if err := st.DeleteCollection(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	refused(t, st.DeleteCollection(ctx, id, nil), store.RefusedNotFound, "deleting it again")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collectionitems`); n != 0 {
		t.Errorf("%d memberships of a deleted collection stay", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 5 {
		t.Errorf("%d titles stay, want 5", n)
	}
}

func TestATitleIsInSeveralCollections_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c")
	storetest.AddItem(t, st, "s", "series", "A Show", "")
	later := made(t, st, "zebra crossing", "a", "s")
	earlier := made(t, st, "Apples", "b", "a")
	between := made(t, st, "Éclairs", "a")

	of, err := st.CollectionsOf(ctx, []string{"a", "b", "c", "s", "nothing"})
	if err != nil {
		t.Fatal(err)
	}
	say := func(id string) string {
		var out []string
		for _, c := range of[id] {
			out = append(out, c.Name+" "+strconv.Itoa(int(c.Titles)))
		}
		return strings.Join(out, ", ")
	}
	for id, want := range map[string]string{
		"a": "Apples 2, Éclairs 1, zebra crossing 2", "b": "Apples 2", "c": "", "s": "zebra crossing 2", "nothing": "",
	} {
		if got := say(id); got != want {
			t.Errorf("%s is in %q, want %q", id, got, want)
		}
	}
	// Each keeps its own order, and a change of one leaves the others.
	if _, err := st.RemoveFromCollection(ctx, earlier.ID, "a", "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := held(t, st, later.ID) + "; " + held(t, st, earlier.ID) + "; " + held(t, st, between.ID); got != "a s; b; a" {
		t.Errorf("after the removal: %s", got)
	}
}

func TestACollectionHoldsMoviesAndShows_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "m")
	storetest.AddItem(t, st, "written", " Movie ", "Written Otherwise", "")
	storetest.AddItem(t, st, "s", "series", "A Show", "")
	storetest.AddItem(t, st, "s1", "season", "Season 1", "s")
	storetest.AddItem(t, st, "e", "episode", "One", "s1")
	storetest.AddItem(t, st, "t", "track", "A Song", "")
	storetest.AddItem(t, st, "al", "album", "An Album", "")
	id := made(t, st, "Kinds", "m", "s", "written").ID
	for _, other := range []string{"s1", "e", "t", "al"} {
		_, err := st.AddToCollection(ctx, id, []string{other}, "admin-1", nil)
		refused(t, err, store.RefusedCollectionTitleKind, "adding "+other)
	}
	// All or nothing.
	movies(t, st, "n")
	_, err := st.AddToCollection(ctx, id, []string{"n", "e"}, "admin-1", nil)
	refused(t, err, store.RefusedCollectionTitleKind, "adding a film and an episode")
	_, err = st.AddToCollection(ctx, id, []string{"n", "gone"}, "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "adding a film and a title there is not")
	if err == nil || !strings.Contains(err.Error(), "unknown item: gone") {
		t.Errorf("which title is not there is not said: %v", err)
	}
	if got := held(t, st, id); got != "m s written" {
		t.Errorf("it holds %q", got)
	}
}

func TestACollectionHolds500TitlesAtMost_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title)
		SELECT 'm' || n, 'movie', 'The Film ' || n FROM generate_series(1, 502) n`)
	ids := func(from, to int) (out []string) {
		for n := from; n <= to; n++ {
			out = append(out, "m"+strconv.Itoa(n))
		}
		return out
	}
	id := made(t, st, "Full").ID
	_, err := st.AddToCollection(ctx, id, ids(1, 501), "admin-1", nil)
	refused(t, err, store.RefusedCollectionLimit, "501 titles at once")
	if _, err := st.AddToCollection(ctx, id, ids(1, 499), "admin-1", nil); err != nil {
		t.Fatal(err)
	}
	_, err = st.AddToCollection(ctx, id, ids(500, 501), "admin-1", nil)
	refused(t, err, store.RefusedCollectionLimit, "the 500th and the 501st")
	if n := read(t, st, id).Titles; n != 499 {
		t.Errorf("after the refusal it holds %d", n)
	}
	// Those that are in it already don't count.
	c, err := st.AddToCollection(ctx, id, append(ids(1, 500), ids(1, 500)...), "admin-1", nil)
	if err != nil || c.Titles != 500 || *c.Added != 1 {
		t.Fatalf("the 500th: %+v %v", c, err)
	}
	_, err = st.AddToCollection(ctx, id, ids(501, 501), "admin-1", nil)
	refused(t, err, store.RefusedCollectionLimit, "the 501st")
	if c, err := st.AddToCollection(ctx, id, ids(3, 7), "admin-1", nil); err != nil || *c.Added != 0 {
		t.Errorf("titles a full one holds: %v", err)
	}
}

func TestATitleThatGoesLeavesItsCollections_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c", "d", "e", "f")
	storetest.AddItem(t, st, "s", "series", "A Show", "")
	storetest.AddItem(t, st, "se", "episode", "One", "s")
	one := made(t, st, "One", "a", "b", "c", "s", "d", "e", "f").ID
	two := made(t, st, "Two", "b", "a").ID
	want := func(when, first, second string) {
		t.Helper()
		if got := held(t, st, one); got != first {
			t.Errorf("%s: the first holds %q, want %q", when, got, first)
		}
		if got := held(t, st, two); got != second {
			t.Errorf("%s: the second holds %q, want %q", when, got, second)
		}
	}

	// Removed by the catalog.
	if ok, err := st.DeleteItem(ctx, "b", store.Deletion{By: "admin-1"}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	want("removed", "a c s d e f", "a")
	// A series goes with its episodes.
	if _, err := st.DeleteItems(ctx, []string{"s", "se"}, store.Deletion{By: "admin-1"}); err != nil {
		t.Fatal(err)
	}
	want("the series removed", "a c d e f", "a")
	// Removed by an instance that knows of no collection.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'c'`)
	want("removed by the statement alone", "a d e f", "a")

	// Given another type.
	episode, series, movie := "episode", "series", "Movie"
	if _, err := st.UpdateItem(ctx, "a", store.ItemWrite{Type: &episode}); err != nil {
		t.Fatal(err)
	}
	want("an episode now", "d e f", "")
	// A movie that is a show is still one of those a collection holds, and a
	// type written the same otherwise is none.
	if _, err := st.UpdateItem(ctx, "d", store.ItemWrite{Type: &series}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateItem(ctx, "e", store.ItemWrite{Type: &movie}); err != nil {
		t.Fatal(err)
	}
	want("a show, and written otherwise", "d e f", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET type = 'track' WHERE id = 'f'`)
	want("a track, by the statement alone", "d e", "")

	if n := read(t, st, one).Titles; n != 2 {
		t.Errorf("the first counts %d", n)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections`); n != 2 {
		t.Errorf("%d collections stay, want both, also the empty one", n)
	}
}

func TestACatalogsCollectionChangedByHandIsMadeByHand_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c")
	name, other, words := "A Series", "Its Own Name", "Words of an admin."
	changes := map[string]func(id string) error{
		"name": func(id string) error {
			_, err := st.UpdateCollection(ctx, id, &other, nil, "admin-1", nil)
			return err
		},
		"description": func(id string) error {
			_, err := st.UpdateCollection(ctx, id, nil, &words, "admin-1", nil)
			return err
		},
		"a title added": func(id string) error {
			_, err := st.AddToCollection(ctx, id, []string{"c"}, "admin-1", nil)
			return err
		},
		"a title removed": func(id string) error {
			_, err := st.RemoveFromCollection(ctx, id, "a", "admin-1", nil)
			return err
		},
		"the order": func(id string) error {
			_, err := st.MoveInCollection(ctx, id, "b", 1, "admin-1", nil)
			return err
		},
	}
	n := 0
	for what, change := range changes {
		n++
		id := "made-" + strconv.Itoa(n)
		catalogs(t, st, id, name, "86311", "a", "b")
		// What changes nothing is no change.
		same := ""
		for _, err := range []error{
			func() error { _, err := st.UpdateCollection(ctx, id, &name, &same, "admin-1", nil); return err }(),
			func() error { _, err := st.UpdateCollection(ctx, id, nil, nil, "admin-1", nil); return err }(),
			func() error { _, err := st.AddToCollection(ctx, id, []string{"a", "b"}, "admin-1", nil); return err }(),
			func() error { _, err := st.MoveInCollection(ctx, id, "a", 1, "admin-1", nil); return err }(),
			func() error { _, err := st.MoveInCollection(ctx, id, "b", 7, "admin-1", nil); return err }(),
			func() error { _, err := st.ReleaseCollection(ctx, id, "admin-1", nil); return err }(),
		} {
			if err != nil {
				t.Fatal(what, err)
			}
		}
		if c := read(t, st, id); c.MadeBy != "catalog" || c.ModifiedAt.UTC().Format(time.DateTime) != "2026-01-02 03:04:05" {
			t.Errorf("%s: changing nothing made it %s, changed at %s", what, c.MadeBy, c.ModifiedAt)
		}

		if err := change(id); err != nil {
			t.Fatal(what, err)
		}
		c := read(t, st, id)
		if c.MadeBy != "hand" || c.FilmSeries == nil || *c.FilmSeries != "86311" || c.ModifiedAt.Year() < 2026 ||
			c.ModifiedAt.UTC().Format(time.DateTime) == "2026-01-02 03:04:05" {
			t.Errorf("%s: it is made by %s, changed at %s", what, c.MadeBy, c.ModifiedAt)
		}
		before := held(t, st, id)
		c, err := st.ReleaseCollection(ctx, id, "admin-2", nil)
		if err != nil || c.MadeBy != "catalog" {
			t.Errorf("%s: handed back: %+v %v", what, c, err)
		}
		// What the catalog sets anew it sets when it reads the metadata again.
		if got := held(t, st, id); got != before {
			t.Errorf("%s: handing back changed the titles to %q", what, got)
		}
		if err := st.DeleteCollection(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	// One an admin made is of no series of films.
	hand := made(t, st, "By hand", "a").ID
	_, err := st.ReleaseCollection(ctx, hand, "admin-1", nil)
	refused(t, err, store.RefusedCollectionNoSeries, "handing back one an admin made")
	_, err = st.ReleaseCollection(ctx, "nothing", "admin-1", nil)
	refused(t, err, store.RefusedNotFound, "handing back none")
}

func TestAChangeOfACollectionThatChangedMeanwhileIsRefused_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c")
	id := made(t, st, "Seen", "a", "b").ID
	now := func() string {
		t.Helper()
		ids, err := st.CollectionTitleIDs(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return read(t, st, id).Fingerprint(ids)
	}
	name, words := "Seen twice", "Words."
	var prints []string
	for _, change := range []func() error{
		func() error { _, err := st.UpdateCollection(ctx, id, &name, nil, "x", nil); return err },
		func() error { _, err := st.UpdateCollection(ctx, id, nil, &words, "x", nil); return err },
		func() error { _, err := st.AddToCollection(ctx, id, []string{"c"}, "x", nil); return err },
		func() error { _, err := st.MoveInCollection(ctx, id, "c", 1, "x", nil); return err },
		func() error { _, err := st.RemoveFromCollection(ctx, id, "c", "x", nil); return err },
		func() error {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_collections SET madeby = 'catalog', filmseries = '1'
				WHERE id = $1`, id)
			return nil
		},
		func() error {
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_items WHERE id = 'b'`)
			return nil
		},
	} {
		seen := now()
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if now() == seen {
			t.Errorf("change %d leaves the fingerprint", len(prints))
		}
		prints = append(prints, seen)
	}
	// What a title is called is none of the collection's.
	seen := now()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Renamed' WHERE id = 'a'`)
	if now() != seen {
		t.Error("a title renamed changes the fingerprint")
	}

	movies(t, st, "d")
	old, other := prints[0], "Another name"
	for what, change := range map[string]func() error{
		"update": func() error { _, err := st.UpdateCollection(ctx, id, &other, nil, "x", &old); return err },
		"add":    func() error { _, err := st.AddToCollection(ctx, id, []string{"d"}, "x", &old); return err },
		"remove": func() error { _, err := st.RemoveFromCollection(ctx, id, "a", "x", &old); return err },
		"move":   func() error { _, err := st.MoveInCollection(ctx, id, "a", 2, "x", &old); return err },
		"release": func() error {
			_, err := st.ReleaseCollection(ctx, id, "x", &old)
			return err
		},
		"delete": func() error { return st.DeleteCollection(ctx, id, &old) },
	} {
		before := now()
		refused(t, change(), store.RefusedCollectionChanged, what)
		if now() != before {
			t.Errorf("%s: a refused change changed it", what)
		}
	}
	// With what was seen it goes through.
	seen = now()
	if _, err := st.AddToCollection(ctx, id, []string{"d"}, "x", &seen); err != nil {
		t.Error(err)
	}
	seen = now()
	if err := st.DeleteCollection(ctx, id, &seen); err != nil {
		t.Error(err)
	}
}

// blockedBy waits until a session waits for the one of pid, or done is closed.
func blockedBy(t *testing.T, st *store.Store, pid int, done <-chan struct{}) {
	t.Helper()
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		select {
		case <-done:
			return
		default:
		}
		if storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid) > 0 {
			return
		}
	}
	t.Fatal("nothing waits")
}

// heldUp begins a transaction that runs sql, which holds what it locks until it
// is committed.
func heldUp(t *testing.T, st *store.Store, sql string) (pgx.Tx, int) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// twoAtOnce runs first, which is held up by the title "slow" it touches, then
// second while first is under way, then lets first go. It answers both errors.
func twoAtOnce(t *testing.T, st *store.Store, first, second func() error) (error, error) {
	t.Helper()
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = title WHERE id = 'slow'`)
	var one, two error
	firstDone, secondDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(firstDone)
		one = first()
	}()
	blockedBy(t, st, pid, firstDone)
	var waiting int
	if err := st.Pool().QueryRow(context.Background(),
		`SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
		t.Fatal("the first did not wait: ", err)
	}
	go func() {
		defer close(secondDone)
		two = second()
	}()
	blockedBy(t, st, waiting, secondDone)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-firstDone
	<-secondDone
	return one, two
}

func TestTwoAdminsChangeACollectionAtOnce_L_C12(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*store.Store, string) {
		t.Helper()
		st := storetest.Open(t)
		movies(t, st, "slow")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title)
			SELECT 'm' || n, 'movie', 'The Film ' || n FROM generate_series(1, 600) n`)
		return st, made(t, st, "Both", "m1", "m2", "m3").ID
	}
	ids := func(from, to int, more ...string) []string {
		out := more
		for n := from; n <= to; n++ {
			out = append(out, "m"+strconv.Itoa(n))
		}
		return out
	}

	t.Run("both add, and it holds 500 at most", func(t *testing.T) {
		st, id := setup(t)
		one, two := twoAtOnce(t, st,
			func() error { _, err := st.AddToCollection(ctx, id, ids(4, 300, "slow"), "a", nil); return err },
			func() error { _, err := st.AddToCollection(ctx, id, ids(301, 600), "b", nil); return err })
		if one != nil {
			t.Error("the first: ", one)
		}
		refused(t, two, store.RefusedCollectionLimit, "the second")
		if n := read(t, st, id).Titles; n != 301 {
			t.Errorf("it holds %d", n)
		}
	})

	t.Run("both add, each at the end", func(t *testing.T) {
		st, id := setup(t)
		one, two := twoAtOnce(t, st,
			func() error { _, err := st.AddToCollection(ctx, id, []string{"slow", "m4"}, "a", nil); return err },
			func() error { _, err := st.AddToCollection(ctx, id, []string{"m5", "m6"}, "b", nil); return err })
		if one != nil || two != nil {
			t.Fatal(one, two)
		}
		if got := held(t, st, id); got != "m1 m2 m3 slow m4 m5 m6" {
			t.Errorf("it holds %q", got)
		}
		if n := storetest.Count(t, st, `SELECT count(DISTINCT position) FROM com_nalet_katalog_collectionitems`); n != 7 {
			t.Errorf("%d places for 7 titles", n)
		}
	})

	t.Run("both change what they saw", func(t *testing.T) {
		st, id := setup(t)
		before, err := st.CollectionTitleIDs(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		seen := read(t, st, id).Fingerprint(before)
		one, two := twoAtOnce(t, st,
			func() error { _, err := st.AddToCollection(ctx, id, []string{"slow"}, "a", &seen); return err },
			func() error { _, err := st.MoveInCollection(ctx, id, "m3", 1, "b", &seen); return err })
		if one != nil {
			t.Error("the first: ", one)
		}
		refused(t, two, store.RefusedCollectionChanged, "the second")
		if got := held(t, st, id); got != "m1 m2 m3 slow" {
			t.Errorf("it holds %q", got)
		}
	})

	t.Run("one adds while the other deletes it", func(t *testing.T) {
		st, id := setup(t)
		one, two := twoAtOnce(t, st,
			func() error { _, err := st.AddToCollection(ctx, id, []string{"slow"}, "a", nil); return err },
			func() error { return st.DeleteCollection(ctx, id, nil) })
		if one != nil || two != nil {
			t.Fatal(one, two)
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collectionitems`); n != 0 {
			t.Errorf("%d memberships stay", n)
		}
	})

	t.Run("a title given another type while it is added", func(t *testing.T) {
		st, id := setup(t)
		tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET type = 'episode' WHERE id = 'slow'`)
		done := make(chan struct{})
		var err error
		go func() {
			defer close(done)
			_, err = st.AddToCollection(ctx, id, []string{"slow"}, "a", nil)
		}()
		blockedBy(t, st, pid, done)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		<-done
		refused(t, err, store.RefusedCollectionTitleKind, "adding what is an episode by then")
		if got := held(t, st, id); got != "m1 m2 m3" {
			t.Errorf("it holds %q", got)
		}
	})

	t.Run("a name taken at once", func(t *testing.T) {
		st := storetest.Open(t)
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				name := "The Same Name"
				if i%2 == 0 {
					name = strings.ToUpper(name)
				}
				_, errs[i] = st.CreateCollection(ctx, name, nil, "a")
			}()
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else {
				refused(t, err, store.RefusedCollectionNameTaken, "another of the name")
			}
		}
		if ok != 1 {
			t.Errorf("%d of 8 made it", ok)
		}
	})

	t.Run("moves while titles are removed", func(t *testing.T) {
		st := storetest.Open(t)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title)
			SELECT 'm' || n, 'movie', 'The Film ' || n FROM generate_series(1, 60) n`)
		id := made(t, st, "Moving", ids(1, 60)...).ID
		var wg sync.WaitGroup
		wg.Add(3)
		for w := range 2 {
			go func() {
				defer wg.Done()
				for n := range 30 {
					_, err := st.MoveInCollection(ctx, id, "m"+strconv.Itoa(31+(n+w*7)%30), int32(n%5+1), "a", nil)
					if err != nil {
						t.Error("a move: ", err)
					}
				}
			}()
		}
		go func() {
			defer wg.Done()
			for n := 1; n <= 30; n++ {
				if _, err := st.DeleteItem(ctx, "m"+strconv.Itoa(n), store.Deletion{By: "a"}); err != nil {
					t.Error("a removal: ", err)
				}
			}
		}()
		wg.Wait()
		if n := read(t, st, id).Titles; n != 30 {
			t.Errorf("it holds %d, want 30", n)
		}
	})
}

func TestTheCollectionsAreListed_L_C12(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	movies(t, st, "a", "b", "c")
	made(t, st, "delta", "a", "b")
	made(t, st, "Bravo", "a", "b")
	made(t, st, "échelon", "a", "b", "c")
	made(t, st, "Alpha")
	made(t, st, "charlie")
	catalogs(t, st, "x", "Foxtrot Saga", "77", "a")
	// Two changed at the same time, one a microsecond after.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_collections SET modifiedat = CASE name
		WHEN 'delta' THEN '2026-05-05 10:00:00.000001+00' WHEN 'Bravo' THEN '2026-05-05 10:00:00+00'
		WHEN 'échelon' THEN '2026-05-05 10:00:00+00' WHEN 'Alpha' THEN '2026-05-07 10:00:00+00'
		WHEN 'charlie' THEN '2026-05-01 10:00:00+00' ELSE '2026-04-01 10:00:00+00' END::timestamptz`)

	// pages walks every page of f, size at a time, and answers the names.
	pages := func(f store.CollectionFilter, size int32) (string, int32) {
		t.Helper()
		var names []string
		var all int32
		f.First = size
		for range 20 {
			found, total, next, err := st.Collections(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) > int(size) {
				t.Fatalf("a page of %d holds %d", size, len(found))
			}
			for _, c := range found {
				names = append(names, c.Name)
			}
			all = total
			if next == nil {
				return strings.Join(names, ", "), all
			}
			f.After = *next
		}
		t.Fatal("the pages do not end")
		return "", 0
	}
	for _, c := range []struct {
		f    store.CollectionFilter
		want string
	}{
		{store.CollectionFilter{}, "Alpha, Bravo, charlie, delta, échelon, Foxtrot Saga"},
		{store.CollectionFilter{Sort: "name", Descending: true}, "Foxtrot Saga, échelon, delta, charlie, Bravo, Alpha"},
		{store.CollectionFilter{Sort: "titles"}, "Alpha, charlie, Foxtrot Saga, Bravo, delta, échelon"},
		{store.CollectionFilter{Sort: "titles", Descending: true}, "échelon, Bravo, delta, Foxtrot Saga, Alpha, charlie"},
		{store.CollectionFilter{Sort: "changed"}, "Foxtrot Saga, charlie, Bravo, échelon, delta, Alpha"},
		{store.CollectionFilter{Sort: "changed", Descending: true}, "Alpha, delta, Bravo, échelon, charlie, Foxtrot Saga"},
		{store.CollectionFilter{By: "catalog"}, "Foxtrot Saga"},
		{store.CollectionFilter{By: "hand"}, "Alpha, Bravo, charlie, delta, échelon"},
		{store.CollectionFilter{Search: "ÉCHE"}, "échelon"},
		{store.CollectionFilter{Search: "  saga   FOX "}, "Foxtrot Saga"},
		{store.CollectionFilter{Search: "saga bravo"}, ""},
		{store.CollectionFilter{Search: "%"}, ""},
		{store.CollectionFilter{Search: "a", By: "hand", Sort: "titles", Descending: true}, "Bravo, delta, Alpha, charlie"},
	} {
		for _, size := range []int32{1, 2, 4, 0} {
			want := size
			if size == 0 {
				want = 200
			}
			got, total := pages(c.f, want)
			n := 0
			if c.want != "" {
				n = len(strings.Split(c.want, ", "))
			}
			if got != c.want || int(total) != n {
				t.Errorf("%+v by %d: %d, %s\nwant %d, %s", c.f, size, total, got, n, c.want)
			}
		}
	}

	_, _, next, err := st.Collections(ctx, store.CollectionFilter{First: 2})
	if err != nil || next == nil {
		t.Fatal(next, err)
	}
	for _, f := range []store.CollectionFilter{{Sort: "titles"}, {Descending: true}, {Sort: "changed"}} {
		f.After = *next
		if _, _, _, err := st.Collections(ctx, f); !errors.Is(err, store.ErrBadCursor) {
			t.Errorf("%+v takes a cursor of the names: %v", f, err)
		}
	}
	if _, _, _, err := st.Collections(ctx, store.CollectionFilter{After: "x"}); !errors.Is(err, store.ErrBadCursor) {
		t.Errorf("no cursor: %v", err)
	}
	if _, _, _, err := st.Collections(ctx, store.CollectionFilter{Sort: "size"}); err == nil {
		t.Error("a sort there is not")
	}
	// 50 without first.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name)
		SELECT 'n' || n, 'Number ' || n FROM generate_series(1, 60) n`)
	found, total, next, err := st.Collections(ctx, store.CollectionFilter{})
	if err != nil || len(found) != 50 || total != 66 || next == nil {
		t.Errorf("without first: %d of %d, %v %v", len(found), total, next, err)
	}
}

// ---- migration 070 ----

// Migration 070 goes onto a catalog with titles, changes none, and can be run
// again, by the service and by hand. A catalog without it keeps no collection,
// and everything else goes on.
func TestMigration070OnACatalogWithTitles_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a", "b")
	storetest.AddItem(t, st, "s", "series", "A Show", "")
	before := lines(t, st, `SELECT to_jsonb(i)::text FROM com_nalet_katalog_items i ORDER BY id`)

	if ok, err := st.CollectionsReady(ctx); err != nil || ok {
		t.Fatal("ready without the migration", err)
	}
	if found, total, next, err := st.Collections(ctx, store.CollectionFilter{}); err != nil || len(found) != 0 || total != 0 || next != nil {
		t.Error("the list without the migration: ", found, err)
	}
	if c, err := st.Collection(ctx, "x"); err != nil || c != nil {
		t.Error("a collection without the migration: ", c, err)
	}
	if of, err := st.CollectionsOf(ctx, []string{"a"}); err != nil || len(of) != 0 {
		t.Error("a title's without the migration: ", of, err)
	}
	if rows, err := st.CollectionTitles(ctx, "x"); err != nil || rows != nil {
		t.Error("its titles without the migration: ", rows, err)
	}
	if ids, err := st.CollectionTitleIDs(ctx, "x"); err != nil || ids != nil {
		t.Error("their ids without the migration: ", ids, err)
	}
	if _, bytes, err := st.CollectionPicture(ctx, "x", "poster"); err != nil || bytes != nil {
		t.Error("a picture without the migration: ", err)
	}
	if ok, err := st.CollectionVisibleTo(ctx, "x", store.ViewerLimits{}); err != nil || ok {
		t.Error("seen without the migration: ", ok, err)
	}
	if _, err := st.CreateCollection(ctx, "Early", nil, "a"); !errors.Is(err, store.ErrNoCollections) {
		t.Error("made without the migration: ", err)
	}
	if err := st.DeleteCollection(ctx, "x", nil); !errors.Is(err, store.ErrNoCollections) {
		t.Error("deleted without the migration: ", err)
	}

	for range 2 {
		if err := st.EnsureCollections(ctx); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, st, migrations.Collections)
	if after := lines(t, st, `SELECT to_jsonb(i)::text FROM com_nalet_katalog_items i ORDER BY id`); after != before {
		t.Errorf("the titles changed:\n%s\nwere\n%s", after, before)
	}
	id := made(t, st, "Late", "a", "s").ID
	storetest.Exec(t, st, migrations.Collections)
	if got := held(t, st, id); got != "a s" {
		t.Errorf("run again it holds %q", got)
	}
	// A new start of the service finds it in place.
	if ok, err := st.CollectionsReady(ctx); err != nil || !ok {
		t.Error("not ready", err)
	}
}

// While the migration waits for a writer of the titles, and after it gave up,
// the titles are read and nothing of it is in place; it goes through once the
// writer is done.
func TestMigration070WaitsForAWriterAndGivesUp_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	ctx := context.Background()
	movies(t, st, "a")
	tx, pid := heldUp(t, st, `UPDATE com_nalet_katalog_items SET title = 'Held' WHERE id = 'a'`)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		err = st.EnsureCollections(ctx)
	}()
	blockedBy(t, st, pid, done)
	// A reader of the titles is not held up by it.
	quick, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var n int
	if err := st.Pool().QueryRow(quick, `SELECT count(*) FROM com_nalet_katalog_items`).Scan(&n); err != nil || n != 1 {
		t.Error("a read while the migration waits: ", n, err)
	}
	<-done
	if err == nil {
		t.Fatal("it went through while a writer held the titles")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()
		AND tablename LIKE 'com_nalet_katalog_collection%'`); n != 0 {
		t.Errorf("%d of its tables are there after it gave up", n)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureCollections(ctx); err != nil {
		t.Fatal(err)
	}
}

// What a role may do to the items it may do to the collections: the read side's
// reads them and changes nothing.
func TestTheReadSideMayReadTheCollections_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	tag := make([]byte, 6)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	reader, other := "Reader-"+hex.EncodeToString(tag), "other_"+hex.EncodeToString(tag)
	for _, role := range []string{reader, other} {
		storetest.Exec(t, st, `CREATE ROLE "`+role+`"`)
		t.Cleanup(func() {
			storetest.Exec(t, st, `DROP OWNED BY "`+role+`"`)
			storetest.Exec(t, st, `DROP ROLE "`+role+`"`)
		})
	}
	storetest.Exec(t, st, `GRANT SELECT ON com_nalet_katalog_items TO "`+reader+`"`)
	if err := st.EnsureCollections(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"com_nalet_katalog_collections", "com_nalet_katalog_collectionitems",
		"com_nalet_katalog_collectionartwork"} {
		if got, want := lines(t, st, `SELECT concat_ws(' ', has_table_privilege($1, $3, 'SELECT'),
				has_table_privilege($1, $3, 'INSERT, UPDATE, DELETE'), has_table_privilege($2, $3, 'SELECT'))`, reader, other, table),
			"t f f"; got != want {
			t.Errorf("%s: the reader reads, writes, and another reads: %s, want %s", table, got, want)
		}
	}
}
