package filecontents

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// What a record may take: a title waits no longer for its records, and no
// record the library writes comes near the size.
var (
	Limit   = 3 * time.Second
	MaxSize = int64(1 << 20)
)

const (
	// atOnce are the places of the reads that are within their limit.
	atOnce = 8
	// unended are the reads begun and not ended at most, those past their
	// limit among them: a read of a disk that stopped answering never ends.
	unended = 64
)

// ErrTooLarge is a record over MaxSize.
var ErrTooLarge = errors.New("the record is larger than a record is")

// ErrHanging is that so many reads have not ended that no more is begun.
var ErrHanging = errors.New("too many records are still being read")

// reading is one read of a record. A path is read once at a time: whoever asks
// for it meanwhile waits for that read.
type reading struct {
	done    chan struct{} // closed when data and err are set
	dropped chan struct{} // closed when nobody waits and it has not begun
	waiters int
	begun   bool
	data    []byte
	err     error
}

var (
	mu       sync.Mutex
	readings = map[string]*reading{}
	begun    int // reads begun and not ended
	places   = make(chan struct{}, atOnce)
)

// Read is what the record at path holds, within MaxSize and Limit. It is asked
// through the storages: one that is away is not asked at all.
func Read(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Limit)
	defer cancel()
	mu.Lock()
	r := readings[path]
	if r == nil {
		if begun >= unended {
			mu.Unlock()
			return nil, ErrHanging
		}
		r = &reading{done: make(chan struct{}), dropped: make(chan struct{})}
		readings[path] = r
		go r.run(path, MaxSize, Limit)
	}
	r.waiters++
	mu.Unlock()
	select {
	case <-r.done:
		return r.data, r.err
	case <-ctx.Done():
		mu.Lock()
		defer mu.Unlock()
		if r.waiters--; r.waiters == 0 && !r.begun && readings[path] == r {
			delete(readings, path)
			close(r.dropped)
		}
		return nil, ctx.Err()
	}
}

// run reads once a place is free. A read past its limit gives its place to the
// next, and is counted until it ends.
func (r *reading) run(path string, most int64, limit time.Duration) {
	select {
	case places <- struct{}{}:
	case <-r.dropped:
		return
	}
	mu.Lock()
	if readings[path] != r { // dropped meanwhile
		mu.Unlock()
		<-places
		return
	}
	if begun >= unended {
		delete(readings, path)
		mu.Unlock()
		<-places
		r.err = ErrHanging
		close(r.done)
		return
	}
	r.begun = true
	begun++
	mu.Unlock()
	var once sync.Once
	give := func() { once.Do(func() { <-places }) }
	late := time.AfterFunc(limit, give)
	data, err := read(path, most)
	late.Stop()
	give()
	mu.Lock()
	begun--
	delete(readings, path)
	mu.Unlock()
	r.data, r.err = data, err
	close(r.done)
}

func read(path string, most int64) ([]byte, error) {
	f, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(data)) > most {
		return nil, ErrTooLarge
	}
	return data, err
}
