package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A file of a title goes only where nothing else of the catalog reaches it, by
// whatever path: a linked folder, a link of another name, the name in other
// letter case or another Unicode form. A link of another name is told by its
// path alone, so every file the catalog has is looked at. A file with a second
// name of its own (a hard link) loses this one only, and its data stays. What
// cannot be told keeps the file. Every deletion of a title's file asks so
// (Look.Delete): a replace's old file, a removal's, an original or an extra's
// that is retired, the subtitle files beside it, an attached subtitle's.

// lookWait is how long a deletion waits for who writes the catalog's files
// now, before the file is kept.
const lookWait = 5 * time.Second

// looksAtOnce is how many of the catalog's files are looked at at a time.
const looksAtOnce = 16

// linksAtMost is how many links are followed from one path.
const linksAtMost = 40

// Beginner is a connection, a transaction or the pool: what a transaction can
// be begun on.
type Beginner interface {
	Querier
	Begin(ctx context.Context) (pgx.Tx, error)
}

// fileKey is what tells a file, or a link, from another.
type fileKey struct {
	dev, ino, nlink uint64
	size            int64
}

func keyOf(path string, fi os.FileInfo) (fileKey, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileKey{}, fmt.Errorf("%s: its file system tells no file from another", path)
	}
	return fileKey{dev: uint64(st.Dev), ino: uint64(st.Ino), nlink: uint64(st.Nlink), size: fi.Size()}, nil
}

// same reports whether a and b are one file. A disk mounted twice is two to
// the system, with the same numbers for its files: one of the same number and
// size on another disk is not told apart.
func (a fileKey) same(b fileKey) (bool, error) {
	switch {
	case a.ino != b.ino:
		return false, nil
	case a.dev == b.dev:
		return true, nil
	case a.size == b.size:
		return false, errors.New("it has the file's number and size on what may be the same disk, mounted twice")
	}
	return false, nil
}

// name is the name of a file in its folder: real, the folder's links followed,
// and what lies there, a link itself where it is one.
type name struct {
	real string
	key  fileKey
}

// is reports whether m is the name n: what goes when n is deleted. A file of
// one name has this one, however it is spelled; one of several is told by its
// folder and its name there.
func (n name) is(m name) (bool, error) {
	if same, err := n.key.same(m.key); err != nil || !same {
		return false, err
	}
	if n.key.nlink < 2 || m.key.nlink < 2 || m.real == n.real {
		return true, nil
	}
	dir, err := storage.Stat(filepath.Dir(n.real))
	if err != nil {
		return false, err
	}
	other, err := storage.Stat(filepath.Dir(m.real))
	if err != nil {
		return false, err
	}
	if !os.SameFile(dir, other) {
		return false, nil
	}
	a, b := filepath.Base(n.real), filepath.Base(m.real)
	if a == b {
		return true, nil
	}
	// Two names of the folder, or one in two spellings its disk takes for one:
	// the folder lists each name it has as it is spelled there.
	d, err := storage.Open(filepath.Dir(n.real))
	if err != nil {
		return false, err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return false, err
	}
	return !slices.Contains(names, a) || !slices.Contains(names, b), nil
}

// way is what whoever opens a path comes by: the name it is, then, that being a
// link, those the link leads to. gone is where the file would be, the links to
// it followed, when there is nothing. err is what kept it from being followed
// to its end; what is not there and may be out of reach is one (EndOf).
type way struct {
	names []name
	gone  string
	err   error
}

// leadsBy reports whether the way w comes by the name n.
func (w way) leadsBy(n name) (bool, error) {
	for _, m := range w.names {
		if is, err := n.is(m); is || err != nil {
			return is, err
		}
	}
	return false, w.err
}

