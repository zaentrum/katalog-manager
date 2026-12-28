package library

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// Whether one folder is, holds or lies inside another says the disk, not their
// paths: a link leads to it, a volume is mounted twice, and on a volume that
// takes A and a for one letter, or é for two ways to write it, one folder has
// several names.

// Trail is a folder with those above it, itself first, each as the file system
// tells it from others (os.SameFile); one that is not there is nil. Err is why
// one could not be read: then nothing is known of it.
type Trail struct {
	Path string
	Err  error
	at   []os.FileInfo
}

// TrailOf reads the trail of the folder at path, its links followed.
func TrailOf(path string) Trail { return newDisk().trail(path) }

// In is how far below the folder o lies the folder of t: 0 when they are one,
// -1 when it does not lie there. Where one is not there their paths say it.
func (t Trail) In(o Trail) int {
	if len(o.at) > 0 && o.at[0] != nil {
		for i, fi := range t.at {
			if fi != nil && os.SameFile(fi, o.at[0]) {
				return i
			}
		}
	}
	switch {
	case t.Path == o.Path:
		return 0
	case Within(o.Path, t.Path):
		return strings.Count(strings.TrimPrefix(t.Path, o.Path), "/")
	}
	return -1
}

// lowest are the names of the last n folders of the path.
func lowest(path string, n int) []string {
	names := strings.Split(path, "/")
	return names[max(0, len(names)-n):]
}

// disk is the file system as one question reads it: each folder once.
type disk struct {
	stats   map[string]os.FileInfo
	failed  map[string]error
	entries map[string][]fs.DirEntry
	names   map[string]map[string]bool
}

func newDisk() *disk {
	return &disk{stats: map[string]os.FileInfo{}, failed: map[string]error{}, entries: map[string][]fs.DirEntry{},
		names: map[string]map[string]bool{}}
}

// stat is the folder at path, nil for one that is not there.
func (d *disk) stat(path string) (os.FileInfo, error) {
	if fi, ok := d.stats[path]; ok {
		return fi, d.failed[path]
	}
	fi, err := storage.Stat(path)
	if err != nil {
		fi = nil
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			err = nil
		}
	}
	d.stats[path], d.failed[path] = fi, err
	return fi, err
}

func (d *disk) trail(path string) Trail {
	t := Trail{Path: resolved(path)}
	for dir := t.Path; ; dir = filepath.Dir(dir) {
		fi, err := d.stat(dir)
		if err != nil && t.Err == nil {
			t.Err = err
		}
		t.at = append(t.at, fi)
		if dir == filepath.Dir(dir) {
			return t
		}
	}
}

// list are the entries of the folder dir.
func (d *disk) list(dir string) ([]fs.DirEntry, error) {
	if all, ok := d.entries[dir]; ok {
		return all, nil
	}
	all, err := storage.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(all))
	for _, e := range all {
		names[e.Name()] = true
	}
	d.entries[dir], d.names[dir] = all, names
	return all, nil
}

// spelled is the folder path inside top as the folders above it name it, where
// the volume finds it by another spelling too.
func (d *disk) spelled(top, path string) string {
	at := top
	for _, name := range strings.Split(strings.Trim(strings.TrimPrefix(path, top), "/"), "/") {
		if name == "" {
			continue
		}
		all, err := d.list(at)
		if err == nil && !d.names[at][name] {
			if is, _ := d.stat(filepath.Join(at, name)); is != nil {
				for _, e := range all {
					if !e.IsDir() {
						continue
					}
					if fi, _ := d.stat(filepath.Join(at, e.Name())); fi != nil && os.SameFile(fi, is) {
						name = e.Name()
						break
					}
				}
			}
		}
		at = filepath.Join(at, name)
	}
	return at
}

// scanRoots are the folders a layout may have as its default folder.
func scanRoots(cfg config.Config) []string {
	roots := []string{cfg.NFSRoot}
	for _, p := range PathsOf(cfg).Storages() {
		roots = append(roots, p.Arrivals)
	}
	var out []string
	for _, root := range roots {
		if root != "" {
			out = append(out, filepath.Clean(root))
		}
	}
	return out
}

// readsAs answers a folder's directory by the path a walk of the default
// folder meets it at, when it lies inside that and is named by another way
// there: its files are known by the walk's paths.
func readsAs(cfg config.Config) func(dir string) string {
	type root struct{ path, real string }
	var roots []root
	several := cfg.Storages.Several()
	for _, path := range scanRoots(cfg) {
		r := root{path: path}
		if !several {
			r.real = resolved(path)
		}
		roots = append(roots, r)
	}
	return func(dir string) string {
		if dir == "" {
			return ""
		}
		if several {
			// No storage is asked where the path says it: this is read in
			// transactions too.
			if slices.ContainsFunc(roots, func(r root) bool { return Within(r.path, dir) || r.path == dir }) {
				return dir
			}
			for i, r := range roots {
				if r.real == "" {
					roots[i].real = resolved(r.path)
				}
			}
		}
		real := ""
		for _, r := range roots {
			if Within(r.path, dir) || r.path == dir {
				return dir
			}
			if real == "" {
				real = resolved(dir)
			}
			if Within(r.real, real) {
				return filepath.Join(r.path, strings.TrimPrefix(real, r.real))
			}
		}
		return dir
	}
}

// FolderDir is the directory of the folder at path on the volume, "" for one
// of a volume that is not mounted (AddedFolders).
func FolderDir(cfg config.Config, volume, path string) string {
	return readsAs(cfg)(cfg.VolumeFolder(volume, path))
}
