package storetest

import (
	"bytes"
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The service's rule (internal/dblock): nothing waits for a second connection
// of the pool while it holds one. Where enough run that each holds one and
// waits for another, they wait for good. Every test whose Store comes from
// here holds the service to it, whatever the pool's size. The test fails,
// saying where, when
//
//   - a goroutine of the service asks the pool while it holds one of its
//     connections, both inside one call of the service with no test code
//     between, or
//   - a goroutine the service started asks the pool while the one that started
//     it holds a connection and stands waiting.
//
// A connection a test takes, itself or through a function of the service it
// calls on its own, is not held against what the test calls beside it, nor is
// one of the service against what a test's hook calls in the middle of it: a
// test holds locks and transactions against the service on purpose.

// Nesting watches a pool's connections go out and come back.
type Nesting struct {
	mu    sync.Mutex
	held  map[*pgx.Conn]taken // the connections the service holds
	found []string
}

// taken is who holds a connection: the goroutine, the functions it was in,
// the outermost first, and the stack in words.
type taken struct {
	by    uint64
	calls []call
	stack string
}

// call is a function on a stack, and whose it is of this module's: the
// service's, a test's, or neither.
type call struct {
	function      string
	service, test bool
}

// NewNesting is a watch of one pool.
func NewNesting() *Nesting { return &Nesting{held: map[*pgx.Conn]taken{}} }

// Watch has the pool of cfg watched.
func (n *Nesting) Watch(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = n }

// Found are the places where the service asked the pool while it held one of
// its connections, each as the stack that asked and the one that took what is
// held.
func (n *Nesting) Found() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.found...)
}

type takenBy struct{}

// TraceAcquireStart notes a goroutine of the service that asks for a
// connection while it holds one (pgxpool.AcquireTracer).
func (n *Nesting) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	calls, service := callsOf()
	if !service {
		return context.WithValue(ctx, takenBy{}, taken{})
	}
	stack := ownStack()
	who := taken{by: numberAfter(stack, []byte("goroutine "), bytes.Index), calls: calls, stack: string(stack)}
	_, held := n.heldBy(who.by, func(of []call) bool { return oneCallOfTheService(of, calls) })
	if by := startedBy(stack); held == "" && by != 0 {
		// what the goroutine that started this one holds counts while it
		// waits, not while each goes about its own work
		if conn, of := n.heldBy(by, func([]call) bool { return true }); of != "" && waits(by) && n.still(conn, of) {
			held = of
		}
	}
	if held != "" {
		n.mu.Lock()
		if len(n.found) < 3 {
			n.found = append(n.found, who.stack+"\nwhile holding the connection taken at\n"+held)
		}
		n.mu.Unlock()
	}
	return context.WithValue(ctx, takenBy{}, who)
}

// ownStack is the whole stack of this goroutine in words, to its "created by".
func ownStack() []byte {
	for size := 8 << 10; ; size *= 2 {
		buf := make([]byte, size)
		if n := runtime.Stack(buf, false); n < size {
			return buf[:n]
		}
	}
}

// heldBy is a connection the goroutine id holds and that counts, with the
// stack it took it on: "" when it holds none such.
func (n *Nesting) heldBy(id uint64, counts func([]call) bool) (*pgx.Conn, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for conn, held := range n.held {
		if held.by == id && counts(held.calls) {
			return conn, held.stack
		}
	}
	return nil, ""
}

// still reports whether conn is held as it was: taken on stack and not come
// back, as it may have while its holder was looked at.
func (n *Nesting) still(conn *pgx.Conn, stack string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.held[conn].stack == stack
}

// oneCallOfTheService reports whether the two stacks of a goroutine run
// through one call of a function of the service: what they share from the
// outermost function on has one of the service's in it, and below that neither
// goes through a test's code, which would be a test calling the service anew.
func oneCallOfTheService(a, b []call) bool {
	shared, service := 0, false
	for ; shared < len(a) && shared < len(b) && a[shared].function == b[shared].function; shared++ {
		service = service || a[shared].service
	}
	isTest := func(c call) bool { return c.test }
	return service && !slices.ContainsFunc(a[shared:], isTest) && !slices.ContainsFunc(b[shared:], isTest)
}

// waits reports whether the goroutine id stands waiting for another one: at one
// place of a select, a channel, a mutex or a WaitGroup, and not for the
// database, for as long as it is looked at. One that goes about its own work
// is held up so for a moment at most; one that has just started another runs
// on until it waits for it, and is looked at again.
func waits(id uint64) bool {
	var at []byte
	for stood, ran := 0, 0; stood < 10; {
		state, where := stackOf(id)
		switch {
		case bytes.HasPrefix(state, []byte("run")) && ran < 50:
			ran++
			stood = 0
			time.Sleep(time.Millisecond)
		case standing(state) && !bytes.Contains(where, []byte("github.com/jackc/pgx")):
			if stood > 0 && !bytes.Equal(at, where) {
				return false
			}
			at = where
			stood++
			time.Sleep(5 * time.Millisecond)
		default:
			return false
		}
	}
	return true
}

