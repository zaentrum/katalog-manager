package library

import "os"

// sameLook reports whether the file at path is the one seen, untouched since
// (sameInfo).
func sameLook(path string, seen os.FileInfo) bool {
	now, err := os.Lstat(path)
	return err == nil && sameInfo(now, seen)
}

// sameInfo reports whether now is the file, or the folder, seen, untouched
// since: the same one, of the same size and times, that of its last change among
// them, which nobody sets.
func sameInfo(now, seen os.FileInfo) bool {
	if seen == nil || !os.SameFile(now, seen) || now.Size() != seen.Size() || !now.ModTime().Equal(seen.ModTime()) {
		return false
	}
	a, ok := changedAt(now)
	b, had := changedAt(seen)
	return ok && had && a == b
}
