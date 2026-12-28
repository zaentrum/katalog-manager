package scanner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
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

// libraryFolder is an added folder of a library, as the walk meets it: its id,
// the folder's path, its library and that library's kind, and its name in the
// log. outside says that it lies outside the default folder, whose walk does
// not meet it.
type libraryFolder struct {
	id, dir, library, kind, name string
	outside                      bool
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

// Why a folder can't be reached (the specification's section Words).
const (
	folderNotMounted = "The volume “%s” is not mounted."
	folderGone       = "The folder can't be reached."
	folderEmpty      = "The folder is empty, but the catalog knows files in it."
)

// ignoredFolder is an added folder of a library a scan does not read as its
// library's, and why; unmounted: its volume is not there, path its path in it.
type ignoredFolder struct {
	name, library, why, path string
	unmounted                bool
}

// moreArrivals are the arrivals of the further storages, which are a part of the
// default folder with the layout v2: none with one storage.
func (s *Scanner) moreArrivals(v2 bool) []string {
	if !v2 {
		return nil
	}
	var out []string
	for _, p := range library.PathsOf(s.cfg).Storages()[1:] {
		out = append(out, absOf(p.Arrivals))
	}
	return out
}

// rootOf is which folder of the default folder path lies in: the first one, or
// the arrivals of a further storage.
func (w *walkState) rootOf(path string) string {
	for _, dir := range w.more {
		if library.Within(dir, path) {
			return dir
		}
	}
	return w.root
}

// addedFolders are the added folders a scan reads as their libraries', the
// longest path first: those inside root, the default folder, and those outside
// it, on whichever volume, which the scan walks after it. ignored are those it
// does not read, each with why: one on a volume that is not mounted; one that is
// root or holds it, as the files of the default folder are what their names say;
// one that the disk says is another of them, by a link or another spelling, or
// lies around or inside one, as each file would be met by two paths; and with the
// v2 layout (v2) one outside the arrivals, where nothing arrives. The arrivals of
// a further storage are the default folder too.
func (s *Scanner) addedFolders(ctx context.Context, root string, v2 bool) (out []libraryFolder, ignored []ignoredFolder, err error) {
	added, err := library.AddedFolders(ctx, s.st.Pool(), s.cfg)
	if err != nil || len(added) == 0 {
		return nil, nil, err
	}
	roots := append([]string{root}, s.moreArrivals(v2)...)
	var defs []library.Trail
	for _, dir := range roots {
		defs = append(defs, library.TrailOf(dir))
	}
	trails := []library.Trail{}
	for _, f := range added {
		dir, why := f.Dir, ""
		if dir != "" {
			if dir, err = filepath.Abs(dir); err != nil {
				return nil, nil, err
			}
		}
		inside, trail := dir != "" && slices.ContainsFunc(roots, func(root string) bool { return library.Within(root, dir) }), library.Trail{}
		if dir != "" {
			trail = library.TrailOf(dir)
		}
		// One whose path says it lies inside another is read as the inner one.
		again := func(o libraryFolder, at library.Trail) bool {
			return !library.Within(o.dir, dir) && !library.Within(dir, o.dir) && (trail.In(at) >= 0 || at.In(trail) >= 0)
		}
		switch {
		case dir == "":
			why = "its volume is not mounted"
		case slices.ContainsFunc(defs, func(def library.Trail) bool { return def.In(trail) >= 0 }):
			why = "it is or holds the default folder"
		case v2 && !inside:
			why = "it is outside the arrivals"
		case !inside && slices.ContainsFunc(defs, func(def library.Trail) bool { return trail.In(def) >= 0 }):
			why = "it lies inside the default folder, which knows it by another name"
		}
		for i, o := range out {
			if why == "" && again(o, trails[i]) {
				why = "it is, holds or lies inside " + o.name + ", by another path"
			}
		}
		if why != "" {
			ignored = append(ignored, ignoredFolder{f.Name(), f.LibraryID, why, f.Path, dir == ""})
			continue
		}
		trails = append(trails, trail)
		out = append(out, libraryFolder{id: f.ID, dir: dir, library: f.LibraryID, kind: f.Kind, name: f.Name(), outside: !inside})
	}
	return out, ignored, nil
}

// reach keeps of the folders a scan walked whether each can be reached, and why
// not: the default folder, at root ("": the scan does not walk it), and the
// added folders of the library only, or of every one. It is what the console
// says of a folder, and changes nothing a scan does: one res lists as passed over
// can't be reached, and else one without a file, by the scan's own rule.
func (s *Scanner) reach(ctx context.Context, root, only string, res *scanResult) {
	added, err := library.AddedFolders(ctx, s.st.Pool(), s.cfg)
	if err != nil {
		return
	}
	if root != "" {
		added = append(added, library.Folder{AddedFolder: store.AddedFolder{ID: store.DefaultFolder, LibraryID: only}, Dir: root})
	}
	for _, f := range added {
		if only != "" && f.LibraryID != only {
			continue
		}
		name := f.Name()
		if f.ID == store.DefaultFolder {
			name = root
		}
		why := s.whyNotReached(ctx, f, res.away[name], res.xs)
		if err := s.st.FolderReached(ctx, f.ID, why); err != nil {
			logf("scanner: whether the folder %s could be reached is not kept: %v", f.Dir, err)
		}
	}
}

// whyNotReached is why the folder f can't be reached, "" when it can. passed:
// the scan passed it over; xs is that scan's walk, nil for none.
func (s *Scanner) whyNotReached(ctx context.Context, f library.Folder, passed bool, xs *walkState) string {
	if f.Dir == "" {
		return fmt.Sprintf(folderNotMounted, f.Volume)
	} else if _, err := storage.ReadDir(f.Dir); err != nil {
		return folderGone
	} else if !holdsFile(f.Dir) {
		known := passed
		if !known && xs != nil {
			known, _ = s.knowsFilesIn(ctx, xs, f.Dir)
		} else if !known {
			known, _ = s.st.KnowsFilesUnder(ctx, f.Dir)
		}
		if known {
			return folderEmpty
		}
	} else if passed {
		return folderGone // it was, while the scan ran
	}
	return ""
}

// ReachDefault keeps of the default folder, at dir, whether it can be reached,
// as a scan of a first library keeps it, outside of one: after a look at the
// work folder (library.WorkTree). answered false: its disk did not answer, and
// it can't be reached.
func (s *Scanner) ReachDefault(ctx context.Context, dir string, answered bool) {
	why := folderGone
	if answered {
		why = s.whyNotReached(ctx, library.Folder{Dir: dir}, false, nil)
	}
	if err := s.st.FolderReached(ctx, store.DefaultFolder, why); err != nil && ctx.Err() == nil {
		logf("scanner: whether the folder %s could be reached is not kept: %v", dir, err)
	}
}

// movedAway reports whether the file at path, which the catalog does not know,
// is another library's now than the walk took it for: a folder was added or
// taken out of its library since the walk began. The scan started for that one
// takes it in, or none does; made here it would be in the wrong library.
func (s *Scanner) movedAway(ctx context.Context, xs *walkState, path string) (bool, error) {
	// Where the folders lie is read from the disk only if the catalog has others.
	rows, err := store.AddedFolders(ctx, s.st.Pool())
	if err != nil || slices.EqualFunc(rows, xs.added, func(a, b store.AddedFolder) bool {
		return a.ID == b.ID && a.LibraryID == b.LibraryID && a.Name() == b.Name()
	}) {
		return false, err
	}
	was, _, _ := xs.folderOf(path)
	now, _, err := s.addedFolders(ctx, xs.root, xs.v2)
	if err != nil {
		return false, err
	}
	is, _, _ := (&walkState{folders: now}).folderOf(path)
	if was.id == is.id {
		return false, nil
	}
	logf("scanner: %s is left to the next scan: its folder was added to a library, or taken out of one, during this one", path)
	return true, nil
}

// walkFolder walks an added folder outside the default folder, where every file
// is what its library's kind says. A folder that is not there, or cannot be
// read, is passed over with a line in the log, and what the catalog knows of
// its files stays: so it does of one without a file, as the folder of a volume
// that is not mounted there is empty. went says that it was walked to its end.
func (s *Scanner) walkFolder(ctx context.Context, f libraryFolder, xs *walkState, res *scanResult, visit fs.WalkDirFunc) (went bool, err error) {
	if _, err := storage.ReadDir(f.dir); err != nil {
		logf("scanner: the folder %s of the library %s is passed over, it can't be read: %v", f.name, f.library, err)
		res.passesFolder(ctx, f.name)
		xs.unread = append(xs.unread, f.dir)
		return false, nil
	}
	return s.walkRoot(ctx, f.dir, f.name, xs, res, visit)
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
// the v2 layout took into the library has no such place left; the folder kept
// with it says it then (migration 065), also when that folder was taken out of
// its library since: such an episode is never the default folder's. Where that
// is unknown it counts where nothing says otherwise: it is known in no added
// folder, and its library has none. One whose year is known
// and more than one from year, the year the show's folder names (0: none), is
// another show of the name: enrichment often gives a series the year next to
// its folder's. The first library's of another year is taken where none fits,
// as a show of one library is found by its name.
//
// Of several the one made under the name comes before one that only has it as
// a name, then the one made first, then the lowest id. No move, scan or
// enrichment changes these of a series, so every scan takes the same one. With
// the files beside titles (besides, migration 071) a sort title or a year a
// details file gave counts for nothing (store.SeriesNameSQL).
func (s *Scanner) defaultSeries(ctx context.Context, q store.Querier, xs *walkState, sort string, year int, first string,
	byScanTitle, besides bool) (string, error) {
	added := []string{}
	for _, f := range xs.folders {
		added = append(added, strings.TrimSuffix(f.dir, "/")+"/")
	}
	join, named, dated := "", "i.sorttitle = $1", "i.year"
	if besides {
		join, named, dated = store.SeriesNameSQL()
	}
	name, order := named, ""
	if byScanTitle {
		name, order = "(i.scantitle = $1 OR "+named+")", "(i.scantitle = $1) DESC NULLS LAST, "
	}
	args := []any{sort, first, strings.TrimSuffix(xs.root, "/") + "/", added, year}
	// The default folder is the one, or with further storages the arrivals of
	// each, where an original lay in those of its title's storage.
	inside := func(path string) string { return `starts_with(` + path + `, $3)` }
	root := "$3"
	if len(xs.more) > 0 {
		roots, ids := []string{args[2].(string)}, []string{""}
		for _, dir := range xs.more {
			roots, ids = append(roots, strings.TrimSuffix(dir, "/")+"/"), append(ids, library.PathsOf(s.cfg).Holding(dir).StorageID())
		}
		args = append(args, roots, ids)
		inside = func(path string) string {
			return `EXISTS (SELECT 1 FROM unnest($6::text[]) r(root) WHERE starts_with(` + path + `, r.root))`
		}
		root = `COALESCE((SELECT r.root FROM unnest($6::text[], $7::text[]) r(root, id) WHERE r.id = ` + store.StorageIDSQL("e") + `), $3)`
	}
	places := `SELECT a.path FROM com_nalet_katalog_playbackassets a WHERE a.item_id = e.id`
	kept := ""
	if xs.v2 {
		places += ` UNION ALL SELECT o.arrivalpath FROM com_nalet_katalog_itemsources o
				WHERE o.item_id = e.id AND o.arrivalpath IS NOT NULL
			UNION ALL SELECT ` + root + ` || o.librarypath FROM com_nalet_katalog_itemsources o
				WHERE o.item_id = e.id AND o.librarypath IS NOT NULL`
	}
	if xs.v2 && xs.folderIDs {
		kept = ` UNION ALL SELECT o.folder_id = '` + store.DefaultFolder + `', o.folder_id <> '` + store.DefaultFolder + `'
			FROM com_nalet_katalog_itemsources o
			WHERE o.item_id = e.id AND o.folder_id IS NOT NULL AND o.librarypath IS NULL
				AND (o.arrivalpath IS NULL OR NOT ` + inside("o.arrivalpath") + `)`
	}
	var id string
	err := q.QueryRow(ctx, `SELECT i.id FROM com_nalet_katalog_items i `+join+`
		LEFT JOIN com_nalet_katalog_libraries l ON l.id = i.library_id AND l.kind = 'shows' AND l.deletedat IS NULL
		WHERE i.type = 'series' AND `+name+` AND (i.library_id IS NULL OR i.library_id = $2
			OR l.id IS NOT NULL AND ($5::int = 0 OR (`+dated+`) IS NULL OR abs((`+dated+`) - $5) <= 1) AND EXISTS (
			SELECT 1 FROM (SELECT i.id UNION ALL
					SELECT s.id FROM com_nalet_katalog_items s WHERE s.parent_id = i.id AND s.type = 'season') of(id)
				JOIN com_nalet_katalog_items e ON e.parent_id = of.id AND e.type = 'episode'
				CROSS JOIN LATERAL (SELECT bool_or(k.here) AS here, bool_or(k.added) AS added FROM (
					SELECT `+inside("p.path")+` AND NOT p.added, p.added
					FROM (SELECT f.path, EXISTS (SELECT 1 FROM unnest($4::text[]) d(dir) WHERE starts_with(f.path, d.dir)) AS added
						FROM (`+places+`) f(path)) p`+kept+`) k(here, added)) w
			WHERE w.here OR (NOT w.added AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraryfolders o
				WHERE o.library_id = i.library_id AND NOT o.isdefault))))
		ORDER BY ($5 <> 0 AND (`+dated+`) IS NOT NULL AND abs((`+dated+`) - $5) > 1), (i.library_id IS NULL OR i.library_id = $2) DESC, `+order+`i.createdat, i.id LIMIT 1`,
		args...).Scan(&id)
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
