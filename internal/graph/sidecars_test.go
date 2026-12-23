package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: the files beside a title, as an admin
// reads them. Every title here is made up.

func TestLC9ATitlesSidecarFiles(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES
		('c1c1c1c1-0000-4000-8000-000000000001', 'movie', 'Made Up'), ('c2c2c2c2-0000-4000-8000-000000000002', 'movie', 'Bare')`)
	if _, err := st.PutDetails(context.Background(), "c1c1c1c1-0000-4000-8000-000000000001", []store.SidecarFile{
		{Path: "/films/a.nfo", Readable: true, Gave: details.Gave{Title: "Read"}},
		{Path: "/films/b.nfo"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	const q = `{ item(id: "c1c1c1c1-0000-4000-8000-000000000001") { sidecarFiles { role path reason } } }`
	want := `{"item":{"sidecarFiles":[{"role":"DETAILS","path":"/films/a.nfo","reason":null},` +
		`{"role":"DETAILS","path":"/films/b.nfo","reason":"The details file can't be read. It has to be XML that starts with movie, tvshow or episodedetails."}]}}`
	if got := query(t, st, q); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if got := query(t, st, `{ item(id: "c1c1c1c1-0000-4000-8000-000000000001") { sidecarFiles { readAt } } }`); !strings.Contains(got, `"readAt":"20`) {
		t.Errorf("no time of reading: %s", got)
	}
	if got, want := query(t, st, `{ item(id: "c2c2c2c2-0000-4000-8000-000000000002") { sidecarFiles { path } } }`),
		`{"item":{"sidecarFiles":[]}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// A catalog without migration 071 answers none.
	fresh := storetest.OpenBeforeLibraries(t)
	withItemView(t, fresh)
	storetest.Exec(t, fresh, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES
		('c3c3c3c3-0000-4000-8000-000000000003', 'movie', 'Older')`)
	if got, want := query(t, fresh, `{ item(id: "c3c3c3c3-0000-4000-8000-000000000003") { sidecarFiles { path } } }`),
		`{"item":{"sidecarFiles":[]}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
