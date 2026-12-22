package graph_test

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C8 of the specification: a library says whether it is watched, and
// why not.
func TestLC8ALibrarySaysWhetherItIsWatched(t *testing.T) {
	st, ask, _ := scansAPI(t)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET scanmode = CASE id WHEN 'shows' THEN 'manual' ELSE 'watch' END`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_librarywatches (library_id, state, note, since)
		VALUES ('films', 'on', NULL, now()), ('movies', 'unavailable', 'Why not.', now()), ('shows', 'on', NULL, now())`)
	const q = `{ films: library(id: "films") { watching watchingNote } movies: library(id: "movies") { watching watchingNote } shows: library(id: "shows") { watching watchingNote } }`
	if got, want := ask(admin, q), `{"films":{"watching":null,"watchingNote":null},"movies":{"watching":null,"watchingNote":null},"shows":{"watching":"OFF","watchingNote":null}}`; got != want {
		t.Errorf("while no instance watches\n%s\nwant\n%s", got, want)
	}
	lock, err := st.OpenScansLock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if has, err := lock.Take(context.Background()); err != nil || !has {
		t.Fatalf("the lock: %v %v", has, err)
	}
	if got, want := ask(admin, q), `{"films":{"watching":"ON","watchingNote":null},"movies":{"watching":"UNAVAILABLE","watchingNote":"Why not."},"shows":{"watching":"OFF","watchingNote":null}}`; got != want {
		t.Errorf("while one does\n%s\nwant\n%s", got, want)
	}
}
