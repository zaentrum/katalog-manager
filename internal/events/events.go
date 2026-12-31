// Package events is the catalog pipeline's Kafka trigger spine. Each stage
// handoff is a Kafka event keyed by item_id (per-item ordering), replacing the
// old poll/ticker/DB-promotion triggers:
//
//	scan INSERT  -> stube.catalog.item.discovered -> enricher
//	enrich done  -> stube.catalog.item.enriched   -> analyzer
//	analyze done -> stube.catalog.item.analyzed    -> transcoder
//	transcode    -> stube.catalog.item.transcoded  -> packager
//
// katalog-manager PRODUCES discovered + enriched and CONSUMES discovered (the
// enricher). The Python workers consume/produce the rest. discovered, packaged
// and removed name the item's identities beside its id (Identity), for a
// consumer outside the core to reconcile by.
//
// An extra of a title (a trailer, a featurette) has a chain of its own, keyed
// by its extraId, on topics under the same prefix:
//
//	katalog-manager -> stube.catalog.extra.queued     -> transcoder
//	transcoder      -> stube.catalog.extra.transcoded -> packager
//	packaging-complete -> stube.catalog.extra.packaged (fan-out only)
//
// Its triggers carry the extraId and no itemId (ExtraEvent): an item worker
// pointed at them by mistake skips them, as it requires an itemId. The DB processing-step
// rows still record STATE (the Activity monitor reads them); events only drive
// the HANDOFF. Delivery is at-least-once — consumers are idempotent via the
// unique (item_id, step) index on com_nalet_katalog_itemprocessingsteps.
//
// TLS is optional: mTLS when KAFKA_CERT_DIR holds user.crt/user.key/ca.crt (the
// prod Strimzi profile), PLAINTEXT otherwise (the bundled single-node demo
// broker at kafka:9092). Everything is defensive — no brokers / unreadable certs
// => a logged no-op, never a crash.
package events

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	kafka "github.com/segmentio/kafka-go"
)

// Catalog pipeline topics, named <prefix><domain>.<entity>.<event>. The prefix
// is CONFIGURABLE (KAFKA_TOPIC_PREFIX, default "stube.") so multiple platform
// instances — e.g. beta and prod — can share one Kafka cluster without topic
// collisions. Call Configure once at boot, before any producer/consumer starts.
var (
	TopicDiscovered = "stube.catalog.item.discovered"
	TopicEnriched   = "stube.catalog.item.enriched"
	TopicAnalyzed   = "stube.catalog.item.analyzed"
	TopicTranscoded = "stube.catalog.item.transcoded"
	// TopicPackaged marks the pipeline's END: the packaged (playable) asset is
	// recorded in the catalog. Emitted by the packaging-complete REST sink — the
	// packager itself stays Kafka-producer-free. Nothing downstream consumes it
	// as a trigger; it exists for live-refresh fan-outs ("became watchable").
	TopicPackaged = "stube.catalog.item.packaged"
	// TopicRemoved announces a catalog deletion (fan-out only, like packaged):
	// live-refresh surfaces drop the item without a reload.
	TopicRemoved = "stube.catalog.item.removed"

	// The extras' chain. TopicExtraQueued triggers the transcoder for an
	// extra; it announces the extra encoded on TopicExtraTranscoded, which
	// triggers the packager. TopicExtraPackaged marks the chain's end, the
	// extra's package recorded (fan-out only), in the shape of an item event
	// of its title (ExtraPackagedEvent): never TopicPackaged, which says the
	// title itself became watchable.
	TopicExtraQueued     = "stube.catalog.extra.queued"
	TopicExtraTranscoded = "stube.catalog.extra.transcoded"
	TopicExtraPackaged   = "stube.catalog.extra.packaged"

	// TopicStepEnded says how a step of a title or an extra ended (facts/v1).
	// A fact starts nothing.
	TopicStepEnded = "stube.catalog.step.ended"
	// TopicOriginalSettled says that an original was deleted, is held, was let
	// go of its hold, or is kept by the deletion gate; TopicVersionVerified how
	// a full check of a version ended; TopicScanFinished how a scan did;
	// TopicItemMatched that a movie or a series got its first match, or another
	// one; TopicFileWrong that an admin said a title's file is another movie or
	// episode than it was matched to, or a part of it. Facts, too.
	TopicOriginalSettled = "stube.catalog.original.settled"
	TopicVersionVerified = "stube.catalog.version.verified"
	TopicScanFinished    = "stube.catalog.scan.finished"
	TopicItemMatched     = "stube.catalog.item.matched"
	TopicFileWrong       = "stube.catalog.file.wrong"
)

