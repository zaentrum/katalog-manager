package events

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	kafka "github.com/segmentio/kafka-go"

	"github.com/zaentrum/katalog-manager/internal/events/brokertest"
)

// facts are n records, each of a title of its own, so that they spread over
// the partitions.
func facts(n int) []Record {
	out := make([]Record, n)
	for i := range out {
		out[i] = Record{Key: fmt.Sprintf("title-%d", i), Value: map[string]int{"n": i}}
	}
	return out
}

// factsProducer is the producer of the facts on b, with connections of its
// own, and its writer.
func factsProducer(b *brokertest.Broker) (*Producer, *kafka.Writer) {
	p := NewFactProducer([]string{b.Addr()}, nil)
	w := p.w.(*kafka.Writer)
	w.Transport = &kafka.Transport{}
	return p, w
}

func allWritten(t *testing.T, errs []error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("a write the broker answers: %v", err)
		}
	}
}

// A write the broker takes and never answers is tried once, the pass's batch in
// one request to each partition: nothing is written again behind the sender's
// back, which keeps the facts and writes them in its next pass.
func TestAWriteTheBrokerNeverAnswersIsTriedOnce(t *testing.T) {
	const partitions = 3
	b := brokertest.New(t, partitions, TopicStepEnded)
	p, w := factsProducer(b)
	if w.MaxAttempts != 1 || w.BatchSize != FactBatch || w.WriteTimeout != FactWriteTimeout {
		t.Fatalf("the facts' writer: %d attempts, batches of %d, %s for one", w.MaxAttempts, w.BatchSize, w.WriteTimeout)
	}
	allWritten(t, p.Write(context.Background(), TopicStepEnded, facts(FactBatch)))
	before := b.Writes()
	if before > partitions || len(b.Taken(TopicStepEnded)) != FactBatch {
		t.Fatalf("a batch of %d: %d requests, %d taken; want one request to each partition at most",
			FactBatch, before, len(b.Taken(TopicStepEnded)))
	}

	b.Hang()
	w.WriteTimeout = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	for i, err := range p.Write(ctx, TopicStepEnded, facts(FactBatch)) {
		if err == nil {
			t.Fatalf("record %d of a write nothing answered is said to be written", i)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the write was given up after %s, want after one attempt", took)
	}
	time.Sleep(2 * time.Second) // what would be tried again is, by now
	if got := b.Writes() - before; got > partitions {
		t.Errorf("%d requests for one batch over %d partitions, want one to each at most", got, partitions)
	}
}

// As the service stops while the broker answers nothing: the write in hand is
// given up with its context, and Close is not waited for.
func TestCloseIsNotWaitedForWhileTheBrokerHangs(t *testing.T) {
	b := brokertest.New(t, 1, TopicStepEnded)
	p, _ := factsProducer(b)
	allWritten(t, p.Write(context.Background(), TopicStepEnded, facts(3)))
	if !p.CloseWithin(10 * time.Second) {
		t.Fatal("a producer with a broker that answers is not closed")
	}

	p, _ = factsProducer(b)
	allWritten(t, p.Write(context.Background(), TopicStepEnded, facts(3)))
	b.Hang()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if errs := p.Write(ctx, TopicStepEnded, facts(3)); !errors.Is(errs[0], context.DeadlineExceeded) {
		t.Fatalf("the write in hand: %v", errs[0])
	}
	start := time.Now()
	if p.CloseWithin(time.Second) {
		t.Error("closed within a second with a write in flight: nothing to leave behind")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("CloseWithin(1s) took %s", took)
	}
	if !(*Producer)(nil).CloseWithin(time.Second) {
		t.Error("a nil producer is not closed")
	}
}

// Where the writer says some records of a batch failed, the others are
// written: each record has its own answer.
func TestAWriteAnswersEachRecordForItself(t *testing.T) {
	refused := errors.New("not the leader")
	w := &fakeWriter{answers: []func(int) error{
		func(n int) error { we := make(kafka.WriteErrors, n); we[1] = refused; return we },
		func(int) error { return refused },
	}}
	p := ProducerOn(w)
	errs := p.Write(context.Background(), "t", facts(3))
	if errs[0] != nil || !errors.Is(errs[1], refused) || errs[2] != nil {
		t.Errorf("one record of three refused: %v", errs)
	}
	errs = p.Write(context.Background(), "t", facts(3))
	for i, err := range errs {
		if !errors.Is(err, refused) {
			t.Errorf("a batch refused: record %d says %v", i, err)
		}
	}
	if len(w.writes) != 2 {
		t.Errorf("%d writes, want one for each call", len(w.writes))
	}
}
