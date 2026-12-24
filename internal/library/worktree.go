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
	"os"
	"path/filepath"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/config"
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
	r := cfg.Roots(true)
	dirs := []string{r.Arrivals, r.Extras}
	for _, d := range []string{WorkReplace, WorkInbox, WorkStaging, WorkTrash, WorkQuarantine, WorkMigration, WorkLegacy} {
		dirs = append(dirs, filepath.Join(r.Work, d))
	}
	for _, d := range dirs {
		if d == "" || !filepath.IsAbs(d) {
			return fmt.Errorf("the work folder %q is no absolute path", d)
		}
	}
	var errs []error
	said := map[string]bool{}
	for _, d := range dirs {
		var err error
		if inUse {
			// The volume d lies on is the library's, unless the
			// configuration puts the work folder, or d itself, outside the
			// library's root: that may be a volume of its own.
			top := r.Library
			switch {
			case d == r.Library || Within(r.Library, d):
			case Within(r.Work, d):
				top = r.Work
			default:
				top = d
			}
			err = makeOnVolume(top, d, top != r.Library)
		} else {
			err = os.MkdirAll(d, DirMode)
		}
		if err != nil && !said[err.Error()] {
			said[err.Error()] = true
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// makeOnVolume creates the folder d of a catalog in use where it is missing;
// d is top, or lies under it, and top is the root of the volume it lies on.
// Folders are made below a top that is there and holds something, one level at
// a time. The library's root is never made. One of its own (own, outside the
// library's root) is made where the folder above it is there and holds
// something, as the transcoder and the packager make their stores.
func makeOnVolume(top, d string, own bool) error {
	if there, err := folderAt(d); there || err != nil {
		return err
	}
	there, err := folderAt(top)
	switch {
	case err != nil:
		return err
	case !there && !own:
		return missingOrEmpty(top)
	case !there:
		if err := holdsAny(filepath.Dir(top)); err != nil {
			return err
		}
		if err := makeFolder(top); err != nil {
			return err
		}
	}
	if d == top {
		return nil
	}
	if there { // one just made holds nothing yet
		if err := holdsAny(top); err != nil {
			return err
		}
	}
	below, err := filepath.Rel(top, d)
	if err != nil {
		return err
	}
	at := top
	for _, name := range strings.Split(below, string(filepath.Separator)) {
		at = filepath.Join(at, name)
		if err := makeFolder(at); err != nil {
			return err
		}
	}
	return nil
}

// folderAt reports whether a folder is at path. An error says that its disk
// did not answer, or that what is there is no folder.
func folderAt(path string) (bool, error) {
	fi, err := os.Stat(path)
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

// holdsAny is nil where the folder at path is there with something in it, and
// else says why nothing may be made in it.
func holdsAny(path string) error {
	some, err := HoldsSome(path)
	switch {
	case NotThere(err), err == nil && !some:
		return missingOrEmpty(path)
	case err != nil:
		return notReady(path, err)
	}
	return nil
}

// making is called before a folder of a catalog in use is made, for a test
// that has its volume go just then.
var making = func(string) {}

// makeFolder creates the one folder at path, never one above it.
func makeFolder(path string) error {
	making(path)
	err := os.Mkdir(path, DirMode)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	there, err := folderAt(path)
	if err == nil && !there {
		return &Away{fmt.Sprintf("the link %s leads nowhere", path), fixMount}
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
