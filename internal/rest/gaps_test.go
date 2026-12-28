package rest

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C40: the titles' CSV of the view SERIES ends in how many episodes each
// series lacks, empty where that is unknown, and takes gaps and sort GAPS.
func TestK_C40_TheSeriesCSVSaysHowManyAreMissing(t *testing.T) {
	st := storetest.Open(t)
	storetest.StatusView(t, st)
	for _, id := range []string{"none", "two", "unread"} {
		storetest.AddItem(t, st, id, "series", id, "")
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x', 'two', 'tmdb', '20'), ('y', 'none', 'tmdb', '21'), ('z', 'unread', 'tmdb', '22')`)
	for series, l := range map[string]struct {
		tmdb string
		days []string
	}{"two": {"20", []string{"2021-03-01", "2021-03-08"}}, "none": {"21", []string{"2200-01-01"}}} {
		var episodes []store.ListedEpisode
		for i, day := range l.days {
			episodes = append(episodes, store.ListedEpisode{Season: 1, Episode: int32(i + 1), AirDate: day})
		}
		if err := st.SaveEpisodeList(context.Background(), series, l.tmdb, false, episodes, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	h := New(Deps{Store: st})
	// The id and the last column of each row.
	for query, want := range map[string]string{
		"view=SERIES&sort=title":             "id=missing_episodes none=0 two=2 unread=",
		"view=SERIES&sort=gaps":              "id=missing_episodes two=2 none=0 unread=",
		"view=SERIES&gaps=some":              "id=missing_episodes two=2",
		"view=SERIES&gaps=UNKNOWN&sort=GAPS": "id=missing_episodes unread=",
	} {
		w := httptest.NewRecorder()
		h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv?"+query, nil))
		rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
		var got []string
		for _, r := range rows {
			got = append(got, r[len(r)-2]+"="+r[len(r)-1])
		}
		if w.Code != http.StatusOK || err != nil || strings.Join(got, " ") != want {
			t.Errorf("?%s: %d %v %q, want %q", query, w.Code, err, strings.Join(got, " "), want)
		}
	}
	for query, says := range map[string]string{
		"gaps=some":             `gaps is \"SOME\": with view SERIES alone`,
		"view=SERIES&gaps=many": `gaps is \"MANY\": SOME, NONE or UNKNOWN`,
		"sort=GAPS":             `sort is \"GAPS\": an order of the series, with view SERIES alone`,
	} {
		w := httptest.NewRecorder()
		h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv?"+query, nil))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), says) {
			t.Errorf("?%s: %d %s, want 400 %s", query, w.Code, w.Body.String(), says)
		}
	}
}

// K.C40: gaps.csv is every missing episode the filters match, in the order
// asked, named by when it was made; a title a spreadsheet would take for a
// formula has a ' before it; a filter it doesn't take is refused.
func TestK_C40_TheMissingEpisodesCSV(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "p", "series", "Pellam Bay", "")
	storetest.AddItem(t, st, "o", "series", "=Ostrow Harbour", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x', 'p', 'tmdb', '20'), ('y', 'o', 'tmdb', '21')`)
	// The library's name is an admin's.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET name = '@Shows' WHERE id = 'shows'`)
	for series, l := range map[string]struct {
		tmdb     string
		episodes []store.ListedEpisode
	}{
		"p": {"20", []store.ListedEpisode{{Season: 1, Episode: 1, Title: `+Arrival, "one"`, AirDate: "2021-03-01"},
			{Season: 1, Episode: 2, AirDate: "2021-03-08"}, {Season: 1, Episode: 3, Title: "Neap", AirDate: "2200-01-01"}}},
		"o": {"21", []store.ListedEpisode{{Season: 2, Episode: 10, Title: "Quay", AirDate: "2021-03-05"}}},
	} {
		if err := st.SaveEpisodeList(context.Background(), series, l.tmdb, false, l.episodes, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	h := New(Deps{Store: st})
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.getGapsCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/gaps.csv?"+query, nil))
		return w
	}

	w := get("")
	name := w.Header().Get("Content-Disposition")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/csv; charset=utf-8; header=present" ||
		w.Header().Get("Cache-Control") != "no-store" ||
		!regexp.MustCompile(`^attachment; filename=missing-episodes-\d{4}-\d\d-\d\dT\d{4}Z\.csv$`).MatchString(name) {
		t.Fatalf("GET: %d %v", w.Code, w.Header())
	}
	const header = "series,season,episode,title,aired,library,series_id\r\n"
	ebb := "Pellam Bay,1,2,,2021-03-08,'@Shows,p\r\n"
	quay := "'=Ostrow Harbour,2,10,Quay,2021-03-05,'@Shows,o\r\n"
	arrival := "Pellam Bay,1,1,\"'+Arrival, \"\"one\"\"\",2021-03-01,'@Shows,p\r\n"
	for query, want := range map[string]string{
		"":                                header + ebb + quay + arrival,
		"descending=false":                header + arrival + quay + ebb,
		"sort=series&search=&descending=": header + quay + arrival + ebb,
		"series=p":                        header + ebb + arrival,
		"search=quay":                     header + quay,
		"library=shows&sort=AIRED":        header + ebb + quay + arrival,
		"search=nothing":                  header,
		"series=nothing&descending=false": header,
	} {
		if got := get(query); got.Code != http.StatusOK || got.Body.String() != want {
			t.Errorf("?%s: %d\n%q\nwant\n%q", query, got.Code, got.Body.String(), want)
		}
	}

	for query, says := range map[string]string{
		"sort=TITLE":      `sort is \"TITLE\": AIRED or SERIES`,
		"descending=down": `descending is \"down\": true or false`,
		"view=SERIES":     `\"view\" is no parameter of gaps.csv, which takes search, library, series, sort, descending`,
	} {
		if got := get(query); got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), says) {
			t.Errorf("?%s: %d %s, want 400 %s", query, got.Code, got.Body.String(), says)
		}
	}
}
