package itemactions

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// A film in a folder the packager builds a version in keeps the staging folder,
// put aside as it is while a run that ended is taken apart, too; the one it is
// built in is named first.
func TestAFilmInAStagingFolderKeepsIt(t *testing.T) {
	for _, c := range []struct {
		films []string
		named string // the folder of the answer, "" where nothing stays
	}{
		{[]string{"version/original.mkv"}, "version"},
		{[]string{"version.ended/original.mkv"}, "version.ended"},
		{[]string{"version.ended/original.mkv", "version/original.mkv"}, "version"},
		{[]string{"version.ended/version.json", "version.ended/hls/master.m3u8"}, ""},
	} {
		dir := t.TempDir()
		for _, name := range c.films {
			librarytest.Write(t, filepath.Join(dir, filepath.FromSlash(name)), []byte("a film"))
		}
		got := strays(dir, dir)
		if c.named == "" && got != "" || c.named != "" && !strings.HasPrefix(got, filepath.Join(dir, c.named)+" holds original.mkv") {
			t.Errorf("%v: %q", c.films, got)
		}
	}
}
