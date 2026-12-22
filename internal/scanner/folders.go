package scanner

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a video file is, by where it lies. In the default folder, the one the
// scan walks of itself, its name and path say it (classify). In a folder an
// admin added to a library, the library's kind does: in a movies library's
// folder every video is a movie, in a shows library's every video is an
// episode, and one whose name numbers no episode is passed over.

// noEpisodeNumber is what a scan's report says of a video in a shows
// library's folder whose name numbers no episode.
const noEpisodeNumber = "The file's name numbers no episode. Name it like “Pioneer One S01E02”."

// libraryFolder is an added folder of a library, as the walk meets it: the
// folder's path, its library and that library's kind.
type libraryFolder struct {
	dir, library, kind string
}

// fileType is the type of the item a file of the folder is made: an audio
// file is a track, as everywhere.
func (f libraryFolder) fileType(isAudio bool) string {
	switch {
	case isAudio:
		return "track"
	case f.kind == store.LibraryOfShows:
		return "episode"
	}
	return "movie"
}

// addedFolders are the added folders whose files a walk of root tells by
// their library's kind, the longest path first: those of the media volume,
// which lies at the share, inside root or beside it. One that is root or
// holds it says nothing: the files of the default folder are what their names
// say.
func (s *Scanner) addedFolders(ctx context.Context, root string) ([]libraryFolder, error) {
	share := s.cfg.Share
	if share == "" {
		return nil, nil
	}
	added, err := s.st.AddedFolders(ctx)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var out []libraryFolder
	for _, f := range added {
		if f.Volume != store.MediaVolume {
			continue
		}
		dir := filepath.Join(share, f.Path)
		if dir == root || library.Within(dir, root) || strings.HasPrefix(root, strings.TrimSuffix(dir, "/")+"/") {
			continue
		}
		out = append(out, libraryFolder{dir: dir, library: f.LibraryID, kind: f.Kind})
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].dir) > len(out[j].dir) })
	return out, nil
}

// folderOf is the added folder the file at path lies in, and the file's path
// inside it.
func (w *walkState) folderOf(path string) (folder libraryFolder, rel string, ok bool) {
	for _, f := range w.folders {
		if library.Within(f.dir, path) {
			rel, err := filepath.Rel(f.dir, path)
			if err != nil {
				continue
			}
			return f, filepath.ToSlash(rel), true
		}
	}
	return libraryFolder{}, "", false
}

// showInFolder is what names the show of an episode's file in a shows
// library's folder, rel its path inside it: the folder after a folder named
// series, tv, shows or tvshows on that path, else the first folder under the
// library's folder, else, for a file directly in it, the file's name before
// its episode's number.
func showInFolder(rel, filename string) string {
	parts := strings.Split(rel, "/")
	for i := 0; i+2 < len(parts); i++ {
		if seriesFolderNames[strings.ToLower(parts[i])] && showTitle(parts[i+1]) != "" {
			return parts[i+1]
		}
	}
	if len(parts) > 1 && !seriesFolderNames[strings.ToLower(parts[0])] && showTitle(parts[0]) != "" {
		return parts[0]
	}
	return beforeNumber(filename)
}
