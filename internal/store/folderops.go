package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

// The operations on the folders of the libraries (change L.C5 of the
// specification). None of them deletes or moves a file, or deletes a title.
// Where a folder may lie says the caller (NewFolder.Place), who knows where the
// volumes are mounted.

// MaxLibraryFolders is the most folders a library has, the default folder
// among them.
const MaxLibraryFolders = 20

// The codes an operation on a library's folders is refused with (the
// specification's section Words).
const (
	RefusedVolumeUnknown  = "VOLUME_UNKNOWN"
	RefusedFolderNotFound = "FOLDER_NOT_FOUND"
	RefusedFolderTaken    = "FOLDER_TAKEN"
	RefusedFolderNested   = "FOLDER_NESTED"
	RefusedFolderReserved = "FOLDER_RESERVED"
	RefusedFolderOutside  = "FOLDER_OUTSIDE"
	RefusedFolderArrivals = "FOLDER_ARRIVALS"
	RefusedFolderLimit    = "FOLDER_LIMIT"
	RefusedFolderDefault  = "FOLDER_DEFAULT"
	RefusedLayoutFolders  = "LAYOUT_FOLDERS"
)

// FolderPlace is where a folder a library is given lies: its volume, its path
// inside it and its directory; Default says that it is the default folder,
// which keeps no volume and no path, More are the further directories it lies at,
// the arrivals of the further storages, and Except are the directories of the
// added folders inside it, whose files are not its own.
type FolderPlace struct {
	Volume, Path, Dir string
	Default           bool
	More, Except      []string
}

// NewFolder is a folder to add to a library. Place says where it lies, or
// refuses it (LibraryRefused): it is asked in the transaction that adds the
// folder, under the lock of the libraries, and reads the catalog by q.
// MoveTitles moves the titles already made from the files in it into the
// library too.
type NewFolder struct {
	Place      func(ctx context.Context, q Querier, l *Library) (*FolderPlace, error)
	MoveTitles bool
}

// addFolder adds the folder f to the library l, by by. It answers how many
// movies and series moved with it.
func addFolder(ctx context.Context, tx pgx.Tx, l *Library, f NewFolder, by string) (moved int32, err error) {
	p, err := f.Place(ctx, tx, l)
	if err != nil {
		return 0, err
	}
	var volume, path *string
	if !p.Default {
		volume, path = &p.Volume, &p.Path
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path, isdefault, createdby)
		VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, $5) RETURNING id`, l.ID, volume, path, p.Default, by).Scan(&id); err != nil {
		return 0, err
	}
	// An original that lies in the folder is of it from now on.
	if ready, err := SourceFoldersReady(ctx, tx); err != nil {
		return 0, err
	} else if ready && !p.Default {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET folder_id = $1::varchar
			WHERE starts_with(arrivalpath, $2) AND state IN ('present', 'retiring', 'superseded')
				AND folder_id IS DISTINCT FROM $1::varchar`, id, dirPrefix(p.Dir)); err != nil {
			return 0, err
		}
	}
	if !f.MoveTitles {
		return 0, nil
	}
	return moveTitlesUnder(ctx, tx, l, p)
}

// moveTitlesUnder moves the titles made from the files in the folder p into
// the library l: into a movies library the movies, into a shows library the
// series with an episode's file there, whole. A title of the other kind stays.
func moveTitlesUnder(ctx context.Context, tx pgx.Tx, l *Library, p *FolderPlace) (int32, error) {
	except := []string{}
	for _, d := range p.Except {
		except = append(except, dirPrefix(d))
	}
	in, args := `starts_with(a.path, $1)`, []any{dirPrefix(p.Dir), except, l.Kind, l.ID}
	if len(p.More) > 0 {
		more := []string{}
		for _, d := range p.More {
			more = append(more, dirPrefix(d))
		}
		in = `(` + in + ` OR EXISTS (SELECT 1 FROM unnest($5::text[]) AS m(dir) WHERE starts_with(a.path, m.dir)))`
		args = append(args, more)
	}
	under := `SELECT CASE WHEN $3 = 'movies' THEN CASE WHEN lower(btrim(i.type)) = 'movie' THEN i.id END
				WHEN lower(btrim(u.type)) = 'series' THEN u.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END
			FROM com_nalet_katalog_playbackassets a
			JOIN com_nalet_katalog_items i ON i.id = a.item_id
			LEFT JOIN com_nalet_katalog_items u ON u.id = i.parent_id
			LEFT JOIN com_nalet_katalog_items g ON g.id = u.parent_id
			WHERE a.isprimary AND ` + in + `
				AND NOT EXISTS (SELECT 1 FROM unnest($2::text[]) AS x(dir) WHERE starts_with(a.path, x.dir))`
	rows, err := tx.Query(ctx, `SELECT id FROM com_nalet_katalog_items WHERE library_id IS DISTINCT FROM $4 AND id IN (`+under+`)
		ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET library_id = $2
		WHERE id = ANY($1) AND library_id IS DISTINCT FROM $2`, ids, l.ID)
	return int32(tag.RowsAffected()), err
}

