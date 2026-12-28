// Package folderwatch has the file system report what arrives, changes and goes
// in every folder under some others (change L.C8 of the specification, ADR-0021).
// It never believes a folder quiet that reports nothing: one on a file system
// that is not known to report every change, a network share above all, is not
// watched, and Open says so (ErrSilent). What it was told it keeps until a path
// has been quiet for long enough (Take). When reports were lost, or a folder is
// another one than it was, it says that too: the folders have to be read then.
package folderwatch

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// Why folders can't be watched.
var (
	// ErrSilent: a file system there does not report every change.
	ErrSilent = errors.New("the file system does not report what changes")
	// ErrTooMany: the system watches no more folders, or for no more watchers.
	ErrTooMany = errors.New("the system can't watch this many folders")
	// ErrAway: a folder is not there, or can't be read.
	ErrAway = errors.New("the folder can't be reached")
)

// SilentError is ErrSilent with the folder whose file system it is.
type SilentError struct{ Dir string }

func (e *SilentError) Error() string { return ErrSilent.Error() + ": " + e.Dir }
func (e *SilentError) Unwrap() error { return ErrSilent }

// maxPending is how many paths are kept at most: with more the folders are read
// as a whole.
const maxPending = 10000

// Watch is a set of folders that is watched, with every folder under them.
type Watch struct {
	fw    *fsnotify.Watcher
	roots []root
	skip  map[string]bool
	takes func(name string) bool
	// mounted is what was mounted at the folders as the watch began.
	mounted string
	over    chan struct{}

	// dirs are the folders watched; only Open and, after it, run use them.
	dirs map[string]struct{}

	mu      sync.Mutex
	pending map[string]time.Time
	lost    bool
	failed  error
}

type root struct {
	dir string
	was os.FileInfo
}

// Open watches the folders dirs and every one under them but skip and those
// whose name begins with a dot. takes says of a file's name whether it matters.
// A folder under them that can't be read is not watched, and is no reason not to
// watch the others. It answers once every folder is watched: what happens from
// then on is reported.
func Open(ctx context.Context, dirs, skip []string, takes func(name string) bool) (*Watch, error) {
	w := &Watch{skip: map[string]bool{}, takes: takes, mounted: mounts(dirs), over: make(chan struct{}),
		dirs: map[string]struct{}{}, pending: map[string]time.Time{}}
	for _, d := range skip {
		w.skip[d] = true
	}
	for _, d := range dirs {
		was, err := storage.Stat(d)
		if err != nil {
			return nil, errors.Join(ErrAway, err)
		}
		if _, err := storage.ReadDir(d); err != nil {
			return nil, errors.Join(ErrAway, err)
		}
		w.roots = append(w.roots, root{d, was})
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, tooMany(err)
	}
	w.fw = fw
	for _, r := range w.roots {
		if err := w.add(ctx, r.dir, false); err != nil {
			_ = fw.Close()
			return nil, err
		}
	}
	go w.run(ctx)
	return w, nil
}

// tooMany is err as ErrTooMany where a limit of the system is reached.
func tooMany(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOMEM) {
		return errors.Join(ErrTooMany, err)
	}
	return err
}

// Close ends the watch and gives back what the system kept for it.
func (w *Watch) Close() {
	_ = w.fw.Close()
	<-w.over
}

// add watches dir and every folder under it. The watch of a folder begins
// before it is read, so that nothing is missed between: with report the files
// that lie there already are reported too, as of a folder that was moved in.
func (w *Watch) add(ctx context.Context, dir string, report bool) error {
	type at struct {
		dir string
		dev uint64
	}
	for todo := []at{{dir, 0}}; len(todo) > 0; {
		f := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if ctx.Err() != nil {
			return ctx.Err()
		}
		info, err := storage.Stat(f.dir)
		if away(err) {
			return errors.Join(ErrAway, err)
		}
		if err != nil || !info.IsDir() {
			continue // it went meanwhile
		}
		// Another file system may be mounted at any folder.
		dev := deviceOf(info)
		if len(w.dirs) == 0 || dev != f.dev {
			var ok bool
			err := storage.Do(f.dir, "statfs", func() (err error) {
				ok, err = reports(f.dir)
				return err
			})
			if away(err) {
				return errors.Join(ErrAway, err)
			}
			if err != nil {
				continue
			} else if !ok {
				return &SilentError{Dir: f.dir}
			}
		}
		if err := storage.Do(f.dir, "watch", func() error { return w.fw.Add(f.dir) }); err != nil {
			if err = tooMany(err); errors.Is(err, ErrTooMany) {
				return err
			}
			if away(err) {
				return errors.Join(ErrAway, err)
			}
			continue // it went, or can't be read: a scan passes it over too
		}
		w.dirs[f.dir] = struct{}{}
		entries, err := storage.ReadDir(f.dir)
		if away(err) {
			return errors.Join(ErrAway, err)
		}
		if err != nil {
			continue
		}
		for _, e := range entries {
			path := filepath.Join(f.dir, e.Name())
			switch {
			case strings.HasPrefix(e.Name(), "."):
			case e.IsDir():
				if !w.skip[path] {
					todo = append(todo, at{path, dev})
				}
			case report && w.takes(e.Name()):
				w.pend(path)
			}
		}
	}
	return nil
}

