package graph

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification, over GraphQL. Every title here is made up.

const fieldsOf = `originalTitle fieldSources { title sortTitle originalTitle year tagline description genres tags minAge }`

// K.C6: a title answers its original title and the source of each of its nine
// fields, none for a field that is empty.
func TestKC6ATitleSaysWhereItsFieldsComeFrom(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	if got, want := query(t, st, `{ item(id: "m1") { `+fieldsOf+` } }`), `{"item":{"originalTitle":null,"fieldSources":{`+
		`"title":"FILE_NAME","sortTitle":null,"originalTitle":null,"year":null,"tagline":null,"description":null,"genres":null,`+
		`"tags":null,"minAge":null}}}`; got != want {
		t.Errorf("a bare title:\n%s\nwant\n%s", got, want)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET sorttitle = 'film', originaltitle = 'Der Film', year = 2020, tagline = 'A line.',
		description = 'Words.', min_age = 12,
		fieldsources = '{"title": "ENRICHMENT", "sorttitle": "FILE_NAME", "originaltitle": "FILES", "genres": "FILES"}'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_handfields (item_id, field) VALUES ('m1', 'year'), ('m1', 'tagline')`)
	query(t, st, `mutation { setItemTags(id: "m1", tags: ["one"]) { id } }`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g', 'Filed')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id) VALUES ('ig', 'm1', 'g')`)
	if got, want := query(t, st, `{ item(id: "m1") { `+fieldsOf+` } }`), `{"item":{"originalTitle":"Der Film","fieldSources":{`+
		`"title":"ENRICHMENT","sortTitle":"FILE_NAME","originalTitle":"FILES","year":"MANUAL","tagline":"MANUAL",`+
		`"description":"FILE_NAME","genres":"FILES","tags":"MANUAL","minAge":"ENRICHMENT"}}}`; got != want {
		t.Errorf("a title of every source:\n%s\nwant\n%s", got, want)
	}
}

// K.C6: a catalog without migration 076 says no source and no original title.
func TestKC6WithoutTheMigrationNoSourceIsSaid(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DROP COLUMN originaltitle, DROP COLUMN fieldsources`)
	if got, want := query(t, st, `{ item(id: "m1") { originalTitle fieldSources { title } } }`),
		`{"item":{"originalTitle":null,"fieldSources":null}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
