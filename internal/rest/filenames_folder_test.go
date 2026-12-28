package rest

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/filenames"
)

// A file handed over on another storage than its title's is told the folder it
// belongs in by its path and by its name; asked for names, by the name once.
// What an addon from before reads of the sentence is the folder as it is said.
func TestL_C41_ARefusalNamesTheFolder(t *testing.T) {
	f := newNaming(t)
	was := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	if code, answer := f.ingest(t, map[string]any{"path": was, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	if err := os.Remove(was); err != nil {
		t.Fatal(err)
	}
	now := f.arrival(t, f.two.Media, "Big Buck Bunny.mkv", "the original")
	folder := f.two.Fast + "/.work/incoming"
	code, answer := f.ingest(t, map[string]any{"path": now, "type": "movie", "title": "Big Buck Bunny"})
	if want := "This title is kept on the storage “fast”. Put the file into its folder “" + folder +
		"”. Its name is “fast:/.work/incoming”."; code != http.StatusConflict || answer["code"] != "STORAGE_OTHER" || answer["error"] != want {
		t.Errorf("%d %v, want %s", code, answer, want)
	}
	said, _ := answer["error"].(string)
	if m := regexp.MustCompile(`Put the file into its folder “([^”]+)”\.`).FindStringSubmatch(said); m == nil || m[1] != folder {
		t.Errorf("an addon from before reads %q", m)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/ingest",
		strings.NewReader(`{"path": "media:/.work/incoming/Big Buck Bunny.mkv", "type": "movie", "title": "Big Buck Bunny"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.tok)
	req.Header.Set(filenames.Header, "1")
	// As the service mounts it: behind the route, so that it knows which it is.
	named := chi.NewRouter()
	named.With(filenames.Answers(f.cfg)).Method(http.MethodPost, "/api/ingest", f.h)
	w := httptest.NewRecorder()
	named.ServeHTTP(w, req)
	want := `Put the file into its folder “fast:/.work/incoming”."`
	if got := w.Body.String(); w.Code != http.StatusConflict || w.Header().Get(filenames.Header) != "1" || !strings.Contains(got, want) ||
		strings.Contains(got, f.two.Fast) {
		t.Errorf("asked for names: %d %s", w.Code, got)
	}
}
