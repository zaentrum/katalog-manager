package store_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// jitSeen notes, for each statement about to be sent, what jit is on its
// connection, which the database is asked then (pgx.QueryTracer).
type jitSeen struct {
	mu   sync.Mutex
	sent []struct{ sql, jit string }
}

func (j *jitSeen) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// The connection below the driver, which no tracer sees.
	jit := "?"
	if res, err := conn.PgConn().Exec(ctx, "SHOW jit").ReadAll(); err == nil && len(res) == 1 && len(res[0].Rows) == 1 {
		jit = string(res[0].Rows[0][0])
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.sent = append(j.sent, struct{ sql, jit string }{data.SQL, jit})
	return ctx
}

func (j *jitSeen) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// of is what jit was as each statement holding one of the marks was sent, since
// the last of.
func (j *jitSeen) of(marks ...string) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []string
	for _, s := range j.sent {
		for _, m := range marks {
			if strings.Contains(s.sql, m) {
				out = append(out, s.jit)
				break
			}
		}
	}
	j.sent = nil
	return out
}

// oneConnection is a second Store on the schema of st with one connection, on
// which JIT is on.
func oneConnection(t *testing.T, st *store.Store, seen *jitSeen) *store.Store {
	t.Helper()
	one, err := store.New(context.Background(), st.Pool().Config().ConnString(), "", "", func(c *pgxpool.Config) {
		c.MaxConns = 1
		c.ConnConfig.RuntimeParams["jit"] = "on"
		if seen != nil {
			c.ConnConfig.Tracer = seen
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	return one
}

func jitOf(t *testing.T, row pgx.Row) string {
	t.Helper()
	var jit string
	if err := row.Scan(&jit); err != nil {
		t.Fatal(err)
	}
	return jit
}

// K.C33: the list's statements of a view, the count, the page and the CSV, are
// run with JIT off, and the connection has it again for whoever takes it next.
func TestK_C33_AViewIsReadWithJITOffAndTheConnectionHasItAgain(t *testing.T) {
	st := openTitles(t)
	storetest.Shelf(t, st)
	ctx := context.Background()
	seen := &jitSeen{}
	one := oneConnection(t, st, seen)
	after := func(what string) {
		t.Helper()
		if jit := jitOf(t, one.Pool().QueryRow(ctx, "SHOW jit")); jit != "on" {
			t.Errorf("after %s: jit is %s", what, jit)
		}
		seen.of()
	}
	// The count, the page's statement and the CSV's.
	const count, pageMark, csv = "SELECT count(*) FROM com_nalet_katalog_items i", "to_json(p.k)",
		"com_nalet_katalog_items mg"
	off := func(what string, got []string, statements int) {
		t.Helper()
		if len(got) != statements || strings.Join(got, "") != strings.Repeat("off", statements) {
			t.Errorf("%s: jit %v as its statements were sent, want off for %d", what, got, statements)
		}
	}
	for _, view := range []string{store.ViewMovies, store.ViewSeries, store.ViewOther} {
		f := store.TitleFilter{View: view}
		first := page(t, one, f, store.TitleOrder{}, 1, "")
		// The first page of the series counts in its own statement.
		statements := 2
		if view == store.ViewSeries {
			statements = 1
		}
		off(view+", a page", seen.of(count, pageMark), statements)
		after(view + ", a page")
		if first.NextCursor == nil {
			t.Fatalf("%s: one page", view)
		}
		page(t, one, f, store.TitleOrder{}, 1, *first.NextCursor)
		off(view+", the next page", seen.of(count, pageMark), 2)
		after(view + ", the next page")
		if err := one.EachTitle(ctx, f, store.TitleOrder{}, func() {},
			func(store.TitleRecord) error { return nil }); err != nil {
			t.Fatal(err)
		}
		off(view+", the CSV", seen.of(csv), 1)
		after(view + ", the CSV")
	}
}

// K.C33: JIT is off until the transaction ends, however it ends: one that is
// committed leaves the connection as it was too.
func TestK_C33_JITIsOffForItsTransactionAlone(t *testing.T) {
	st := openTitles(t)
	ctx := context.Background()
	one := oneConnection(t, st, nil)
	tx, err := one.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.NoJIT(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if jit := jitOf(t, tx.QueryRow(ctx, "SHOW jit")); jit != "off" {
		t.Errorf("in the transaction: jit is %s", jit)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if jit := jitOf(t, one.Pool().QueryRow(ctx, "SHOW jit")); jit != "on" {
		t.Errorf("after the commit: jit is %s", jit)
	}
}
