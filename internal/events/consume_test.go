package events

import (
	"context"
	"errors"
	"strings"
	"testing"

	kafka "github.com/segmentio/kafka-go"
)

// fakeReader stands in for a group's reader on one partition: it hands out
// msgs in order, then ends the consumer's context, and keeps the offsets
// committed.
type fakeReader struct {
	msgs      []kafka.Message
	next      int
	committed []int64
	stop      context.CancelFunc
	refused   error // what a commit answers
}

func (f *fakeReader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	if f.next == len(f.msgs) {
		f.stop()
		return kafka.Message{}, ctx.Err()
	}
	m := f.msgs[f.next]
	f.next++
	return m, nil
}

func (f *fakeReader) CommitMessages(_ context.Context, msgs ...kafka.Message) error {
	for _, m := range msgs {
		f.committed = append(f.committed, m.Offset)
	}
	return f.refused
}

// read runs a consumer over items, an event each at offsets 0, 1, ...; "?" is
// a message that is no event. h is given the consumer's stop.
func read(items []string, h func(stop context.CancelFunc, item string) error) (f *fakeReader, handled string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &fakeReader{stop: cancel}
	for i, item := range items {
		value := `{"itemId":"` + item + `"}`
		if item == "?" {
			value = "not an event"
		}
		f.msgs = append(f.msgs, kafka.Message{Topic: "t", Offset: int64(i), Value: []byte(value)})
	}
	var seen []string
	ConsumeOn(ctx, f, "g", func(_ context.Context, _ string, ev ItemEvent) error {
		seen = append(seen, ev.ItemID)
		return h(cancel, ev.ItemID)
	})
	return f, strings.Join(seen, " ")
}

func offsets(o []int64) string {
	var b strings.Builder
	for _, n := range o {
		b.WriteByte(byte('0' + n))
	}
	return b.String()
}

// An event is committed once its handler returned, with an error or a panic
// too, so that no event stalls the partition; so is a message that is none.
func TestAnEventIsCommittedOnceHandled(t *testing.T) {
	var before []int
	var f *fakeReader
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &fakeReader{stop: cancel, msgs: []kafka.Message{{Offset: 0, Value: []byte(`{"itemId":"a"}`)},
		{Offset: 1, Value: []byte(`{"itemId":"b"}`)}}}
	ConsumeOn(ctx, f, "g", func(context.Context, string, ItemEvent) error {
		before = append(before, len(f.committed))
		return nil
	})
	if len(before) != 2 || before[0] != 0 || before[1] != 1 || offsets(f.committed) != "01" {
		t.Errorf("committed %s, and %v were committed when the handler ran, want each after its handler", offsets(f.committed), before)
	}

	f, handled := read([]string{"a", "?", "c", "d"}, func(_ context.CancelFunc, item string) error {
		switch item {
		case "a":
			return errors.New("no")
		case "c":
			panic("no")
		}
		return nil
	})
	if handled != "a c d" || offsets(f.committed) != "0123" {
		t.Errorf("handled %q, committed %s, want every message committed", handled, offsets(f.committed))
	}
}

// An event its handler holds is not committed, and the consumer reads no
// further: a later commit would take the held one with it.
func TestAHeldEventEndsTheConsumerUncommitted(t *testing.T) {
	f, handled := read([]string{"a", "b", "c"}, func(_ context.CancelFunc, item string) error {
		if item == "b" {
			return ErrHold
		}
		return nil
	})
	if handled != "a b" || offsets(f.committed) != "0" || f.next != 2 {
		t.Errorf("handled %q, committed %s, fetched %d, want b held and c left unread", handled, offsets(f.committed), f.next)
	}
}

// An event in hand when the consumer is stopped is not committed, whatever its
// handler returned: it may be half done.
func TestAStopLeavesTheEventInHandOnTheBus(t *testing.T) {
	for _, answer := range []error{nil, context.Canceled} {
		f, handled := read([]string{"a", "b", "c"}, func(stop context.CancelFunc, item string) error {
			if item == "b" {
				stop()
				return answer
			}
			return nil
		})
		if handled != "a b" || offsets(f.committed) != "0" {
			t.Errorf("handler answering %v: handled %q, committed %s, want b read again", answer, handled, offsets(f.committed))
		}
	}
}

// A commit the broker refuses, as in a rebalance, stops nothing: the event is
// read again by whoever has the partition, or a later commit covers it.
func TestARefusedCommitDoesNotStopTheConsumer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &fakeReader{stop: cancel, refused: errors.New("rebalance in progress"),
		msgs: []kafka.Message{{Offset: 0, Value: []byte(`{}`)}, {Offset: 1, Value: []byte(`{}`)}}}
	n := 0
	ConsumeOn(ctx, f, "g", func(context.Context, string, ItemEvent) error { n++; return nil })
	if n != 2 {
		t.Errorf("handled %d events, want both", n)
	}
}
