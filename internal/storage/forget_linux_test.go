package storage

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A file that is read back is read from its disk: after Forget this machine has none
// of it in memory, so what changed on a share's server is what is read.
func TestL_C27_AFileThatIsForgotten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.mkv")
	const size = 4 << 20
	var fs unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(path), &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC {
		t.Skip("the test's folder is in memory")
	}
	f, err := OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if inMemory(t, f, size) == 0 {
		t.Skip("this file system keeps nothing in memory")
	}
	if err := f.Forget(); err != nil {
		t.Fatal(err)
	}
	if n := inMemory(t, f, size); n != 0 {
		t.Errorf("%d pages of the file are in memory still", n)
	}
}

// inMemory is how many pages of the file this machine has in memory.
func inMemory(t *testing.T, f *File, size int) (n int) {
	t.Helper()
	m, err := unix.Mmap(int(f.File.Fd()), 0, size, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Munmap(m) }()
	pages := make([]byte, (size+os.Getpagesize()-1)/os.Getpagesize())
	if _, _, no := syscall.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&m[0])), uintptr(size), uintptr(unsafe.Pointer(&pages[0]))); no != 0 {
		t.Fatal(no)
	}
	for _, p := range pages {
		n += int(p & 1)
	}
	return n
}
