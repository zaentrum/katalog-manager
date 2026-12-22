package enrichgate

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kafka "github.com/segmentio/kafka-go"

	"github.com/zaentrum/katalog-manager/internal/events"
)

func init() { Every = time.Millisecond }

// bus stands in for one partition and its group: a reader of it starts at the
// group's committed offset, as the next consumer of a group does.
type bus struct {
	mu        sync.Mutex
	items     []string
	committed int // the offset the group reads next
	readers   int // the readers running
	most      int // the most at a time
}

func (b *bus) add(item string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items = append(b.items, item)
}

func (b *bus) state() (committed, readers, most int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.committed, b.readers, b.most
}

type reader struct {
	b    *bus
	next int
}

func (r *reader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	for {
		r.b.mu.Lock()
		if r.next < len(r.b.items) {
			m := kafka.Message{Offset: int64(r.next), Value: []byte(`{"itemId":"` + r.b.items[r.next] + `"}`)}
			r.next++
			r.b.mu.Unlock()
			return m, nil
		}
		r.b.mu.Unlock()
		select {
		case <-ctx.Done():
			return kafka.Message{}, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

func (r *reader) CommitMessages(_ context.Context, msgs ...kafka.Message) error {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	for _, m := range msgs {
		r.b.committed = int(m.Offset) + 1
	}
	return nil
}

// consume is a consumer of b, as events.Consume is one of a broker.
func (b *bus) consume(h events.Handler) func(context.Context) {
	return func(ctx context.Context) {
		b.mu.Lock()
		r := &reader{b: b, next: b.committed}
		b.readers++
		b.most = max(b.most, b.readers)
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			b.readers--
			b.mu.Unlock()
		}()
		events.ConsumeOn(ctx, r, "g", h)
	}
}

// key is a key that comes and goes, and whose lookup can fail.
type key struct {
	mu     sync.Mutex
	there  bool
	broken error // what a look answers instead, when set
}

func (k *key) set(there bool) { k.mu.Lock(); defer k.mu.Unlock(); k.there = there }
func (k *key) fail(err error) { k.mu.Lock(); defer k.mu.Unlock(); k.broken = err }
func (k *key) has(context.Context) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.broken != nil {
		return false, k.broken
	}
	return k.there, nil
}

// logged collects what the log says.
type logged struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logged) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

func capture(t *testing.T) *logged {
	l := &logged{}
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return l
}

// eventually waits for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
		<-time.After(time.Millisecond)
	}
}

// a while is many looks for the key.
func aWhile() { <-time.After(30 * time.Millisecond) }

const why = "new titles wait to be enriched"

// start runs the gate over b and returns what it enriched and how to end it.
func start(t *testing.T, b *bus, k *key, during func(ctx context.Context, item string)) (enriched func() string, end func()) {
	var mu sync.Mutex
	var seen []string
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	h := held(k.has, func(ctx context.Context, _ string, ev events.ItemEvent) error {
		if during != nil {
			during(ctx, ev.ItemID)
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, ev.ItemID)
		return nil
	})
	go func() {
		defer close(stopped)
		run(ctx, k.has, b.consume(h))
	}()
	end = func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("the gate did not end with its context")
		}
	}
	t.Cleanup(end)
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(seen, " ")
	}, end
}

// While there is no key nothing is read, and the log says once why; the titles
// discovered until then are enriched once there is one.
func TestTitlesWaitOnTheBusUntilThereIsAKey(t *testing.T) {
	out := capture(t)
	b, k := &bus{items: []string{"a", "b"}}, &key{}
	enriched, end := start(t, b, k, nil)
	eventually(t, "the log says why", func() bool { return out.count(why) > 0 })
	aWhile()
	if c, r, _ := b.state(); enriched() != "" || c != 0 || r != 0 || out.count(why) != 1 {
		t.Fatalf("without a key: enriched %q, committed %d, %d readers, said why %d times", enriched(), c, r, out.count(why))
	}
	k.set(true)
	eventually(t, "both enriched", func() bool { c, _, _ := b.state(); return enriched() == "a b" && c == 2 })
	aWhile()
	if _, r, most := b.state(); r != 1 || most != 1 {
		t.Errorf("%d readers, %d at most, want one", r, most)
	}
	end()
	if _, r, _ := b.state(); r != 0 {
		t.Errorf("%d readers after the end", r)
	}
}

// A key that goes stops the consumer, and what is discovered then waits for
// the next; the log says why again.
func TestAKeyThatGoesLosesNoEvent(t *testing.T) {
	out := capture(t)
	b, k := &bus{items: []string{"a"}}, &key{there: true}
	enriched, _ := start(t, b, k, nil)
	eventually(t, "a enriched", func() bool { c, _, _ := b.state(); return c == 1 })
	if n := out.count(why); n != 0 {
		t.Fatalf("said why %d times with a key", n)
	}
	k.set(false)
	eventually(t, "the consumer stopped", func() bool { _, r, _ := b.state(); return r == 0 })
	b.add("b")
	aWhile()
	if c, r, _ := b.state(); enriched() != "a" || c != 1 || r != 0 || out.count(why) != 1 {
		t.Fatalf("the key gone: enriched %q, committed %d, %d readers, said why %d times", enriched(), c, r, out.count(why))
	}
	k.set(true)
	eventually(t, "b enriched", func() bool { c, _, _ := b.state(); return enriched() == "a b" && c == 2 })
}