// away reports whether err says that a folder's storage is away: whatever lies in
// it goes unwatched then, unlike a folder that went or can't be read.
func away(err error) bool {
	var is *storage.Away
	return errors.As(err, &is)
}

func deviceOf(info fs.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}

// run reads what is reported until the watch is closed.
func (w *Watch) run(ctx context.Context) {
	defer close(w.over)
	for {
		select {
		case e, ok := <-w.fw.Events:
			if !ok {
				return
			}
			if err := w.see(ctx, e); err != nil {
				w.fail(err)
			}
		case _, ok := <-w.fw.Errors:
			if !ok {
				return
			}
			// Reports were lost (fsnotify.ErrEventOverflow), or could not be read.
			w.Lose()
		}
	}
}

// see takes a report in.
func (w *Watch) see(ctx context.Context, e fsnotify.Event) error {
	name := filepath.Base(e.Name)
	if strings.HasPrefix(name, ".") || w.skip[e.Name] {
		return nil
	}
	_, watched := w.dirs[e.Name]
	switch {
	case watched && (e.Has(fsnotify.Remove) || e.Has(fsnotify.Rename)):
		w.forget(e.Name, e.Has(fsnotify.Rename))
		if !slices.ContainsFunc(w.roots, func(r root) bool { return r.dir == e.Name }) {
			w.pend(e.Name)
		}
	case watched:
	case e.Has(fsnotify.Create), e.Has(fsnotify.Chmod):
		// A folder that came, or that can be read now.
		info, err := storage.Lstat(e.Name)
		if away(err) {
			return errors.Join(ErrAway, err)
		}
		if err == nil && info.IsDir() {
			return w.add(ctx, e.Name, true)
		}
		// A report may hold several: only a change of the rights alone says
		// nothing of what a file holds.
		if e.Op != fsnotify.Chmod && w.takes(name) {
			w.pend(e.Name)
		}
	case w.takes(name):
		w.pend(e.Name)
	}
	return nil
}

// forget ends the watch of dir and, as one that was moved takes its folders
// with it, of those under it: the system goes on to report them by the paths
// they had.
func (w *Watch) forget(dir string, under bool) {
	_ = w.fw.Remove(dir)
	delete(w.dirs, dir)
	if under {
		maps.DeleteFunc(w.dirs, func(d string, _ struct{}) bool {
			if !within(dir, d) {
				return false
			}
			_ = w.fw.Remove(d)
			return true
		})
	}
}

// within reports whether path is dir or lies in it.
func within(dir, path string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// pend keeps that path was reported now.
func (w *Watch) pend(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending[path] = time.Now(); len(w.pending) > maxPending {
		w.lost = true
		clear(w.pending)
	}
}

// Lose has the watch say that reports were lost, as when what was taken could
// not be looked at.
func (w *Watch) Lose() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lost = true
	clear(w.pending)
}

func (w *Watch) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed == nil {
		w.failed = err
	}
}

// Take answers the paths reported that nothing was reported of for quiet, and
// keeps them no longer: files, and folders that went. A file still being
// written is reported again and again, and so waits.
func (w *Watch) Take(quiet time.Duration) (paths []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	for p, at := range w.pending {
		if now.Sub(at) >= quiet {
			paths = append(paths, p)
			delete(w.pending, p)
		}
	}
	slices.Sort(paths)
	return paths
}

// Again keeps the paths for a later Take, as they could not be read now.
func (w *Watch) Again(paths []string) {
	for _, p := range paths {
		w.pend(p)
	}
}

// Lost reports, once, that reports were lost: whatever lies in the folders may
// have changed, and a folder that came may be one that is not watched. Who asks
// closes the watch and opens another.
func (w *Watch) Lost() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	lost := w.lost
	w.lost = false
	return lost
}

// Err is why the folders can't be watched any longer: a folder came that can't
// be. nil while they can.
func (w *Watch) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

// Same reports whether the folders are still those the watch began with. A disk
// that is mounted or unmounted at one, above it or below reports nothing.
func (w *Watch) Same() bool {
	dirs := make([]string, len(w.roots))
	for i, r := range w.roots {
		dirs[i] = r.dir
		if now, err := storage.Stat(r.dir); err != nil || !os.SameFile(r.was, now) {
			return false
		}
	}
	return mounts(dirs) == w.mounted
}
