package dblock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// theLock is a lock of a test's schema, as a job's is.
const theLock = `hashtext('dblock-test/' || current_schema())`

// within is a context a test waits no longer than.
func within(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// locked opens a connection of the kind k and takes theLock on it.
func locked(t *testing.T, st *store.Store, k dblock.Kind) *dblock.Conn {
	t.Helper()
	c, err := dblock.Open(within(t), st.Pool(), k, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	var got bool
	if err := c.QueryRow(within(t), `SELECT pg_try_advisory_lock(`+theLock+`)`).Scan(&got); err != nil || !got {
		t.Fatalf("the lock: %v, %v", got, err)
	}
	return c
}

// free reports whether theLock can be taken by another session.
func free(t *testing.T, st *store.Store) bool {
	t.Helper()
	var got bool
	if err := st.Pool().QueryRow(within(t), `SELECT CASE WHEN pg_try_advisory_lock(`+theLock+`)
		THEN pg_advisory_unlock(`+theLock+`) ELSE false END`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The connection is none of the pool's: a pool of one answers while it is
// held.
func TestALocksConnectionIsNoneOfThePools(t *testing.T) {
	st := storetest.Open(t)
	one := storetest.OneConn(t, st)
	locked(t, one, dblock.Check)
	if _, err := one.Pool().Exec(within(t), `SELECT 1`); err != nil {
		t.Fatalf("the pool of one while a lock is held: %v", err)
	}
	if n := one.Pool().Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d of the pool's connections are out", n)
	}
}

// A connection that breaks ends the job's claim to be alone, and stays ended.
func TestALostConnectionIsNoLockAnyMore(t *testing.T) {
	st := storetest.Open(t)
	c := locked(t, st, dblock.Check)
	ctx := dblock.Under(within(t), c)
	if err := dblock.Lost(ctx); err != nil {
		t.Fatalf("held: %v", err)
	}
	var pid int
	if err := c.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `SELECT pg_terminate_backend($1, 5000)`, pid); err != nil {
		t.Fatal(err)
	}
	if err := dblock.Lost(ctx); !errors.Is(err, dblock.ErrLost) {
		t.Fatalf("its session ended: %v, want the lock lost", err)
	}
	if err := c.Held(ctx); !errors.Is(err, dblock.ErrLost) {
		t.Errorf("asked again: %v", err)
	}
	if !free(t, st) {
		t.Error("the lock is still held")
	}
}

// So does a session that holds no lock any more.
func TestASessionThatHoldsNoLockHasLostIt(t *testing.T) {
	st := storetest.Open(t)
	c := locked(t, st, dblock.Check)
	if _, err := c.Exec(within(t), `SELECT pg_advisory_unlock(`+theLock+`)`); err != nil {
		t.Fatal(err)
	}
	if err := c.Held(within(t)); !errors.Is(err, dblock.ErrLost) {
		t.Errorf("unlocked: %v, want the lock lost", err)
	}
}

// Work under no lock has lost none.
func TestWorkUnderNoLockHasLostNone(t *testing.T) {
	if err := dblock.Lost(context.Background()); err != nil {
		t.Errorf("under no lock: %v", err)
	}
}

// A stopping job's context has ended when it lets go: the lock is free at
// once, and asking whether it holds it still does not end the connection.
func TestAnEndedContextStillLetsTheLockGo(t *testing.T) {
	st := storetest.Open(t)
	c := locked(t, st, dblock.Check)
	ctx, cancel := context.WithCancel(dblock.Under(within(t), c))
	cancel()
	if err := dblock.Lost(ctx); err != nil {
		t.Errorf("asked with an ended context: %v", err)
	}
	if free(t, st) {
		t.Error("another session takes the lock while it is held")
	}
	c.Close()
	c.Close()
	if !free(t, st) {
		t.Error("the lock is held after Close")
	}
}

// One process has no more of a kind than its places: the next is told at once,
// or waits as long as it says, and gets the place once it is given up.
func TestAKindHasItsPlaces(t *testing.T) {
	st := storetest.Open(t)
	ctx := within(t)
	first := locked(t, st, dblock.Projector)
	if _, err := dblock.Open(ctx, st.Pool(), dblock.Projector, 0); !errors.Is(err, dblock.ErrNoPlace) {
		t.Fatalf("a second at once: %v, want no place", err)
	}
	if _, err := dblock.Open(ctx, st.Pool(), dblock.Projector, 100*time.Millisecond); !errors.Is(err, dblock.ErrNoPlace) {
		t.Fatalf("a second after its wait: %v, want no place", err)
	}
	ended, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := dblock.Open(ended, st.Pool(), dblock.Projector, dblock.Forever); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second whose context ends: %v", err)
	}
	// another kind's places are its own
	other, err := dblock.Open(ctx, st.Pool(), dblock.Verifier, 0)
	if err != nil {
		t.Fatal(err)
	}
	other.Close()

	next := make(chan error, 1)
	go func() {
		c, err := dblock.Open(ctx, st.Pool(), dblock.Projector, dblock.Forever)
		if err == nil {
			c.Close()
		}
		next <- err
	}()
	select {
	case err := <-next:
		t.Fatalf("a second did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	first.Close()
	select {
	case err := <-next:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a second waits on after the place was given up")
	}
}

// Wait returns once every connection of the pool's locks is closed, as the
// service waits before it closes its pool.
func TestWaitIsUntilEveryLockIsLetGo(t *testing.T) {
	st := storetest.Open(t)
	c := locked(t, st, dblock.Check)
	done := make(chan struct{})
	go func() {
		dblock.Wait(st.Pool())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Wait returned while a lock is held")
	case <-time.After(200 * time.Millisecond):
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Wait does not return once the lock is let go")
	}
}

// What the package comment, AGENTS.md and the service's connection budget say.
func TestTheMostThereAre(t *testing.T) {
	if n := dblock.Most(); n != 12 {
		t.Errorf("one process opens %d connections of this package at most, documented are 12", n)
	}
}
