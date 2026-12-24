package itemactions

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
)

// A folder is asked for the names given where it lies: its own record is no file
// of another kind of folder.
func TestAFolderIsAskedForTheNamesOfItsPlace(t *testing.T) {
	const id = "abababab-0000-4000-8000-000000000001"
	s := &Service{cfg: config.Config{LibraryRoot: "/library", WorkRoot: "/library/.work", PackagesRoot: "/packages"}}
	p := library.PathsOf(s.cfg)
	for _, c := range []struct {
		dir, own string
		layout   folderLayout
	}{
		{p.InboxDir(id), "renditions.json", handoffLayout},
		{"/packages/_inbox/" + id, "prepared.mkv", handoffLayout},
		{"/packages/movies/ab/" + id, "manifest.json", storeLayout},
		{p.MovieDir(id), "item.json", recordLayout},
		{library.ExtraDir(p.MovieDir(id), id), "extra.json", extraLayout},
		{p.StagingDir(id), ".packaging", stagingLayout},
	} {
		if got := s.layoutOf(c.dir); got != c.layout || notAWorkers(got, c.own) || !notAWorkers(got, "holiday.mkv") {
			t.Errorf("%s: layout %d, want %d; %s is a worker's: %v", c.dir, got, c.layout, c.own, !notAWorkers(got, c.own))
		}
	}
}

// In a folder a NAS or an operating system keeps for itself a film, a sound or a
// subtitle, a part of one too, is told by its extension; anything else is theirs.
func TestAFilmInANasFolderIsToldByItsName(t *testing.T) {
	for media, names := range map[bool][]string{
		true: {"a.3g2", "a.3gp", "a.asf", "a.avi", "a.f4v", "a.img", "a.iso", "a.m2ts", "a.m2v", "a.m4s", "a.m4v", "a.MKV", "a.mov", "a.mp4",
			"a.mpeg", "a.mpg", "a.mxf", "a.ogv", "a.rm", "a.rmvb", "a.ts", "a.webm", "a.wmv", "a.flac", "a.m4a", "a.m4b", "a.mp3", "a.ogg", "a.opus",
			"a.wav", "a.ass", "a.en.srt", "a.ssa", "a.sub", "a.vtt", "a.mkv.part", "a.mkv.partial", "a.RMVB.PART"},
		false: {"a.jpg", "a.mkv.jpg", "a.part", "SYNOINDEX_MEDIA_INFO", "Thumbs.db", "._a.mkv", "a.json", "a.partial", "mkv", "a.mkvx"},
	} {
		for _, name := range names {
			for _, in := range []string{"@eaDir/", ".@__thumb/x/", "#recycle/", "hls/.AppleDouble/"} {
				for _, l := range []folderLayout{handoffLayout, storeLayout, recordLayout, extraLayout, stagingLayout} {
					if notAWorkers(l, in+name) != media {
						t.Errorf("%s, layout %d: taken for a film, a sound or a subtitle: %v", in+name, l, !media)
					}
				}
			}
		}
	}
}

// Every file of the titles the library's contract shows as examples has a name a
// worker or the catalog gives, but for the originals: one that has none would keep
// the folder of every title removed.
func TestTheContractsExamplesHaveWorkersNames(t *testing.T) {
	examples := filepath.Join("..", "library", "testdata", "contract", "library", "v2", "examples")
	files := 0
	for _, kind := range []string{"movies", "series"} {
		folders, err := filepath.Glob(filepath.Join(examples, kind, "*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range folders {
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || d.Name() == ".keep" { // which stands for the segments
					return err
				}
				rel, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				files++
				if original := strings.HasPrefix(d.Name(), "original."); notAWorkers(recordLayout, filepath.ToSlash(rel)) != original {
					t.Errorf("%s: taken for a file no worker writes: %v", rel, !original)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if files == 0 {
		t.Error("the contract shows no title")
	}
}
