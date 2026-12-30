package tmdb

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// txTimes measures how long the transactions of a pool last in which a title's
// match is counted: how long an identify holds the title.
type txTimes struct {
	mu      sync.Mutex
	began   map[*pgx.Conn]time.Time
	counted map[*pgx.Conn]bool
	all     []time.Duration
}

func (x *txTimes) TraceQueryStart(ctx context.Context, c *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	x.mu.Lock()
	defer x.mu.Unlock()
	switch sql := strings.ToLower(strings.TrimSpace(q.SQL)); {
	case strings.HasPrefix(sql, "begin"):
		x.began[c], x.counted[c] = time.Now(), false
	case strings.HasPrefix(sql, "set constraints"):
		x.counted[c] = true
	case sql == "commit":
		return context.WithValue(ctx, x, true)
	}
	return ctx
}

func (x *txTimes) TraceQueryEnd(ctx context.Context, c *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(x) == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.counted[c] {
		x.all = append(x.all, time.Since(x.began[c]))
	}
}

func (x *txTimes) said() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	slices.Sort(x.all)
	if len(x.all) == 0 {
		return "none"
	}
	at := func(p int) time.Duration { return x.all[(len(x.all)-1)*p/100].Round(10 * time.Microsecond) }
	return fmt.Sprintf("%d, half within %v, 99 of 100 within %v, the longest %v", len(x.all), at(50), at(99), at(100))
}

// How long a movie's identify takes and holds the title, and what the first
// matches of a whole library cost beside those written part by part. The
// reference database answers at once here. KM_SPEED=1 runs it.
func TestKC49Speed(t *testing.T) {
	if os.Getenv("KM_SPEED") == "" {
		t.Skip("KM_SPEED is not set")
	}
	ctx := context.Background()
	w := newWholeWorld(t)
	held := &txTimes{began: map[*pgx.Conn]time.Time{}, counted: map[*pgx.Conn]bool{}}
	s := w.service(t, w.beside(t, held))
	id := w.title(t)
	var took []time.Duration
	s.runBehind = func(func()) {}
	for n := range 400 {
		film := []int64{newFilm, oldFilm}[n%2]
		began := time.Now()
		if _, _, err := s.IdentifyOne(ctx, id, "", &film); err != nil {
			t.Fatal(err)
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	t.Logf("a movie's identify answers after %v (half), %v (the longest); its transactions: %s",
		took[len(took)/2].Round(10*time.Microsecond), took[len(took)-1].Round(10*time.Microsecond), held.said())

	titles := times(t, "KATALOG_TEST_TITLES", 20_000)
	for _, whole := range []bool{false, true} {
		w := newWholeWorld(t)
		// In no series of films: one of 20,000 films there is not.
		w.f.details("movie/9202", map[string]any{"overview": "Newmark words", "release_date": "2012-03-01", "belongs_to_collection": nil})
		storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_items (id, createdat, modifiedat, type, title, sorttitle, namedby)
			SELECT 'c4920000-0000-4000-8000-' || lpad(n::text, 12, '0'), now(), now(), 'movie', 'Newmark Harbour', 'newmark harbour', 'file'
			FROM generate_series(1, $1::int) n`, titles)
		var next atomic.Int64
		var wg sync.WaitGroup
		began := time.Now()
		for range 8 {
			wg.Add(1)
			s := w.service(t, w.beside(t, nil))
			if !whole {
				s.whole = nil
			}
			go func() {
				defer wg.Done()
				for n := next.Add(1); n <= int64(titles); n = next.Add(1) {
					if status, msg, err := s.EnrichOne(ctx, fmt.Sprintf("c4920000-0000-4000-8000-%012d", n)); err != nil || status != statusDone {
						t.Errorf("%s %s %v", status, msg, err)
						return
					}
				}
			}()
		}
		wg.Wait()
		all := time.Since(began)
		t.Logf("the first matches of %d movies, whole %v: %v, %v a title of one server; %d facts wait, %s", titles, whole, all.Round(time.Second),
			(all * 8 / time.Duration(titles)).Round(10*time.Microsecond), storetest.Count(t, w.st, `SELECT count(*) FROM com_nalet_katalog_facts`),
			columnOf(t, w.st, `SELECT pg_size_pretty(pg_total_relation_size('com_nalet_katalog_facts'))`))
	}
}