// wayOf follows path. leftEmpty tells a folder a removal emptied, which is there
// though nothing lies in it.
func wayOf(path string, leftEmpty func(os.FileInfo) bool) (w way) {
	path = withoutEnd(path)
	from := ""
	for range linksAtMost {
		slash := strings.LastIndexByte(path, filepath.Separator)
		dir, err := storage.EvalSymlinks(path[:slash+1])
		if NotThere(err) {
			if from != "" {
				w.err = &Away{Why: fmt.Sprintf("the link %s leads to %s, whose folder is not there", from, path), Fix: fixGone}
				return w
			}
			w.gone, w.err = EndOf(path, leftEmpty)
			return w
		}
		if err != nil {
			w.err = err
			return w
		}
		if dir == "" {
			dir = "."
		}
		real := filepath.Join(dir, path[slash+1:])
		fi, err := storage.Lstat(real)
		if NotThere(err) {
			_, w.err = EndOf(dir, leftEmpty)
			w.gone = real
			return w
		}
		var key fileKey
		if err == nil {
			key, err = keyOf(real, fi)
		}
		if err != nil {
			w.err = err
			return w
		}
		w.names = append(w.names, name{real, key})
		if fi.Mode()&os.ModeSymlink == 0 {
			return w
		}
		to, err := storage.Readlink(real)
		if err != nil {
			w.err = err
			return w
		}
		if !filepath.IsAbs(to) {
			to = dir + string(filepath.Separator) + to // not cleaned: ".." after a link leads out of its folder
		}
		from, path = real, to
	}
	w.err = errors.New("too many links")
	return w
}

// withoutEnd is path without a slash at its end, which names the same file.
func withoutEnd(path string) string {
	if short := strings.TrimRight(path, "/"); short != "" {
		return short
	}
	return path
}

// Mount is a folder the catalog's files lie in, a root the service is
// configured with or a folder added to a library: it may be a disk's. Was is
// the folder as it was found first, and Emptied the one an earlier removal left
// empty there, nil for none.
type Mount struct {
	Path         string
	Was, Emptied os.FileInfo
}

// There reports whether the folder is there, with something in it or as a
// removal left it, and still the one that was found first. One emptied since is.
func (m *Mount) There() (there bool) {
	m.Was, there = StillThere(m.Path, m.Was, m.Emptied)
	return there
}

func (m *Mount) leftEmpty(fi os.FileInfo) bool { return m.Emptied != nil && os.SameFile(m.Emptied, fi) }

// The kinds of file the catalog has.
const (
	HolderAsset    = "asset"    // a title's file
	HolderOriginal = "original" // an original's (itemsources)
	HolderExtra    = "extra"    // a live extra's
	HolderSubtitle = "subtitle" // a subtitle's
)

// Holder is a row of the catalog that names a file: its kind, its id and its
// item's.
type Holder struct {
	Path, Item, ID, Kind string
	// packaged is a package's manifest, which is a file of its title only at
	// its own path; ours is a file the platform's own processes wrote (ours).
	packaged, ours bool
}

func (h Holder) String() string {
	switch h.Kind {
	case HolderExtra:
		return "extra " + h.ID + " of item " + h.Item
	case HolderOriginal:
		return "an original of item " + h.Item
	case HolderSubtitle:
		return "a subtitle of item " + h.Item
	}
	return "a file of item " + h.Item
}

// key tells a row from every other of the catalog's files.
func (h Holder) key() string { return h.Kind + "/" + h.ID }

// byKind puts a title's file before an extra's, an original and a subtitle.
func byKind(a, b Holder) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Item, b.Item), strings.Compare(a.Path, b.Path),
		strings.Compare(a.ID, b.ID))
}

// holderTables are the tables the holders are read from, which a deletion locks
// (lock). A catalog may lack those of later migrations, not the one of the
// titles' files.
var holderTables = []struct{ name, kind, sql string }{
	{store.SourcesTable, HolderOriginal, `SELECT arrivalpath AS path, item_id, id, 'original' AS kind, false AS packaged
		FROM ` + store.SourcesTable + ` WHERE arrivalpath IS NOT NULL AND state <> 'removed'`},
	{"com_nalet_katalog_playbackassets", HolderAsset, `SELECT path, item_id, id, 'asset', COALESCE(kind, 'primary') = 'packaged'
		FROM com_nalet_katalog_playbackassets WHERE path IS NOT NULL`},
	{"com_nalet_katalog_itemextras", HolderExtra, `SELECT sourcepath, item_id, id, 'extra', false
		FROM com_nalet_katalog_itemextras WHERE sourcepath IS NOT NULL AND removedat IS NULL`},
	{"com_nalet_katalog_subtitleassets", HolderSubtitle, `SELECT path, item_id, id, 'subtitle', false
		FROM com_nalet_katalog_subtitleassets WHERE path IS NOT NULL`},
}

// outOfReach are the folders the catalog's files lie in that are not there, and
// those of the libraries on a volume that is not mounted.
type outOfReach struct {
	dirs    []string
	folders []Folder
}

