// Package brokertest stands in for a Kafka broker, for the tests: as much of
// one as a writer asks of it. It says what it is and which topics it has, and
// takes what is written to them, or takes it and never answers.
package brokertest

import (
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/segmentio/kafka-go/protocol"
	"github.com/segmentio/kafka-go/protocol/apiversions"
	"github.com/segmentio/kafka-go/protocol/metadata"
	"github.com/segmentio/kafka-go/protocol/produce"
)

// Broker is the stand-in, listening until its test ends.
type Broker struct {
	ln         net.Listener
	partitions int
	topics     []string

	mu     sync.Mutex
	hang   bool
	writes int
	got    map[string][]string // the values taken, by topic
	open   map[net.Conn]bool
	closed bool
}

// New is a broker of topics, each of so many partitions.
func New(t testing.TB, partitions int, topics ...string) *Broker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &Broker{ln: ln, partitions: partitions, topics: topics, got: map[string][]string{}, open: map[net.Conn]bool{}}
	t.Cleanup(b.close)
	go b.accept()
	return b
}

// Addr is where it listens.
func (b *Broker) Addr() string { return b.ln.Addr().String() }

// Hang has it take every write from now on and never answer it.
func (b *Broker) Hang() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hang = true
}

// Writes is how many produce requests came.
func (b *Broker) Writes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writes
}

// Taken are the values it took and answered for, of topic.
func (b *Broker) Taken(topic string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.got[topic])
}

func (b *Broker) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.ln.Close()
	for c := range b.open {
		c.Close()
	}
}

func (b *Broker) accept() {
	for {
		c, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		if b.closed {
			c.Close()
		} else {
			b.open[c] = true
			go b.serve(c)
		}
		b.mu.Unlock()
	}
}

// serve answers the requests of one connection; one it does not know ends it.
func (b *Broker) serve(c net.Conn) {
	defer func() {
		b.mu.Lock()
		delete(b.open, c)
		b.mu.Unlock()
		c.Close()
	}()
	host, port, _ := net.SplitHostPort(b.ln.Addr().String())
	p, _ := strconv.ParseInt(port, 10, 32)
	for {
		version, id, _, req, err := protocol.ReadRequest(c)
		if err != nil {
			return
		}
		var res protocol.Message
		switch r := req.(type) {
		case *apiversions.Request:
			res = &apiversions.Response{ApiKeys: []apiversions.ApiKeyResponse{
				{ApiKey: int16(protocol.Produce), MinVersion: 0, MaxVersion: 7},
				{ApiKey: int16(protocol.Metadata), MinVersion: 0, MaxVersion: 6},
				{ApiKey: int16(protocol.ApiVersions), MinVersion: 0, MaxVersion: 0}}}
		case *metadata.Request:
			res = b.metadata(host, int32(p))
		case *produce.Request:
			answer := b.take(r)
			if answer == nil {
				_, _ = io.Copy(io.Discard, c) // until the other side gives up
				return
			}
			res = answer
		default:
			return
		}
		if err := protocol.WriteResponse(c, version, id, res); err != nil {
			return
		}
	}
}

func (b *Broker) metadata(host string, port int32) *metadata.Response {
	res := &metadata.Response{Brokers: []metadata.ResponseBroker{{NodeID: 1, Host: host, Port: port}}, ControllerID: 1}
	for _, name := range b.topics {
		topic := metadata.ResponseTopic{Name: name}
		for i := range b.partitions {
			topic.Partitions = append(topic.Partitions, metadata.ResponsePartition{PartitionIndex: int32(i), LeaderID: 1,
				ReplicaNodes: []int32{1}, IsrNodes: []int32{1}})
		}
		res.Topics = append(res.Topics, topic)
	}
	return res
}

// take keeps what r writes and answers that it has it, or answers nil for a
// write it never answers.
func (b *Broker) take(r *produce.Request) *produce.Response {
	taken := map[string][]string{}
	res := &produce.Response{}
	for _, t := range r.Topics {
		topic := produce.ResponseTopic{Topic: t.Topic}
		for _, partition := range t.Partitions {
			for {
				record, err := partition.RecordSet.Records.ReadRecord()
				if err != nil {
					break
				}
				value, _ := protocol.ReadAll(record.Value)
				taken[t.Topic] = append(taken[t.Topic], string(value))
			}
			topic.Partitions = append(topic.Partitions, produce.ResponsePartition{Partition: partition.Partition})
		}
		res.Topics = append(res.Topics, topic)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writes++
	if b.hang {
		return nil
	}
	for topic, values := range taken {
		b.got[topic] = append(b.got[topic], values...)
	}
	return res
}
