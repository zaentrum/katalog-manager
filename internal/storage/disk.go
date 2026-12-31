package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// Every is how often each storage is asked for its mark and its room, and
	// Answer how long it may take to answer.
	Every  = 15 * time.Second
	Answer = 10 * time.Second
	// mostBlocked is how many accesses to one storage may wait for it at once.
	mostBlocked = 16
)

// The states of a storage.
const (
	Connected  = "connected"
	NearlyFull = "nearly-full" // less than twice what it leaves free is free
	Full       = "full"        // no more is free than it leaves free
	IsAway     = "away"
)

// MarkFile is the name of a storage's mark, at its top.
const MarkFile = ".storage.json"

// Mark is what the mark says: whose storage it is, and which.
type Mark struct {
	Platform string `json:"platform"`
	Storage  string `json:"storage"`
	Name     string `json:"name"`
}

// State is how a storage was when it was asked last, and since when it is so.
type State struct {
	Word       string
	Since      time.Time
	Size, Free int64 // as it said last, also while it is away
	Why        string
}

// Away is why what was asked of a file is not known, and how that is put right:
// its storage, or the folder it lies in, may be out of reach. It is never “not
// there”.
type Away struct {
	Why, Fix string
	// Storage is the name of the storage that is away, "" where it is a folder
	// that seems to be.
	Storage string
}

func (e *Away) Error() string { return e.Why }

// Disk is a storage of a Set, and what is known of it.
type Disk struct {
	Storage
	platform string
	roots    []string // the folders on it
	*live
}

// live is what is known of a storage, the same as its fields change.
type live struct {
	mu     sync.Mutex
	state  State
	asking *question
	// stalled says that an access to a file did not come back, so that no other
	// is begun until the storage answered again.
	stalled bool
	// deletions and changes are how many deletions, and how many other changes,
	// were given up on and are still out. A share carries them out once it is
	// back, whatever was done there since: the storage is away until each of them
	// has come back (open).
	deletions, changes int
	blocked            chan struct{}
	// last is when it was found away last.
	last time.Time
	// real are the folders the links above the storage's lead to, as they did
	// when it was there last (follow).
	real atomic.Pointer[[]string]

	// limit is how long an answer and an access may take: Answer, but in tests.
	limit time.Duration
	// limitOf says it instead, in tests where that changes while they run.
	limitOf func() time.Duration
	// before is called on the thread of each access to the storage before it,
	// with what it is and the path: in tests, to have it not come back.
	before func(op, path string)
	// refuse is what a write ends with that the storage does not carry out, in tests.
	refuse func(path string, n int) error
	// measured stands for what the file system says of its room, in tests.
	measured func() (size, free int64, err error)
}

// question is a look at a storage's mark and room.
type question struct {
	began time.Time
	done  chan struct{}
	err   error
	late  bool // no answer came in time
}

func newDisk(platform string, is Storage) *Disk {
	return hooked(&Disk{Storage: is, platform: platform, live: &live{blocked: make(chan struct{}, mostBlocked), limit: Answer,
		state: State{Word: IsAway, Why: "it was not asked yet", Since: time.Now()}}})
}

// as is the storage with the fields of is.
func (d *Disk) as(is Storage) *Disk { return &Disk{Storage: is, platform: d.platform, live: d.live} }

// unknown stands for the storages this process does not know.
var unknown = &Disk{Storage: Storage{Name: "not known here", Root: nowhere}, live: &live{blocked: make(chan struct{}, mostBlocked),
	limit: Answer, before: func(string, string) {}, state: State{Word: IsAway, Why: "this instance does not know it yet"}}}

// most is how long an answer of the storage, or an access to it, may take now.
func (d *Disk) most() time.Duration {
	if d.limitOf != nil {
		return d.limitOf()
	}
	return d.limit
}

// State is how the storage was when it was asked last.
func (d *Disk) State() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state
}

// Keep gives the storage what was known of it before the service started: its
// size, its free space and since when it is as it is. It is away until it
// answers.
func (d *Disk) Keep(s State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Size == 0 {
		d.state.Size, d.state.Free = s.Size, s.Free
	}
	if s.Word == IsAway && d.state.Word == IsAway && !s.Since.IsZero() {
		d.state.Since = s.Since
	}
}

// Connected is nil while the storage was there when it was asked last, and
// else an Away. It asks nothing.
func (d *Disk) Connected() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.Word == IsAway {
		return d.away(d.state.Why)
	}
	if d.stalled {
		return d.away("it does not answer")
	}
	return nil
}

func (d *Disk) away(why string) *Away {
	return &Away{Why: fmt.Sprintf("the storage “%s” is away: %s", d.Name, why), Fix: "bring the storage back", Storage: d.Name}
}

