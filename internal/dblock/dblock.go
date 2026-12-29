// Package dblock gives a session advisory lock a connection of its own, none
// of the pool's.
//
// The service's rule: nothing waits for a second connection of the pool while
// it holds one. A session lock that is held over work which asks the pool
// therefore has its connection from here, as that work is many functions
// deep; a transaction, open rows and a lock whose work all goes through its
// one connection stay the pool's, and are asked through, never past.
//
// The connections are few: each Kind has so many places in one process, and
// one is opened for as long as it is held.
package dblock

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Kind is what a connection is for, and how many of it one process has at
// once.
type Kind struct {
	name   string
	places int
}

// The kinds, one for each lock held over work that asks the pool.
var (
	// Projector is the projector's lock: a pass, and a refresh asked for.
	Projector = Kind{"projector", 1}
	// Verifier is the verifier's.
	Verifier = Kind{"verifier", 1}
	// Retire is a pass of the retire job.
	Retire = Kind{"retire", 1}
	// RetireList is the run of a list of originals to retire, which takes the
	// retire job's locks on it too.
	RetireList = Kind{"retire list", 1}
	// Compliance is a pass of the library's compliance check.
	Compliance = Kind{"compliance", 1}
	// Changes is the read of the reference database's change lists.
	Changes = Kind{"change lists", 1}
	// FilmSeries is a pass over the series of films.
	FilmSeries = Kind{"series of films", 1}
	// EpisodeLists is a pass that reads the episode lists of the series.
	EpisodeLists = Kind{"episode lists", 1}
	// Queue is the sending of the titles queued to be encoded again.
	Queue = Kind{"re-encode queue", 1}
	// Migration is an adopt, revert, names, checksums or subtitles of a
	// migration's run: two runs at once, a third waits for one of them.
	Migration = Kind{"library migration", 2}
	// Moves is the one that moves titles to another storage.
	Moves = Kind{"title moves", 1}
	// Check is one question asked past a connection that may have broken.
	Check = Kind{"check", 1}
	// Facts is the sender of the facts that wait for the bus.
	Facts = Kind{"facts", 1}
)

// kinds are all the kinds there are, which Most counts.
var kinds = []Kind{Projector, Verifier, Retire, RetireList, Compliance, Changes, FilmSeries, EpisodeLists, Queue,
	Migration, Moves, Check, Facts}

// Most is how many connections of this package one process has open at once at
// the most, beside its pool.
func Most() (n int) {
	for _, k := range kinds {
		n += k.places
	}
	return n
}

var (
	// ErrNoPlace: every connection of the kind is in use in this process.
	ErrNoPlace = errors.New("in use in this process")
	// ErrLost: the connection broke, or its session holds no lock any more:
	// another instance may have it, and the work that ran under it stops.
	ErrLost = errors.New("the lock's connection is lost, and the lock with it")
)

// Forever has Open wait for a place until ctx ends.
const Forever time.Duration = -1

// askTime is how long a lock's connection has to answer whether it holds its
// lock still, and closeTime how long it has to let go of it.
const (
	askTime   = 10 * time.Second
	closeTime = 5 * time.Second
)

// ofPool are the places taken and the connections open of one pool.
type ofPool struct {
	places map[Kind]chan struct{}
	open   int
}

var (
	mu    sync.Mutex
	pools = map[*pgxpool.Pool]*ofPool{}
	// closed is signalled when a connection closes.
	closed = sync.NewCond(&mu)
)

// Conn is a connection of its own. It is safe for more than one goroutine but
// for Q, which is one goroutine's.
type Conn struct {
	mu   sync.Mutex
	conn *pgx.Conn
	lost error
	once sync.Once
	free func()
}

