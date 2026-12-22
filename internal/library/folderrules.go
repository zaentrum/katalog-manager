package library

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The rules of a folder a library is given (change L.C5 of the specification,
// "The rules of a folder"). They only read the file system.

// MaxFolderChoices is the most folders one answer of Choices names.
const MaxFolderChoices = 500

// FolderRules says which folder a library may be given.
type FolderRules struct {
	cfg config.Config
	// With the legacy layout and with v2, links followed: the default folder,
	// and the platform's own places.
	defaults map[bool]string
	own      map[bool][]string
}

// NewFolderRules are the rules on the volumes and the roots of cfg.
func NewFolderRules(cfg config.Config) FolderRules {
	r := FolderRules{cfg: cfg, defaults: map[bool]string{}, own: map[bool][]string{}}
	for _, v2 := range []bool{false, true} {
		roots := cfg.Roots(v2)
		def := resolved(defaultRoot(cfg, v2))
		r.defaults[v2] = def
		for _, p := range []string{cfg.PackagesRoot, roots.Extras, roots.Work, roots.Library} {
			if p == "" {
				continue
			}
			// The work folder of v2 holds the arrivals, and the library's folder
			// may be the volume: then its record alone is the platform's.
			at := resolved(p)
			if at != def && !Within(at, def) {
				r.own[v2] = append(r.own[v2], at)
			} else if p == roots.Library {
				for _, d := range []string{MoviesDir, SeriesDir, PeopleDir} {
					r.own[v2] = append(r.own[v2], filepath.Join(at, d))
				}
			}
		}
	}
	return r
}

// defaultRoot is the default folder: the media root, or with v2 the arrivals.
func defaultRoot(cfg config.Config, v2 bool) string {
	if v2 {
		return filepath.Clean(cfg.Roots(true).Arrivals)
	}
	return filepath.Clean(cfg.NFSRoot)
}

// resolved is path with its links followed, as far as it is there.
func resolved(path string) string {
	path = filepath.Clean(path)
	if at, err := filepath.EvalSymlinks(path); err == nil {
		return at
	}
	if up := filepath.Dir(path); up != path {
		return filepath.Join(resolved(up), filepath.Base(path))
	}
	return path
}

func refusedFolder(code, what string) error { return &store.LibraryRefused{Code: code, What: what} }

// lookedAt is a folder of a volume as it was found: its path inside the volume
// with every link followed, its directory by that path, and both the volume's
// and its own directory with the links to the volume followed too.
type lookedAt struct {
	volume, path, dir string
	top, real         string
}

// look finds the folder at path on the volume, one that can be read.
func (r FolderRules) look(volume, path string) (*lookedAt, error) {
	root := r.cfg.VolumeFolder(volume, "/")
	if root == "" {
		return nil, refusedFolder(store.RefusedVolumeUnknown, volume)
	}
	gone := refusedFolder(store.RefusedFolderNotFound, volume+":"+path)
	switch {
	case slices.Contains(strings.Split(path, "/"), ".."):
		return nil, refusedFolder(store.RefusedFolderOutside, volume+":"+path)
	case len(path) > 2048 || !utf8.ValidString(path) || strings.ContainsRune(path, 0):
		return nil, gone
	}
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, gone
	}
	real, err := filepath.EvalSymlinks(r.cfg.VolumeFolder(volume, path))
	if err != nil {
		return nil, gone
	}
	if real != top && !Within(top, real) {
		return nil, refusedFolder(store.RefusedFolderOutside, volume+":"+path)
	}
	d, err := os.Open(real)
	if err != nil {
		return nil, gone
	}
	_, err = d.Readdirnames(1)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, gone
	}
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return nil, gone
	}
	at := &lookedAt{volume: volume, path: filepath.Join("/", rel), top: top, real: real}
	at.dir = r.cfg.VolumeFolder(volume, at.path)
	// A path is compared without the spaces around it (Within): the files of a
	// folder whose name ends in one would not be found to be its own.
	if len(at.path) > 2048 || strings.TrimSpace(at.dir) != at.dir {
		return nil, gone
	}
	return at, nil
}

// hidden reports whether the folder is hidden: its name or one above it on the
// volume begins with a dot. The default folder is not, nor what holds it; one
// inside it is by its path there.
func (at *lookedAt) hidden(def string) bool {
	if at.real == def || Within(at.real, def) {
		return false
	}
	base := at.top
	if Within(def, at.real) {
		base = def
	}
	rel, err := filepath.Rel(base, at.real)
	return err != nil || rel != "." && slices.ContainsFunc(strings.Split(rel, "/"), func(name string) bool {
		return strings.HasPrefix(name, ".")
	})
}

