package facts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// bus stands in for the event bus. It notes what reaches it, "title step", with
// the eventId of each, and answers what fail says.
type bus struct {
	mu   sync.Mutex
	off  bool
	got  []string
	ids  []string
	on   map[string]int // messages taken, by topic
	fail func(topic, key, step string) error
	// lost takes the messages and answers that it did not.
	lost bool
}

func (b *bus) Enabled() bool { return !b.off }

func (b *bus) Write(_ context.Context, topic string, records []events.Record) []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	errs := make([]error, len(records))
	for i, r := range records {
		var m struct{ EventID, Step string }
		raw, err := json.Marshal(r.Value)
		if err == nil {
			err = json.Unmarshal(raw, &m)
		}
		if err == nil && b.fail != nil {
			err = b.fail(topic, r.Key, m.Step)
		}
		if err != nil {
			errs[i] = err
			continue
		}
		b.got = append(b.got, r.Key+" "+m.Step)
		b.ids = append(b.ids, m.EventID)
		if b.on == nil {
			b.on = map[string]int{}
		}
		b.on[topic]++
		if b.lost {
			errs[i] = errors.New("write: the answer was lost")
		}
	}
	return errs
}

func (b *bus) taken() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.got)
}

func (b *bus) eventIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ids)
}

func catalog(t *testing.T, items ...string) *store.Store {
	t.Helper()
	st := storetest.Open(t)
	for _, id := range items {
		storetest.AddItem(t, st, id, "movie", "Film "+id, "")
	}
	if err := st.SetFactBus(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	return st
}

// ends has the steps of each item end done, one after the other.
func ends(t *testing.T, st *store.Store, item string, steps ...string) {
	t.Helper()
	for _, step := range steps {
		if err := processing.New(st.Pool()).Upsert(context.Background(), item, step, processing.StatusDone, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func waiting_(t *testing.T, st *store.Store) int {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM `+tbl)
}

// quick is a sender that waits hardly at all.
func quick(st *store.Store, pub Publisher) *Sender {
	s := NewSender(st, pub)
	s.idle, s.again, s.standBy, s.dropEvery = 5*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond
	return s
}

// run has s send until the function it answers is called, which returns once
// the sender has.
func run(s *Sender) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// until waits for what to be so.
func until(t *testing.T, what string, so func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !so(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within 20s: %s", what)
		}
	}
}

// logged is what the service logs while the test runs.
type logged struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logged) count(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), part)
}

func capture(t *testing.T) *logged {
	l := &logged{}
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return l
}

// terminateSender ends the database connection that holds the sender's lock of
// st, as a database that restarts does.
func terminateSender(t *testing.T, st *store.Store) {
	t.Helper()
	n := storetest.Count(t, st, `SELECT count(pg_terminate_backend(pid)) FROM pg_locks WHERE locktype = 'advisory' AND granted
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND ((classid::bigint << 32) | objid::bigint) = `+lockKey+`::bigint`)
	if n != 1 {
		t.Fatalf("%d connections hold the sender's lock, want one", n)
	}
}

// Two instances on one database: one sends, in the order the facts were
// written; when it stops, or its connection to the database ends, facts are
// still sent, each once.
func TestOneInstanceSendsAtATime(t *testing.T) {
	st := catalog(t, "m1", "m2")
	other := storetest.OneConn(t, st)
	a, b := &bus{}, &bus{}
	stopA := run(quick(st, a))
	defer stopA()
	ends(t, st, "m1", "transcode", "package")
	until(t, "the first instance sends", func() bool { return len(a.taken()) == 2 })
	stopB := run(quick(other, b))
	defer stopB()

	ends(t, st, "m2", "transcode", "subtitle", "package")
	ends(t, st, "m1", "subtitle")
	until(t, "all are sent", func() bool { return waiting_(t, st) == 0 })
	want := []string{"m1 transcode", "m1 package", "m2 transcode", "m2 subtitle", "m2 package", "m1 subtitle"}
	if got := a.taken(); !slices.Equal(got, want) || len(b.taken()) != 0 {
		t.Errorf("the holder of the lock sent %q and the other %q; want %q and nothing", got, b.taken(), want)
	}

	terminateSender(t, st)
	ends(t, st, "m2", "tmdb")
	until(t, "the facts are sent after the holder's connection ended", func() bool { return waiting_(t, st) == 0 })
	if got := len(a.taken()) + len(b.taken()); got != len(want)+1 {
		t.Errorf("%d messages, want %d: each fact once", got, len(want)+1)
	}

	stopA()
	ends(t, st, "m2", "chapter")
	until(t, "the other instance sends once the first stopped", func() bool { return waiting_(t, st) == 0 })
	if got := b.taken(); len(got) == 0 || got[len(got)-1] != "m2 chapter" {
		t.Errorf("the instance left sent %q, want the last fact", got)
	}
}

// While the bus is away the facts wait, said in the log once, and they go in
// their order when it is back. A write whose answer is lost is made again, with
// the same eventId.
func TestTheFactsWaitForTheBus(t *testing.T) {
	st := catalog(t, "m1")
	out := capture(t)
	away := true
	b := &bus{}
	b.fail = func(_, _, _ string) error {
		if away {
			return errors.New("dial: connection refused")
		}
		return nil
	}
	s := quick(st, b)
	s.again = 0
	ctx := context.Background()
	ends(t, st, "m1", "transcode", "package")
	for range 20 {
		if _, err := s.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := waiting_(t, st); n != 2 || len(b.taken()) != 0 {
		t.Fatalf("with the bus away %d facts wait and %d went, want 2 and none", n, len(b.taken()))
	}
	if n := out.count("cannot be written"); n != 1 {
		t.Errorf("20 failed writes are said %d times, want once in ten minutes", n)
	}
	away, b.lost = false, true
	if _, err := s.Pass(ctx); err != nil || waiting_(t, st) != 2 {
		t.Fatalf("a write whose answer is lost: %v, %d facts wait, want 2", err, waiting_(t, st))
	}
	b.lost = false
	if _, err := s.Pass(ctx); err != nil || waiting_(t, st) != 0 {
		t.Fatalf("the write made again: %v, %d facts wait", err, waiting_(t, st))
	}
	want := []string{"m1 transcode", "m1 package", "m1 transcode", "m1 package"}
	if got := b.taken(); !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
	if ids := b.eventIDs(); len(ids) != 4 || ids[0] == ids[1] || ids[0] != ids[2] || ids[1] != ids[3] {
		t.Errorf("the eventIds %q: want each fact its own, the same when sent again", ids)
	}
}

// A topic that cannot be written holds its own facts alone, and a fact behind
// a failed one of its title stays with it.
func TestATopicThatIsMissingHoldsItsOwnFacts(t *testing.T) {
	st := catalog(t, "m1", "m2")
	before := topics
	t.Cleanup(func() { topics = before })
	topics = append(slices.Clone(topics), struct {
		name  string
		topic func() string
	}{"test.other", func() string { return "test.other" }})
	missing := true
	b := &bus{}
	b.fail = func(topic, _, _ string) error {
		if missing && topic == events.TopicStepEnded {
			return errors.New("kafka: unknown topic or partition")
		}
		return nil
	}
	s := quick(st, b)
	s.again = 0
	ctx := context.Background()
	ends(t, st, "m1", "transcode")
	storetest.Exec(t, st, `INSERT INTO `+tbl+` (topic, itemid, eventid, occurredat, data)
		VALUES ('test.other', 'm2', 'other-1', now(), '{"step": "transcode", "status": "done"}')`)
	if _, err := s.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.taken(); !slices.Equal(got, []string{"m2 transcode"}) || waiting_(t, st) != 1 {
		t.Errorf("sent %q with %d left, want the other topic's fact and the step's waiting", got, waiting_(t, st))
	}

	// of one title's facts the second fails: the third waits with it
	missing = false
	if _, err := s.Pass(ctx); err != nil || waiting_(t, st) != 0 {
		t.Fatal(err, waiting_(t, st))
	}
	ends(t, st, "m1", "subtitle", "package", "chapter")
	ends(t, st, "m2", "package")
	b.fail = func(_, key, step string) error {
		if key == "m1" && step == "package" {
			return errors.New("kafka: request timed out")
		}
		return nil
	}
	if _, err := s.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := st.Pool().Query(ctx, `SELECT itemid || ' ' || (data->>'step') FROM `+tbl+` ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		left = append(left, l)
	}
	if want := []string{"m1 package", "m1 chapter"}; !slices.Equal(left, want) {
		t.Errorf("waiting: %q, want %q", left, want)
	}
}

// A sender that ends between the write and the removal leaves the facts, and
// they are sent again with the same eventId.
func TestAFactIsRemovedOnlyOnceTheBusHasIt(t *testing.T) {
	st := catalog(t, "m1")
	b := &bus{}
	s := quick(st, b)
	s.remove = func() error { return errors.New("the process ends here") }
	ends(t, st, "m1", "transcode")
	if _, err := s.Pass(context.Background()); err == nil || waiting_(t, st) != 1 || len(b.taken()) != 1 {
		t.Fatalf("ended between send and removal: %v, %d wait, %d sent", err, waiting_(t, st), len(b.taken()))
	}
	if _, err := quick(st, b).Pass(context.Background()); err != nil || waiting_(t, st) != 0 {
		t.Fatal(err, waiting_(t, st))
	}
	if ids := b.eventIDs(); len(ids) != 2 || ids[0] != ids[1] || ids[0] == "" {
		t.Errorf("the eventIds %q, want the same twice", ids)
	}
}

// Two catalogs of one database, each a schema of its own, send each their own
// facts: the sender's lock is its catalog's.
func TestEachCatalogOfADatabaseSendsItsOwn(t *testing.T) {
	one, two := catalog(t, "m1"), catalog(t, "m2")
	a, b := &bus{}, &bus{}
	defer run(quick(one, a))()
	defer run(quick(two, b))()
	ends(t, one, "m1", "transcode")
	ends(t, two, "m2", "package")
	until(t, "each catalog's fact is sent", func() bool { return waiting_(t, one) == 0 && waiting_(t, two) == 0 })
	if got, other := a.taken(), b.taken(); !slices.Equal(got, []string{"m1 transcode"}) || !slices.Equal(other, []string{"m2 package"}) {
		t.Errorf("sent %q and %q, want each catalog's own", got, other)
	}
}

// A sender whose lock is gone writes nothing: another instance may hold it by
// now.
func TestASenderThatLostItsLockWritesNothing(t *testing.T) {
	st := catalog(t, "m1")
	ctx := context.Background()
	conn, err := dblock.Open(ctx, st.Pool(), dblock.Facts, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(`+lockKey+`)`); err != nil {
		t.Fatal(err)
	}
	under := dblock.Under(ctx, conn)
	b := &bus{}
	s := quick(st, b)
	ends(t, st, "m1", "transcode")
	if _, err := s.Pass(under); err != nil || len(b.taken()) != 1 {
		t.Fatalf("under its lock: %v, %d sent", err, len(b.taken()))
	}
	ends(t, st, "m1", "package")
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pass(under); !errors.Is(err, dblock.ErrLost) || len(b.taken()) != 1 || waiting_(t, st) != 1 {
		t.Errorf("without its lock: %v, %d sent in all, %d wait; want the lock said lost and the fact waiting",
			err, len(b.taken()), waiting_(t, st))
	}
}

// The service stops once the bus has a batch: its facts are removed all the
// same, and are not sent again at the next start.
func TestAStopAfterTheWriteStillRemovesTheFacts(t *testing.T) {
	st := catalog(t, "m1")
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	b := &bus{}
	s := quick(st, b)
	s.remove = func() error { stop(); return nil }
	ends(t, st, "m1", "transcode")
	if _, err := s.Pass(ctx); err != nil || waiting_(t, st) != 0 || len(b.taken()) != 1 {
		t.Errorf("stopped between the write and the removal: %v, %d wait, %d sent", err, waiting_(t, st), len(b.taken()))
	}
}

// silent is a bus that takes a write and answers only when the write is given
// up.
type silent struct{}

func (silent) Enabled() bool { return true }

func (silent) Write(ctx context.Context, _ string, records []events.Record) []error {
	<-ctx.Done()
	errs := make([]error, len(records))
	for i := range errs {
		errs[i] = ctx.Err()
	}
	return errs
}

// A write has an end: a bus that answers nothing holds the sender up for so
// long and no longer, longer than the producer waits for the broker.
func TestAWriteThatIsNeverAnsweredIsGivenUp(t *testing.T) {
	st := catalog(t, "m1")
	s := quick(st, silent{})
	if s.writeWithin <= events.FactWriteTimeout {
		t.Errorf("a write is given %s, the producer %s for the broker's answer: the sender would give up first",
			s.writeWithin, events.FactWriteTimeout)
	}
	s.writeWithin = 100 * time.Millisecond
	ends(t, st, "m1", "transcode")
	passed := make(chan error, 1)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		_, err := s.Pass(ctx)
		passed <- err
	}()
	select {
	case err := <-passed:
		if err != nil || waiting_(t, st) != 1 {
			t.Errorf("a write given up: %v, %d facts wait, want the one", err, waiting_(t, st))
		}
	case <-time.After(20 * time.Second):
		stop()
		<-passed
		t.Error("a write nothing answers was never given up")
	}
}

// A topic that failed is left alone for a while, not written again at once.
func TestATopicThatFailedRests(t *testing.T) {
	st := catalog(t, "m1")
	writes := 0
	b := &bus{fail: func(_, _, _ string) error { writes++; return errors.New("kafka: request timed out") }}
	s := quick(st, b)
	s.again = time.Hour
	ends(t, st, "m1", "transcode")
	for range 5 {
		if _, err := s.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Errorf("%d writes in five passes of a topic that rests for an hour, want one", writes)
	}
}

// A fact waits seven days for the bus, then it is dropped, and the log says how
// many were. Without a bus none is written, and the ones that wait from a time
// with one are still dropped.
func TestAFactIsKeptSevenDaysAtMost(t *testing.T) {
	st := catalog(t, "m1")
	out := capture(t)
	ends(t, st, "m1", "transcode", "package", "subtitle")
	storetest.Exec(t, st, `UPDATE `+tbl+` SET occurredat = now() - interval '7 days 1 minute' WHERE data->>'step' <> 'subtitle'`)
	storetest.Exec(t, st, `UPDATE `+tbl+` SET occurredat = now() - interval '6 days 23 hours' WHERE data->>'step' = 'subtitle'`)

	off := &bus{off: true}
	if err := st.SetFactBus(context.Background(), off.Enabled()); err != nil {
		t.Fatal(err)
	}
	stop := run(quick(st, off))
	until(t, "the old facts are dropped", func() bool { return waiting_(t, st) == 1 })
	time.Sleep(100 * time.Millisecond) // more drops, which find nothing
	ends(t, st, "m1", "chapter", "tmdb")
	stop()
	if n := waiting_(t, st); n != 1 || len(off.taken()) != 0 {
		t.Errorf("without a bus %d facts wait and %d went, want the one young fact and none", n, len(off.taken()))
	}
	if n := out.count("catalog facts: dropped 2 facts that waited more than 7 days for the bus"); n != 1 {
		t.Errorf("the drop is said %d times with its count, want once; the log:\n%s", n, fmt.Sprint(out.buf.String()))
	}
}
