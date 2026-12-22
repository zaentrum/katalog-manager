package store

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"
)

// The operations on libraries (change L.C3 of the specification): they list
// them, make, change and delete one, and move titles between them. None of
// them deletes a title or a file. The rules of what a title's library is are
// the database's, for every writer (db/migrations/063_library_moves.sql).

// MaxLibraries is the most libraries the catalog keeps, and MaxMovedTitles
// the most titles one move takes.
const (
	MaxLibraries   = 50
	MaxMovedTitles = 500
)

// The codes an operation on libraries is refused with (the specification's
// section Words).
const (
	RefusedNotFound         = "NOT_FOUND"
	RefusedLibraryName      = "LIBRARY_NAME"
	RefusedLibraryNameTaken = "LIBRARY_NAME_TAKEN"
	RefusedLibraryID        = "LIBRARY_ID"
	RefusedLibraryIDTaken   = "LIBRARY_ID_TAKEN"
	RefusedLibraryLimit     = "LIBRARY_LIMIT"
	RefusedLibraryNotEmpty  = "LIBRARY_NOT_EMPTY"
	RefusedLibraryItself    = "LIBRARY_ITSELF"
	RefusedLibraryKind      = "LIBRARY_KIND"
	RefusedTitleNotMovable  = "TITLE_NOT_MOVABLE"
	RefusedScanInterval     = "SCAN_INTERVAL"
)

// LibraryRefused is an operation on libraries refused, nothing changed: its
// code, and what was not found. Unread says of a FOLDER_NESTED that a folder of
// the library What can't be read: whether one holds the other is not known.
type LibraryRefused struct {
	Code, What string
	Unread     bool
	// Loose is a library that holds no title, but seasons or episodes without
	// their series.
	Loose bool
}

func (e *LibraryRefused) Error() string {
	if e.Unread {
		return e.Code + ": a folder of the library " + e.What + " can't be read"
	}
	if e.What != "" {
		return e.Code + ": " + e.What
	}
	return e.Code
}

func refused(code string) error { return &LibraryRefused{Code: code} }

// ErrNoLibraries is a catalog without migration 061, which keeps none, or
// without 063, which holds a change of them to its rules.
var ErrNoLibraries = errors.New("libraries can't be changed: migrations 061 and 063 are not both applied")

// Library is a library that is not deleted: First when it has the default
// folder, Titles its movies or its series, Holds when any item is in it, also
// an episode without its series.
type Library struct {
	ID, Name, Kind, ScanMode string
	ScanInterval             int32
	First, Holds             bool
	Titles                   int32
	Folders                  []LibraryFolder
	// Added is the id of the folder AddLibraryFolder gave it, in its answer
	// alone.
	Added string
}

// LibraryFolder is a folder of a library. The default folder holds no volume
// and no path: the service's configuration names it. Reachable is what the
// last scan found, nil before one said; UnreachableSince and
// UnreachableReason since when it can't be reached and why.
type LibraryFolder struct {
	ID, LibraryID     string
	Volume, Path      *string
	Default           bool
	Reachable         *bool
	UnreachableSince  *time.Time
	UnreachableReason *string
}

// Libraries are the libraries, by name, or with id the one of that id; none
// on a catalog without migration 061.
func (s *Store) Libraries(ctx context.Context, id string) ([]*Library, error) {
	if ok, err := librariesReady(ctx, s.pool); err != nil || !ok {
		return nil, err
	}
	return librariesIn(ctx, s.pool, id)
}

