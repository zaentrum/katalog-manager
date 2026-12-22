package graph

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change R.C20 of the specification: the query libraryStorage.
func TestRC20TheQueryLibraryStorage(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "e1", "episode", "One", "s1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 1999 WHERE id = 'm1'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, kind, isprimary) VALUES
		('a1', 'm1', '/media/a.mkv', 3000000000, 'primary', true),
		('a2', 'm1', '/packages/a/manifest.json', 1000000000, 'packaged', false),
		('a3', 'e1', '/media/s/e1.mkv', 500, 'primary', true),
		('a4', 'e1', '/packages/e1/manifest.json', NULL, 'packaged', false)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, sourcesize)
		VALUES ('x1', 'm1', 'trailer', 'Trailer', 'api', '/extras/a.mov', 20)`)

	for _, c := range []struct{ query, want string }{
		{`{ libraryStorage { packagesBytes originalsBytes extrasBytes titles unsized
			largest { id title type year packageBytes originalBytes totalBytes unsized } } }`,
			`{"libraryStorage":{"packagesBytes":1000000000,"originalsBytes":3000000500,"extrasBytes":20,"titles":2,"unsized":1,` +
				`"largest":[{"id":"m1","title":"A Film","type":"movie","year":1999,"packageBytes":1000000000,"originalBytes":3000000020,"totalBytes":4000000020,"unsized":0},` +
				`{"id":"s1","title":"A Show","type":"series","year":null,"packageBytes":0,"originalBytes":500,"totalBytes":500,"unsized":1}]}}`},
		{`{ libraryStorage { largest(limit: 1, offset: 1) { id } } }`, `{"libraryStorage":{"largest":[{"id":"s1"}]}}`},
		{`{ libraryStorage { titles largest(limit: 0, offset: -3) { id } } }`,
			`{"libraryStorage":{"titles":2,"largest":[{"id":"m1"},{"id":"s1"}]}}`},
	} {
		if got := exec(t, st, c.query, false); got != c.want {
			t.Errorf("%s:\n %s\nwant:\n %s", c.query, got, c.want)
		}
	}
}
