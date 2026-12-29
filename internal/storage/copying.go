package storage

import (
	"os"
	"time"
)

// What a title's copy on another storage needs besides (L.C27).

// Chtimes is os.Chtimes, with the moment the file was changed for both.
func Chtimes(path string, changed time.Time) error {
	return change([]string{path}, "chtimes", func() error { return os.Chtimes(path, changed, changed) })
}

// SyncDir has the names in the folder at path on its disk when it is nil.
func SyncDir(path string) error {
	f, err := Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	if shut := f.Close(); err == nil {
		err = shut
	}
	return err
}

// Forget has what this machine keeps in memory of the file read again from its
// disk. What was written to it has to be synced before.
func (f *File) Forget() error {
	return f.do("forget", func() error {
		raw, err := f.File.SyscallConn()
		if err != nil {
			return err
		}
		var no error
		if err := raw.Control(func(fd uintptr) { no = forget(int(fd)) }); err != nil {
			return err
		}
		return no
	})
}