// Configure derives the topic names from a tenant prefix. Blank falls back to
// "stube."; a missing trailing dot is added. Not goroutine-safe by design —
// boot-time only.
func Configure(prefix string) {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = "stube."
	}
	if !strings.HasSuffix(p, ".") {
		p += "."
	}
	TopicDiscovered = p + "catalog.item.discovered"
	TopicEnriched = p + "catalog.item.enriched"
	TopicAnalyzed = p + "catalog.item.analyzed"
	TopicTranscoded = p + "catalog.item.transcoded"
	TopicPackaged = p + "catalog.item.packaged"
	TopicRemoved = p + "catalog.item.removed"
	TopicExtraQueued = p + "catalog.extra.queued"
	TopicExtraTranscoded = p + "catalog.extra.transcoded"
	TopicExtraPackaged = p + "catalog.extra.packaged"
	TopicStepEnded = p + "catalog.step.ended"
	TopicOriginalSettled = p + "catalog.original.settled"
	TopicVersionVerified = p + "catalog.version.verified"
	TopicScanFinished = p + "catalog.scan.finished"
	TopicItemMatched = p + "catalog.item.matched"
	TopicFileWrong = p + "catalog.file.wrong"
}

// ItemEvent is the minimal envelope carried on the catalog topics: identity +
// the step this event unblocks + provenance. Consumers that need the media path
// or details read the DB by ItemID (notification-plus-identity, not full state).
// discovered, packaged and removed also name the item's identities (Identity).
type ItemEvent struct {
	EventID    string `json:"eventId"`
	ItemID     string `json:"itemId"`
	Type       string `json:"type,omitempty"`
	Step       string `json:"step,omitempty"`
	Status     string `json:"status,omitempty"`
	OccurredAt string `json:"occurredAt"`
	Source     string `json:"source,omitempty"`
	Identity
}

// Identity is what an item event names of the item's identities outside any
// one library (ADR-0012), so that a consumer reconciles what it knows of a
// title without a lookup: the item's own reference ids, each source to its id
// as the catalog keeps them (externalIds: tmdb, tvdb, imdb, and an episode's
// own TMDB id under tmdb-episode), and of an episode its series' ids
// (seriesExternalIds) and its numbers. Each field is optional, left out when
// the catalog knows none. catalog.item.discovered, .packaged and .removed
// carry them.
type Identity struct {
	ExternalIDs       map[string]string `json:"externalIds,omitempty"`
	SeriesExternalIDs map[string]string `json:"seriesExternalIds,omitempty"`
	SeasonNumber      *int32            `json:"seasonNumber,omitempty"`
	EpisodeNumber     *int32            `json:"episodeNumber,omitempty"`
}

