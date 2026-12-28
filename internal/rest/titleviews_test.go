package rest

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C33: titles.csv of a view has the view's columns and file name, its status
// the title's; a sort by a series' number needs the view of the series.
func TestK_C33_TheTitlesCSVOfEachView(t *testing.T) {
	st := storetest.Open(t)
	storetest.Shelf(t, st)
	h := New(Deps{Store: st})
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.getTitlesCSV(w, httptest.NewRequest(http.MethodGet, "/api/manage/titles.csv?"+query, nil))
		return w
	}
	for query, c := range map[string]struct{ name, body string }{
		"view=MOVIES&sort=title": {"movies", "title,year,library,match,has_original,original_bytes,package_bytes,packaged," +
			"status,added,id\r\n" +
			"'=1+1,,Movies,NOT_MATCHED,false,,,false,FILE_GONE,2026-01-03T00:00:00Z,m3\r\n" +
			"The Harbour,1999,Movies,MATCHED,true,5000000000,2000000000,true,DONE,2026-01-01T00:00:00Z,m1\r\n" +
			"Kite,2001,Movies,NOT_MATCHED,true,7,,false,FAILED,2026-01-02T00:00:00Z,m2\r\n" +
			"Über alles,2001,Movies,NOT_MATCHED,false,,,false,PARTLY_FAILED,2026-01-03T00:00:00Z,m4\r\n"},
		"view=series&sort=EPISODES": {"series", "title,year,library,match,seasons,episodes,ready,files_gone,size_bytes," +
			"status,added,id,missing_episodes\r\n" +
			"Lantern,2010,Shows,MATCHED,2,4,2,1,5000,FILE_GONE,2026-01-04T00:00:00Z,s1,\r\n" +
			"Orchard,2010,Shows,NOT_MATCHED,1,2,0,0,500,DONE,2026-01-10T00:00:00Z,s3,\r\n" +
			"Meadow,2015,Shows,NOT_MATCHED,0,0,0,0,,FAILED,2026-01-09T00:00:00Z,s2,\r\n"},
		"view=OTHER&descending=false": {"other", "title,type,year,library,match,has_original,original_bytes,package_bytes," +
			"packaged,status,added,id\r\n" +
			"Lost season,season,,Shows,,,,,false,WAITING,2026-01-13T00:00:00Z,sx\r\n" +
			"Lost episode,episode,,Shows,,false,,,false,WAITING,2026-01-14T00:00:00Z,x1\r\n" +
			"Stray,episode,1988,Shows,,true,40,,false,WAITING,2026-01-15T00:00:00Z,x2\r\n" +
			"Songs,album,1990,,,,,,false,WAITING,2026-01-16T00:00:00Z,al\r\n" +
			"Song one,track,,,,true,9,,false,WAITING,2026-01-17T00:00:00Z,tr\r\n"},
		"view=SERIES&search=second&missing=true": {"series", "title,year,library,match,seasons,episodes,ready," +
			"files_gone,size_bytes,status,added,id,missing_episodes\r\n" +
			"Lantern,2010,Shows,MATCHED,2,4,2,1,5000,FILE_GONE,2026-01-04T00:00:00Z,s1,\r\n"},
		"view=SERIES&search=nothing": {"series", "title,year,library,match,seasons,episodes,ready,files_gone," +
			"size_bytes,status,added,id,missing_episodes\r\n"},
	} {
		w := get(query)
		named := regexp.MustCompile(`^attachment; filename=` + c.name + `-\d{4}-\d\d-\d\dT\d{4}Z\.csv$`)
		if w.Code != http.StatusOK || !named.MatchString(w.Header().Get("Content-Disposition")) || w.Body.String() != c.body {
			t.Errorf("?%s: %d %q\n%q\nwant %s\n%q", query, w.Code, w.Header().Get("Content-Disposition"), w.Body.String(),
				c.name, c.body)
		}
	}
	for query, says := range map[string]string{
		"view=albums":              `view is \"ALBUMS\": MOVIES, SERIES or OTHER`,
		"sort=SIZE&view=SERIES":    `sort is \"SIZE\": ADDED, TITLE, YEAR, ORIGINAL_SIZE, PACKAGE_SIZE, SEASONS`,
		"sort=READY_EPISODES":      `sort is \"READY_EPISODES\": an order of the series, with view SERIES alone`,
		"sort=SEASONS&view=movies": `sort is \"SEASONS\": an order of the series, with view SERIES alone`,
		"views=SERIES":             `\"views\" is no parameter of titles.csv`,
	} {
		w := get(query)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), says) {
			t.Errorf("?%s: %d %s, want 400 saying %s", query, w.Code, w.Body.String(), says)
		}
	}
}
