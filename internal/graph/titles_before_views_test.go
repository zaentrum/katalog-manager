package graph

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C33: titles without view answers as before the views came, its rows, its
// count and its cursors. testdata/titles_before_views.json holds, for each
// question, what the service answered then (KATALOG_TEST_WRITE_BEFORE=1
// writes it); "view": null is the question without a view.
func TestK_C33_TitlesWithoutAViewAnswersAsBefore(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))
	const query = `query($search: String, $type: String, $genre: String, $year: Int, $hasOriginal: Boolean,
		$missing: Boolean, $library: ID, $match: TitleMatch, $sort: TitleSort, $descending: Boolean, $first: Int,
		$after: String) {
		titles(search: $search, type: $type, genre: $genre, year: $year, hasOriginal: $hasOriginal, missing: $missing,
			library: $library, match: $match, sort: $sort, descending: $descending, first: $first, after: $after) {
			rows { id type title match inLibrary { id name } createdAt originalBytes packageBytes hasOriginal
				isPackaged overallStatus { overallStatus } episodeCount } total nextCursor } }`
	answers := func() *bytes.Buffer {
		got := &bytes.Buffer{}
		for _, vars := range []map[string]any{
			{}, {"sort": "TITLE"}, {"sort": "YEAR", "descending": false}, {"sort": "ORIGINAL_SIZE"}, {"sort": "PACKAGE_SIZE"},
			{"search": "light"}, {"type": "series"}, {"genre": "Animation"}, {"year": 2010}, {"hasOriginal": false},
			{"missing": true}, {"missing": false}, {"library": "shows"}, {"match": "NOT_MATCHED"},
			{"first": 3}, {"first": 3, "sort": "TITLE"}, {"first": 3, "sort": "ORIGINAL_SIZE"},
		} {
			// Every page of the question, by its cursors.
			for page := 0; page < 20; page++ {
				res := schema.Exec(as(admin), query, "", vars)
				if len(res.Errors) != 0 {
					t.Fatalf("%v: %v", vars, res.Errors)
				}
				asked, err := json.Marshal(vars)
				if err != nil {
					t.Fatal(err)
				}
				got.Write(asked)
				got.WriteByte('\n')
				got.Write(res.Data)
				got.WriteByte('\n')
				var a struct{ Titles struct{ NextCursor *string } }
				if err := json.Unmarshal(res.Data, &a); err != nil {
					t.Fatal(err)
				}
				if a.Titles.NextCursor == nil {
					break
				}
				next := map[string]any{"after": *a.Titles.NextCursor}
				for k, v := range vars {
					if k != "after" {
						next[k] = v
					}
				}
				vars = next
			}
		}
		return got
	}
	got := answers()
	const file = "testdata/titles_before_views.json"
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
		t.Errorf("titles without a view:\n%s\nbefore the views:\n%s", got.Bytes(), want)
	}
	// K.C40: a listed episode is never an item, so with an episode list the
	// answers are the same.
	storetest.ShelfLists(t, st)
	if with := answers(); !bytes.Equal(with.Bytes(), want) {
		t.Errorf("titles with an episode list:\n%s\nbefore the views:\n%s", with.Bytes(), want)
	}
}
