package library

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// Whether a file that is not there is gone, or its disk is away: the one answer
// for whoever deletes a title's file, or marks one as gone.

// Away is why a file that is not there may be out of reach and not gone, and
// what puts that right (Remedy).
type Away = storage.Away

// StorageAway is why err says nothing of a file, when its storage is away; nil
// for any other error, and none.
func StorageAway(err error) *Away {
	var away *Away
	if errors.As(err, &away) && away.Storage != "" {
		return away
	}
	return nil
}

// What puts right a place of which it cannot be told what lay there. A title
// whose file is gone keeps nothing any more once it is removed.
const (
	fixMount  = "mount the disk"
	fixEmpty  = "mount the disk or, if the file is gone, delete the empty folder"
	fixGone   = "mount the disk or, if the file is gone, remove the title"
	fixUnread = "make the path readable or, if the file is gone, remove the title"
)

// missingOrEmpty says that the folder dir, which may be a disk's, is not
// there or holds nothing.
func missingOrEmpty(dir string) *Away {
	return &Away{Why: fmt.Sprintf("%s is missing or empty, its disk not mounted, it seems", dir), Fix: fixMount}
}

// Remedy is how the place that err names is put right.
func Remedy(err error) string {
	var away *Away
	if errors.As(err, &away) {
		return away.Fix
	}
	return fixUnread
}

// NotThere reports whether err says that there is nothing at a path.
func NotThere(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// HoldsSome reports whether something lies in the folder at path.
func HoldsSome(path string) (bool, error) {
	dir, err := storage.Open(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	if _, err = dir.Readdirnames(1); errors.Is(err, io.EOF) {
		return false, nil
	}
	return err == nil, err
}

// StillThere reports whether the folder at path, which may be a disk's, is
// there, with something in it, and still the one it was (nil: it was not looked
// at yet), and what it is now. Without anything in it, it is taken for the
// folder a disk that is not mounted leaves, unless it is emptied, one that is
// known to have been left empty (nil for none). A folder of a further storage is
// there with the storage's mark, also when it is empty (storage.Further), here
// and in EndOf.
func StillThere(path string, was, emptied os.FileInfo) (now os.FileInfo, there bool) {
	now, err := storage.Stat(path)
	if err != nil {
		return was, false
	}
	if was == nil && storage.Further(path) {
		was = now // its storage's mark was read
	} else if was == nil {
		some, err := HoldsSome(path)
		if err != nil || !some && (emptied == nil || !os.SameFile(emptied, now)) {
			return nil, false
		}
		was = now
	}
	return was, os.SameFile(was, now)
}

// EndOf is where path, at which nothing lies, would be, the links above it
// followed. It is an error when what lay there may be out of reach and not gone:
// a folder's link above it leads nowhere, or the last folder there is on the way
// is empty, as a disk that is not mounted leaves the one it is mounted on, and
// not one that leftEmpty (nil for none) knows to have been left so.
func EndOf(path string, leftEmpty func(os.FileInfo) bool) (string, error) {
	if strings.Contains(path, "/../") {
		return "", fmt.Errorf("where %s leads cannot be told", path)
	}
	below := ""
	for at := filepath.Clean(path); ; at = filepath.Dir(at) {
		_, err := storage.Lstat(at)
		if NotThere(err) && at != filepath.Dir(at) {
			below = filepath.Join(filepath.Base(at), below)
			continue
		}
		if err != nil {
			return "", err
		}
		real, err := storage.EvalSymlinks(at)
		if NotThere(err) {
			return "", &Away{Why: fmt.Sprintf("the link %s leads nowhere", at), Fix: fixGone}
		}
		if err != nil {
			return "", err
		}
		fi, err := storage.Stat(real)
		if err != nil || !fi.IsDir() || storage.Further(real) {
			return filepath.Join(real, below), err
		}
		some, err := HoldsSome(real)
		if err == nil && !some && (leftEmpty == nil || !leftEmpty(fi)) {
			err = &Away{Why: fmt.Sprintf("the folder %s is empty, its disk not mounted, it seems", at), Fix: fixEmpty}
		}
		return filepath.Join(real, below), err
	}
}