// Ask asks the storage for its mark and its room, and is nil when it is there:
// its own mark was read, by a question put after Ask was called. An Away says
// that it is not, or does not answer in time, or that a change given up on is
// still out. While an answer is out, the storage is asked nothing more: who asks
// meanwhile waits for it, or is told at once that the storage is away when it is
// over its time.
func (d *Disk) Ask(ctx context.Context) error {
	if d == unknown {
		return d.away(d.state.Why)
	}
	called := time.Now()
	over := time.NewTimer(d.most())
	defer over.Stop()
	for {
		d.mu.Lock()
		q := d.asking
		if q == nil {
			q = &question{began: time.Now(), done: make(chan struct{})}
			d.asking = q
			go d.answer(q)
		}
		late := q.late
		d.mu.Unlock()
		if late {
			return d.away("it does not answer")
		}
		select {
		case <-q.done:
			if !q.began.Before(called) {
				if q.err != nil {
					return q.err
				}
				return d.Connected() // an access may have been given up on since
			}
		case <-over.C:
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.asking == q {
				q.late = true
				d.is(State{Word: IsAway, Why: "it does not answer"})
			}
			return d.away("it does not answer")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// answer puts the question q, for as long as that takes.
func (d *Disk) answer(q *question) {
	err := d.readMark()
	var size, free int64
	if err == nil {
		d.follow()
		if size, free, err = d.measure(); err != nil {
			err = d.away("its room can't be read: " + err.Error())
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if why := d.open(); err == nil && why != "" {
		err = d.away(why)
	}
	if err == nil {
		d.stalled = false
		d.is(State{Word: stateOf(d.LeaveFree, size, free), Size: size, Free: free})
	} else {
		var away *Away
		why := err.Error()
		if errors.As(err, &away) {
			why = trimAway(d.Name, away.Why)
		}
		d.is(State{Word: IsAway, Why: why})
	}
	q.err, d.asking = err, nil
	close(q.done)
}

// open says, with d.mu held, that a change given up on is still out; "" when
// none is.
func (d *Disk) open() string {
	switch {
	case d.deletions > 0:
		return "a deletion from before is still open"
	case d.changes > 0:
		return "a change from before is still open"
	}
	return ""
}

// left notes, with d.mu held, that an access was given up on: no other is begun
// until the storage answered again, and not before what changes something has
// come back.
func (d *Disk) left(is access) {
	d.stalled, d.last = true, time.Now()
	switch {
	case !is.changes:
		return
	case is.op == opRemove:
		d.deletions++
	default:
		d.changes++
	}
	if d.state.Word != IsAway { // else it says why already
		d.is(State{Word: IsAway, Why: d.open()})
	}
}

// cameBack notes that an access that was given up on has come back. After the
// last of those that change something the storage is asked again.
func (d *Disk) cameBack(is access) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case !is.changes:
		return
	case is.op == opRemove:
		d.deletions--
	default:
		d.changes--
	}
	if d.open() == "" {
		go func() { _ = d.Ask(context.Background()) }()
	}
}

// trimAway is why without the storage's name in front.
func trimAway(name, why string) string {
	if head := fmt.Sprintf("the storage “%s” is away: ", name); len(why) > len(head) && why[:len(head)] == head {
		return why[len(head):]
	}
	return why
}

// is notes the state now, with d.mu held.
func (d *Disk) is(now State) {
	if now.Since = d.state.Since; now.Word != d.state.Word {
		now.Since = time.Now()
	}
	if now.Word == IsAway { // what it said last
		now.Size, now.Free = d.state.Size, d.state.Free
		d.last = time.Now()
	}
	d.state = now
}

// stateOf is the state of a storage that is there, of size bytes with free of
// them free, that leaves leave per cent free.
func stateOf(leave int, size, free int64) string {
	switch keeps := LeftFree(leave, size); {
	case free <= keeps:
		return Full
	case free < 2*keeps:
		return NearlyFull
	}
	return Connected
}

// LeftFree is how many of size bytes stay free with leave per cent.
func LeftFree(leave int, size int64) int64 { return size / 100 * int64(leave) }

// WordOf is the state with the storage's fields as they are now.
func (d *Disk) WordOf(s State) string {
	if s.Word == IsAway {
		return IsAway
	}
	return stateOf(d.LeaveFree, s.Size, s.Free)
}

// readMark is nil when the storage's own mark lies at its top.
func (d *Disk) readMark() error {
	path := filepath.Join(d.Root, MarkFile)
	d.hook("mark", path)
	m, err := ReadMark(d.Root)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return d.away("its mark is not there")
	case err != nil:
		return d.away("its mark can't be read: " + err.Error())
	case m != d.Mark():
		return d.away("another volume lies in its place")
	}
	return nil
}

// Mark is what the storage's mark says.
func (d *Disk) Mark() Mark { return Mark{Platform: d.platform, Storage: d.ID, Name: d.Name} }

// ReadMark reads the mark at the top of the volume root. The error is
// fs.ErrNotExist where there is none.
func ReadMark(root string) (m Mark, err error) {
	b, err := os.ReadFile(filepath.Join(root, MarkFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s is no mark: %w", filepath.Join(root, MarkFile), err)
	}
	return m, nil
}

func (d *Disk) hook(op, path string) {
	d.mu.Lock()
	before := d.before
	d.mu.Unlock()
	if before != nil {
		before(op, path)
	}
}

func (d *Disk) measure() (size, free int64, err error) {
	d.mu.Lock()
	measured := d.measured
	d.mu.Unlock()
	if measured != nil {
		return measured()
	}
	return Measure(d.Root)
}

// Measure is the size of the file system dir lies on, and what of it is free to
// the service.
func Measure(dir string) (size, free int64, err error) {
	var st syscall.Statfs_t
	for {
		if err = syscall.Statfs(dir, &st); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return 0, 0, &fs.PathError{Op: "statfs", Path: dir, Err: err}
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), nil
}

// AskAll asks every storage of the set at once, and answers when each has
// answered or is away.
func (s *Set) AskAll(ctx context.Context) {
	var all sync.WaitGroup
	for _, d := range s.All() {
		all.Add(1)
		go func() {
			defer all.Done()
			_ = d.Ask(ctx)
		}()
	}
	all.Wait()
}
