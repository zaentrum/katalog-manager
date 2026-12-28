package rest

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C33: titles.csv without view answers byte for byte as before the views
// came. testdata/titles_before_views.csv holds, for each query, what the
// service wrote then (KATALOG_TEST_WRITE_BEFORE=1 writes it).
func TestK_C33_TheTitlesCSVWithoutAViewIsAsBefore(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	h := New(Deps{Store: st})
	answers := func() *bytes.Buffer {
		got := &bytes.Buffer{}
		for _, query := range []string{"", "sort=title", "sort=title&descending=true", "sort=YEAR&descending=false",
			"sort=ORIGINAL_SIZE", "sort=PACKAGE_SIZE&descending=false", "search=light", "type=series", "type=episode",
			"genre=Animation", "year=2010", "hasOriginal=true", "hasOriginal=false", "missing=true", "missing=false",
			"library=shows", "match=matched", "match=not_matched", "view="} {
			w := httptest.NewRecorder()
			h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv?"+query, nil))
			// "view=" is as no view: the answer is that of the first query. Before
			// the views it was refused, so it is held to the first and not written.
			if query == "view=" {
				first := httptest.NewRecorder()
				h.getTitlesCSV(first, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv", nil))
				if os.Getenv("KATALOG_TEST_WRITE_BEFORE") == "" && (w.Code != http.StatusOK || w.Body.String() != first.Body.String()) {
					t.Errorf("?view=: %d %q", w.Code, w.Body.String())
				}
				continue
			}
			if w.Code != http.StatusOK {
				t.Fatalf("?%s: %d %s", query, w.Code, w.Body.String())
			}
			got.WriteString("?" + query + "\n")
			got.Write(w.Body.Bytes())
		}
		return got
	}
	got := answers()
	const file = "testdata/titles_before_views.csv"
	if os.Getenv("KATALOG_TEST_WRITE_BEFORE") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Errorf("titles.csv without a view:\n%s\nbefore the views:\n%s", got.Bytes(), want)
	}
	// K.C40: a listed episode is never an item, so with an episode list the
	// file is the same.
	storetest.ShelfLists(t, st)
	if with := answers(); !bytes.Equal(with.Bytes(), want) {
		t.Errorf("titles.csv with an episode list:\n%s\nbefore the views:\n%s", with.Bytes(), want)
	}
}