func standing(state []byte) bool {
	for _, waiting := range []string{"select", "chan ", "semacquire", "sync."} {
		if bytes.HasPrefix(state, []byte(waiting)) {
			return true
		}
	}
	return false
}

// stackOf is the state of the goroutine id and its stack, nothing once it has
// ended.
func stackOf(id uint64) (state, where []byte) {
	buf := make([]byte, 4<<20)
	for _, g := range bytes.Split(buf[:runtime.Stack(buf, true)], []byte("\n\n")) {
		// "goroutine <n> [<state>, ..]:"
		head, rest, _ := bytes.Cut(g, []byte("\n"))
		if numberAfter(head, []byte("goroutine "), bytes.Index) != id {
			continue
		}
		_, state, _ = bytes.Cut(head, []byte("["))
		return state, rest
	}
	return nil, nil
}

// TraceAcquireEnd notes who holds the connection.
func (n *Nesting) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	who, _ := ctx.Value(takenBy{}).(taken)
	if who.by == 0 || data.Err != nil || data.Conn == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.held[data.Conn] = who
}

// TraceRelease notes a connection come back (pgxpool.ReleaseTracer).
func (n *Nesting) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.held, data.Conn)
}

// TraceQueryStart does nothing (pgx.QueryTracer, which a tracer is).
func (n *Nesting) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// TraceQueryEnd does nothing.
func (n *Nesting) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const module = "github.com/zaentrum/katalog-manager/"

// callsOf are the functions that ask for a connection, the outermost first,
// and whether the service's code does: whether the nearest function of this
// module, the watch aside, is the service's.
func callsOf() (calls []call, service bool) {
	pcs := make([]uintptr, 128)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	nearest := false
	for {
		f, more := frames.Next()
		if !strings.HasSuffix(f.File, "/storetest/nesting.go") {
			ofModule := strings.HasPrefix(f.Function, module)
			its := ofModule && ofService(f.File)
			if ofModule && !nearest {
				nearest, service = true, its
			}
			calls = append(calls, call{function: f.Function, service: its, test: ofModule && !its})
		}
		if !more {
			break
		}
	}
	slices.Reverse(calls)
	return calls, service
}

// ofService reports whether the file of this module at path is the service's:
// no test's, and in no package of the tests' helpers (one named …test).
func ofService(path string) bool {
	return !strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(filepath.Dir(path), "test")
}

// startedBy is the goroutine that started the one of stack, where the service
// did, else 0.
func startedBy(stack []byte) uint64 {
	i := bytes.LastIndex(stack, []byte("\ncreated by "))
	if i < 0 {
		return 0
	}
	// "created by <function> in goroutine <n>\n\t<file>:<line> +0x.."
	created, rest, _ := bytes.Cut(stack[i+1:], []byte("\n"))
	file, _, _ := bytes.Cut(bytes.TrimSpace(rest), []byte(":"))
	if !bytes.Contains(created, []byte(module)) || !ofService(string(file)) {
		return 0
	}
	return numberAfter(created, []byte(" in goroutine "), bytes.LastIndex)
}

func numberAfter(stack, mark []byte, find func(s, sep []byte) int) uint64 {
	i := find(stack, mark)
	if i < 0 {
		return 0
	}
	rest := stack[i+len(mark):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	n, _ := strconv.ParseUint(string(rest[:end]), 10, 64)
	return n
}

// watched has t fail at its end where the service waited for a second
// connection of the pool. It is to be called before the pool's Close is put
// into t's cleanup, so that it looks once the pool is closed.
func watched(t testing.TB) *Nesting {
	n := NewNesting()
	t.Cleanup(func() {
		for _, stack := range n.Found() {
			t.Errorf("the service asked the pool for a connection while it held one of its connections "+
				"(see internal/dblock):\n%s", stack)
		}
	})
	return n
}

// OneConn is a second Store on the schema of st whose pool has one connection,
// watched as st's is: whoever waits for a second one there waits for good.
func OneConn(t testing.TB, st *store.Store) *store.Store {
	t.Helper()
	n := watched(t)
	one, err := store.New(context.Background(), st.Pool().Config().ConnString(), "", "", func(c *pgxpool.Config) {
		c.MaxConns = 1
		n.Watch(c)
	})
	if err != nil {
		t.Fatalf("open a store of one connection: %v", err)
	}
	t.Cleanup(one.Close)
	t.Cleanup(func() { dblock.Wait(one.Pool()) })
	return one
}
