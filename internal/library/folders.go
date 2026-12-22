package library

import (
	"context"
	"path/filepath"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Where the folders of the libraries lie, and which of them an original was
// taken in from (change L.C5 of the specification, migration 065).

// Folder is a folder an admin added to a library, and the directory it is:
// "" for one on a volume that is not mounted.
type Folder struct {
	store.AddedFolder
	Dir string
}

// AddedFolders are the folders the libraries have besides the default folder,
// each with its directory as cfg says the volumes are mounted.
func AddedFolders(ctx context.Context, q Querier, cfg config.Config) ([]Folder, error) {
	added, err := store.AddedFolders(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]Folder, 0, len(added))
	for _, f := range added {
		out = append(out, Folder{AddedFolder: f, Dir: cfg.VolumeFolder(f.Volume, f.Path)})
	}
	// One inside another, which no operation makes, is asked first.
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Dir) > len(out[j].Dir) })
	return out, nil
}

// FolderDirs are the directories of the added folders whose volume is
// mounted.
func FolderDirs(folders []Folder) []string {
	var out []string
	for _, f := range folders {
		if f.Dir != "" {
			out = append(out, f.Dir)
		}
	}
	return out
}

// FolderAt is the added folder the file at path lies in, nil for none.
func FolderAt(folders []Folder, path string) *Folder {
	for i, f := range folders {
		if f.Dir != "" && Within(f.Dir, path) {
			return &folders[i]
		}
	}
	return nil
}

// folderOf is the folder an original at path is of: the id of an added one,
// store.DefaultFolder, or "" where path tells none: in no library's folder, or
// in a place of the platform's own.
//
// The default folder is the arrivals or, before the v2 layout and for a file
// its adoption has yet to move, the media root. A folder inside the one is the
// folder of the same path inside the other, whichever of the two the layout
// has the folders lie in now.
func (p Paths) folderOf(added []Folder, path string) string {
	if p.cfg == nil || path == "" || !filepath.IsAbs(path) {
		return ""
	}
	path = filepath.Clean(path)
	if f := FolderAt(added, path); f != nil {
		return f.ID
	}
	roots := []string{p.Arrivals, p.cfg.NFSRoot}
	for i, root := range roots {
		if !Within(root, path) {
			continue
		}
		if i == 1 && (p.InRecord(path) || Within(p.Work, path) || Within(p.cfg.PackagesRoot, path)) {
			return ""
		}
		if rel, err := filepath.Rel(filepath.Clean(root), path); err == nil && roots[1-i] != "" {
			if f := FolderAt(added, filepath.Join(roots[1-i], rel)); f != nil {
				return f.ID
			}
		}
		return store.DefaultFolder
	}
	return ""
}

// placesOf are where the original of the source s lies or lay among the
// folders, as far as its row says.
func (p Paths) placesOf(s *Source) []string {
	var out []string
	if s.ArrivalPath != nil && !p.InRecord(*s.ArrivalPath) {
		out = append(out, *s.ArrivalPath)
	}
	if s.LibraryPath != nil && *s.LibraryPath != "" && p.Arrivals != "" {
		out = append(out, filepath.Join(p.Arrivals, filepath.FromSlash(*s.LibraryPath)))
	}
	return out
}

// KeepFolder keeps with the source sourceID the folder its original is of: the
// first that one of places tells, where the original lies or lay. One that is
// kept already stays, unless the original moved there (moved). Where no place
// tells a folder, nothing changes. A catalog without migration 065 keeps none.
func (p Paths) KeepFolder(ctx context.Context, q Querier, sourceID string, moved bool, places ...string) error {
	if p.cfg == nil || len(places) == 0 {
		return nil
	}
	if ready, err := store.SourceFoldersReady(ctx, q); err != nil || !ready {
		return err
	}
	added, err := AddedFolders(ctx, q, *p.cfg)
	if err != nil {
		return err
	}
	for _, place := range places {
		if folder := p.folderOf(added, place); folder != "" {
			_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET folder_id = $2::varchar
				WHERE id = $1 AND (folder_id IS NULL OR $3 AND folder_id <> $2::varchar)`, sourceID, folder, moved)
			return err
		}
	}
	return nil
}

// KeepFolderOf is KeepFolder of the source s by what its row says, asked
// before that is taken from the row.
func (p Paths) KeepFolderOf(ctx context.Context, q Querier, s *Source) error {
	return p.KeepFolder(ctx, q, s.ID, false, p.placesOf(s)...)
}

// knownFoldersBatch is how many sources KnownFolders reads and writes at once.
const knownFoldersBatch = 1000

// KnownFolders gives the sources from before migration 065 their folder where
// it is certain, and answers how many got one. It is certain while the row
// says where the original lies, or lay among the arrivals; an original whose
// record took that from its row keeps none, and neither does one that is gone
// from a place a folder was added at only later. It writes a batch a
// statement, no more than the column, and only where none is kept: it may be
// cut short, run again and run beside every other writer.
func (p Paths) KnownFolders(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	if ready, err := store.SourceFoldersReady(ctx, pool); err != nil || !ready {
		return 0, err
	}
	kept, after := 0, ""
	for {
		added, err := AddedFolders(ctx, pool, *p.cfg)
		if err != nil {
			return kept, err
		}
		made := map[string]time.Time{}
		for _, f := range added {
			made[f.ID] = f.CreatedAt
		}
		rows, err := pool.Query(ctx, `SELECT id, arrivalpath, librarypath, state IN ('present', 'retiring', 'superseded'), createdat
			FROM com_nalet_katalog_itemsources
			WHERE id > $1 AND folder_id IS NULL AND (arrivalpath IS NOT NULL OR librarypath IS NOT NULL)
			ORDER BY id LIMIT $2`, after, knownFoldersBatch)
		if err != nil {
			return kept, err
		}
		read, ids, folders := 0, []string{}, []string{}
		for rows.Next() {
			var s Source
			var there bool
			var created time.Time
			if err := rows.Scan(&s.ID, &s.ArrivalPath, &s.LibraryPath, &there, &created); err != nil {
				rows.Close()
				return kept, err
			}
			read, after = read+1, s.ID
			for _, place := range p.placesOf(&s) {
				folder := p.folderOf(added, place)
				if folder == "" {
					continue
				}
				if since, ok := made[folder]; !ok || there || !created.Before(since) {
					ids, folders = append(ids, s.ID), append(folders, folder)
				}
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return kept, err
		}
		if len(ids) > 0 {
			tag, err := pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources s SET folder_id = k.folder
				FROM unnest($1::varchar[], $2::varchar[]) AS k(id, folder) WHERE s.id = k.id AND s.folder_id IS NULL`, ids, folders)
			if err != nil {
				return kept, err
			}
			kept += int(tag.RowsAffected())
		}
		if read < knownFoldersBatch {
			return kept, nil
		}
	}
}
