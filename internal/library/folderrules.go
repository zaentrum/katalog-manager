package library

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The rules of a folder a library is given (change L.C5 of the specification,
// "The rules of a folder"). They only read the file system.

// MaxFolderChoices is the most folders one answer of Choices names.
const MaxFolderChoices = 500

// FolderRules says which folder a library may be given.
type FolderRules struct{ cfg config.Config }

// NewFolderRules are the rules on the volumes and the roots of cfg.
func NewFolderRules(cfg config.Config) FolderRules { return FolderRules{cfg: cfg} }

// own are the platform's own places with the layout, whose default folder is
// def.
func (r FolderRules) own(d *disk, v2 bool, def Trail) []Trail {
	var out []Trail
	roots := r.cfg.Roots(v2)
	for _, p := range []string{r.cfg.PackagesRoot, roots.Extras, roots.Work, roots.Library} {
		if p == "" {
			continue
		}
		// The work folder of v2 holds the arrivals, and the library's folder
		// may be the volume: then its record alone is the platform's.
		if at := d.trail(p); def.In(at) < 0 {
			out = append(out, at)
		} else if p == roots.Library {
			for _, name := range []string{MoviesDir, SeriesDir, PeopleDir} {
				out = append(out, d.trail(filepath.Join(at.Path, name)))
			}
		}
	}
	return out
}

// ownOf are the platform's own places on the further storage p. Its arrivals are
// one: they are a part of the default folder, and no folder of their own.
func (p Paths) ownOf(d *disk) []Trail {
	var out []Trail
	for _, dir := range append(p.RecordTops(), p.Extras) {
		out = append(out, d.trail(dir))
	}
	return out
}

// further are the further storages with a folder at path, "" for any path: no
// folder lies on two storages, so those of the others need no look. One that is
// away has none that can be given.
func (r FolderRules) further(v2 bool, path string) []Paths {
	if !v2 {
		return nil
	}
	p := PathsOf(r.cfg)
	return slices.DeleteFunc(p.Storages()[1:], func(q Paths) bool {
		return path != "" && p.Holding(path).storage != q.storage || q.Set().ByID(q.storage).Connected() != nil
	})
}

// apart reports whether the folders at a and b lie on different storages, which
// share none.
func (r FolderRules) apart(a, b string) bool {
	p := PathsOf(r.cfg)
	return p.Set().Several() && a != "" && b != "" && p.Holding(a).storage != p.Holding(b).storage
}

// defaultRoot is the default folder: the media root, or with v2 the arrivals.
func defaultRoot(cfg config.Config, v2 bool) string {
	if v2 {
		return filepath.Clean(PathsOf(cfg).Arrivals)
	}
	return filepath.Clean(cfg.NFSRoot)
}

func refusedFolder(code, what string) error { return &store.LibraryRefused{Code: code, What: what} }

// lookedAt is a folder of a volume as it was found: its path inside the volume
// with every link followed and each name as the folder above it has it, its
// directory by that path, and both the volume's and its own directory with the
// links to the volume followed too.
type lookedAt struct {
	volume, path, dir string
	top, real         string
	trail             Trail
}

// look finds the folder at path on the volume, one that can be read.
func (r FolderRules) look(disk *disk, volume, path string) (*lookedAt, error) {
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
	top, err := storage.EvalSymlinks(root)
	if err != nil {
		return nil, gone
	}
	real, err := storage.EvalSymlinks(r.cfg.VolumeFolder(volume, path))
	if err != nil {
		return nil, gone
	}
	if real != top && !Within(top, real) {
		return nil, refusedFolder(store.RefusedFolderOutside, volume+":"+path)
	}
	d, err := storage.Open(real)
	if err != nil {
		return nil, gone
	}
	_, err = d.Readdirnames(1)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, gone
	}
	real = disk.spelled(top, real)
	rel, err := filepath.Rel(top, real)
	if err != nil {
		return nil, gone
	}
	at := &lookedAt{volume: volume, path: filepath.Join("/", rel), top: top, real: real, trail: disk.trail(real)}
	if at.trail.Err != nil {
		return nil, gone
	}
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
func (at *lookedAt) hidden(defs []Trail) bool {
	names := strings.Split(strings.TrimPrefix(at.real, at.top), "/")
	for _, def := range defs {
		inside := at.trail.In(def)
		if inside == 0 || def.In(at.trail) >= 0 {
			return false
		}
		if inside > 0 {
			names = lowest(at.real, inside)
		}
	}
	return slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, ".") })
}

