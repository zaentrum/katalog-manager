package storage

import (
	"sync/atomic"
	"time"
)

// Hooks stand in, in tests alone, for what the disks of the storages do: a share
// whose server is off, how full one is.
type Hooks struct {
	// Limit is how long an answer and an access may take, Answer without.
	Limit time.Duration
	// LimitOf, where set, says it instead for the storage whose top is root, each
	// time an answer or an access of it is waited for.
	LimitOf func(root string) time.Duration
	// Before is called on the thread of each access to a storage before it, with
	// what it is and the path: an access of a share whose server is off never
	// comes back from it.
	Before func(op, path string)
	// Room is the size and the free space of the storage whose top is root.
	Room func(root string) (size, free int64, err error)
	// Refuse is what the storage answers a write of n bytes to the file at path
	// with, nil for one it carries out: a share with a limit says that it has room
	// (Room), and refuses what is written.
	Refuse func(path string, n int) error
	// OneCase has a volume that does not tell capitals from small letters, as the
	// disk of a developer's machine, count as one that does.
	OneCase bool
}

var hooks atomic.Pointer[Hooks]

// Hook has the storages made from now on, and the volumes tried, go by h until
// the test ends.
func Hook(t interface{ Cleanup(func()) }, h Hooks) {
	was := hooks.Swap(&h)
	t.Cleanup(func() { hooks.Store(was) })
}

// hooked is d as the hooks have it.
func hooked(d *Disk) *Disk {
	h := hooks.Load()
	if h == nil {
		return d
	}
	if d.before, d.refuse = h.Before, h.Refuse; h.Limit > 0 {
		d.limit = h.Limit
	}
	if h.LimitOf != nil {
		d.limitOf = func() time.Duration { return h.LimitOf(d.Root) }
	}
	if h.Room != nil {
		d.measured = func() (int64, int64, error) { return h.Room(d.Root) }
	}
	return d
}
