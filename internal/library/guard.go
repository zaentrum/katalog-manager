package library

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// A volume that is away leaves its empty mount point. A folder made in it
// passes for the library, so that whatever asks whether the library is there is
// answered yes from then on. Every folder of the library's writers is made by
// MkdirAll, which therefore asks first. The question is put to the disk, not to
// the database. A mount point that holds folders already cannot be told from
// the library.

// guarded are the library roots below which MkdirAll asks.
var guarded struct {
	sync.RWMutex
	roots []string
}

// Guard has MkdirAll make a folder below the library's root of cfg only while
// the library is there, and never the root itself.
func Guard(cfg config.Config) {
	root := filepath.Clean(PathsOf(cfg).Root)
	guarded.Lock()
	defer guarded.Unlock()
	if !slices.Contains(guarded.roots, root) {
		guarded.roots = append(guarded.roots, root)
	}
}

// mayMake is nil where the folder dir, and those above it that are missing, may
// be made: dir is there already, or lies under no guarded root, or the library
// is there. Else it is an Away.
func mayMake(dir string) error {
	dir = filepath.Clean(dir)
	guarded.RLock()
	i := slices.IndexFunc(guarded.roots, func(root string) bool { return dir == root || Within(root, dir) })
	root := ""
	if i >= 0 {
		root = guarded.roots[i]
	}
	guarded.RUnlock()
	if root == "" {
		return nil
	}
	if fi, err := storage.Stat(dir); err == nil && fi.IsDir() {
		return nil
	}
	below, err := filepath.Rel(root, dir)
	if err != nil {
		return err
	}
	// A title's folder lies under movies/ or series/.
	top, _, _ := strings.Cut(below, string(filepath.Separator))
	return libraryAt(root, top == MoviesDir || top == SeriesDir)
}

// libraryAt is nil while the library is there at root: its folder holds
// something, people/ alone not counted where a title is to be written, as in
// Projector.libraryThere. Else it is an Away, which names the one folder a new
// or emptied library needs made once.
func libraryAt(root string, title bool) error {
	library := ""
	if title {
		library = root
	}
	err := holdsAny(root, library, filepath.Join(root, MoviesDir))
	if later := new(unanswered); errors.As(err, &later) {
		return &Away{Why: later.msg, Fix: fixUnread}
	}
	return err
}

// Present is nil while the library is there to be written to (libraryAt), for
// a caller that reads of it first, and would take a volume that is away for a
// record that is broken.
func (p Paths) Present() error { return libraryAt(p.Root, true) }
