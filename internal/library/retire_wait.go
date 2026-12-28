package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// A share that hangs answers nothing, and no call of the system to it ends
// when its context does. What the retire job asks of a disk is asked beside it
// (within), for as long as a slow disk may take and no longer (patience): one
// that did not answer by then is left, its original where it is, and the job
// goes on with the next. It is asked again later.

const (
	// leastPatience is how long a title may take that reads next to nothing.
	leastPatience = 10 * time.Minute
	// slowDisk is what a disk reads in a second at least, and slowTimes how
	// many times longer than that takes it may take.
	slowDisk  = 50_000_000
	slowTimes = 3
	// restWait is how long a retirement that waits for its disk is left before
	// the job asks it again.
	restWait = 10 * time.Minute
	// endWait is how long work that is over its time has to end by itself once
	// it is told to.
	endWait = 5 * time.Second
	// idleLook is how long a deletion may hold the catalog's files still while
	// it asks a disk, before the database ends it.
	idleLook = time.Minute
	// sweepWait is how long the retry sweep waits for a pass it started.
	sweepWait = time.Minute
)

// limits are the times the retire job gives a disk.
type limits struct {
	least time.Duration // for work that reads next to nothing (leastPatience)
	speed float64       // what a disk reads in a second at least (slowDisk)
	end   time.Duration // for work told to end (endWait)
	idle  time.Duration // for a deletion's transaction (idleLook)
	rest  time.Duration // until a disk that did not answer is asked again (restWait)
	sweep time.Duration // for a pass, by the retry sweep (sweepWait)
}

var theLimits = limits{least: leastPatience, speed: slowDisk, end: endWait, idle: idleLook, rest: restWait, sweep: sweepWait}

// of is how long reading bytes may take: the larger of least and three times as
// long as they take at the least speed.
func (l limits) of(bytes int64) time.Duration {
	return max(l.least, time.Duration(float64(bytes)*slowTimes/l.speed*float64(time.Second)))
}

// patience is how long work may still take. Before each part of it that reads
// the disk it says how much that reads (reads).
type patience struct {
	limits limits
	mu     sync.Mutex
	given  time.Duration
	until  time.Time
}

// patience is the time work of the job has, reading next to nothing.
func (r *Retirer) patience() *patience {
	c := &patience{limits: r.limits}
	c.reads(0)
	return c
}

// reads gives the work the time that reading bytes may take, from now on.
func (c *patience) reads(bytes int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.given = c.limits.of(bytes)
	c.until = time.Now().Add(c.given)
}

// left is the time it has left, and given what it was given.
func (c *patience) left() (left, given time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Until(c.until), c.given
}

// bytesOf is how many bytes the files of the folder dir have, as far as it can be
// looked at.
func bytesOf(dir string) int64 {
	var n int64
	_ = storage.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// hanging is the work given up on that has not ended yet, by the catalog and
// what it is of: nothing of the same is begun beside it, by the job or a list.
var hanging sync.Map

type hangingKey struct {
	pool *pgxpool.Pool
	of   string
}

// hangs reports whether work of of is at the disk still.
func (r *Retirer) hangs(of string) bool {
	_, is := hanging.Load(hangingKey{r.pool, of})
	return is
}

// within has work, which is of of, ask the disk for as long as c gives it, and
// answers what it says. Work that is over its time is told to end by its
// context, which every question to the catalog asks, and the last one before a
// file moves, and is left: an unanswered then.
func within[T any](ctx context.Context, r *Retirer, of string, c *patience, work func(context.Context) (T, error)) (T, error) {
	type answer struct {
		of  T
		err error
	}
	var none T
	key := hangingKey{r.pool, of}
	if _, still := hanging.LoadOrStore(key, true); still {
		return none, &unanswered{msg: "disk: no answer yet"}
	}
	done := make(chan answer, 1)
	inner, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		of, err := work(inner)
		hanging.Delete(key)
		done <- answer{of, err}
	}()
	over := time.NewTimer(0)
	defer over.Stop()
	for {
		left, _ := c.left()
		if left <= 0 {
			break
		}
		over.Reset(left)
		select {
		case a := <-done:
			return a.of, a.err
		case <-over.C:
			continue // it may have been given more meanwhile
		case <-ctx.Done():
		}
		break
	}
	_, given := c.left()
	stop()
	select {
	case a := <-done:
		if a.err == nil || !errors.Is(a.err, context.Canceled) {
			return a.of, a.err // it ended all the same
		}
	case <-time.After(c.limits.end):
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return none, &unanswered{msg: fmt.Sprintf("disk: no answer within %s", given.Round(time.Millisecond))}
}

// waits are the originals the job leaves alone for now, as their disk did not
// answer: they take no other's turn.
func (r *Retirer) waits() []string {
	r.saying.Lock()
	defer r.saying.Unlock()
	maps.DeleteFunc(r.resting, func(id string, until time.Time) bool { return !time.Now().Before(until) && !r.hangs(id) })
	return nonNil(slices.Collect(maps.Keys(r.resting)))
}

// rests has the job leave the original id alone for a while.
func (r *Retirer) rests(id string) {
	r.saying.Lock()
	defer r.saying.Unlock()
	r.resting[id] = time.Now().Add(r.limits.rest)
}

// keep has the pass name originals as kept (Report.Kept).
func (r *Retirer) keep(k ...Kept) {
	r.saying.Lock()
	defer r.saying.Unlock()
	r.kept = append(r.kept, k...)
}

// named are the originals the pass named as kept so far, none from now on.
func (r *Retirer) named() []Kept {
	r.saying.Lock()
	defer r.saying.Unlock()
	kept := r.kept
	r.kept = nil
	return kept
}

// endIdle has the database end the transaction tx once it is left idle for idle,
// as one does whose disk hangs: it holds nothing of the catalog longer than that.
func endIdle(ctx context.Context, tx pgx.Tx, idle time.Duration) error {
	if idle <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL idle_in_transaction_session_timeout = %d`, max(1, idle.Milliseconds())))
	return err
}