// Look is what a deletion saw of the catalog's files: each path followed once,
// whatever is deleted after. An action looks once for all its files: what it
// saw is kept by path and by file, and asked again it reads the rows written
// since alone, which it knows by the transaction that wrote them. A row that
// would keep a file is read again first, as it may be gone.
type Look struct {
	cfg    config.Config
	p      Paths
	mounts []*Mount
	lost   map[string]bool // of mounts, those that were away once
	roots  []string        // the configuration's, titles' files lie in
	// known are the folders it is told of at all: of a file recorded in none of
	// them, as a title keeps that was made in a folder taken out of its library
	// since, nothing says that its disk is there.
	known []string
	// on is the storage of the file it is asked of now: no link leads from one
	// storage to another, so the files of the others hold none of its, and
	// neither they nor their disks are looked at (apart).
	on string

	tables []string          // of holderTables, those the catalog has
	reads  map[string]string // the rows of each kind of holder it has
	// since is the oldest transaction that may have written rows not read yet, ""
	// before the first look.
	since string
	rows  map[string]Holder   // by their key
	at    map[string][]string // the keys of the rows of a path
	ways  map[string]way      // by path
	files map[uint64][]string // the paths that come by a file of this number
	open  map[string]bool     // the paths that lead to nothing, or cannot be followed
	ahead map[string]bool     // the paths to be followed
	begun time.Time           // when it looked first
	away  func(ctx context.Context, q Querier) (outOfReach, error)

	// Wait is how long a deletion waits for who writes the catalog's files, and
	// Tries how often it does so, letting them write between.
	Wait  time.Duration
	Tries int
	// Idle is how long a deletion holds them back while it asks a disk that does
	// not answer (0: without end): the file stays then.
	Idle time.Duration
	// Looking is called around each look at files not seen before, "to look" and
	// "looked"; nil outside the tests.
	Looking func(stage string)
}

// NewLook is a look at the files of the catalog of cfg, which lie in mounts and
// the folders of the libraries. The package store's own folder is no mount of
// it: what the packager writes there leads to no title's file. The folder each
// mount is now has to be there still later; one that is away once stays away
// for the look, as what was looked at in it was not there.
func NewLook(cfg config.Config, mounts []*Mount) *Look {
	l := &Look{cfg: cfg, p: PathsOf(cfg), lost: map[string]bool{}, rows: map[string]Holder{}, at: map[string][]string{},
		ways: map[string]way{}, files: map[uint64][]string{}, open: map[string]bool{}, ahead: map[string]bool{},
		Wait: lookWait, Tries: 1}
	named := func(dirs ...string) []string {
		return slices.DeleteFunc(dirs, func(dir string) bool { return dir == "" })
	}
	l.roots = named(cfg.NFSRoot, cfg.Roots(false).Extras)
	// The media volume is there with its media root, whichever folder of it a
	// file lies in.
	l.known = named(cfg.Share, cfg.PackagesRoot)
	for _, p := range l.p.Storages() {
		l.roots = append(l.roots, named(p.Work, p.Arrivals, p.Extras)...)
		l.known = append(l.known, named(p.Root, p.Work, p.Arrivals, p.Extras)...)
	}
	for _, m := range mounts {
		l.known = append(l.known, m.Path)
		if m.Path != cfg.PackagesRoot {
			l.lost[m.Path] = !m.There()
			l.mounts = append(l.mounts, m)
		}
	}
	l.away = l.outOfReach
	return l
}