// AddLibraryFolder adds the folder f to the library id, by by. Without
// f.MoveTitles it changes no title; it answers how many movies and series
// moved. It is done while the library is as seen.
func (s *Store) AddLibraryFolder(ctx context.Context, id string, f NewFolder, by string, seen ...Seen) (out *Library, moved int32, err error) {
	err = s.onLibraries(ctx, func(tx pgx.Tx) error {
		l, err := theLibrary(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := l.changed(whatWasSeen(seen).Fingerprint); err != nil {
			return err
		}
		if moved, err = addFolder(ctx, tx, l, f, by); err != nil {
			return err
		}
		if err := touchLibrary(ctx, tx, id, by); err != nil {
			return err
		}
		if out, err = oneLibrary(ctx, tx, id); err != nil {
			return err
		}
		for _, f := range out.Folders {
			if !slices.ContainsFunc(l.Folders, func(was LibraryFolder) bool { return was.ID == f.ID }) {
				out.Added = f.ID
			}
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out, moved, nil
}

// RemoveLibraryFolder takes the folder out of the library id, by by: the
// catalog looks there no more. The titles made from its files stay in their
// library, with their files, and an original keeps the folder's id. The
// default folder is not taken out. It answers the folder too. It is done while
// the library is as seen.
func (s *Store) RemoveLibraryFolder(ctx context.Context, id, folder, by string, seen ...Seen) (out *Library, was *LibraryFolder, err error) {
	err = s.onLibraries(ctx, func(tx pgx.Tx) error {
		l, err := theLibrary(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := l.changed(whatWasSeen(seen).Fingerprint); err != nil {
			return err
		}
		i := slices.IndexFunc(l.Folders, func(f LibraryFolder) bool { return f.ID == folder })
		if i < 0 {
			return &LibraryRefused{Code: RefusedNotFound, What: "unknown folder of the library " + id + ": " + folder}
		}
		if was = &l.Folders[i]; was.Default {
			return refused(RefusedFolderDefault)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_libraryfolders WHERE id = $1`, folder); err != nil {
			return err
		}
		if err := touchLibrary(ctx, tx, id, by); err != nil {
			return err
		}
		out, err = oneLibrary(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return out, was, nil
}

// theLibrary is the library id; NOT_FOUND without one.
func theLibrary(ctx context.Context, q querier, id string) (*Library, error) {
	if id != "" {
		if l, err := oneLibrary(ctx, q, id); err != nil || l != nil {
			return l, err
		}
	}
	return nil, &LibraryRefused{Code: RefusedNotFound, What: "unknown library: " + id}
}

func touchLibrary(ctx context.Context, tx pgx.Tx, id, by string) error {
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_libraries SET modifiedat = now(), modifiedby = $2 WHERE id = $1`, id, by)
	return err
}

// PutFolder has the added folder id lie at the path on the volume from now on,
// as the change of the library's layout has it (library.MoveFolders).
func PutFolder(ctx context.Context, q Querier, id, volume, path string) error {
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_libraryfolders SET volume = $2, path = $3,
		reachable = NULL, unreachablesince = NULL, unreachablereason = NULL WHERE id = $1 AND NOT isdefault`, id, volume, path)
	return err
}

// FolderReached keeps what a scan found of the added folder id, or of the
// default folder (DefaultFolder) in every library that has it: "" that it
// could be reached, else why not. Since when it can't is when the first scan
// of those in a row said so.
func (s *Store) FolderReached(ctx context.Context, id, why string) error {
	_, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_libraryfolders SET reachable = ($2 = ''),
			unreachablesince = CASE WHEN $2 = '' THEN NULL ELSE COALESCE(unreachablesince, now()) END,
			unreachablereason = NULLIF($2, '')
		WHERE (id = $1 OR isdefault AND $1 = '`+DefaultFolder+`')
			AND (reachable IS DISTINCT FROM ($2 = '') OR unreachablereason IS DISTINCT FROM NULLIF($2, ''))`, id, why)
	if undefinedTable(err) { // a catalog without migration 061
		return nil
	}
	return err
}

// KnowsFilesUnder reports whether the catalog knows a title's file in dir.
func (s *Store) KnowsFilesUnder(ctx context.Context, dir string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets
		WHERE isprimary AND starts_with(path, $1))`, dirPrefix(dir)).Scan(&ok)
	return ok, err
}

// dirPrefix is what the path of every file in dir begins with.
func dirPrefix(dir string) string {
	for len(dir) > 0 && dir[len(dir)-1] == '/' {
		dir = dir[:len(dir)-1]
	}
	return dir + "/"
}

// UnderLibrariesLock runs f in a transaction under the lock the libraries
// change under (onLibraries), also on a catalog that keeps none: a change of
// the library's layout, which says where the default folder lies, and a
// folder added, whose rules read it, so see one another.
func (s *Store) UnderLibrariesLock(ctx context.Context, f func(tx pgx.Tx) error) error {
	return Again(func() error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()))`); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// IsRefused reports whether err is an operation on libraries refused with the
// code.
func IsRefused(err error, code string) bool {
	var no *LibraryRefused
	return errors.As(err, &no) && no.Code == code
}
