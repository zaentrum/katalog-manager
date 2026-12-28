package library

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// renameOverNothing renames from to to where nothing lies at to, in one step of the
// filesystem: os.ErrExist where something does, and EINVAL of a filesystem that has no
// such rename, as a network share of Linux's NFS client.
func renameOverNothing(from, to string) error {
	return storage.Moves(from, to, func() error {
		if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
			return &os.LinkError{Op: "renameat2", Old: from, New: to, Err: err}
		}
		return nil
	})
}
