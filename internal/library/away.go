package library

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Whether a file that is not there is gone, or its disk is away: the one answer
// for whoever deletes a title's file, or marks one as gone.

// NotThere reports whether err says that there is nothing at a path.
func NotThere(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// HoldsSome reports whether something lies in the folder at path.
func HoldsSome(path string) (bool, error) {
	dir, err := os.Open(path)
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
// known to have been left empty (nil for none).
func StillThere(path string, was, emptied os.FileInfo) (now os.FileInfo, there bool) {
	now, err := os.Stat(path)
	if err != nil {
		return was, false
	}
	if was == nil {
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
		_, err := os.Lstat(at)
		if NotThere(err) && at != filepath.Dir(at) {
			below = filepath.Join(filepath.Base(at), below)
			continue
		}
		if err != nil {
			return "", err
		}
		real, err := filepath.EvalSymlinks(at)
		if NotThere(err) {
			return "", fmt.Errorf("the link %s leads nowhere", at)
		}
		if err != nil {
			return "", err
		}
		fi, err := os.Stat(real)
		if err != nil || !fi.IsDir() {
			return filepath.Join(real, below), err
		}
		some, err := HoldsSome(real)
		if err == nil && !some && (leftEmpty == nil || !leftEmpty(fi)) {
			err = fmt.Errorf("the folder %s is empty, its disk not mounted, it seems", at)
		}
		return filepath.Join(real, below), err
	}
}
