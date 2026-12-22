package scanner

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
// which lies at the share, inside root. One that is root or
// holds it says nothing: the files of the default folder are what their names
// say. One line of the log names those whose files the walk does not take into
// their library: these, those of another volume, and those outside root.
func (s *Scanner) addedFolders(ctx context.Context, root string) ([]libraryFolder, error) {
	share := s.cfg.Share
	added, err := s.st.AddedFolders(ctx)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var out []libraryFolder
	var ignored []string
	for _, f := range added {
		dir := filepath.Join(share, f.Path)
		if share == "" || f.Volume != store.MediaVolume || !library.Within(root, dir) {
			ignored = append(ignored, f.Volume+":"+f.Path+" ("+f.LibraryID+")")
			continue
		}
		out = append(out, libraryFolder{dir: dir, library: f.LibraryID, kind: f.Kind})
	}
	if len(ignored) > 0 {
		log.Printf("scanner: %d folders of libraries are not read as theirs, the scan reads those inside %s alone: %s",
			len(ignored), root, strings.Join(ignored, ", "))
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

// defaultSeries is the series of the default folder found by the name sort (its
// scan name, with migration 046, or its sort title): the one in first, the
// first shows library, before one in another shows library, where an admin moved
// it and its next episode follows it. "" when there is none. One query reads
// both, so that a series on its way from one to the other is in one of them.
//
// Another library may hold a series of the same name that is not the default
// folder's; so an episode of it has to be: one with a file, by the places the
// catalog knows of it, in the default folder and in no added folder. An original
// the v2 layout took into the library has no such place left; it counts where
// nothing says otherwise: it is known in no added folder, and its library has
// none. One whose year is known and more than one from year, the year the
// show's folder names (0: none), is another show of the name: enrichment often
// gives a series the year next to its folder's. The first library's of another
// year is taken where none fits, as a show of one library is found by its name.
//
// Of several the one made under the name comes before one that only has it as
// its sort title, then the one made first, then the lowest id. No move, scan or
// enrichment changes these of a series, so every scan takes the same one.
func (s *Scanner) defaultSeries(ctx context.Context, pool *pgxpool.Pool, xs *walkState, sort string, year int, first string, byScanTitle bool) (string, error) {
	added := []string{}
	for _, f := range xs.folders {
		added = append(added, strings.TrimSuffix(f.dir, "/")+"/")
	}
	name, order := "i.sorttitle = $1", ""
	if byScanTitle {
		name, order = "(i.scantitle = $1 OR i.sorttitle = $1)", "(i.scantitle = $1) DESC NULLS LAST, "
	}
	places := `SELECT a.path FROM com_nalet_katalog_playbackassets a WHERE a.item_id = e.id`
	if xs.v2 {
		places += ` UNION ALL SELECT o.arrivalpath FROM com_nalet_katalog_itemsources o
				WHERE o.item_id = e.id AND o.arrivalpath IS NOT NULL
			UNION ALL SELECT $3 || o.librarypath FROM com_nalet_katalog_itemsources o
				WHERE o.item_id = e.id AND o.librarypath IS NOT NULL`
	}
	var id string
	err := pool.QueryRow(ctx, `SELECT i.id FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_libraries l ON l.id = i.library_id AND l.kind = 'shows' AND l.deletedat IS NULL
		WHERE i.type = 'series' AND `+name+` AND (i.library_id IS NULL OR i.library_id = $2
			OR l.id IS NOT NULL AND ($5::int = 0 OR i.year IS NULL OR abs(i.year - $5) <= 1) AND EXISTS (
			SELECT 1 FROM (SELECT i.id UNION ALL
					SELECT s.id FROM com_nalet_katalog_items s WHERE s.parent_id = i.id AND s.type = 'season') of(id)
				JOIN com_nalet_katalog_items e ON e.parent_id = of.id AND e.type = 'episode'
				CROSS JOIN LATERAL (SELECT bool_or(starts_with(p.path, $3) AND NOT p.added) AS here, bool_or(p.added) AS added
					FROM (SELECT f.path, EXISTS (SELECT 1 FROM unnest($4::text[]) d(dir) WHERE starts_with(f.path, d.dir)) AS added
						FROM (`+places+`) f(path)) p) w
			WHERE w.here OR (NOT w.added AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraryfolders o
				WHERE o.library_id = i.library_id AND NOT o.isdefault))))
		ORDER BY ($5 <> 0 AND i.year IS NOT NULL AND abs(i.year - $5) > 1), (i.library_id IS NULL OR i.library_id = $2) DESC, `+order+`i.createdat, i.id LIMIT 1`,
		sort, first, strings.TrimSuffix(xs.root, "/")+"/", added, year).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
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
