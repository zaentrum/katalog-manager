package storetest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// Queries are the statements a counted Store sent, in turn.
type Queries struct {
	mu   sync.Mutex
	sent []string
}

// TraceQueryStart notes a statement (pgx.QueryTracer).
func (q *Queries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.sent = append(q.sent, data.SQL)
	return ctx
}

// TraceQueryEnd does nothing (pgx.QueryTracer).
func (q *Queries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Take are the statements sent since the last Take.
func (q *Queries) Take() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	sent := q.sent
	q.sent = nil
	return sent
}

// Counted is a second Store on the schema of st that notes every statement it
// sends.
func Counted(t testing.TB, st *store.Store) (*store.Store, *Queries) {
	t.Helper()
	q := &Queries{}
	counted, err := store.New(context.Background(), st.Pool().Config().ConnString(), "", "",
		func(c *pgxpool.Config) { c.ConnConfig.Tracer = q })
	if err != nil {
		t.Fatalf("open a counted store: %v", err)
	}
	t.Cleanup(counted.Close)
	return counted, q
}
