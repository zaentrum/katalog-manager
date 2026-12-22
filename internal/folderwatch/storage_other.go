//go:build !linux

package folderwatch

// The service runs on Linux; elsewhere, where it is developed, a folder is taken
// for one of the machine's own disk.

func reports(string) (bool, error) { return true, nil }

func mounts([]string) string { return "" }