// folderState is what the catalog says the rules go by: the layout, the added
// folders, and the name of the first library of each kind there is one of.
type folderState struct {
	v2    bool
	added []Folder
	first map[string]string
}

func (r FolderRules) state(ctx context.Context, q Querier) (*folderState, error) {
	set, err := ReadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	s := &folderState{v2: set.V2(), first: map[string]string{}}
	if s.added, err = AddedFolders(ctx, q, r.cfg); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT l.kind, l.name FROM com_nalet_katalog_libraryfolders f
		JOIN com_nalet_katalog_libraries l ON l.id = f.library_id AND l.deletedat IS NULL WHERE f.isdefault`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			return nil, err
		}
		s.first[kind] = name
	}
	return s, rows.Err()
}

// judge says where the folder at goes in the library l, or refuses it. Without
// a library it says whether one may be given it.
func (r FolderRules) judge(at *lookedAt, s *folderState, l *store.Library) (*store.FolderPlace, error) {
	def := r.defaults[s.v2]
	place := &store.FolderPlace{Volume: at.volume, Path: at.path, Dir: at.dir, Default: at.real == def}
	switch {
	case place.Default:
		if l != nil && s.first[l.Kind] != "" || len(s.first) == 2 {
			return nil, refusedFolder(store.RefusedFolderTaken, "")
		}
		place.Dir = defaultRoot(r.cfg, s.v2)
		for _, dir := range FolderDirs(s.added) {
			if Within(place.Dir, dir) {
				place.Except = append(place.Except, dir)
			}
		}
	case s.v2 && !Within(def, at.real):
		return nil, refusedFolder(store.RefusedFolderArrivals, "")
	case slices.ContainsFunc(r.own[s.v2], func(own string) bool {
		return own == at.real || Within(own, at.real) || Within(at.real, own)
	}):
		return nil, refusedFolder(store.RefusedFolderReserved, "")
	case Within(at.real, def):
		// It holds the default folder: the files there are the first libraries'.
		for _, kind := range []string{store.LibraryOfMovies, store.LibraryOfShows} {
			if name := s.first[kind]; name != "" {
				return nil, refusedFolder(store.RefusedFolderNested, name)
			}
		}
		return nil, refusedFolder(store.RefusedFolderReserved, "")
	case at.hidden(def):
		return nil, refusedFolder(store.RefusedFolderNotFound, "")
	default:
		for _, f := range s.added {
			switch {
			case f.Dir == at.dir:
				return nil, refusedFolder(store.RefusedFolderTaken, "")
			case Within(f.Dir, at.dir) || Within(at.dir, f.Dir):
				return nil, refusedFolder(store.RefusedFolderNested, f.Library)
			}
		}
	}
	if l != nil && len(l.Folders) >= store.MaxLibraryFolders {
		return nil, refusedFolder(store.RefusedFolderLimit, "")
	}
	return place, nil
}

// Place is what store.NewFolder asks for the folder at path on the volume. The
// file system is read now, before the transaction that adds the folder; what
// the catalog says of it is read in that.
func (r FolderRules) Place(volume, path string) func(context.Context, store.Querier, *store.Library) (*store.FolderPlace, error) {
	at, err := r.look(volume, path)
	return func(ctx context.Context, q store.Querier, l *store.Library) (*store.FolderPlace, error) {
		if err != nil {
			return nil, err
		}
		s, err := r.state(ctx, q)
		if err != nil {
			return nil, err
		}
		return r.judge(at, s, l)
	}
}

// FolderChoice is a folder of a volume, by the name and the path it is found
// at; Refused is why a library is not given it, nil when it may be.
type FolderChoice struct {
	Name, Volume, Path string
	Refused            error
}

// FolderChoices are folders to choose from: the first MaxFolderChoices, how
// many more there are, and the folders above them from the volume down.
type FolderChoices struct {
	Folders, Above []FolderChoice
	More           int
}

// Choices are the volumes by their names, or with a volume the folders in the
// one at path on it by theirs, each with whether the library l, or without it
// a new one, may be given it. A hidden folder and a link that leads out of the
// volume are not there.
func (r FolderRules) Choices(ctx context.Context, q Querier, l *store.Library, volume, path string) (*FolderChoices, error) {
	s, err := r.state(ctx, q)
	if err != nil {
		return nil, err
	}
	choice := func(name, volume, path string) FolderChoice {
		c := FolderChoice{Name: name, Volume: volume, Path: path}
		at, err := r.look(volume, path)
		if err == nil {
			_, err = r.judge(at, s, l)
		}
		c.Refused = err
		return c
	}
	out := &FolderChoices{}
	if volume == "" {
		if path != "" {
			return nil, refusedFolder(store.RefusedVolumeUnknown, "")
		}
		var names []string
		for name := range r.cfg.LibraryVolumes {
			names = append(names, name)
		}
		if r.cfg.Share != "" {
			names = append(names, store.MediaVolume)
		}
		sort.Strings(names)
		for _, name := range names {
			out.Folders = append(out.Folders, choice(name, name, "/"))
		}
		return out, nil
	}
	gone := refusedFolder(store.RefusedFolderNotFound, volume+":"+path)
	def := r.defaults[s.v2]
	at, err := r.look(volume, path)
	if err != nil && !store.IsRefused(err, store.RefusedFolderOutside) {
		return nil, err
	}
	if err != nil || at.hidden(def) {
		return nil, gone
	}
	entries, err := os.ReadDir(at.real)
	if err != nil {
		return nil, gone
	}
	var names []string
	for _, e := range entries {
		sub := lookedAt{top: at.top, real: filepath.Join(at.real, e.Name())}
		if !utf8.ValidString(e.Name()) || sub.hidden(def) {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			to, err := filepath.EvalSymlinks(sub.real)
			if err != nil {
				continue
			}
			sub.real = to
			if fi, err := os.Stat(to); err != nil || !fi.IsDir() || to != at.top && !Within(at.top, to) || sub.hidden(def) {
				continue
			}
		} else if !e.IsDir() {
			continue
		}
		names = append(names, e.Name())
	}
	slices.SortFunc(names, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	if len(names) > MaxFolderChoices {
		names, out.More = names[:MaxFolderChoices], len(names)-MaxFolderChoices
	}
	for _, name := range names {
		out.Folders = append(out.Folders, choice(name, volume, filepath.Join(at.path, name)))
	}
	for up := at.path; up != "/"; {
		up = filepath.Dir(up)
		name := filepath.Base(up)
		if up == "/" {
			name = volume
		}
		out.Above = append(out.Above, choice(name, volume, up))
	}
	slices.Reverse(out.Above)
	return out, nil
}

// MoveFolders has the added folders inside the default folder lie at the same
// paths inside the default folder of the layout the library changes to, in q,
// the transaction that changes it, under the lock of the libraries. No file is
// moved. A change to v2 is refused (LAYOUT_FOLDERS), naming them, while a
// library has a folder outside the default folder.
func (r FolderRules) MoveFolders(ctx context.Context, q Querier, toV2 bool) error {
	added, err := AddedFolders(ctx, q, r.cfg)
	if err != nil {
		return err
	}
	from, to := defaultRoot(r.cfg, !toV2), defaultRoot(r.cfg, toV2)
	type moved struct{ id, volume, path string }
	var moves []moved
	var outside []string
	for _, f := range added {
		var volume, path string
		if f.Dir != "" && Within(from, f.Dir) {
			volume, path = r.volumeOf(filepath.Join(to, strings.TrimPrefix(f.Dir, from)))
		}
		switch {
		case volume != "":
			moves = append(moves, moved{f.ID, volume, path})
		case toV2:
			outside = append(outside, f.Name())
		}
	}
	if len(outside) > 0 {
		sort.Strings(outside)
		return refusedFolder(store.RefusedLayoutFolders, strings.Join(outside, "”, “"))
	}
	for _, m := range moves {
		if err := store.PutFolder(ctx, q, m.id, m.volume, m.path); err != nil {
			return err
		}
	}
	return nil
}

// volumeOf is the volume dir lies on, and its path inside it; "" for none.
func (r FolderRules) volumeOf(dir string) (volume, path string) {
	roots := map[string]string{store.MediaVolume: r.cfg.Share}
	for name, root := range r.cfg.LibraryVolumes {
		roots[name] = root
	}
	longest := ""
	for name, root := range roots {
		if root != "" && Within(root, dir) && len(root) > len(longest) {
			longest, volume = root, name
		}
	}
	if volume == "" {
		return "", ""
	}
	return volume, filepath.Join("/", strings.TrimPrefix(dir, filepath.Clean(longest)))
}
