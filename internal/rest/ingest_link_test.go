package rest

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A file handed over that is a symbolic link is recorded with the size of the
// file it names, in either layout.
func TestAnIngestRecordsALinkWithTheSizeOfTheFileItNames(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "v2"}[v2], func(t *testing.T) {
			f := newIngester(t, v2)
			target := f.file(t, "elsewhere/sintel.bin")
			const size = 100_000 // more than the length of the link's text
			if err := os.Truncate(target, size); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(filepath.Dir(target), "Sintel (2010).mkv")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if code, answer := f.ingest(t, map[string]any{"path": link, "type": "movie", "title": "Sintel"}); code != http.StatusOK {
				t.Fatalf("POST /api/ingest: %d %v", code, answer)
			}
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets
				WHERE path = $1 AND sizebytes = $2`, link, size); n != 1 {
				t.Errorf("the link is not recorded with the %d bytes of its file", size)
			}
		})
	}
}