func librariesIn(ctx context.Context, q querier, id string) ([]*Library, error) {
	rows, err := q.Query(ctx, `SELECT l.id, l.name, l.kind, l.scanmode, l.scaninterval,
			EXISTS (SELECT 1 FROM com_nalet_katalog_libraryfolders f WHERE f.library_id = l.id AND f.isdefault),
			EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.library_id = l.id),
			(SELECT count(*) FROM com_nalet_katalog_items i WHERE i.library_id = l.id
				AND lower(btrim(i.type)) = CASE l.kind WHEN 'movies' THEN 'movie' ELSE 'series' END)::int
		FROM com_nalet_katalog_libraries l WHERE l.deletedat IS NULL AND ($1 = '' OR l.id = $1)
		ORDER BY lower(l.name), l.id`, id)
	if err != nil {
		return nil, err
	}
	var out []*Library
	var ids []string
	byID := map[string]*Library{}
	for rows.Next() {
		l := &Library{}
		if err := rows.Scan(&l.ID, &l.Name, &l.Kind, &l.ScanMode, &l.ScanInterval, &l.First, &l.Holds, &l.Titles); err != nil {
			rows.Close()
			return nil, err
		}
		out, ids, byID[l.ID] = append(out, l), append(ids, l.ID), l
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	folders, err := q.Query(ctx, `SELECT id, library_id, volume, path, isdefault, reachable, unreachablesince, unreachablereason
		FROM com_nalet_katalog_libraryfolders WHERE library_id = ANY($1) ORDER BY isdefault DESC, volume, path, id`, ids)
	if err != nil {
		return nil, err
	}
	defer folders.Close()
	for folders.Next() {
		var f LibraryFolder
		if err := folders.Scan(&f.ID, &f.LibraryID, &f.Volume, &f.Path, &f.Default, &f.Reachable, &f.UnreachableSince,
			&f.UnreachableReason); err != nil {
			return nil, err
		}
		byID[f.LibraryID].Folders = append(byID[f.LibraryID].Folders, f)
	}
	return out, folders.Err()
}

// TitlesUnder counts the movies and the series of the library libraryID that
// have a file under dir and under none of except.
func (s *Store) TitlesUnder(ctx context.Context, libraryID, dir string, except []string) (int32, error) {
	under := func(d string) string {
		return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSuffix(d, "/")) + "/%"
	}
	not := []string{}
	for _, d := range except {
		not = append(not, under(d))
	}
	var n int32
	err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT CASE WHEN lower(btrim(i.type)) = 'movie' THEN i.id
			WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END)::int
		FROM com_nalet_katalog_playbackassets a
		JOIN com_nalet_katalog_items i ON i.id = a.item_id
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		WHERE i.library_id = $1 AND a.isprimary AND a.path LIKE $2 ESCAPE '\'
			AND NOT EXISTS (SELECT 1 FROM unnest($3::text[]) AS x(prefix) WHERE a.path LIKE x.prefix ESCAPE '\')`,
		libraryID, under(dir), not).Scan(&n)
	return n, err
}

// TitleLibrary is a title's library: its id and its name.
type TitleLibrary struct{ ID, Name string }

// LibrariesOf are the libraries of the items ids, by item; an item of no
// library has none.
func (s *Store) LibrariesOf(ctx context.Context, ids []string) (map[string]TitleLibrary, error) {
	out := map[string]TitleLibrary{}
	if ok, err := librariesReady(ctx, s.pool); err != nil || !ok {
		return out, err
	}
	rows, err := s.pool.Query(ctx, `SELECT i.id, l.id, l.name FROM com_nalet_katalog_items i
		JOIN com_nalet_katalog_libraries l ON l.id = i.library_id AND l.deletedat IS NULL WHERE i.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item string
		var l TitleLibrary
		if err := rows.Scan(&item, &l.ID, &l.Name); err != nil {
			return nil, err
		}
		out[item] = l
	}
	return out, rows.Err()
}

// NewLibrary is a library to make. Without an ID it is made of the name;
// without a scan mode it is watch, without an interval 60 minutes. Folder is
// its first folder, nil for none: refused, the library is not made either.
type NewLibrary struct {
	Name, Kind   string
	ID, ScanMode *string
	ScanInterval *int32
	Folder       *NewFolder
}

// libraryIDPattern is what a library's id is.
var libraryIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// idOfName is the id made of a library's name: its letters in lower case
// without their marks, its digits, and a hyphen for every run of anything
// else. A name without a letter to begin with begins with the kind.
func idOfName(name, kind string) string {
	var b strings.Builder
	gap := false
	for _, r := range norm.NFKD.String(strings.ToLower(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if gap && b.Len() > 0 {
				b.WriteByte('-')
			}
			gap = false
			b.WriteRune(r)
		case unicode.Is(unicode.Mn, r): // a mark: its letter stays
		default:
			gap = true
		}
	}
	id := b.String()
	if id == "" {
		return kind
	}
	if id[0] < 'a' || id[0] > 'z' {
		id = kind + "-" + id
	}
	return cutID(id, 32)
}

// cutID is id cut to n bytes, ending in no hyphen.
func cutID(id string, n int) string {
	if len(id) > n {
		id = id[:n]
	}
	return strings.TrimRight(id, "-")
}

func libraryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 60 || strings.ContainsRune(name, 0) {
		return "", refused(RefusedLibraryName)
	}
	return name, nil
}

func scanInterval(minutes *int32) error {
	if minutes != nil && (*minutes < 1 || *minutes > 10080) {
		return refused(RefusedScanInterval)
	}
	return nil
}

// onLibraries runs f in a transaction that holds the lock libraries are made
// under, so that of two changes at once the second sees the first. One the
// database gives up as a deadlock runs again (Again): f sets what it answers
// anew each time.
func (s *Store) onLibraries(ctx context.Context, f func(tx pgx.Tx) error) error {
	for _, ready := range []func(context.Context, querier) (bool, error){librariesReady, libraryMovesReady} {
		if ok, err := ready(ctx, s.pool); err != nil {
			return err
		} else if !ok {
			return ErrNoLibraries
		}
	}
	return s.UnderLibrariesLock(ctx, f)
}

// nameFree refuses a name another library than except has, whatever the case
// of its letters.
func nameFree(ctx context.Context, tx pgx.Tx, name, except string) error {
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries
		WHERE deletedat IS NULL AND lower(name) = lower($1) AND id <> $2)`, name, except).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return refused(RefusedLibraryNameTaken)
	}
	return nil
}

