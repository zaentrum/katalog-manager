package store

import (
	"context"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The tables db/migrations/061_libraries.sql creates: the catalog's
// libraries, each a named part of it that holds movies or shows, and their
// folders. A title names its library in its library_id. (What this service
// calls the library elsewhere, library.go too, is the record of the titles'
// files.)
const (
	LibrariesTable      = "com_nalet_katalog_libraries"
	LibraryFoldersTable = "com_nalet_katalog_libraryfolders"
)

// The kinds of library: a movie belongs to one of movies; a series, a season
// and an episode to one of shows; an item of another type to none.
const (
	LibraryOfMovies = "movies"
	LibraryOfShows  = "shows"
)

// LibraryKind is the kind of library an item of the type typ belongs to, ""
// for none, as the catalog's com_nalet_katalog_library_kind says it.
func LibraryKind(typ string) string {
	switch typ {
	case "movie":
		return LibraryOfMovies
	case "series", "season", "episode":
		return LibraryOfShows
	}
	return ""
}

// MediaVolume is the name of the volume the media claim is, on which the
// default folder lies.
const MediaVolume = "media"

// AddedFolder is a folder of a library besides the default folder: a volume
// and a path inside it, with its library, that library's name and kind, and
// when it was added.
type AddedFolder struct {
	ID, LibraryID, Library, Kind, Volume, Path string
	CreatedAt                                  time.Time
}

// Name is the folder as the catalog writes it: archive:/films.
func (f AddedFolder) Name() string { return f.Volume + ":" + f.Path }

// AddedFolders are the folders the libraries have besides the default folder;
// none on a catalog without migration 061. Where each lies says
// library.AddedFolders.
func AddedFolders(ctx context.Context, q Querier) ([]AddedFolder, error) {
	if ok, err := librariesReady(ctx, q); err != nil || !ok {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT f.id, l.id, l.name, l.kind, f.volume, f.path, f.createdat
		FROM com_nalet_katalog_libraryfolders f
		JOIN com_nalet_katalog_libraries l ON l.id = f.library_id AND l.deletedat IS NULL
		WHERE NOT f.isdefault AND f.volume IS NOT NULL AND f.path IS NOT NULL ORDER BY f.volume, f.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AddedFolder
	for rows.Next() {
		var f AddedFolder
		if err := rows.Scan(&f.ID, &f.LibraryID, &f.Library, &f.Kind, &f.Volume, &f.Path, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// librariesReady reports whether migration 061 is in place: its tables and
// indexes, the items' library_id, its functions and its triggers.
func librariesReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM unnest($1::text[]) AS r(name) WHERE to_regclass(r.name) IS NOT NULL) = cardinality($1::text[])
		AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = to_regclass('com_nalet_katalog_items')
		            AND a.attname = 'library_id' AND a.attnum > 0 AND NOT a.attisdropped)
		AND (SELECT count(DISTINCT p.proname) FROM pg_proc p
		     WHERE p.proname = ANY($2::text[]) AND pg_function_is_visible(p.oid)) = cardinality($2::text[])
		AND (SELECT count(*) FROM pg_trigger g WHERE g.tgrelid = to_regclass('com_nalet_katalog_items')
		     AND g.tgname IN ('item_placed', 'item_placed_again')) = 2`,
		[]string{LibrariesTable, LibraryFoldersTable, "idx_libraries_name", "idx_libraryfolders_library",
			"idx_libraryfolders_default", "idx_items_library"},
		[]string{"com_nalet_katalog_library_kind", "com_nalet_katalog_first_library", "com_nalet_katalog_item_placed"}).Scan(&ok)
	return ok, err
}

// titlesPlaced reports whether every title has its library, on a catalog
// that has migration 061.
func titlesPlaced(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items
		WHERE library_id IS NULL AND com_nalet_katalog_library_kind(type) IS NOT NULL)`).Scan(&ok)
	return ok, err
}

// LibrariesReady reports whether migrations 061 and 062 are in place: the
// catalog keeps libraries, and every title has its own.
func (s *Store) LibrariesReady(ctx context.Context) (bool, error) {
	if ok, err := librariesReady(ctx, s.pool); err != nil || !ok {
		return false, err
	}
	return titlesPlaced(ctx, s.pool)
}

// libraryMovesReady reports whether migration 063 is in place: its triggers,
// and its function that places a title, which 061 applied again replaces with
// its own.
func libraryMovesReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_proc WHERE oid = to_regproc('com_nalet_katalog_item_placed')
		        AND prosrc LIKE '%migration 063%')
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_items')
		            AND tgname = 'item_carried')
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass('com_nalet_katalog_libraryfolders')
		            AND tgname = 'one_default_folder')`).Scan(&ok)
	return ok, err
}

// EnsureLibraries applies db/migrations/061_libraries.sql when any of its
// objects is missing, then 062_first_libraries.sql when a title has no
// library: the first libraries of a catalog from before them, with every
// title in the one of its kind. Then 063_library_moves.sql, the rules a title
// moved between libraries is held to. Each is one transaction under the
// migrations' lock (applyLocked): of instances that start at once one applies
// it, and one cut short leaves the catalog as it was, for the next start.
// Without 061 and 062 no title has a library; without 063 no operation changes
// a library.
func (s *Store) EnsureLibraries(ctx context.Context) error {
	if err := s.applyLocked(ctx, librariesReady, migrations.Libraries); err != nil {
		return err
	}
	if err := s.applyLocked(ctx, titlesPlaced, migrations.FirstLibraries); err != nil {
		return err
	}
	return s.applyLocked(ctx, libraryMovesReady, migrations.LibraryMoves)
}

// HasFirstLibrary reports whether a library of the kind has the default folder.
// It needs migration 061.
func (s *Store) HasFirstLibrary(ctx context.Context, kind string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
		JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault
		WHERE l.kind = $1 AND l.deletedat IS NULL)`, kind).Scan(&ok)
	return ok, err
}

// FirstLibrary is the id of the first library of the kind, the one that has
// the default folder, which the catalog makes when there is none. It needs
// migration 061.
func (s *Store) FirstLibrary(ctx context.Context, kind string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT com_nalet_katalog_first_library($1)`, kind).Scan(&id)
	return id, err
}
