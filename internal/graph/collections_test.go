package graph

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C12 of the specification: the API of the collections.

func TestTheAPIKeepsTheCollections_L_C12(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	call := librariesAPI(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "m2", "movie", "Another Film", "")
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "s1e1", "episode", "One", "s1")
	ask := func(query, want string) {
		t.Helper()
		if got, no := call(query); no != "" || got != want {
			t.Errorf("%s\n got  %s %s\n want %s", query, got, no, want)
		}
	}
	// id is the id of the collection named name.
	id := func(name string) string {
		t.Helper()
		var id string
		if err := st.Pool().QueryRow(context.Background(),
			`SELECT id FROM com_nalet_katalog_collections WHERE name = $1`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	ask(`{ collections { total nextCursor rows { id } } items(type: "movie") { id collections { id } } }`,
		`{"collections":{"total":0,"nextCursor":null,"rows":[]},"items":[{"id":"m2","collections":[]},{"id":"m1","collections":[]}]}`)
	ask(`mutation { createCollection(name: " Favourites ", description: " Ours. ") {
		name description madeBy titles items { id } posterUrl backdropUrl added } }`,
		`{"createCollection":{"name":"Favourites","description":"Ours.","madeBy":"HAND","titles":0,"items":[],"posterUrl":null,"backdropUrl":null,"added":null}}`)
	c := id("Favourites")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections
		WHERE createdby = 'admin-1' AND modifiedby = 'admin-1'`); n != 1 {
		t.Error("the admin who made it is not kept")
	}
	ask(`mutation { addToCollection(id: "`+c+`", itemIds: ["s1", "m1", "s1"]) { added titles items { id title } } }`,
		`{"addToCollection":{"added":2,"titles":2,"items":[{"id":"s1","title":"A Show"},{"id":"m1","title":"A Film"}]}}`)
	ask(`mutation { moveInCollection(id: "`+c+`", itemId: "m1", position: 1) { added items { id } } }`,
		`{"moveInCollection":{"added":null,"items":[{"id":"m1"},{"id":"s1"}]}}`)
	ask(`mutation { updateCollection(id: "`+c+`", name: "The Best") { name description } }`,
		`{"updateCollection":{"name":"The Best","description":"Ours."}}`)
	ask(`mutation { updateCollection(id: "`+c+`", description: "") { name description } }`,
		`{"updateCollection":{"name":"The Best","description":null}}`)
	ask(`mutation { createCollection(name: "Again") { name } }`, `{"createCollection":{"name":"Again"}}`)
	a := id("Again")
	ask(`mutation { addToCollection(id: "`+a+`", itemIds: ["m1"]) { added } }`, `{"addToCollection":{"added":1}}`)

	ask(`{ items(type: "movie") { id collections { name titles } } }`,
		`{"items":[{"id":"m2","collections":[]},{"id":"m1","collections":[{"name":"Again","titles":1},{"name":"The Best","titles":2}]}]}`)
	ask(`{ item(id: "s1") { collections { name items { id collections { name } } } } }`,
		`{"item":{"collections":[{"name":"The Best","items":[{"id":"m1","collections":[{"name":"Again"},{"name":"The Best"}]},`+
			`{"id":"s1","collections":[{"name":"The Best"}]}]}]}}`)
	ask(`{ collections { total rows { name titles madeBy } } }`,
		`{"collections":{"total":2,"rows":[{"name":"Again","titles":1,"madeBy":"HAND"},{"name":"The Best","titles":2,"madeBy":"HAND"}]}}`)
	ask(`{ collections(sort: TITLES, descending: true, first: 1) { total rows { name } } }`,
		`{"collections":{"total":2,"rows":[{"name":"The Best"}]}}`)
	ask(`{ collections(search: "best") { rows { name } } byCatalog: collections(by: CATALOG) { total }
		byHand: collections(by: HAND, sort: CHANGED) { total } collection(id: "nothing") { id } }`,
		`{"collections":{"rows":[{"name":"The Best"}]},"byCatalog":{"total":0},"byHand":{"total":2},"collection":null}`)
	got, no := call(`{ collections(first: 1) { nextCursor } }`)
	cursor, _, _ := strings.Cut(strings.TrimPrefix(got, `{"collections":{"nextCursor":"`), `"`)
	if no != "" || cursor == "" {
		t.Fatal("no next page: ", got, no)
	}
	ask(`{ collections(first: 1, after: "`+cursor+`") { nextCursor rows { name } } }`,
		`{"collections":{"nextCursor":null,"rows":[{"name":"The Best"}]}}`)

	// The fingerprint.
	got, no = call(`{ collection(id: "` + c + `") { fingerprint } }`)
	print := strings.TrimSuffix(strings.TrimPrefix(got, `{"collection":{"fingerprint":"`), `"}}`)
	if no != "" || print == "" || print == got {
		t.Fatal("no fingerprint: ", got, no)
	}
	ask(`{ collection(id: "`+c+`") { same: unchangedSince(fingerprint: "`+print+`") other: unchangedSince(fingerprint: "x")
		none: unchangedSince } }`, `{"collection":{"same":true,"other":false,"none":false}}`)

	var many []string
	for i := range 501 {
		many = append(many, `"m`+strconv.Itoa(i)+`"`)
	}
	for _, r := range []struct{ mutation, no string }{
		{`createCollection(name: " ") { id }`, "COLLECTION_NAME Give the collection a name of 1 to 120 characters."},
		{`createCollection(name: "the best") { id }`,
			"COLLECTION_NAME_TAKEN A collection with this name already exists. Choose another name."},
		{`createCollection(name: "Long", description: "` + strings.Repeat("x", 2001) + `") { id }`,
			"COLLECTION_DESCRIPTION A description has 2,000 characters at most."},
		{`addToCollection(id: "` + c + `", itemIds: ["s1e1"]) { id }`,
			"COLLECTION_TITLE_KIND A collection holds movies and shows, not single episodes."},
		{`addToCollection(id: "` + c + `", itemIds: [` + strings.Join(many, ",") + `]) { id }`,
			"COLLECTION_LIMIT A collection holds 500 titles at most."},
		{`releaseCollection(id: "` + c + `") { id }`,
			"COLLECTION_NO_SERIES Only a collection the catalog made from a series of films can be handed back."},
		{`updateCollection(id: "nothing", name: "X") { id }`, "NOT_FOUND unknown collection: nothing"},
		{`addToCollection(id: "` + c + `", itemIds: ["nothing"]) { id }`, "NOT_FOUND unknown item: nothing"},
		{`removeFromCollection(id: "` + c + `", itemId: "m2") { id }`,
			"NOT_FOUND unknown title of the collection " + c + ": m2"},
		{`moveInCollection(id: "` + c + `", itemId: "m2", position: 1) { id }`,
			"NOT_FOUND unknown title of the collection " + c + ": m2"},
		{`deleteCollection(id: "nothing")`, "NOT_FOUND unknown collection: nothing"},
		{`deleteCollection(id: "` + c + `", fingerprint: "x")`,
			"COLLECTION_CHANGED This collection was changed meanwhile. Nothing was changed now. Look at it again."},
		{`addToCollection(id: "` + c + `", itemIds: ["m2"], fingerprint: "x") { id }`,
			"COLLECTION_CHANGED This collection was changed meanwhile. Nothing was changed now. Look at it again."},
	} {
		if _, no := call(`mutation { ` + r.mutation + ` }`); no != r.no {
			t.Errorf("%.80s is refused with %q, want %q", r.mutation, no, r.no)
		}
	}
	if _, no := call(`{ collections(sort: TITLES, after: "` + cursor + `") { total } }`); !strings.HasPrefix(no, "BAD_CURSOR ") {
		t.Errorf("a cursor of another order: %q", no)
	}

	ask(`mutation { removeFromCollection(id: "`+c+`", itemId: "m1", fingerprint: "`+print+`") { titles items { id } } }`,
		`{"removeFromCollection":{"titles":1,"items":[{"id":"s1"}]}}`)

	// One the catalog made: the URLs of its pictures, and handing it back.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name, madeby, filmseries)
		VALUES ('made', 'A Saga', 'catalog', '7')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionartwork (collection_id, kind, contenttype, bytes)
		VALUES ('made', 'poster', 'image/png', '\x00'), ('made', 'backdrop', 'image/png', '\x00')`)
	ask(`{ collection(id: "made") { madeBy posterUrl backdropUrl } }`,
		`{"collection":{"madeBy":"CATALOG","posterUrl":"/api/manage/artwork/collection/made/poster",`+
			`"backdropUrl":"/api/manage/artwork/collection/made/backdrop"}}`)
	ask(`mutation { updateCollection(id: "made", name: "Our Saga") { madeBy } }`, `{"updateCollection":{"madeBy":"HAND"}}`)
	ask(`mutation { releaseCollection(id: "made") { madeBy name } }`,
		`{"releaseCollection":{"madeBy":"CATALOG","name":"Our Saga"}}`)

	ask(`mutation { deleteCollection(id: "`+c+`") }`, `{"deleteCollection":true}`)
	ask(`{ collections { total } item(id: "s1") { id collections { id } } }`,
		`{"collections":{"total":2},"item":{"id":"s1","collections":[]}}`)
}

// Every operation on collections is an admin's: the catalog console's.
func TestCollectionsAreAnAdminsAlone_L_C12(t *testing.T) {
	st := storetest.Open(t)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('c', 'Kept')`)
	for _, q := range []string{
		`{ collections { total } }`, `{ collection(id: "c") { name } }`,
		`mutation { createCollection(name: "X") { id } }`, `mutation { updateCollection(id: "c", name: "X") { id } }`,
		`mutation { addToCollection(id: "c", itemIds: []) { id } }`,
		`mutation { removeFromCollection(id: "c", itemId: "m") { id } }`,
		`mutation { moveInCollection(id: "c", itemId: "m", position: 1) { id } }`,
		`mutation { releaseCollection(id: "c") { id } }`, `mutation { deleteCollection(id: "c") }`,
	} {
		for _, who := range []context.Context{as(viewer), as(addon), as(service), context.Background()} {
			resp := schema.Exec(who, q, "", nil)
			if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "FORBIDDEN" {
				t.Errorf("%s: %v %s", q, resp.Errors, resp.Data)
			}
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_collections WHERE id = 'c' AND name = 'Kept'`); n != 1 {
		t.Error("it was changed")
	}
}

// On a catalog older than migration 070 there is no collection, and none is
// made.
func TestTheAPIOfACatalogWithoutCollections_L_C12(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	call := librariesAPI(t, st)
	if got, no := call(`{ collections { total rows { id } } collection(id: "c") { id } item(id: "m1") { collections { id } } }`); no != "" ||
		got != `{"collections":{"total":0,"rows":[]},"collection":null,"item":{"collections":[]}}` {
		t.Errorf("got %s %s", got, no)
	}
	for _, m := range []string{`createCollection(name: "X") { id }`, `updateCollection(id: "c", name: "X") { id }`,
		`addToCollection(id: "c", itemIds: ["m1"]) { id }`, `deleteCollection(id: "c")`} {
		want := "UNAVAILABLE The catalog's collections can't be changed until its database is updated."
		if _, no := call(`mutation { ` + m + ` }`); no != want {
			t.Errorf("%s: %q", m, no)
		}
	}
}

// An item answered without a page of its own has its collections too.
func TestAnItemWithoutAPageHasItsCollections_L_C12(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collections (id, name) VALUES ('c', 'Kept')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position)
		VALUES ('c', 'm1', 1)`)
	r := &itemResolver{m: &model.Item{ID: "m1"}, s: st}
	if of, err := r.Collections(context.Background()); err != nil || len(of) != 1 || of[0].ID() != "c" {
		t.Errorf("its collections are %v, %v", of, err)
	}
}
