package itemactions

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

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The old file of a replaced title goes only where nothing of the catalog
// reaches it any more, by whatever path: a linked folder, a link of another
// name, the name in other letter case or another Unicode form. A link of
// another name is told by its path alone, so every title's file is looked at.
// A file with a second name of its own (a hard link) loses this one only, and
// its data stays. What cannot be told keeps the file.

// oldFileWait is how long the deletion of an old file waits for who writes the
// catalog's files now, before the file is kept.
const oldFileWait = 5 * time.Second

// looksAtOnce is how many of the catalog's files are looked at at a time.
const looksAtOnce = 16

// linksAtMost is how many links are followed from one path.
const linksAtMost = 40

// beginner is a connection, or the pool, a transaction can be begun on.
type beginner interface {
	store.Querier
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
		return false, errors.New("it has the old file's number and size on what may be the same disk, mounted twice")
	}
	return false, nil
}

// name is the name of a file in its folder: real, the folder's links followed,
// and what lies there, a link itself where it is one.
type name struct {
	real string
	key  fileKey
}

// is reports whether real, where fi lies, is the name n: what goes when n is
// deleted. A file of one name has this one, however it is spelled; one of
// several is told by its folder and its name there.
func (n name) is(real string, fi os.FileInfo) (bool, error) {
	key, err := keyOf(real, fi)
	if err != nil {
		return false, err
	}
	if same, err := n.key.same(key); err != nil || !same {
		return false, err
	}
	if n.key.nlink < 2 || key.nlink < 2 || real == n.real {
		return true, nil
	}
	dir, err := os.Stat(filepath.Dir(n.real))
	if err != nil {
		return false, err
	}
	other, err := os.Stat(filepath.Dir(real))
	if err != nil {
		return false, err
	}
	if !os.SameFile(dir, other) {
		return false, nil
	}
	a, b := filepath.Base(n.real), filepath.Base(real)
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

// reachedBy reports whether whoever opens path comes by the name n: it is n, or
// a link that leads to it, over other links maybe. gone is where the way ends
// when there is nothing.
func (n name) reachedBy(path string) (reached bool, gone string, err error) {
	for range linksAtMost {
		slash := strings.LastIndexByte(path, filepath.Separator)
		dir, err := filepath.EvalSymlinks(path[:slash+1])
		if notThere(err) {
			return false, path, nil
		}
		if err != nil {
			return false, "", err
		}
		if dir == "" {
			dir = "."
		}
		real := filepath.Join(dir, path[slash+1:])
		fi, err := os.Lstat(real)
		if notThere(err) {
			return false, path, nil
		}
		if err != nil {
			return false, "", err
		}
		if is, err := n.is(real, fi); is || err != nil {
			return is, "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return false, "", nil
		}
		to, err := os.Readlink(real)
		if err != nil {
			return false, "", err
		}
		if !filepath.IsAbs(to) {
			to = dir + string(filepath.Separator) + to // not cleaned: ".." after a link leads out of its folder
		}
		path = to
	}
	return false, "", errors.New("too many links")
}

// catalogFile is a file the catalog has: an asset's of the item, its extra's
// (extra, its id) or an original's (original).
type catalogFile struct {
	path, item, extra string
	original          bool
}

func (c catalogFile) String() string {
	switch {
	case c.extra != "":
		return "extra " + c.extra + " of item " + c.item
	case c.original:
		return "an original of item " + c.item
	}
	return "a file of item " + c.item
}

// tablesOfFiles are the tables catalogFiles reads that the catalog has.
func tablesOfFiles(ctx context.Context, q store.Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM unnest($1::text[]) WITH ORDINALITY AS t(name, n)
		WHERE to_regclass(name) IS NOT NULL ORDER BY n`,
		[]string{"com_nalet_katalog_playbackassets", store.SourcesTable, "com_nalet_katalog_itemextras"})
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// catalogFiles are the files the catalog has in tables besides the one src was
// (its original's row still names it), a package's manifest aside unless it is
// that very path.
func catalogFiles(ctx context.Context, q store.Querier, tables []string, src source) ([]catalogFile, error) {
	each := []string{`SELECT path, item_id, '' AS extra, false AS original FROM com_nalet_katalog_playbackassets
		WHERE path IS NOT NULL AND (COALESCE(kind, 'primary') <> 'packaged' OR path = $1)`}
	if slices.Contains(tables, store.SourcesTable) {
		each = append(each, `SELECT arrivalpath, item_id, '', true FROM `+store.SourcesTable+`
			WHERE arrivalpath IS NOT NULL AND state <> 'removed'`)
	}
	if slices.Contains(tables, "com_nalet_katalog_itemextras") {
		each = append(each, `SELECT sourcepath, item_id, id, false FROM com_nalet_katalog_itemextras
			WHERE sourcepath IS NOT NULL AND removedat IS NULL`)
	}
	rows, err := q.Query(ctx, strings.Join(each, " UNION ALL ")+` ORDER BY original, extra, item_id, path`, src.path)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c catalogFile, err error) {
		return c, row.Scan(&c.path, &c.item, &c.extra, &c.original)
	})
	return slices.DeleteFunc(all, func(c catalogFile) bool {
		return c.original && c.item == src.itemID && c.path == src.path
	}), err
}

// heldAsWritten says which of files is the one at path as the catalog writes
// it, "" when none is.
func heldAsWritten(files []catalogFile, path string) string {
	for _, c := range files {
		switch {
		case c.path != path:
		case c.extra != "" || c.original:
			return "it is " + c.String()
		default:
			return "it is " + c.String() + " still"
		}
	}
	return ""
}

// outOfReach are the folders the catalog's files lie in that are not there, and
// those of the libraries on a volume that is not mounted.
type outOfReach struct {
	dirs    []string
	volumes []library.Folder
}

// heldByPath says which of files reaches the name n by its path, or of which
// it cannot be told, "" when none does. cur is the title's new file, and away
// the folders the catalog's files lie in that are not there: what is not found
// in one is not gone.
func (n name) heldByPath(files []catalogFile, cur string, away outOfReach) string {
	held, unsure := make([]bool, len(files)), make([]error, len(files))
	var all sync.WaitGroup
	next := make(chan int)
	for range min(looksAtOnce, len(files)) {
		all.Add(1)
		go func() {
			defer all.Done()
			for i := range next {
				var gone string
				if held[i], gone, unsure[i] = n.reachedBy(files[i].path); gone == "" {
					continue
				}
				for _, dir := range away.dirs {
					if underRoot(dir, files[i].path) || underRoot(dir, gone) {
						unsure[i] = fmt.Errorf("%s is missing or empty, its disk not mounted, it seems", dir)
					}
				}
				for _, path := range []string{files[i].path, gone} {
					if folder := unmountedOf(away.volumes, path); folder != "" {
						unsure[i] = fmt.Errorf("the volume of the library's folder %s is not mounted", folder)
					}
				}
			}
		}()
	}
	for i := range files {
		next <- i
	}
	close(next)
	all.Wait()
	for i, c := range files {
		switch {
		case !held[i]:
		case filepath.Clean(c.path) == cur:
			return "the new one leads to it"
		case c.extra != "" || c.original:
			return "it is " + c.String() + ", by " + c.path
		default:
			return "it is " + c.String() + " too, by " + c.path
		}
	}
	for i, c := range files {
		if unsure[i] != nil {
			return fmt.Sprintf("whether it is the file of item %s at %s cannot be told: %v", c.item, c.path, unsure[i])
		}
	}
	return ""
}

// deleteUnheld deletes the title's old file, the name real where fi lies,
// unless something of the catalog reaches it: why says what, or what could not
// be told. files are what the catalog had when it was asked first. All of them
// are looked at; then, with the old file's name taken as an ingest or a scan
// takes it, and with no one writing the catalog's files, those it has got
// since, right before the file goes.
func (s *Service) deleteUnheld(ctx context.Context, q beginner, src source, real string, fi os.FileInfo, cur string,
	files []catalogFile, tables, added []string) (why string, err error) {
	key, err := keyOf(real, fi)
	if err != nil {
		return err.Error(), nil
	}
	if to, err := os.Stat(real); err == nil && to.IsDir() {
		return "it leads to a folder", nil // whose files are reached by it
	}
	n := name{real, key}
	var away outOfReach
	if away.volumes, err = s.librariesFolders(ctx, q); err != nil {
		return err.Error(), nil
	}
	for _, m := range s.mountsOf(false, added) {
		if m.path != s.cfg.PackagesRoot && !m.there() {
			away.dirs = append(away.dirs, m.path)
		}
	}
	if why := n.heldByPath(files, cur, away); why != "" {
		return why, nil
	}

	unread := func(err error) (string, error) { return unreadCatalog(err), nil }
	tx, err := q.Begin(ctx)
	if err != nil {
		return unread(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var free bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, src.path).
		Scan(&free); err != nil {
		return unread(err)
	}
	if !free {
		return "an ingest or a scan has its name now", nil
	}
	wait := s.oldFileWait
	if wait <= 0 {
		wait = oldFileWait
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = %d`, wait.Milliseconds())); err != nil {
		return unread(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE `+strings.Join(tables, ", ")+` IN SHARE MODE`); err != nil {
		return unread(err)
	}
	now, err := catalogFiles(ctx, tx, tables, src)
	if err != nil {
		return unread(err)
	}
	if why := heldAsWritten(now, src.path); why != "" {
		return why, nil
	}
	known := map[catalogFile]bool{}
	for _, c := range files {
		known[c] = true
	}
	now = slices.DeleteFunc(now, func(c catalogFile) bool { return known[c] })
	if why := n.heldByPath(now, cur, away); why != "" {
		return why, nil
	}
	switch is, err := os.Lstat(real); {
	case err != nil:
		return "", err
	case !os.SameFile(fi, is) || is.Size() != fi.Size() || !is.ModTime().Equal(fi.ModTime()):
		return "it changed meanwhile", nil
	}
	return "", os.Remove(real)
}

// unreadCatalog says that the catalog could not be asked for an old file.
func unreadCatalog(err error) string {
	return "whether the catalog holds it still could not be read: " + err.Error()
}
