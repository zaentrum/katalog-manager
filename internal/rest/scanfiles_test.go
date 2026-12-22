package rest

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C6 of the specification: a title's file handed over again at its place
// is gone no more, in either layout; the title is made no second time.
func TestLC6AFileHandedOverAgainIsBack(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		f := newIngester(t, v2)
		film := map[string]any{"path": f.file(t, "Sintel (2010)/Sintel (2010).mkv"), "type": "movie", "title": "Sintel"}
		_, first := f.ingest(t, film)
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET missingsince = now()`)
		if code, again := f.ingest(t, film); code != http.StatusOK || again["itemId"] != first["itemId"] || again["created"] != false ||
			storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE missingsince IS NOT NULL`) != 0 {
			t.Errorf("v2 %v: %d %v, first %v, or its file is gone still", v2, code, again, first)
		}
	}
}

// A file handed over again by more callers at once than the pool has connections:
// each is answered, as none waits for a second connection with one in its hands.
func TestLC6AFileHandedOverAgainByManyAtOnce(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		f := newIngester(t, v2)
		film := map[string]any{"path": f.file(t, "Sintel (2010)/Sintel (2010).mkv"), "type": "movie", "title": "Sintel"}
		if code, a := f.ingest(t, film); code != http.StatusOK {
			t.Fatalf("%d %v", code, a)
		}
		body, err := json.Marshal(film)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		codes := make(chan int)
		n := 3 * int(f.st.Pool().Config().MaxConns)
		for range n {
			go func() {
				req := httptest.NewRequest(http.MethodPost, "/api/ingest", bytes.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+f.tok)
				w := httptest.NewRecorder()
				f.h.ServeHTTP(w, req)
				codes <- w.Code
			}()
		}
		answered := map[int]int{}
		for range n {
			answered[<-codes]++
		}
		if answered[http.StatusOK] != n {
			t.Errorf("v2 %v: of %d at once these were answered: %v", v2, n, answered)
		}
	}
}

// Change L.C6 of the specification: the files of a scan as CSV, a header row
// and every file that matches, by path, also more than a page of them.
func TestLC6TheFilesOfAScanAreACSV(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	token := iss.Admin(t)
	storetest.AddItem(t, st, "m1", "movie", `The "Sintel", again`, "")
	job, _, err := st.StartLibraryScan(ctx, "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	item, moved := "m1", "The file moved here from “/a”."
	if _, err := st.ListScanFiles(ctx, job.ID, store.ScanCounts{}, 0, []store.ScanFile{
		{Path: "=a.mkv", Outcome: model.ScanAdded, Kind: model.ScanAdded, ItemID: &item},
		{Folder: "archive:/films", Path: "b.mkv", Outcome: model.ScanGone, Kind: model.ScanGone, ItemID: &item},
		{Path: "c.mkv", Outcome: model.ScanChanged, Kind: model.ScanMoved, Reason: &moved},
		{Path: "d.mkv", Outcome: model.ScanPassed, Kind: model.ScanCopy},
	}); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanfiles (scanjob_id, n, path, outcome, kind)
		SELECT $1, n, 'x' || lpad(n::text, 5, '0'), 'passed', 'unreadable' FROM generate_series(10, 2510) n`, job.ID)
	at := "/api/manage/scans/" + job.ID + "/files.csv"
	w := do(h, http.MethodGet, at, "", token)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/csv; charset=utf-8; header=present" ||
		!regexp.MustCompile(`^attachment; filename=scan-\d{4}-\d\d-\d\dT\d{4}Z\.csv$`).MatchString(w.Header().Get("Content-Disposition")) ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("GET: %d %v", w.Code, w.Header())
	}
	want := strings.Join([]string{
		`file,what_happened,kind,reason,title,id`,
		`'=a.mkv,added,added,"Taken in as “The ""Sintel"", again”.","The ""Sintel"", again",m1`,
		`archive:/films/b.mkv,gone,gone,The file is no longer in its folder. The title stays in the catalog.,"The ""Sintel"", again",m1`,
		`c.mkv,changed,moved,The file moved here from “/a”.,,`,
		`d.mkv,passed over,copy,This is a copy of a file the library already has.,,`,
		`x00010,passed over,unreadable,The file can't be read. Check who may read it.,,`,
	}, "\r\n") + "\r\n"
	if body := w.Body.String(); !strings.HasPrefix(body, want) || !strings.HasSuffix(body, "\r\n") {
		t.Errorf("the file is\n%.900s\nwant\n%s", body, want)
	}
	if rows, err := csv.NewReader(w.Body).ReadAll(); err != nil || len(rows) != 2506 || rows[2505][0] != "x02510" {
		t.Errorf("%d rows, %v; want the header and 2505", len(rows), err)
	}
	for query, n := range map[string]int{"?show=GONE": 1, "?show=passed&search=x0001": 10, "?search=films+B": 1, "?show=": 2505} {
		if got := strings.Count(do(h, http.MethodGet, at+query, "", token).Body.String(), "\r\n") - 1; got != n {
			t.Errorf("%s: %d files, want %d", query, got, n)
		}
	}
	if w := do(h, http.MethodGet, "/scans/"+job.ID+"/files.csv?show=ADDED", "", token); w.Code != http.StatusOK || strings.Count(w.Body.String(), "\r\n") != 2 {
		t.Errorf("beside /query: %d %s", w.Code, w.Body)
	}
	for path, code := range map[string]int{at + "?show=lost": http.StatusBadRequest, "/api/manage/scans/nothing/files.csv": http.StatusNotFound} {
		if w := do(h, http.MethodGet, path, "", token); w.Code != code || w.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: %d %s, want %d", path, w.Code, w.Body, code)
		}
	}
}

// The CSV is written a page at a time, each sent before the next is read, and
// one that can't be read to its end is cut off.
func TestLC6TheCSVIsWrittenAsItIsRead(t *testing.T) {
	var sent bytes.Buffer
	pages, flushed := 0, 0
	broken := errors.New("the database went away")
	err := writeScanFiles(context.Background(), &sent, store.ScanFileFilter{}, func(_ context.Context, f store.ScanFileFilter) ([]store.ScanFile, *string, error) {
		if flushed != pages || strings.Count(sent.String(), "page") != pages || f.After != strings.Repeat("n", pages) {
			t.Errorf("page %d is read once %d were sent, after %q", pages, flushed, f.After)
		}
		if pages++; pages == 4 {
			return nil, nil, broken
		}
		next := strings.Repeat("n", pages)
		return []store.ScanFile{{Path: "page"}}, &next, nil
	}, func() { flushed++ })
	if !errors.Is(err, broken) || flushed != 3 {
		t.Errorf("%d pages were sent, %v", flushed, err)
	}

	// Through the service: the connection is cut.
	st := storetest.Open(t)
	h, iss := server(t, st, testConfig(t.TempDir()))
	job, _, err := st.StartLibraryScan(context.Background(), "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_scanfiles RENAME COLUMN n TO m`)
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/manage/scans/"+job.ID+"/files.csv", nil)
	req.Header.Set("Authorization", "Bearer "+iss.Admin(t))
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		_, err = new(bytes.Buffer).ReadFrom(resp.Body)
	}
	if err == nil {
		t.Error("a CSV that could not be read ends as if it were whole")
	}
}
