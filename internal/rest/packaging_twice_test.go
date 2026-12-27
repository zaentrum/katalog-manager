package rest

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A version handed over twice at once is taken once, and the second, which
// finds it taken once it has the title's lock, is answered as the first: in its
// own transaction, which asks nothing past itself (katalog-manager#132).
func TestAVersionHandedOverTwiceAtOnceIsAnsweredTheSame(t *testing.T) {
	f := newV2Film(t)
	body := f.payload(filmVersion, filmPackage, f.version(t, filmVersion, filmPackage))
	ctx := context.Background()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := library.LockItem(ctx, tx, filmItem); err != nil {
		t.Fatal(err)
	}
	answers := make(chan string, 2)
	for range 2 {
		go func() {
			code, answer := f.complete(t, body)
			answers <- fmt.Sprint(code, answer)
		}()
	}
	// both have read the version as being built, and wait for the title
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the two hand-overs never wait for the title")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var got [2]string
	for i := range got {
		select {
		case got[i] = <-answers:
		case <-time.After(30 * time.Second):
			t.Fatal("a hand-over is not answered")
		}
	}
	if want := fmt.Sprint(http.StatusOK); got[0] != got[1] || got[0][:len(want)] != want {
		t.Errorf("the two answers:\n%s\n%s", got[0], got[1])
	}
}