// folderState is what the catalog says the rules go by: the layout, the added
// folders, and the name of the first library of each kind there is one of. The
// folders of those, the default folder and the platform's own places are as the
// disk has them.
type folderState struct {
	v2     bool
	added  []Folder
	first  map[string]string
	def    Trail
	own    []Trail
	trails []Trail // of each of added; without one on a volume that is not mounted
	// more are the arrivals of the further storages, which are a part of the
	// default folder, and dirs where each lies.
	more []Trail
	dirs []string
}

// defaults are the folders of the default folder.
func (s *folderState) defaults() []Trail { return append([]Trail{s.def}, s.more...) }

// state is what the catalog says, for a folder at the directory at ("" for any):
// a storage without it is not looked at.
func (r FolderRules) state(ctx context.Context, q Querier, disk *disk, at string) (*folderState, error) {
	set, err := ReadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	s := &folderState{v2: set.V2(), first: map[string]string{}}
	if s.added, err = AddedFolders(ctx, q, r.cfg); err != nil {
		return nil, err
	}
	s.def = disk.trail(defaultRoot(r.cfg, s.v2))
	s.own = r.own(disk, s.v2, s.def)
	for _, p := range r.further(s.v2, at) {
		s.more, s.dirs = append(s.more, disk.trail(p.Arrivals)), append(s.dirs, filepath.Clean(p.Arrivals))
		s.own = append(s.own, p.ownOf(disk)...)
	}
	for _, f := range s.added {
		t := Trail{}
		if f.Dir != "" && !r.apart(at, f.Dir) {
			t = disk.trail(f.Dir)
		}
		s.trails = append(s.trails, t)
	}
	for _, t := range append(append(s.defaults(), s.own...), s.trails...) {
		if t.Err != nil {
			log.Printf("libraries: the folder %s can't be read, and no library is given a folder while that is so: %v", t.Path, t.Err)
		}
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
// a library it says whether one may be given it. One that can't be told from a
// place that can't be read is refused as if it were that place.
func (r FolderRules) judge(at *lookedAt, s *folderState, l *store.Library) (*store.FolderPlace, error) {
	inside, root := at.trail.In(s.def), defaultRoot(r.cfg, s.v2)
	place := &store.FolderPlace{Volume: at.volume, Path: at.path, Dir: at.dir, Default: inside == 0}
	for i, def := range s.more {
		if n := at.trail.In(def); n == 0 {
			return nil, refusedFolder(store.RefusedFolderReserved, "")
		} else if n > 0 && inside < 0 {
			inside, root = n, s.dirs[i]
		}
	}
	switch {
	case s.def.Err != nil:
		return nil, refusedFolder(store.RefusedFolderReserved, "")
	case place.Default:
		if l != nil && s.first[l.Kind] != "" || len(s.first) == 2 {
			return nil, refusedFolder(store.RefusedFolderTaken, "")
		}
		place.Dir = defaultRoot(r.cfg, s.v2)
		if s.v2 {
			for _, p := range PathsOf(r.cfg).Storages()[1:] {
				place.More = append(place.More, filepath.Clean(p.Arrivals))
			}
		}
		for _, dir := range FolderDirs(s.added) {
			if Within(place.Dir, dir) || slices.ContainsFunc(place.More, func(in string) bool { return Within(in, dir) }) {
				place.Except = append(place.Except, dir)
			}
		}
	case s.v2 && inside < 0:
		return nil, refusedFolder(store.RefusedFolderArrivals, "")
	case slices.ContainsFunc(s.own, func(own Trail) bool {
		return own.Err != nil || at.trail.In(own) >= 0 || own.In(at.trail) >= 0
	}):
		return nil, refusedFolder(store.RefusedFolderReserved, "")
	case s.def.In(at.trail) >= 0:
		// It holds the default folder: the files there are the first libraries'.
		for _, kind := range []string{store.LibraryOfMovies, store.LibraryOfShows} {
			if name := s.first[kind]; name != "" {
				return nil, refusedFolder(store.RefusedFolderNested, name)
			}
		}
		return nil, refusedFolder(store.RefusedFolderReserved, "")
	case at.hidden(s.defaults()):
		return nil, refusedFolder(store.RefusedFolderNotFound, "")
	default:
		var unread error
		for i, f := range s.added {
			switch t := s.trails[i]; {
			case f.Dir == "" || r.apart(at.dir, f.Dir):
			case at.trail.In(t) == 0:
				return nil, refusedFolder(store.RefusedFolderTaken, "")
			case at.trail.In(t) > 0 || t.In(at.trail) > 0:
				return nil, refusedFolder(store.RefusedFolderNested, f.Library)
			case t.Err != nil && unread == nil:
				unread = &store.LibraryRefused{Code: store.RefusedFolderNested, What: f.Library, Unread: true}
			}
		}
		if unread != nil {
			return nil, unread
		}
		if inside > 0 {
			// By the volume and the path the default folder's walk meets it at,
			// whatever way it was found: a scan would not know it by another
			// volume's, and take its files as the default folder's.
			place.Dir = filepath.Join(root, filepath.Join(lowest(at.real, inside)...))
			if volume, path := r.volumeOf(place.Dir); volume != "" {
				place.Volume, place.Path = volume, path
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
	at, err := r.look(newDisk(), volume, path)
	return func(ctx context.Context, q store.Querier, l *store.Library) (*store.FolderPlace, error) {
		if err != nil {
			return nil, err
		}
		s, err := r.state(ctx, q, newDisk(), at.dir)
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
	disk := newDisk()
	s, err := r.state(ctx, q, disk, r.cfg.VolumeFolder(volume, path))
	if err != nil {
		return nil, err
	}
	choice := func(name, volume, path string) FolderChoice {
		c := FolderChoice{Name: name, Volume: volume, Path: path}
		at, err := r.look(disk, volume, path)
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
	at, err := r.look(disk, volume, path)
	if err != nil && !store.IsRefused(err, store.RefusedFolderOutside) {
		return nil, err
	}
	defaults := s.defaults()
	if err != nil || at.hidden(defaults) {
		return nil, gone
	}
	entries, err := disk.list(at.real)
	if err != nil {
		return nil, gone
	}
	// Below a folder without a dot in its path, or in the default folder, a name
	// without one is not hidden: the disk is not asked of each.
	plain := !strings.Contains(at.path, "/.") || slices.ContainsFunc(defaults, func(def Trail) bool { return at.trail.In(def) >= 0 })
	hidden := func(real string) bool {
		sub := lookedAt{top: at.top, real: real, trail: disk.trail(real)}
		return sub.hidden(defaults)
	}
	var names []string
	for _, e := range entries {
		link := e.Type()&os.ModeSymlink != 0
		if !link && !e.IsDir() || !utf8.ValidString(e.Name()) {
			continue
		}
		real := filepath.Join(at.real, e.Name())
		if link {
			to, err := storage.EvalSymlinks(real)
			if err != nil || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if fi, err := storage.Stat(to); err != nil || !fi.IsDir() || to != at.top && !Within(at.top, to) || hidden(to) {
				continue
			}
		} else if !(plain && !strings.HasPrefix(e.Name(), ".")) && hidden(real) {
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