// Open takes a place of the kind k for the database of pool, waiting up to wait
// for one (0: not at all, Forever: as long as ctx lasts), and connects to that
// database as the pool does. It holds no lock yet: the caller takes it, on
// this connection, and Close lets it go.
func Open(ctx context.Context, pool *pgxpool.Pool, k Kind, wait time.Duration) (*Conn, error) {
	mu.Lock()
	p := pools[pool]
	if p == nil {
		p = &ofPool{places: map[Kind]chan struct{}{}}
		pools[pool] = p
	}
	place := p.places[k]
	if place == nil {
		place = make(chan struct{}, k.places)
		p.places[k] = place
	}
	// counted before the place is waited for, so that Wait does not miss one
	p.open++
	mu.Unlock()
	leave := func() {
		mu.Lock()
		defer mu.Unlock()
		p.open--
		closed.Broadcast()
	}

	select {
	case place <- struct{}{}:
	default:
		if wait == 0 {
			leave()
			return nil, fmt.Errorf("%s: %w", k.name, ErrNoPlace)
		}
		var over <-chan time.Time
		if wait > 0 {
			t := time.NewTimer(wait)
			defer t.Stop()
			over = t.C
		}
		select {
		case place <- struct{}{}:
		case <-over:
			leave()
			return nil, fmt.Errorf("%s: %w", k.name, ErrNoPlace)
		case <-ctx.Done():
			leave()
			return nil, ctx.Err()
		}
	}
	free := func() {
		<-place
		leave()
	}
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		free()
		return nil, fmt.Errorf("the connection of the %s lock: %w", k.name, err)
	}
	return &Conn{conn: conn, free: free}, nil
}

// Wait is until every connection opened for pool is closed, as closing the pool
// waits for its own: a service that stops lets its jobs end what they do under
// their locks.
func Wait(pool *pgxpool.Pool) {
	mu.Lock()
	defer mu.Unlock()
	p := pools[pool]
	if p == nil {
		return
	}
	for p.open > 0 {
		closed.Wait()
	}
}

// QueryRow asks through the connection. Its row is to be scanned.
func (c *Conn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.mu.Lock()
	return &row{c: c, row: c.conn.QueryRow(ctx, sql, args...)}
}

type row struct {
	c   *Conn
	row pgx.Row
}

func (r *row) Scan(dest ...any) error {
	defer r.c.mu.Unlock()
	return r.row.Scan(dest...)
}

// Exec runs a statement through the connection.
func (c *Conn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.Exec(ctx, sql, args...)
}

// Q is the connection itself, for work that asks all it asks through it.
func (c *Conn) Q() *pgx.Conn { return c.conn }

// Held is nil while the session holds an advisory lock, and ErrLost once it
// does not: then, and ever after. It asks the database, also when ctx has
// ended meanwhile, which would otherwise close the connection.
func (c *Conn) Held(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost != nil {
		return c.lost
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askTime)
	defer cancel()
	var held bool
	err := c.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
		WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted)`).Scan(&held)
	switch {
	case err != nil:
		c.lost = fmt.Errorf("%w: %v", ErrLost, err)
	case !held:
		c.lost = ErrLost
	}
	return c.lost
}

// Close lets go of what the session holds, at once, ends the connection and
// gives up its place. It does so though the context of the work has ended.
func (c *Conn) Close() {
	c.once.Do(func() {
		defer c.free()
		c.mu.Lock()
		defer c.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), closeTime)
		defer cancel()
		if !c.conn.IsClosed() {
			_, _ = c.conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`)
		}
		_ = c.conn.Close(ctx)
	})
}

type under struct{}

// Under is ctx of work that runs under the lock c holds.
func Under(ctx context.Context, c *Conn) context.Context { return context.WithValue(ctx, under{}, c) }

// Lost is why the lock that the work of ctx runs under is held no more: nil
// while it is held, and for work under none. Work asks between two of what it
// does, and stops.
func Lost(ctx context.Context) error {
	c, ok := ctx.Value(under{}).(*Conn)
	if !ok {
		return nil
	}
	return c.Held(ctx)
}