func (l *Look) outOfReach(ctx context.Context, q Querier) (away outOfReach, err error) {
	away.dirs = l.awayDirs()
	if away.folders, err = AddedFolders(ctx, q, l.cfg); err != nil {
		err = fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	return away, err
}

// apart reports whether path lies on another storage than the file the look is
// asked of now.
func (l *Look) apart(path string) bool {
	return l.p.Set().Several() && l.p.Holding(path).storage != l.on
}

// awayDirs are the mounts that are away now, or were once.
func (l *Look) awayDirs() (away []string) {
	for _, m := range l.mounts {
		if l.apart(m.Path) {
			continue
		}
		if l.lost[m.Path] = l.lost[m.Path] || !m.There(); l.lost[m.Path] {
			away = append(away, m.Path)
		}
	}
	return away
}

func (l *Look) leftEmpty(fi os.FileInfo) bool {
	return slices.ContainsFunc(l.mounts, func(m *Mount) bool { return m.leftEmpty(fi) })
}

// lies reports whether path lies where the catalog keeps files: under a root of
// the configuration, in the record, or in a folder of a library, of added.
func (l *Look) lies(path string, added []Folder) bool {
	return l.ours(path) || slices.ContainsFunc(l.roots, func(dir string) bool { return Within(dir, path) }) ||
		slices.ContainsFunc(added, func(f Folder) bool { return f.Dir != "" && Within(f.Dir, path) })
}

// of says which of what is out of reach the file may lie in that is not found
// at path, nor at gone, where its links lead.
func (a outOfReach) of(path, gone string) (err error) {
	for _, dir := range a.dirs {
		if Within(dir, path) || Within(resolved(dir), gone) {
			err = missingOrEmpty(dir)
		}
	}
	for _, at := range []string{path, gone} {
		if folder := UnmountedOf(a.folders, at); folder != "" {
			err = &Away{Why: fmt.Sprintf("the volume of the library's folder %s is not mounted", folder), Fix: fixMount}
		}
	}
	return err
}

// UnmountedOf is the name of the folder of a library, of those on a volume that
// is not mounted here, that a file at path may lie in, "" for none. Where the
// volume was mounted nothing says; the folder's own path on it is in the
// file's.
func UnmountedOf(added []Folder, path string) string {
	for _, f := range added {
		if inside := strings.TrimSuffix(filepath.Join("/", f.Path), "/") + "/"; f.Dir == "" && strings.Contains(path, inside) {
			return f.Name()
		}
	}
	return ""
}

// follow follows paths, and keeps their ways.
func (l *Look) follow(paths []string) {
	ways := make([]way, len(paths))
	var all sync.WaitGroup
	next := make(chan int)
	for range min(looksAtOnce, len(paths)) {
		all.Add(1)
		go func() {
			defer all.Done()
			for i := range next {
				ways[i] = wayOf(paths[i], l.leftEmpty)
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	all.Wait()
	for i, path := range paths {
		l.keep(path, ways[i])
	}
}

// keep keeps the way of path, by the files it comes by.
func (l *Look) keep(path string, w way) {
	for _, n := range l.ways[path].names {
		l.files[n.key.ino] = slices.DeleteFunc(l.files[n.key.ino], func(p string) bool { return p == path })
	}
	l.ways[path] = w
	for _, n := range w.names {
		if at := l.files[n.key.ino]; !slices.Contains(at, path) {
			l.files[n.key.ino] = append(at, path)
		}
	}
	if delete(l.open, path); w.gone != "" || w.err != nil {
		l.open[path] = true
	}
}

// Delete has remove take the file g from its place unless something of the
// catalog holds it: Hold says what, or what could not be told. The catalog's
// files are looked at first, unless this look has seen them; then, with g's
// name taken as an ingest or a scan takes it, and with no one writing the
// catalog's files, those it has got since, right before the file goes. q is
// the caller's connection or transaction, or the pool: what is locked is let go
// again before Delete answers.
//
// The file's storage is asked for its mark before anything is locked: while it is
// away the file stays, with its Away. An access to it while the catalog's files
// are locked is waited for as long as an access is at most, once, and is not
// begun again after that (storage.run).
func (l *Look) Delete(ctx context.Context, q Beginner, g Going, remove func() error) (Hold, error) {
	if err := storage.There(ctx, g.Real); err != nil {
		return Hold{}, err
	}
	fi, err := storage.Lstat(g.Real)
	if err != nil {
		return Hold{}, err
	}
	key, err := keyOf(g.Real, fi)
	if err != nil {
		return Hold{Why: err.Error()}, nil
	}
	if to, err := storage.Stat(g.Real); err == nil && to.IsDir() {
		return Hold{Why: "it leads to a folder"}, nil // whose files are reached by it
	}
	n := name{g.Real, key}
	if l.since == "" {
		if err := l.read(ctx, q); err != nil {
			return unread(err), nil
		}
		if h := l.ask(ctx, q, g, n); h.Why != "" {
			return h, nil
		}
	}
	for try := 1; ; try++ {
		h, err := l.deleteNow(ctx, q, g, n, fi, remove)
		if try >= l.Tries || !LockTaken(h.Unread) {
			return h, err
		}
	}
}

func (l *Look) deleteNow(ctx context.Context, q Beginner, g Going, n name, fi os.FileInfo, remove func() error) (Hold, error) {
	tx, err := q.Begin(ctx)
	if err != nil {
		return unread(err), nil
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := endIdle(ctx, tx, l.Idle); err != nil {
		return unread(err), nil
	}
	if g.First != nil {
		if err := l.waitAtMost(ctx, tx); err != nil {
			return unread(err), nil
		}
		if err := g.First(ctx, tx); err != nil {
			return unread(err), nil
		}
	}
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, g.Path).
		Scan(&free); err != nil {
		return unread(err), nil
	}
	if !free {
		return Hold{Why: "an ingest or a scan has its name now"}, nil
	}
	if err := l.lock(ctx, tx); err != nil {
		return unread(err), nil
	}
	if err := l.read(ctx, tx); err != nil {
		return unread(err), nil
	}
	if h := l.ask(ctx, tx, g, n); h.Why != "" {
		return h, nil
	}
	switch is, err := storage.Lstat(g.Real); {
	case err != nil:
		return Hold{}, err
	case !os.SameFile(fi, is) || is.Size() != fi.Size() || !is.ModTime().Equal(fi.ModTime()):
		return Hold{Why: "it changed meanwhile"}, nil
	}
	if g.Still != nil {
		if err := g.Still(); err != nil {
			return Hold{Why: err.Error()}, nil
		}
	}
	return Hold{}, remove()
}

// lock takes the tables of the catalog's files in tx against writers, waiting for
// them no longer than l.Wait. It waits for one table at a time and holds none of
// the others then: who writes an original's source and its asset, in either
// order (adopting and retiring write the source first, a replace and an ingest
// with the library's v2 layout the asset), never waits for it in a circle.
// Before them it takes the lock of the libraries, shared: no folder is taken out
// of its library then until the file went. Who adds one has that lock while the
// originals' folders are written, so it comes first.
func (l *Look) lock(ctx context.Context, tx pgx.Tx) error {
	first, end := 0, time.Now().Add(l.Wait)
	if err := l.waitAtMost(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtext('katalog-libraries/' || current_schema()))`); err != nil {
		return err
	}
	for {
		at, err := l.lockAll(ctx, tx, first, time.Until(end))
		if err == nil || at == first || !LockTaken(err) || !time.Now().Before(end) {
			return err
		}
		first = at
	}
}

// waitAtMost has tx wait for a lock no longer than l.Wait.
func (l *Look) waitAtMost(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, max(1, l.Wait.Milliseconds())))
	return err
}

// lockAll takes all the tables in tx, or none: it waits for the one at first
// alone, and answers the one that was taken.
func (l *Look) lockAll(ctx context.Context, tx pgx.Tx, first int, wait time.Duration) (at int, err error) {
	each, err := tx.Begin(ctx)
	if err != nil {
		return first, err
	}
	defer func() { _ = each.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := each.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, max(1, wait.Milliseconds()))); err != nil {
		return first, err
	}
	if _, err := each.Exec(ctx, `LOCK TABLE `+l.tables[first]+` IN SHARE MODE`); err != nil {
		return first, err
	}
	for i, table := range l.tables {
		if _, err := each.Exec(ctx, `LOCK TABLE `+table+` IN SHARE MODE NOWAIT`); err != nil {
			return i, err
		}
	}
	return first, each.Commit(ctx)
}

// LockTaken reports whether err says that a lock is another's (lock_not_available).
func LockTaken(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "55P03"
}

// GoingAt is the file the catalog has at path as one that is to go: a link
// there goes itself.
func GoingAt(path string, own func(Holder) bool) (Going, error) {
	slash := strings.LastIndexByte(path, filepath.Separator)
	dir, err := storage.EvalSymlinks(path[:slash+1])
	return Going{Path: path, Real: filepath.Join(dir, path[slash+1:]), Own: own}, err
}

// LookOf is NewLook with the roots cfg configures and the folders of the
// libraries, as q reads them.
func LookOf(ctx context.Context, q Querier, cfg config.Config) (*Look, error) {
	added, err := AddedFolders(ctx, q, cfg)
	if err != nil {
		return nil, fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	paths := []string{cfg.NFSRoot, cfg.Roots(false).Extras}
	for _, p := range PathsOf(cfg).Storages() {
		paths = append(paths, p.Root, p.Arrivals, p.Extras)
	}
	var mounts []*Mount
	seen := map[string]bool{"": true}
	for _, path := range append(paths, FolderDirs(added)...) {
		if !seen[path] {
			seen[path] = true
			mounts = append(mounts, &Mount{Path: path})
		}
	}
	return NewLook(cfg, mounts), nil
}
