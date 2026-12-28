package library

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// renameOverNothing renames from to to where nothing lies at to, in one step of the
// filesystem: os.ErrExist where something does, and ENOTSUP of a filesystem that has no
// such rename.
func renameOverNothing(from, to string) error {
	return storage.Moves(from, to, func() error {
		if err := unix.RenamexNp(from, to, unix.RENAME_EXCL); err != nil {
			return &os.LinkError{Op: "renamex_np", Old: from, New: to, Err: err}
		}
		return nil
	})
}