// NewItemEvent stamps a fresh event (random id + now()).
func NewItemEvent(itemID string) ItemEvent {
	return ItemEvent{
		EventID:    newEventID(),
		ItemID:     itemID,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// ExtraEvent is the envelope of an extra's trigger (TopicExtraQueued),
// keyed by its extraId: the extra, the title it belongs to (parentId), its
// kind, and the step it unblocks, the transcode. It carries no itemId, so
// an item worker skips it. Status is "queued", or "retry" for a trigger the
// service sends again after a failed run (Source "retry" then too): a
// transcoder that finds the extra encoded since then only acknowledges it.
type ExtraEvent struct {
	EventID    string `json:"eventId"`
	ExtraID    string `json:"extraId"`
	ParentID   string `json:"parentId"`
	Type       string `json:"type"` // always "extra"
	Kind       string `json:"kind"`
	Step       string `json:"step"`
	Status     string `json:"status"`
	OccurredAt string `json:"occurredAt"`
	Source     string `json:"source,omitempty"`
}

// NewExtraEvent stamps a fresh trigger of the extra extraID of the title
// parentID, of kind, for its transcode.
func NewExtraEvent(extraID, parentID, kind string) ExtraEvent {
	return ExtraEvent{
		EventID:    newEventID(),
		ExtraID:    extraID,
		ParentID:   parentID,
		Type:       "extra",
		Kind:       kind,
		Step:       "transcode",
		Status:     "queued",
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// ExtraPackagedEvent announces an extra's package recorded
// (TopicExtraPackaged) in the shape of an item event of its title, so a
// live-refresh bridge that reads item events refreshes the title: ItemID is
// the title, Type its type, Step "extra", Status "done"; ExtraID and Kind
// name the extra.
type ExtraPackagedEvent struct {
	ItemEvent
	ExtraID string `json:"extraId"`
	Kind    string `json:"kind"`
}

// ---------------------------------------------------------------- Producer

// Producer writes catalog events. A nil *Producer is a valid no-op (so callers
// need no nil-checks); NewProducer returns nil when no brokers are configured.
type Producer struct {
	w Writer
}

// Writer is what a Producer writes through: a *kafka.Writer.
type Writer interface {
	WriteMessages(ctx context.Context, msgs ...kafka.Message) error
	Close() error
}

// ProducerOn is a producer that writes through w, a writer set up elsewhere
// (or one that stands in for the bus).
func ProducerOn(w Writer) *Producer { return &Producer{w: w} }

// NewProducer builds a key-hashing writer over brokers. tlsCfg nil => PLAINTEXT.
// Returns nil (no-op producer) when brokers is empty.
func NewProducer(brokers []string, tlsCfg *tls.Config) *Producer {
	if len(brokers) == 0 {
		log.Printf("catalog events: no Kafka brokers configured; producer disabled (service stays healthy)")
		return nil
	}
	transport := kafka.DefaultTransport
	scheme := "PLAINTEXT"
	if tlsCfg != nil {
		transport = &kafka.Transport{TLS: tlsCfg}
		scheme = "SSL"
	}
	w := &kafka.Writer{
		Addr:                   kafka.TCP(brokers...),
		Balancer:               &kafka.Hash{}, // Key=item_id => deterministic partition => per-item ordering
		RequiredAcks:           kafka.RequireAll,
		AllowAutoTopicCreation: true, // demo broker has auto-create on; prod topics are pre-provisioned
		Transport:              transport,
	}
	log.Printf("catalog events: producer active (brokers=%s, %s) topics=stube.catalog.item.*", strings.Join(brokers, ","), scheme)
	return &Producer{w: w}
}

const (
	// FactBatch is how many facts one Write of the facts' producer takes: the
	// writer keeps them together, one batch to each partition.
	FactBatch = 500
	// FactWriteTimeout is how long the facts' producer waits for the broker's
	// answer to a batch: shorter than the sender waits for a Write.
	FactWriteTimeout = 20 * time.Second
)

// NewFactProducer is NewProducer for the sender of the facts, which writes
// batches of its own and keeps what fails: a write does not wait out the
// writer's batch timeout, and is tried once, as the next pass tries again. So
// no batch is still being written, or written again, after the sender has
// given its Write up.
func NewFactProducer(brokers []string, tlsCfg *tls.Config) *Producer {
	p := NewProducer(brokers, tlsCfg)
	if p != nil {
		if w, ok := p.w.(*kafka.Writer); ok {
			w.BatchTimeout, w.MaxAttempts = 10*time.Millisecond, 1
			w.BatchSize, w.WriteTimeout = FactBatch, FactWriteTimeout
		}
	}
	return p
}

// Record is a message of Write: the key it goes by and what it says.
type Record struct {
	Key   string
	Value any
}

// Write writes records to topic in one batch, once, and returns one error per
// record, nil for each one written. Without brokers every record fails with
// ErrNoBus.
func (p *Producer) Write(ctx context.Context, topic string, records []Record) []error {
	errs := make([]error, len(records))
	fail := func(err error) []error {
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	if !p.Enabled() {
		return fail(ErrNoBus)
	}
	batch := make([]kafka.Message, len(records))
	for i, r := range records {
		b, err := json.Marshal(r.Value)
		if err != nil {
			return fail(fmt.Errorf("marshal the %s message of %s: %w", topic, r.Key, err))
		}
		batch[i] = kafka.Message{Topic: topic, Key: []byte(r.Key), Value: b}
	}
	err := p.w.WriteMessages(ctx, batch...)
	var werr kafka.WriteErrors
	switch {
	case err == nil:
	case errors.As(err, &werr) && len(werr) == len(records):
		copy(errs, werr)
	default:
		return fail(err)
	}
	return errs
}

// emitAttempts / emitBackoff bound the produce-retry loop. The bundled demo
// broker is ephemeral (emptyDir) and topics auto-create, so the FIRST produce
// after a broker restart (or a cold topic) returns UNKNOWN_TOPIC_OR_PARTITION
// while the broker creates the topic — a transient that clears within a second
// or two. Without a retry that first event is silently lost (a stuck item);
// retrying makes the pipeline self-heal across a broker restart / topic
// auto-create race. Total worst-case wait ~5.5s (0.3+0.6+..+1.8).
const emitAttempts = 6

var emitBackoff = 300 * time.Millisecond // a variable for the tests

// Emit publishes payload to topic keyed by key (the item_id), retrying transient
// produce errors (topic auto-create window, leader election) with a bounded
// backoff. A final failure is logged, never propagated — the DB step row is
// still the source of truth and a stuck item stays recoverable by re-emitting.
func (p *Producer) Emit(ctx context.Context, topic, key string, payload any) {
	if p == nil || p.w == nil {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		log.Printf("catalog events: marshal %s failed: %v", topic, err)
		return
	}
	msg := kafka.Message{Topic: topic, Key: []byte(key), Value: b}
	var lastErr error
	for attempt := 1; attempt <= emitAttempts; attempt++ {
		if lastErr = p.w.WriteMessages(ctx, msg); lastErr == nil {
			log.Printf("catalog events: emitted %s key=%s", topic, key)
			return
		}
		if ctx.Err() != nil {
			return
		}
		// AllowAutoTopicCreation means the failed write also triggers the
		// broker to create the topic; the next attempt lands once it exists.
		time.Sleep(time.Duration(attempt) * emitBackoff)
	}
	log.Printf("catalog events: emit to %s (key=%s) FAILED after %d attempts: %v", topic, key, emitAttempts, lastErr)
}

// EmitItem is the common case: an ItemEvent to a stage topic.
func (p *Producer) EmitItem(ctx context.Context, topic string, ev ItemEvent) {
	p.Emit(ctx, topic, ev.ItemID, ev)
}

// ErrNoBus is what Publish says of every event when the service has no Kafka
// brokers configured.
var ErrNoBus = errors.New("no event bus: KAFKA_BROKERS is not set")

// Enabled reports whether p writes events: brokers are configured.
func (p *Producer) Enabled() bool { return p != nil && p.w != nil }

// Message is an item event and the topic it goes to.
type Message struct {
	Topic string
	Event ItemEvent
}

// Publish writes msgs, each to its topic keyed by its item, in one batch (a
// write of one event waits out the writer's batch timeout; a batch waits it
// once), and writes again the ones that fail, as Emit does. It returns one
// error per message, nil for each one written. Without brokers every message
// fails with ErrNoBus.
func (p *Producer) Publish(ctx context.Context, msgs []Message) []error {
	out := make([]outgoing, len(msgs))
	for i, m := range msgs {
		out[i] = outgoing{topic: m.Topic, key: m.Event.ItemID, event: m.Event}
	}
	return p.publish(ctx, out)
}

// ExtraMessage is an extra's trigger and the topic it goes to.
type ExtraMessage struct {
	Topic string
	Event ExtraEvent
}

// PublishExtras writes msgs as Publish does, each keyed by its extra.
func (p *Producer) PublishExtras(ctx context.Context, msgs []ExtraMessage) []error {
	out := make([]outgoing, len(msgs))
	for i, m := range msgs {
		out[i] = outgoing{topic: m.Topic, key: m.Event.ExtraID, event: m.Event}
	}
	return p.publish(ctx, out)
}

// outgoing is an event, the topic it goes to and the key it goes by.
type outgoing struct {
	topic, key string
	event      any
}

func (p *Producer) publish(ctx context.Context, msgs []outgoing) []error {
	errs := make([]error, len(msgs))
	if !p.Enabled() {
		for i := range errs {
			errs[i] = ErrNoBus
		}
		return errs
	}
	values := make([][]byte, len(msgs))
	var pending []int
	for i, m := range msgs {
		b, err := json.Marshal(m.event)
		if err != nil {
			errs[i] = fmt.Errorf("marshal the %s event of %s: %w", m.topic, m.key, err)
			continue
		}
		values[i] = b
		pending = append(pending, i)
	}
	for attempt := 1; attempt <= emitAttempts && len(pending) > 0; attempt++ {
		batch := make([]kafka.Message, len(pending))
		for j, i := range pending {
			batch[j] = kafka.Message{Topic: msgs[i].topic, Key: []byte(msgs[i].key), Value: values[i]}
		}
		err := p.w.WriteMessages(ctx, batch...)
		var werr kafka.WriteErrors
		var failed []int
		for j, i := range pending {
			switch {
			case err == nil:
				errs[i] = nil
			case errors.As(err, &werr) && len(werr) == len(pending):
				if errs[i] = werr[j]; werr[j] != nil {
					failed = append(failed, i)
				}
			default:
				errs[i] = err
				failed = append(failed, i)
			}
		}
		pending = failed
		if len(pending) == 0 || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(attempt) * emitBackoff)
	}
	written := 0
	for _, e := range errs {
		if e == nil {
			written++
		}
	}
	if written < len(msgs) {
		log.Printf("catalog events: published %d of %d events; the first failure: %v", written, len(msgs), firstErr(errs))
	} else {
		log.Printf("catalog events: published %d events", written)
	}
	return errs
}

func firstErr(errs []error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// Close flushes and closes the underlying writer.
func (p *Producer) Close() {
	if p != nil && p.w != nil {
		_ = p.w.Close()
	}
}

// CloseWithin is Close for at most d: a writer whose broker answers nothing is
// left to close by itself, and the answer is false.
func (p *Producer) CloseWithin(d time.Duration) bool {
	closed := make(chan struct{})
	go func() {
		p.Close()
		close(closed)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-closed:
		return true
	case <-t.C:
		return false
	}
}

// ---------------------------------------------------------------- Consumer

// Handler processes one message. Its event is committed once Handler has
// returned, so one in hand when the consumer is stopped, or the process ends,
// is read again. Returning an error logs it (poison-message safe) but does not
// stall the partition: the event is committed all the same. ErrHold is the one
// error that does not commit.
type Handler func(ctx context.Context, topic string, ev ItemEvent) error

// ErrHold is a Handler saying it cannot take the event now: the event is not
// committed, and the consumer ends, as one that read on would commit past it.
// The group's next consumer reads it again.
var ErrHold = errors.New("the event is held on the bus")

// Reader is what a consumer reads through: a *kafka.Reader of a consumer
// group.
type Reader interface {
	FetchMessage(ctx context.Context) (kafka.Message, error)
	CommitMessages(ctx context.Context, msgs ...kafka.Message) error
}

// Consume runs a consumer-group reader over topics until ctx is cancelled, or
// h holds an event (ErrHold), invoking h per message. It starts at the EARLIEST offset (a fresh group works
// through history — right for pipeline stages, which must not miss items). TLS
// is optional (see package doc). Defensive: no brokers / unreadable certs =>
// logged no-op return (service stays healthy).
func Consume(ctx context.Context, brokers []string, certDir, groupID string, topics []string, h Handler) {
	consume(ctx, brokers, certDir, groupID, topics, h, kafka.FirstOffset)
}

// ConsumeLatest is Consume starting at the LATEST offset: a fresh group sees
// only NEW events. Right for live-tail fan-outs (the SSE catalog stream), where
// replaying history would blast stale notifications at every boot.
func ConsumeLatest(ctx context.Context, brokers []string, certDir, groupID string, topics []string, h Handler) {
	consume(ctx, brokers, certDir, groupID, topics, h, kafka.LastOffset)
}

func consume(ctx context.Context, brokers []string, certDir, groupID string, topics []string, h Handler, startOffset int64) {
	if len(brokers) == 0 {
		log.Printf("catalog events consumer(%s): no Kafka brokers; not starting (service stays healthy)", groupID)
		return
	}
	var dialer *kafka.Dialer
	scheme := "PLAINTEXT"
	if tlsCfg, err := MaybeTLS(certDir); err != nil {
		log.Printf("catalog events consumer(%s): certs present but unreadable in %s (%v); not starting", groupID, certDir, err)
		return
	} else if tlsCfg != nil {
		dialer = &kafka.Dialer{Timeout: 10 * time.Second, DualStack: true, TLS: tlsCfg}
		scheme = "SSL"
	} else {
		dialer = &kafka.Dialer{Timeout: 10 * time.Second, DualStack: true}
	}

	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers:     brokers,
		GroupID:     groupID,
		GroupTopics: topics,
		Dialer:      dialer,
		StartOffset: startOffset,
	})
	defer reader.Close()
	log.Printf("catalog events consumer(%s) active (%s) topics=%s", groupID, scheme, strings.Join(topics, ","))
	ConsumeOn(ctx, reader, groupID, h)
}

// ConsumeOn is Consume on a reader set up elsewhere (or one that stands in for
// the bus). An event is committed after h, never before: one h held, and one
// in hand when ctx ended, stays on the bus. So an event may be read twice, and
// none is lost.
func ConsumeOn(ctx context.Context, r Reader, groupID string, h Handler) {
	for {
		msg, err := r.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("catalog events consumer(%s): read error: %v", groupID, err)
			continue
		}
		var ev ItemEvent
		if err := json.Unmarshal(msg.Value, &ev); err != nil {
			log.Printf("catalog events consumer(%s): bad event on %s: %v", groupID, msg.Topic, err)
		} else if errors.Is(handle(ctx, groupID, msg.Topic, ev, h), ErrHold) {
			return
		}
		// What h did with a context that ended may be half done.
		if ctx.Err() != nil {
			return
		}
		if err := r.CommitMessages(ctx, msg); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("catalog events consumer(%s): commit on %s: %v", groupID, msg.Topic, err)
		}
	}
}

// handle runs h on ev, logs what went wrong of it and returns its error; a
// panic is logged and is no error, so that its event is not read for ever.
func handle(ctx context.Context, groupID, topic string, ev ItemEvent, h Handler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("catalog events consumer(%s): recovered from panic on %s: %v", groupID, topic, r)
		}
	}()
	err = h(ctx, topic, ev)
	if err != nil && !errors.Is(err, ErrHold) {
		log.Printf("catalog events consumer(%s): handler error on %s (item=%s): %v", groupID, topic, ev.ItemID, err)
	}
	return err
}

// ---------------------------------------------------------------- TLS

// MaybeTLS returns (nil, nil) when the cert dir has no user.crt (PLAINTEXT),
// a populated *tls.Config when the full mTLS triple is present, or an error when
// certs are partially present but unreadable (so the caller can stay inactive).
func MaybeTLS(dir string) (*tls.Config, error) {
	certPath := filepath.Join(dir, "user.crt")
	if _, err := os.Stat(certPath); err != nil {
		return nil, nil // no client cert => plaintext
	}
	keyPath := filepath.Join(dir, "user.key")
	caPath := filepath.Join(dir, "ca.crt")
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", certPath, err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", keyPath, err)
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", caPath, err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load keypair: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("ca.crt contains no valid certificate")
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool}, nil
}

// SplitBrokers turns a comma-separated bootstrap list into a slice, dropping blanks.
func SplitBrokers(s string) []string {
	var out []string
	for _, b := range strings.Split(s, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

func newEventID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ev-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
