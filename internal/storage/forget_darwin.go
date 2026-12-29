package storage

import "golang.org/x/sys/unix"

func forget(fd int) error {
	_, err := unix.FcntlInt(uintptr(fd), unix.F_NOCACHE, 1)
	return err
}
