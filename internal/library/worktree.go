// Package library is the catalog's side of the library record on storage
// (platform-library/1): with the setting library.layout=v2 the share's root
// holds movies/, series/ and people/, the record, beside .work/, everything
// that is not the record. katalog-manager decides every path in it: the
// workers get theirs in their worker records and compute none themselves.
//
// It holds the path rules, the writer of the records katalog-manager writes
// (item.json, the events) and of the projections (metadata.json,
// person.json), the checks of a version's chain, and the deletion gate.
package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The folders of the work folder: the files that arrive (incoming, the scan
// root, and extras, the extras' files taken in by the API), the files handed
// to replaceSource (replace), the transcoder's handoffs to the packager
// (inbox), the packager's staging, the retired originals during their grace
// (trash), the sweep's quarantine, the migration's runs and what is left of
// the old layout (legacy).
const (
	WorkIncoming   = "incoming"
	WorkExtras     = "extras"
	WorkReplace    = "replace"
	WorkInbox      = "inbox"
	WorkStaging    = "staging"
	WorkTrash      = "trash"
	WorkQuarantine = "quarantine"
	WorkMigration  = "migration"
	WorkLegacy     = "legacy"
	// WorkMoving holds the copies of the titles that come from another storage:
	// a catalog with one has none.
	WorkMoving = "moving"
)

// DirMode and FileMode are what the library's writers create, under the
// umask 0002 every writer of the share runs with: the group writes too.
const (
	DirMode  os.FileMode = 0o775
	FileMode os.FileMode = 0o664
)

// EnsureWorkTree creates the work folder and its folders where they are
// missing: ARRIVALS_ROOT and EXTRAS_ROOT where the configuration puts them,
// the others under WORK_ROOT.
//
// A catalog that holds nothing yet (inUse false, InUse) gets them all, with
// every folder above them, the library's root too. One in use gets nothing
// made on a volume that is away, as what is made in its empty mount point
// passes for the volume, to the transcoder and the packager too: see
// makeOnVolume. Its error says of each such volume why; the folders of the
// others are made.
func EnsureWorkTree(cfg config.Config, inUse bool) error {
	var errs []error
	for _, v := range workVolumes(cfg) {
		errs = append(errs, v.ensure(inUse)...)
	}
	return joinOnce(errs)
}

// workVolume is the folders of the work folder that are judged by one root, as
// they lie on one volume.
type workVolume struct {
	library string // the library's root
	root    string // the library's too, or one the configuration sets
	dirs    []string
	fresh   []string // made only for a catalog that holds nothing yet
}

// workVolumes are the work folder's folders of cfg, by the root each is judged
// by. A folder the configuration sets (WORK_ROOT, ARRIVALS_ROOT, EXTRAS_ROOT)
// may be a volume of its own, also below the library's root; one it leaves to
// its default goes with the folder above it.
func workVolumes(cfg config.Config) []workVolume {
	r := cfg.Roots(true)
	dirs := []string{r.Arrivals, r.Extras}
	for _, d := range []string{WorkReplace, WorkInbox, WorkStaging, WorkTrash, WorkQuarantine, WorkMigration, WorkLegacy} {
		dirs = append(dirs, filepath.Join(r.Work, d))
	}
	var out []workVolume
	of := map[string]int{}
	for _, d := range dirs {
		root := r.Library
		switch {
		case cfg.ArrivalsRoot != "" && d == r.Arrivals, cfg.ExtrasRoot != "" && d == r.Extras:
			root = d
		case cfg.WorkRoot != "" && Within(r.Work, d):
			root = r.Work
		}
		i, known := of[root]
		if !known {
			i, of[root] = len(out), len(out)
			out = append(out, workVolume{library: r.Library, root: root})
		}
		out[i].dirs = append(out[i].dirs, d)
	}
	// Where no folder of the work folder lies in the library's root, nothing
	// else would be there to tell a new catalog's library from an empty mount
	// point when its first record is written (MkdirAll).
	if filepath.IsAbs(r.Library) && !slices.ContainsFunc(dirs, func(d string) bool { return Within(r.Library, d) }) {
		out = append(out, workVolume{library: r.Library, root: r.Library,
			fresh: []string{filepath.Join(r.Library, MoviesDir)}})
	}
	return out
}

// ensure creates the volume's folders that are missing, and says why it could
// not, folder by folder.
func (v workVolume) ensure(inUse bool) (errs []error) {
	dirs := v.dirs
	if !inUse {
		dirs = append(slices.Clip(dirs), v.fresh...)
	}
	for _, d := range dirs {
		if d == "" || !filepath.IsAbs(d) {
			return []error{fmt.Errorf("the work folder %q is no absolute path", d)}
		}
	}
	for _, d := range dirs {
		var err error
		if inUse {
			err = v.makeOnVolume(d)
		} else {
			err = storage.MkdirAll(d, DirMode)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// joinOnce joins errs, each said once.
func joinOnce(errs []error) error {
	var out []error
	said := map[string]bool{}
	for _, err := range errs {
		if !said[err.Error()] {
			said[err.Error()] = true
			out = append(out, err)
		}
	}
	return errors.Join(out...)
}

// makeOnVolume creates the folder d of a catalog in use where it is missing; d
// is the volume's root, or lies under it. Folders are made below a root that
// is there and holds something, one level at a time, each only while the root
// is still the folder that was looked at: a volume that goes meanwhile leaves
// its empty mount point in its place. The library's root is never made.
// Another is made where the folder above it is there and holds something, as
// the transcoder and the packager make their stores.
func (v workVolume) makeOnVolume(d string) error {
	if there, err := folderAt(d); there || err != nil {
		return err
	}
	there, err := folderAt(v.root)
	switch {
	case err != nil:
		return err
	case !there && v.root == v.library:
		return missingOrEmpty(v.root)
	case !there:
		above, err := see(filepath.Dir(v.root))
		if err != nil {
			return err
		}
		if err := holdsAny(above.path, v.library, v.root); err != nil {
			return err
		}
		if err := makeFolder(v.root, above); err != nil {
			return err
		}
	}
	if d == v.root {
		return nil
	}
	root, err := see(v.root)
	if err != nil {
		return err
	}
	if there { // one just made holds nothing yet
		// the first folder below the root, of the volume's first folder
		first, err := filepath.Rel(v.root, v.dirs[0])
		if err != nil {
			return err
		}
		first, _, _ = strings.Cut(first, string(filepath.Separator))
		if err := holdsAny(v.root, v.library, filepath.Join(v.root, first)); err != nil {
			return err
		}
	}
	below, err := filepath.Rel(v.root, d)
	if err != nil {
		return err
	}
	at := v.root
	for _, name := range strings.Split(below, string(filepath.Separator)) {
		at = filepath.Join(at, name)
		if err := makeFolder(at, root); err != nil {
			return err
		}
	}
	return nil
}

// folderAt reports whether a folder is at path. An error says that its disk
// did not answer, or that what is there is no folder.
func folderAt(path string) (bool, error) {
	fi, err := storage.Stat(path)
	switch {
	case NotThere(err):
		return false, nil
	case err != nil:
		return false, notReady(path, err)
	case !fi.IsDir():
		return false, fmt.Errorf("%s is no folder", path)
	}
	return true, nil
}

// seen is a folder as it was when it was looked at.
type seen struct {
	path string
	info os.FileInfo
}

// see looks at the folder at path.
func see(path string) (seen, error) {
	info, err := storage.Stat(path)
	switch {
	case NotThere(err):
		return seen{}, missingOrEmpty(path)
	case err != nil:
		return seen{}, notReady(path, err)
	}
	return seen{path, info}, nil
}

// still is nil while the folder at the path is the one that was seen: not where
// its volume has gone and left its mount point, or nothing.
func (s seen) still() error {
	now, err := see(s.path)
	if err == nil && !os.SameFile(s.info, now.info) {
		err = missingOrEmpty(s.path)
	}
	return err
}

// holdsAny is nil where the folder at path is there with something in it, and
// else says why nothing may be made in it; where it is empty, with the folder
// byHand, which a new empty volume needs made once. In the library's root
// people/ alone is nothing, as in Projector.libraryThere, and the folder to
// make is movies/, which satisfies it too.
func holdsAny(path, library, byHand string) error {
	var some bool
	var err error
	if path == library {
		some, err = holdsBesidePeople(path)
		byHand = filepath.Join(path, MoviesDir)
	} else {
		some, err = HoldsSome(path)
	}
	switch {
	case NotThere(err):
		return missingOrEmpty(path)
	case StorageAway(err) != nil: // it says itself which storage
		return err
	case err != nil:
		return notReady(path, err)
	case !some:
		away := missingOrEmpty(path)
		away.Why += "; a new empty volume needs " + byHand + " made once"
		return away
	}
	return nil
}

// holdsBesidePeople reports whether the folder at path holds anything but
// people/.
func holdsBesidePeople(path string) (bool, error) {
	dir, err := storage.Open(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(2)
		for _, name := range names {
			if name != PeopleDir {
				return true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// making is called before a folder of a catalog in use is made, for a test
// that has its volume go just then.
var making = func(string) {}

// makeFolder creates the one folder at path, never one above it, while the
// folder under, above it, is the one that was seen.
func makeFolder(path string, under seen) error {
	making(path)
	if err := under.still(); err != nil {
		return err
	}
	err := storage.Mkdir(path, DirMode)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	there, err := folderAt(path)
	if err == nil && !there {
		return &Away{Why: fmt.Sprintf("the link %s leads nowhere", path), Fix: fixMount}
	}
	return err
}

// InUse reports whether the catalog holds anything that lies, or lay, on the
// library's volumes: a title, one it removed, a file or a package of one, or
// what a version, a source or an extra keeps. A new installation holds
// nothing of it. It is an error where the database does not say; a table of a
// migration that is not in place holds nothing.
func InUse(ctx context.Context, q Querier) (bool, error) {
	for _, table := range []string{"com_nalet_katalog_items", "com_nalet_katalog_deleteditems",
		"com_nalet_katalog_playbackassets", store.SourcesTable, "com_nalet_katalog_itemversions",
		"com_nalet_katalog_itemextras"} {
		var there, some bool
		if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&there); err != nil {
			return false, err
		}
		// Every catalog has the titles' table: one without it is not to be
		// told from a new one.
		if !there && table != "com_nalet_katalog_items" {
			continue
		}
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+`)`).Scan(&some); err != nil || some {
			return some, err
		}
	}
	return false, nil
}