// An event in hand while the key goes is not committed, and is enriched again
// once there is a key.
func TestTheEventInHandWhenTheKeyGoesIsReadAgain(t *testing.T) {
	capture(t)
	b, k := &bus{items: []string{"a", "b"}}, &key{there: true}
	var once sync.Once
	enriched, _ := start(t, b, k, func(_ context.Context, item string) {
		if item == "a" {
			once.Do(func() { k.set(false) })
		}
	})
	eventually(t, "a handled", func() bool { return strings.HasPrefix(enriched(), "a") })
	aWhile()
	if c, _, _ := b.state(); c != 0 || enriched() != "a" {
		t.Fatalf("the key gone while a was in hand: enriched %q, committed %d, want a held", enriched(), c)
	}
	k.set(true)
	eventually(t, "a again, then b", func() bool { c, _, _ := b.state(); return enriched() == "a a b" && c == 2 })
}

// An event read just as the key goes is not handed on.
func TestAnEventReadWithoutAKeyIsHeld(t *testing.T) {
	ran := 0
	none := func(context.Context) (bool, error) { return false, nil }
	h := held(none, func(context.Context, string, events.ItemEvent) error { ran++; return nil })
	if err := h(context.Background(), "t", events.ItemEvent{}); err != events.ErrHold || ran != 0 {
		t.Errorf("%v, the handler ran %d times, want held and not run", err, ran)
	}
}

// Without brokers there is nothing to wait for: it returns, and says nothing
// of a key.
func TestWithoutBrokersNothingWaits(t *testing.T) {
	out := capture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	Consume(ctx, (&key{}).has, nil, "", "g", []string{"t"}, nil)
	if ctx.Err() != nil || out.count(why) != 0 {
		t.Errorf("ctx %v, said why %d times", ctx.Err(), out.count(why))
	}
}

const noAnswer = "whether there is a TMDB key could not be read"

// A look for the key that gets no answer changes nothing: the consumer
// running stays, the lookup in hand is not cancelled, and the log says once
// what it is, not that there is no key. The event is committed only once there
// is an answer again.
func TestALookWithoutAnAnswerChangesNothing(t *testing.T) {
	out := capture(t)
	b, k := &bus{items: []string{"a"}}, &key{there: true}
	inHand, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var cancelled atomic.Bool
	open := sync.OnceFunc(func() { close(release) })
	enriched, _ := start(t, b, k, func(ctx context.Context, item string) {
		if item != "b" {
			return
		}
		once.Do(func() {
			close(inHand)
			<-release
			cancelled.Store(ctx.Err() != nil)
		})
	})
	defer open() // lets the handler go if the test ends first
	eventually(t, "a enriched", func() bool { c, _, _ := b.state(); return c == 1 })
	b.add("b")
	<-inHand
	k.fail(errors.New("the database is gone"))
	eventually(t, "the log says so", func() bool { return out.count(noAnswer) > 0 })
	aWhile()
	if _, r, _ := b.state(); r != 1 {
		t.Errorf("%d consumers while the key cannot be read, want the one running", r)
	}
	open()
	aWhile()
	if c, _, _ := b.state(); c != 1 || cancelled.Load() {
		t.Errorf("committed %d, the lookup in hand cancelled %v, want b uncommitted and not cancelled", c, cancelled.Load())
	}
	if out.count(noAnswer) != 1 || out.count("stays running") != 1 || out.count(why) != 0 {
		t.Errorf("the log said no answer %d times and no key %d times, want once and never", out.count(noAnswer), out.count(why))
	}
	k.fail(nil)
	eventually(t, "b committed", func() bool { c, _, _ := b.state(); return c == 2 })
	if !strings.HasPrefix(enriched(), "a b") {
		t.Errorf("enriched %q", enriched())
	}
}

// A consumer that is not running stays so while the key cannot be read.
func TestWithoutAnAnswerNothingIsStarted(t *testing.T) {
	out := capture(t)
	b, k := &bus{items: []string{"a"}}, &key{there: true}
	k.fail(errors.New("the database is gone"))
	enriched, _ := start(t, b, k, nil)
	eventually(t, "the log says so", func() bool { return out.count(noAnswer) > 0 })
	aWhile()
	if _, r, most := b.state(); r != 0 || most != 0 || enriched() != "" || out.count(noAnswer) != 1 ||
		out.count("stays stopped") != 1 || out.count(why) != 0 {
		t.Errorf("%d consumers, enriched %q, said no answer %d times and no key %d times", most, enriched(), out.count(noAnswer), out.count(why))
	}
	k.fail(nil)
	eventually(t, "a enriched once there is an answer", func() bool { c, _, _ := b.state(); return c == 1 })
}

// A certificate that cannot be read is said once for each reason, however
// often the consumer is started.
func TestAnUnreadableCertificateIsSaidOncePerReason(t *testing.T) {
	out := capture(t)
	dir := t.TempDir()
	put := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("not a certificate"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("user.crt")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		Consume(ctx, (&key{there: true}).has, []string{"127.0.0.1:1"}, dir, "g", []string{"t"}, nil)
	}()
	defer func() { cancel(); <-stopped }()
	const unreadable = "certs present but unreadable"
	eventually(t, "the log says why", func() bool { return out.count(unreadable) > 0 })
	aWhile()
	if n := out.count(unreadable); n != 1 {
		t.Fatalf("said %d times, want once", n)
	}
	put("user.key")
	eventually(t, "the next reason is said", func() bool { return out.count(unreadable) == 2 })
	aWhile()
	if n := out.count(unreadable); n != 2 {
		t.Errorf("said %d times for two reasons", n)
	}
}