func oneLibrary(ctx context.Context, q querier, id string) (*Library, error) {
	all, err := librariesIn(ctx, q, id)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

// CreateLibrary makes the library n, with its first folder if it names one, by
// by.
func (s *Store) CreateLibrary(ctx context.Context, n NewLibrary, by string) (*Library, error) {
	name, err := libraryName(n.Name)
	if err != nil {
		return nil, err
	}
	if n.Kind != LibraryOfMovies && n.Kind != LibraryOfShows {
		return nil, refused(RefusedLibraryKind)
	}
	if err := scanInterval(n.ScanInterval); err != nil {
		return nil, err
	}
	mode, every := "watch", int32(60)
	if n.ScanMode != nil {
		mode = *n.ScanMode
	}
	if n.ScanInterval != nil {
		every = *n.ScanInterval
	}
	if n.ID != nil && !libraryIDPattern.MatchString(*n.ID) {
		return nil, refused(RefusedLibraryID)
	}
	var out *Library
	err = s.onLibraries(ctx, func(tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE deletedat IS NULL`).
			Scan(&count); err != nil {
			return err
		}
		if count >= MaxLibraries {
			return refused(RefusedLibraryLimit)
		}
		if err := nameFree(ctx, tx, name, ""); err != nil {
			return err
		}
		// An id in use, or a deleted library's, is never given again.
		rows, err := tx.Query(ctx, `SELECT id FROM com_nalet_katalog_libraries`)
		if err != nil {
			return err
		}
		used, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		var id string
		if n.ID != nil {
			if id = *n.ID; slices.Contains(used, id) {
				return refused(RefusedLibraryIDTaken)
			}
		} else {
			base := idOfName(name, n.Kind)
			id = base
			for i := 2; slices.Contains(used, id); i++ {
				suffix := "-" + strconv.Itoa(i)
				id = cutID(base, 32-len(suffix)) + suffix
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_libraries
				(id, name, kind, scanmode, scaninterval, createdby, modifiedby) VALUES ($1, $2, $3, $4, $5, $6, $6)`,
			id, name, n.Kind, mode, every, by); err != nil {
			return err
		}
		if out, err = oneLibrary(ctx, tx, id); err != nil || n.Folder == nil {
			return err
		}
		if _, err := addFolder(ctx, tx, out, *n.Folder, by); err != nil {
			return err
		}
		out, err = oneLibrary(ctx, tx, id)
		return err
	})
	return out, err
}

// LibraryChange is what UpdateLibrary changes of a library: what is not nil.
type LibraryChange struct {
	Name, ScanMode *string
	ScanInterval   *int32
}

