package facts

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// slow is a bus whose write to one topic is answered only once it is let go,
// or given up.
type slow struct {
	bus
	topic   string
	letGo   chan struct{}
	mu      sync.Mutex
	writing map[string]int // the writes a topic has under way
	most    int            // the most one topic had
	lingers time.Duration  // how long a write given up takes to end
}

func (b *slow) Write(ctx context.Context, topic string, records []events.Record) []error {
	b.mu.Lock()
	b.writing[topic]++
	b.most = max(b.most, b.writing[topic])
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.writing[topic]--
		b.mu.Unlock()
	}()
	if topic == b.topic {
		select {
		case <-b.letGo:
		case <-ctx.Done():
			time.Sleep(b.lingers)
			errs := make([]error, len(records))
			for i := range errs {
				errs[i] = ctx.Err()
			}
			return errs
		}
	}
	return b.bus.Write(ctx, topic, records)
}

func (b *slow) underWay() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, w := range b.writing {
		n += w
	}
	return n
}

// While a write of one topic is not answered, the other topics' facts go, those
// written meanwhile too, and the slow one has one write under way. A sender that
// stops gives that write up before it lets its lock go.
func TestASlowTopicHoldsUpNoOther(t *testing.T) {
	st := catalog(t, "m1", "m2")
	b := &slow{topic: events.TopicStepEnded, letGo: make(chan struct{}), writing: map[string]int{}}
	stop := run(quick(st, b))
	defer func() { stop() }() // also where it fails with a write under way
	ends(t, st, "m1", "transcode")
	until(t, "the step's fact is on its way", func() bool { return b.underWay() == 1 })
	for n := range 3 {
		checked(t, st, "m1", "m2")
		until(t, "the checks are sent beside it", func() bool { return left(t, st) == 1 })
		if got := len(b.taken()); got != 2*(n+1) {
			t.Fatalf("%d facts taken in round %d", got, n)
		}
	}
	ends(t, st, "m1", "package")
	time.Sleep(50 * time.Millisecond) // several looks
	close(b.letGo)
	until(t, "the steps' facts are sent", func() bool { return left(t, st) == 0 })
	var steps []string
	for _, g := range b.taken() {
		if g != "m1 " && g != "m2 " {
			steps = append(steps, g)
		}
	}
	if !slices.Equal(steps, []string{"m1 transcode", "m1 package"}) || b.most != 1 {
		t.Errorf("the steps' facts %q, with %d writes of one topic at a time", steps, b.most)
	}
	stop()

	b.letGo, b.lingers = make(chan struct{}), 200*time.Millisecond
	stop = run(quick(st, b))
	ends(t, st, "m1", "subtitle")
	until(t, "a write is under way", func() bool { return b.underWay() == 1 })
	stop()
	if n := b.underWay(); n != 0 {
		t.Errorf("%d writes go on after the sender stopped", n)
	}
	if n := left(t, st); n != 1 {
		t.Errorf("%d facts wait after the write was given up, want the one", n)
	}
}

// An idle sender asks one question at a time for all topics together, once in
// its wait, and asks no topic for facts it has none of.
func TestAnIdleSenderAsksOnceForAllTopics(t *testing.T) {
	st := catalog(t, "m1")
	counted, sent := storetest.Counted(t, st)
	b := &bus{}
	s := quick(counted, b)
	if NewSender(st, b).idle != time.Second {
		t.Errorf("an idle sender looks every %s, want every second", NewSender(st, b).idle)
	}
	s.idle, s.dropEvery = 200*time.Millisecond, time.Hour
	stop := run(s)
	time.Sleep(1100 * time.Millisecond)
	stop()
	looks, reads := 0, 0
	for _, sql := range sent.Take() {
		switch {
		case strings.Contains(sql, "unnest"):
			looks++
		case strings.Contains(sql, "FROM "+tbl):
			reads++
		}
	}
	// the drop at the start is the one other word of the table
	if looks < 2 || looks > 7 || reads > 1 {
		t.Errorf("%d looks and %d reads of a table without facts in 1.1 s, want about five looks and the first drop", looks, reads)
	}
	checked(t, st, "m1")
	sent.Take()
	if _, err := s.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	reads = 0
	for _, sql := range sent.Take() {
		if strings.Contains(sql, "ORDER BY id LIMIT") {
			reads++
		}
	}
	if reads != 1 || b.on[events.TopicVersionVerified] != 1 {
		t.Errorf("%d topics read for one with facts; sent %v", reads, b.on)
	}
}

// Every fact says when with six digits of the second, a whole second too, in
// UTC.
func TestEveryFactSaysWhenWithSixDigits(t *testing.T) {
	east := time.FixedZone("east", 3600)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2027, 1, 5, 12, 30, 0, 123456000, east), "2027-01-05T11:30:00.123456Z"},
		{time.Date(2027, 1, 5, 11, 30, 0, 0, time.UTC), "2027-01-05T11:30:00.000000Z"},
		{time.Date(2027, 1, 5, 11, 30, 0, 500000000, time.UTC), "2027-01-05T11:30:00.500000Z"},
	} {
		for _, of := range topics {
			w := waiting{occurredAt: c.at}
			raw, err := json.Marshal(of.message(w, w.head(events.Identity{})))
			if err != nil || !strings.Contains(string(raw), `"occurredAt":"`+c.want+`"`) {
				t.Errorf("%s at %s: %s, %v; want %s", of.name, c.at, raw, err, c.want)
			}
		}
	}
}

// A scan's fact, which is of no title, goes by the scan's id.
func TestAScansFactGoesByTheScan(t *testing.T) {
	st := catalog(t)
	b := &bus{}
	storetest.Exec(t, st, `SELECT fact_write('catalog.scan.finished', NULL, NULL, '{"scanId": "scan-1", "outcome": "done"}')`)
	if _, err := quick(st, b).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.taken(); !slices.Equal(got, []string{"scan-1 "}) {
		t.Errorf("sent %q, want the scan's by its id", got)
	}
}

// More facts of a topic than a batch takes go one batch after the other,
// without a wait between them.
func TestABatchAfterAnotherDoesNotWait(t *testing.T) {
	st := catalog(t, "m1")
	b := &bus{}
	s := quick(st, b)
	s.idle = time.Hour
	storetest.Exec(t, st, `SELECT fact_write('catalog.version.verified', 'm1', NULL, '{"outcome": "whole", "versionId": "v"}')
		FROM generate_series(1, $1)`, 2*batch+1)
	defer run(s)()
	until(t, "three batches are sent", func() bool { return left(t, st) == 0 })
	if n := b.on[events.TopicVersionVerified]; n != 2*batch+1 {
		t.Errorf("%d facts sent, want %d", n, 2*batch+1)
	}
}
