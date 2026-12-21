package rest

import (
	"net/http"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C1 of the specification: a title handed over goes into the first
// library of its kind, which the catalog makes, in either layout: a movie,
// and an episode by its series' identity with the series and the episodes its
// file covers made for it.
func TestLC1AnIngestGivesEachTitleItMakesItsLibrary(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "v2"}[v2], func(t *testing.T) {
			f := newIngester(t, v2)
			movie := map[string]any{"path": f.file(t, "A Film.mkv"), "type": "movie", "title": "A Film"}
			if code, answer := f.ingest(t, movie); code != http.StatusOK || answer["created"] != true {
				t.Fatalf("a movie: %d %v", code, answer)
			}
			show := episodeBody(f.file(t, "Show.S01E01E02.mkv"), "Show", map[string]any{"tvdb": "1001"}, 1, 1)
			show["episodeEnd"] = 2
			if code, answer := f.ingest(t, show); code != http.StatusOK || answer["created"] != true {
				t.Fatalf("a file of two episodes: %d %v", code, answer)
			}
			for typ, want := range map[string]struct {
				lib string
				n   int
			}{"movie": {"movies", 1}, "series": {"shows", 1}, "episode": {"shows", 2}} {
				if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = $1 AND library_id = $2`,
					typ, want.lib); n != want.n {
					t.Errorf("%d items of the type %s are in %s, want %d", n, typ, want.lib, want.n)
				}
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraries`); n != 2 {
				t.Errorf("%d libraries, want 2", n)
			}
		})
	}
}
