package rest

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: a hand-over leaves the fields an admin set
// by hand. Every title here is made up.

// set writes the fields of w of the item id.
func (f *scanning) set(t *testing.T, id string, w store.FieldsWrite) {
	t.Helper()
	if found, err := f.st.WriteFields(t.Context(), id, w, true, store.NameFields{}, nil); err != nil || !found {
		t.Fatalf("the write of %v: %v %v", w.Set, found, err)
	}
}

// K.C6: each field by hand stays as its title is handed over, though its old
// match goes, and the others are the body's; also where the body locks the title.
func TestKC6AHandOverLeavesTheFieldsByHand(t *testing.T) {
	year := int32(1950)
	w := store.FieldsWrite{Title: "Typed", SortTitle: "typed, the", Year: &year, Description: "Typed words.", Tagline: "Typed line."}
	const (
		handed = "The Film|film, the|2023|What it is about|-"
		hand   = "Typed|typed, the|1950|Typed words.|Typed line."
	)
	fields := []string{details.Title, store.HandSortTitle, details.Year, details.Description, store.FieldTagline}
	for i, field := range append(fields, "") {
		for _, lock := range []bool{false, true} {
			t.Run(field+map[bool]string{true: " locked"}[lock], func(t *testing.T) {
				f := newScanning(t, false)
				path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
				f.scan(t)
				id := f.titleOf(t, path)
				f.matched(t, id, "file", "tmdb", "99")
				want := strings.Split(handed, "|")
				if field != "" {
					w.Set = []string{field}
					f.set(t, id, w)
					want[i] = strings.Split(hand, "|")[i]
				}
				if field == details.Title {
					want[1] = "matched" // the sort title stays with it
				}
				body := map[string]any{"path": path, "type": "movie", "title": "The Film", "sortTitle": "film, the", "year": 2023,
					"description": "What it is about", "identity": map[string]any{"tmdb": "12345"}}
				if lock {
					body["metadataLocked"] = true
				}
				code, answer := f.ingest(t, body)
				if why, _ := answer["notTakenOver"].(string); code != http.StatusOK || strings.Contains(why, "set by hand, and stay: "+field) != (field != "") {
					t.Errorf("the hand-over: %d %v", code, answer)
				}
				if got := f.text(t, `SELECT concat_ws('|', title, COALESCE(sorttitle, '-'), year, COALESCE(description, '-'), COALESCE(tagline, '-'))
					FROM com_nalet_katalog_items WHERE id = $1`, id); got != strings.Join(want, "|") {
					t.Errorf("it is %s; want %s", got, strings.Join(want, "|"))
				}
				of, err := f.st.FieldSourcesOf(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				for _, one := range fields[:4] {
					want := store.SourceFileName
					switch {
					case one == field || lock:
						want = store.SourceManual
					case one == store.HandSortTitle && field == details.Title:
						want = store.SourceEnrichment // the old match's
					}
					if of[one] != want {
						t.Errorf("the %s is from %q, want %q", one, of[one], want)
					}
				}
			})
		}
	}
}

// K.C6: an episode a scan made for a file's second number, a field of which is by
// hand, stays with its series where the file goes to another; the answer says so.
func TestKC6ASeriesWithAnEpisodeChangedByHandStays(t *testing.T) {
	for what, byHand := range map[string]bool{"by hand": true, "nobody's": false} {
		t.Run(what, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "series/Show/Show.S01E01E02.mkv")
			f.scan(t)
			f.has(t)
			id := f.titleOf(t, path)
			series := f.seriesOf(t, id)
			covered := f.text(t, `SELECT id FROM com_nalet_katalog_items WHERE coveredby = $1`, id)
			// The other series has the second episode, with a file.
			const second = "e0200000-0000-4000-8000-000000000002"
			storetest.AddItem(t, f.st, second, "episode", "The Show", older)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = 2 WHERE id = '`+second+`'`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
				VALUES ('a2', '`+second+`', '/m/Show.S01E02.mkv', true)`)
			if byHand {
				f.set(t, covered, store.FieldsWrite{Set: []string{store.FieldTagline}, Tagline: "Typed line."})
			}
			code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
			why, _ := answer["notTakenOver"].(string)
			if code != http.StatusOK || strings.Contains(why, "stays: an episode of it was changed by hand") != byHand {
				t.Errorf("the hand-over: %d %v", code, answer)
			}
			for _, one := range []string{series, covered} {
				if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, one); (n == 1) != byHand {
					t.Errorf("%d are left of %s", n, one)
				}
			}
		})
	}
}

// K.C6: a series a scan made is not removed once its last episode is handed over
// to another, while a field of it is by hand.
func TestKC6AnEmptiedSeriesWithAFieldByHandStays(t *testing.T) {
	for what, byHand := range map[string]bool{"by hand": true, "nobody's": false} {
		t.Run(what, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "series/Show/Show.S01E01.mkv")
			f.has(t)
			f.scan(t)
			series := f.seriesOf(t, f.titleOf(t, path))
			if series == older {
				t.Fatal("the scan found the older series")
			}
			if byHand {
				f.set(t, series, store.FieldsWrite{Set: []string{store.FieldTagline}, Tagline: "Typed line."})
			}
			code, answer := f.ingest(t, episodeBody(path, "The Show", map[string]any{"tmdb": "1"}, 1, 1))
			why, _ := answer["notTakenOver"].(string)
			if code != http.StatusOK || strings.Contains(why, "it was changed by hand") != byHand {
				t.Errorf("the hand-over: %d %v", code, answer)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, series); (n == 1) != byHand {
				t.Errorf("%d of the scan's series are left", n)
			}
		})
	}
}