// UpdateLibrary changes the library id, by by, while it is as seen. Its id and
// kind never change.
func (s *Store) UpdateLibrary(ctx context.Context, id string, c LibraryChange, by string, seen ...Seen) (*Library, error) {
	var out *Library
	err := s.onLibraries(ctx, func(tx pgx.Tx) error {
		was, err := oneLibrary(ctx, tx, id)
		if err != nil {
			return err
		}
		if was == nil || id == "" {
			return &LibraryRefused{Code: RefusedNotFound, What: "unknown library: " + id}
		}
		if err := was.changed(whatWasSeen(seen).Fingerprint); err != nil {
			return err
		}
		if c.Name != nil {
			name, err := libraryName(*c.Name)
			if err != nil {
				return err
			}
			if err := nameFree(ctx, tx, name, id); err != nil {
				return err
			}
			c.Name = &name
		}
		if err := scanInterval(c.ScanInterval); err != nil {
			return err
		}
		if c.Name != nil || c.ScanMode != nil || c.ScanInterval != nil {
			// modifiedat is since when its scans are as they are: another name leaves
			// it, so that a night's scan that waits is not lost (ScanTime.Changed).
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_libraries SET name = COALESCE($2, name),
					scanmode = COALESCE($3, scanmode), scaninterval = COALESCE($4, scaninterval),
					modifiedat = CASE WHEN COALESCE($3, scanmode) = scanmode AND COALESCE($4, scaninterval) = scaninterval THEN modifiedat ELSE now() END,
					modifiedby = $5 WHERE id = $1`, id, c.Name, c.ScanMode, c.ScanInterval, by); err != nil {
				return err
			}
		}
		out, err = oneLibrary(ctx, tx, id)
		return err
	})
	return out, err
}

// kindOf is the kind of the library id that is not deleted, its row locked as
// lock says; NOT_FOUND without one.
func kindOf(ctx context.Context, tx pgx.Tx, id, lock string) (string, error) {
	var kind string
	err := tx.QueryRow(ctx, `SELECT kind FROM com_nalet_katalog_libraries WHERE id = $1 AND deletedat IS NULL `+lock, id).
		Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &LibraryRefused{Code: RefusedNotFound, What: "unknown library: " + id}
	}
	return kind, err
}

// DeleteLibrary deletes the library id, by by: it frees its folders and keeps
// its row, so that its id is not given again. It holds no title then: it was
// empty, or its titles go into the library moveTo of its kind, all or
// nothing, and with them the default folder, if it has it. No title and no file is deleted. It answers how many movies and
// series moved. It is done while both libraries are as seen.
func (s *Store) DeleteLibrary(ctx context.Context, id string, moveTo *string, by string, seen ...Seen) (moved int32, err error) {
	saw := whatWasSeen(seen)
	err = s.onLibraries(ctx, func(tx pgx.Tx) error {
		// Each series before its seasons, those before the episodes, and the
		// titles before the library: the order a title made under one of them
		// takes them in (063), so neither waits for the other.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE library_id = $1
			ORDER BY CASE lower(btrim(type)) WHEN 'season' THEN 1 WHEN 'episode' THEN 2 ELSE 0 END, id FOR UPDATE`, id); err != nil {
			return err
		}
		kind, err := kindOf(ctx, tx, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		// No title joins or leaves it from here on: its row and its titles are
		// locked.
		if err := asSeen(ctx, tx, id, saw.Fingerprint, saw.Titles); err != nil {
			return err
		}
		if moveTo != nil && *moveTo != id {
			other, err := kindOf(ctx, tx, *moveTo, "FOR KEY SHARE")
			if err != nil {
				return err
			}
			if err := asSeen(ctx, tx, *moveTo, saw.ToFingerprint, nil); err != nil {
				return err
			}
			if other != kind {
				return refused(RefusedLibraryKind)
			}
			if err := tx.QueryRow(ctx, `SELECT count(*)::int FROM com_nalet_katalog_items WHERE library_id = $1
				AND lower(btrim(type)) IN ('movie', 'series')`, id).Scan(&moved); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET library_id = $2 WHERE library_id = $1`, id, *moveTo); err != nil {
				return err
			}
			// A first library's default folder goes where its titles go, else
			// the next scan would make another first library and split their
			// shows. The one that gets it keeps its scan mode.
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_libraryfolders SET library_id = $2
				WHERE library_id = $1 AND isdefault`, id, *moveTo); err != nil {
				return err
			}
		}
		l, err := theLibrary(ctx, tx, id)
		if err != nil {
			return err
		}
		if l.Holds {
			return l.notEmpty()
		}
		if moveTo != nil && *moveTo == id {
			return refused(RefusedLibraryItself)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_libraryfolders WHERE library_id = $1`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_libraries SET deletedat = now(), modifiedat = now(), modifiedby = $2
			WHERE id = $1`, id, by)
		return err
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}

// MoveTitles moves the movies and the series ids into the library to, all or
// nothing: a movie into a movies library, a series with its seasons and
// episodes into a shows library. It answers how many moved, a series with
// what is in it counted once, and one that is there already not at all. It is
// done while the library is as seen, and each title in the library it was seen
// in.
func (s *Store) MoveTitles(ctx context.Context, ids []string, to string, seen ...Seen) (moved int32, err error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	err = s.onLibraries(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, lower(btrim(type)), COALESCE(library_id, '') FROM com_nalet_katalog_items
			WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
		if err != nil {
			return err
		}
		types, in := map[string]string{}, map[string]string{}
		for rows.Next() {
			var id, typ, library string
			if err := rows.Scan(&id, &typ, &library); err != nil {
				rows.Close()
				return err
			}
			types[id], in[id] = typ, library
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		kind, err := kindOf(ctx, tx, to, "FOR KEY SHARE")
		if err != nil {
			return err
		}
		saw := whatWasSeen(seen)
		if err := asSeen(ctx, tx, to, saw.Fingerprint, nil); err != nil {
			return err
		}
		if saw.Places != nil && *saw.Places != fingerprint(in) {
			return refused(RefusedTitlesChanged)
		}
		for _, id := range ids {
			typ, ok := types[id]
			switch {
			case !ok:
				return &LibraryRefused{Code: RefusedNotFound, What: "unknown item: " + id}
			case typ == "episode" || typ == "season":
				return refused(RefusedTitleNotMovable)
			case LibraryKind(typ) != kind:
				return refused(RefusedLibraryKind)
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET library_id = $2
			WHERE id = ANY($1) AND library_id IS DISTINCT FROM $2`, ids, to)
		if err != nil {
			return err
		}
		moved = int32(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}
