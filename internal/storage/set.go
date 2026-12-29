// Package storage knows the storages titles are kept on (L.C20 of the
// specification): which there are, where each lies, and whether it is there.
//
// A storage is a mounted volume with a mark at its top, and only its mark says
// that it is there: an empty mount point, another volume in its place and a
// server that does not answer are all a storage that is away. One place asks
// each of them (Disk.Ask), with one question open at a time and a limit on the
// answer, as an access to a share whose server is off never ends.
//
// An installation with one storage has an empty Set: nothing here asks or
// writes anything then.
package storage

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// First is the name of the first storage, the media volume, which stays.
const First = "media"

// What a storage does while it is full: its new titles wait. Any other value
// names the storage they go to.
const Wait = "wait"

// Where the finished titles of a storage go: they stay. Any other value names the
// storage they go to.
const Stay = "stay"

// Storage is a storage as the catalog keeps it.
type Storage struct {
	ID   string
	Name string // its volume's
	// Root is its top, and also for a volume that is not mounted the folder it
	// would lie in, so that its titles never have the folders of another.
	Root string
	// NewTitles is whether new titles go to it, LeaveFree how much of it stays
	// free, in per cent, and WhenFull Wait or another storage's name.
	NewTitles bool
	LeaveFree int
	WhenFull  string
	// FinishedTo is Stay, "" too, or the storage its finished titles go to.
	FinishedTo string
}

// IsFirst reports whether it is the first storage.
func (s Storage) IsFirst() bool { return s.Name == First }

// PassesOn reports whether its finished titles go to another storage.
func (s Storage) PassesOn() bool { return s.FinishedTo != "" && s.FinishedTo != Stay }

// Key is its id as its titles name it: none for the first storage.
func (s Storage) Key() string {
	if s.IsFirst() {
		return ""
	}
	return s.ID
}

// Set is the storages of a catalog, the first one first; none while it has
// one. The zero value and nil have none.
type Set struct {
	disks atomic.Pointer[[]*Disk]
	// changing is held while Put changes them.
	changing sync.Mutex
	platform string
}

// All are the storages, the first one first; none while there is one.
func (s *Set) All() []*Disk {
	if s == nil {
		return nil
	}
	if all := s.disks.Load(); all != nil {
		return *all
	}
	return nil
}

// Several reports whether the catalog keeps titles on more than one storage.
func (s *Set) Several() bool { return len(s.All()) > 0 }

// Platform is the id its storages' marks name.
func (s *Set) Platform() string {
	s.changing.Lock()
	defer s.changing.Unlock()
	return s.platform
}

// ByID is the storage of the id, "" the first; nil for one there is not.
func (s *Set) ByID(id string) *Disk {
	return s.find(func(d *Disk) bool { return d.ID == id || id == "" && d.IsFirst() })
}

// Named is the storage of the name; nil for none.
func (s *Set) Named(name string) *Disk {
	return s.find(func(d *Disk) bool { return d.Name == name })
}

// Holding is the storage the file at path lies on, by its name; nil for one
// that lies on none.
func (s *Set) Holding(path string) *Disk { return holding(s.All(), path) }

func (s *Set) find(is func(*Disk) bool) *Disk {
	for _, d := range s.All() {
		if is(d) {
			return d
		}
	}
	return nil
}

// Put has the set hold all, the first one first, of the platform. A storage it
// had stays the one it was, with what is known of it. first are the folders
// that lie on the first storage besides its top.
func (s *Set) Put(platform string, all []Storage, first ...string) {
	s.changing.Lock()
	defer s.changing.Unlock()
	was := s.All()
	var now []*Disk
	for _, is := range all {
		var d *Disk
		if i := slices.IndexFunc(was, func(d *Disk) bool { return d.ID == is.ID && d.Root == is.Root && d.platform == platform }); i >= 0 {
			d = was[i].as(is)
		} else {
			d = newDisk(platform, is)
		}
		d.roots = []string{filepath.Clean(is.Root)}
		if is.IsFirst() {
			for _, dir := range first {
				if dir != "" && !within(d.roots, dir) {
					d.roots = append(d.roots, filepath.Clean(dir))
				}
			}
		}
		now = append(now, d)
	}
	s.platform = platform
	if len(now) < 2 {
		now = nil
	}
	s.disks.Store(&now)
	reindex(was, now)
}

// index is the storages of every Set of the process, by which an access to a
// file finds its storage; nil while none has several.
var index struct {
	sync.Mutex
	all atomic.Pointer[[]*Disk]
}

func reindex(was, now []*Disk) {
	index.Lock()
	defer index.Unlock()
	var all []*Disk
	if had := index.all.Load(); had != nil {
		all = slices.DeleteFunc(slices.Clone(*had), func(d *Disk) bool { return slices.Contains(was, d) })
	}
	if all = append(all, now...); len(all) == 0 {
		index.all.Store(nil)
		return
	}
	index.all.Store(&all)
}

// diskOf is the storage an access to path asks; nil where there is none to ask.
func diskOf(path string) *Disk {
	if all := index.all.Load(); all != nil {
		if d := holding(*all, path); d != nil {
			return d
		}
	}
	if Unknown(path) {
		return unknown
	}
	return nil
}

// folders are the folders on the storage, by the names it is given and by those
// the links above them lead to.
func (d *Disk) folders() []string {
	if real := d.real.Load(); real != nil {
		return append(*real, d.roots...)
	}
	return d.roots
}

// follow notes where the links above the storage's folders lead: a file found by
// its real path lies on the storage too. While one can't be followed, what was
// known stays.
func (d *Disk) follow() {
	var real []string
	for _, root := range d.roots {
		to, err := filepath.EvalSymlinks(root)
		if err == nil && !slices.Contains(d.roots, to) && !slices.Contains(real, to) {
			real = append(real, to)
		}
		if was := d.real.Load(); err != nil && was != nil {
			for _, to := range *was {
				if !slices.Contains(real, to) {
					real = append(real, to)
				}
			}
		}
	}
	real = slices.Clip(real)
	d.real.Store(&real)
}

// holding is the storage of all in whose folders path lies, the one that says
// so with the longest.
func holding(all []*Disk, path string) (d *Disk) {
	path, longest := filepath.Clean(path), -1
	for _, of := range all {
		for _, root := range of.folders() {
			if len(root) > longest && (path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")) {
				d, longest = of, len(root)
			}
		}
	}
	return d
}

func within(roots []string, path string) bool {
	path = filepath.Clean(path)
	return slices.ContainsFunc(roots, func(root string) bool { return path == root || strings.HasPrefix(path, root+"/") })
}

// nowhere is the folder of storages this process does not know, which is on no
// disk.
const nowhere = "/storage-not-known"

// UnknownRoot is where a title lies that the catalog has on a storage this
// process does not know (yet): nowhere, on a storage that is away. It is never
// looked for on another storage.
func UnknownRoot(id string) string { return filepath.Join(nowhere, id) }

// Unknown reports whether path lies on a storage this process does not know.
func Unknown(path string) bool { return strings.HasPrefix(path, nowhere+"/") }
