package library

import (
	"os"
	"syscall"
)

// changedAt is when the file fi was last changed in any way (its ctime), which
// nobody sets, in nanoseconds; false where it can't be told.
func changedAt(fi os.FileInfo) (int64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Ctimespec.Nano(), true
}
