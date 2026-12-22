package library

import (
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
	dir, err := os.Stat(filepath.Dir(n.real))
	if err != nil {
		return false, err
	}
	other, err := os.Stat(filepath.Dir(m.real))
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
	d, err := os.Open(filepath.Dir(n.real))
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
	from := ""
	for range linksAtMost {
		slash := strings.LastIndexByte(path, filepath.Separator)
		dir, err := filepath.EvalSymlinks(path[:slash+1])
		if NotThere(err) {
			if from != "" {
				w.err = fmt.Errorf("the link %s leads to %s, whose folder is not there", from, path)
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
		fi, err := os.Lstat(real)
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
		to, err := os.Readlink(real)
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

// holderTables are the tables the holders are read from, which a deletion locks
// (lock). A catalog may lack those of later migrations.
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
// whatever is deleted after.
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

	tables []string // of holderTables, those the catalog has
	sql    string
	ways   map[string]way
	seen   bool // every file was looked at once
	away   func(ctx context.Context, q Querier) (outOfReach, error)

	// Wait is how long a deletion waits for who writes the catalog's files, and
	// Tries how often it does so, letting them write between.
	Wait  time.Duration
	Tries int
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
	l := &Look{cfg: cfg, p: PathsOf(cfg), lost: map[string]bool{}, ways: map[string]way{}, Wait: lookWait, Tries: 1}
	named := func(dirs ...string) []string {
		return slices.DeleteFunc(dirs, func(dir string) bool { return dir == "" })
	}
	l.roots = named(cfg.NFSRoot, cfg.Roots(false).Extras, l.p.Work, l.p.Arrivals, l.p.Extras)
	// The media volume is there with its media root, whichever folder of it a
	// file lies in.
	l.known = named(cfg.Share, cfg.PackagesRoot, l.p.Root, l.p.Work, l.p.Arrivals, l.p.Extras)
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
	for _, m := range l.mounts {
		if l.lost[m.Path] = l.lost[m.Path] || !m.There(); l.lost[m.Path] {
			away.dirs = append(away.dirs, m.Path)
		}
	}
	if away.folders, err = AddedFolders(ctx, q, l.cfg); err != nil {
		err = fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	return away, err
}

func (l *Look) leftEmpty(fi os.FileInfo) bool {
	return slices.ContainsFunc(l.mounts, func(m *Mount) bool { return m.leftEmpty(fi) })
}

// Holders are the files the catalog has now, as q reads it.
func (l *Look) Holders(ctx context.Context, q Querier) ([]Holder, error) {
	if l.sql == "" {
		var each []string
		l.tables = nil
		for _, t := range holderTables {
			var there bool
			if err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, t.name).Scan(&there); err != nil {
				return nil, err
			}
			if there {
				l.tables, each = append(l.tables, t.name), append(each, t.sql)
			}
		}
		// a title's file is named before an original, and an extra's last
		l.sql = `SELECT * FROM (` + strings.Join(each, " UNION ALL ") + `) h (path, item_id, id, kind, packaged) ORDER BY kind, item_id, path, id`
	}
	rows, err := q.Query(ctx, l.sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (h Holder, err error) {
		err = row.Scan(&h.Path, &h.Item, &h.ID, &h.Kind, &h.packaged)
		h.ours = l.ours(h.Path)
		return h, err
	})
}

// Going is a file that is to go.
type Going struct {
	// Path is where the catalog says it is, and Real where that is with the
	// links of its folders followed, which is what is deleted.
	Path, Real string
	// Own tells the rows that keep nothing: those whose file it is, which go or
	// change with it. nil for none.
	Own func(Holder) bool
	// Still is asked right before the file goes whether what it goes for is
	// there still, the title's new file or its package: its error keeps the
	// file. nil for none.
	Still func() error
}

// Hold is why a file stays, "" when nothing keeps it: By is the row whose file
// it is, nil when it cannot be told, and Unread the catalog's error when that
// could not be asked.
type Hold struct {
	Why    string
	By     *Holder
	Unread error
}

func unread(err error) Hold {
	return Hold{Why: "whether the catalog holds it still could not be read: " + err.Error(), Unread: err}
}

// ours reports whether the platform's own processes wrote the file at path: in
// the record or the package store.
func (l *Look) ours(path string) bool {
	return l.p.InRecord(path) || l.cfg.PackagesRoot != "" && Within(l.cfg.PackagesRoot, path)
}

// counts reports whether h may hold g: not a row of its own, nor a manifest or,
// unless g is one too, a subtitle the packager wrote, which leads to no other
// file.
func (l *Look) counts(h Holder, g Going) bool {
	switch {
	case g.Own != nil && g.Own(h):
		return false
	case h.Path == g.Path:
		return true
	case h.packaged:
		return false
	}
	return h.Kind != HolderSubtitle || !h.ours || l.ours(g.Path)
}

// Ask says of each of files what of the catalog, as q reads it, holds it now,
// or what of it cannot be told; nothing of one that is not there. A deletion
// that follows looks at what the catalog got since alone.
func (l *Look) Ask(ctx context.Context, q Querier, files ...Going) []Hold {
	out := make([]Hold, len(files))
	holders, err := l.Holders(ctx, q)
	for i, g := range files {
		if err != nil {
			out[i] = unread(err)
			continue
		}
		fi, err := os.Lstat(g.Real)
		if NotThere(err) {
			continue
		}
		var key fileKey
		if err == nil {
			key, err = keyOf(g.Real, fi)
		}
		if err != nil {
			out[i] = Hold{Why: err.Error()}
			continue
		}
		out[i] = l.ask(ctx, q, g, name{g.Real, key}, holders)
		l.seen = l.seen || out[i].Why == ""
	}
	return out
}

func (l *Look) ask(ctx context.Context, q Querier, g Going, n name, holders []Holder) Hold {
	holders = slices.DeleteFunc(slices.Clone(holders), func(h Holder) bool { return !l.counts(h, g) })
	for _, h := range holders {
		if h.Path != g.Path {
			continue
		}
		why := "it is " + h.String()
		if h.Kind == HolderAsset {
			why += " still"
		}
		return Hold{Why: why, By: &h}
	}
	var paths []string
	for _, h := range holders {
		if _, ok := l.ways[h.Path]; !ok {
			l.ways[h.Path] = way{}
			paths = append(paths, h.Path)
		}
	}
	if l.Looking != nil {
		l.Looking("to look")
	}
	l.follow(paths)
	if l.Looking != nil {
		l.Looking("looked")
	}
	// What is away is asked after the files, so that a disk that went away
	// while they were looked at is away; those not found are looked at once more
	// after it, so that one that was back by then is seen.
	away, err := l.away(ctx, q)
	if err != nil {
		for _, path := range paths {
			delete(l.ways, path)
		}
		return Hold{Why: err.Error(), Unread: err}
	}
	l.follow(slices.DeleteFunc(paths, func(path string) bool { return l.ways[path].gone == "" || l.ways[path].err != nil }))
	var unsure Hold
	for _, h := range holders {
		w := l.ways[h.Path]
		held, err := w.leadsBy(n)
		if held {
			why := "it is " + h.String()
			if h.Kind == HolderAsset {
				why += " too"
			}
			return Hold{Why: why + ", by " + h.Path, By: &h}
		}
		if w.gone != "" {
			if err == nil && !slices.ContainsFunc(l.known, func(dir string) bool { return Within(dir, h.Path) }) {
				err = errors.New("it is not there, and it lies in no folder the catalog looks in: its disk may not be mounted")
			}
			if by := away.of(h.Path, w.gone); by != nil {
				err = by
			}
		}
		if err != nil && unsure.Why == "" {
			unsure.Why = fmt.Sprintf("whether it is the file of item %s at %s cannot be told: %v", h.Item, h.Path, err)
		}
	}
	if !l.lies(g.Path, away.folders) {
		return Hold{Why: "its folder was taken out of its library meanwhile"}
	}
	return unsure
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
			err = fmt.Errorf("%s is missing or empty, its disk not mounted, it seems", dir)
		}
	}
	for _, at := range []string{path, gone} {
		if folder := UnmountedOf(a.folders, at); folder != "" {
			err = fmt.Errorf("the volume of the library's folder %s is not mounted", folder)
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
		l.ways[path] = ways[i]
	}
}

// Delete has remove take the file g from its place unless something of the
// catalog holds it: Hold says what, or what could not be told. The catalog's
// files are looked at first, unless this look has seen them; then, with g's
// name taken as an ingest or a scan takes it, and with no one writing the
// catalog's files, those it has got since, right before the file goes. q is
// the caller's connection or transaction, or the pool: what is locked is let go
// again before Delete answers.
func (l *Look) Delete(ctx context.Context, q Beginner, g Going, remove func() error) (Hold, error) {
	fi, err := os.Lstat(g.Real)
	if err != nil {
		return Hold{}, err
	}
	key, err := keyOf(g.Real, fi)
	if err != nil {
		return Hold{Why: err.Error()}, nil
	}
	if to, err := os.Stat(g.Real); err == nil && to.IsDir() {
		return Hold{Why: "it leads to a folder"}, nil // whose files are reached by it
	}
	n := name{g.Real, key}
	if !l.seen {
		holders, err := l.Holders(ctx, q)
		if err != nil {
			return unread(err), nil
		}
		if h := l.ask(ctx, q, g, n, holders); h.Why != "" {
			return h, nil
		}
		l.seen = true
	}
	for try := 1; ; try++ {
		h, err := l.deleteNow(ctx, q, g, n, fi, remove)
		if try >= l.Tries || !lockTaken(h.Unread) {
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
	now, err := l.Holders(ctx, tx)
	if err != nil {
		return unread(err), nil
	}
	if h := l.ask(ctx, tx, g, n, now); h.Why != "" {
		return h, nil
	}
	switch is, err := os.Lstat(g.Real); {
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
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, max(1, l.Wait.Milliseconds()))); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtext('katalog-libraries/' || current_schema()))`); err != nil {
		return err
	}
	for {
		at, err := l.lockAll(ctx, tx, first, time.Until(end))
		if err == nil || at == first || !lockTaken(err) || !time.Now().Before(end) {
			return err
		}
		first = at
	}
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

// lockTaken reports whether err says that a lock is another's (lock_not_available).
func lockTaken(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "55P03"
}

// GoingAt is the file the catalog has at path as one that is to go: a link
// there goes itself.
func GoingAt(path string, own func(Holder) bool) (Going, error) {
	slash := strings.LastIndexByte(path, filepath.Separator)
	dir, err := filepath.EvalSymlinks(path[:slash+1])
	return Going{Path: path, Real: filepath.Join(dir, path[slash+1:]), Own: own}, err
}

// LookOf is NewLook with the roots cfg configures and the folders of the
// libraries, as q reads them.
func LookOf(ctx context.Context, q Querier, cfg config.Config) (*Look, error) {
	added, err := AddedFolders(ctx, q, cfg)
	if err != nil {
		return nil, fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	p := PathsOf(cfg)
	var mounts []*Mount
	seen := map[string]bool{"": true}
	for _, path := range append([]string{cfg.NFSRoot, cfg.Roots(false).Extras, p.Root, p.Arrivals, p.Extras}, FolderDirs(added)...) {
		if !seen[path] {
			seen[path] = true
			mounts = append(mounts, &Mount{Path: path})
		}
	}
	return NewLook(cfg, mounts), nil
}
