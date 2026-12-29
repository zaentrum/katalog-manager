// Package facts sends the facts that wait in the catalog onto the bus: how
// each step of a title or an extra ended (facts/v1 of the schemas,
// catalog.step.ended). The database writes them, in the transaction that ends
// a step (migration 088); this package only sends them.
//
// One instance sends at a time, in the order the facts were written, so those
// of one title arrive in that order. A fact is removed once the bus has it, so
// one is sent at least once, each time with the same eventId. One that can't
// be sent waits: a topic that can't be written holds its own facts alone. A
// fact that has waited keepFor is dropped, and the log says how many were.
package facts

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

const (
	tbl = "com_nalet_katalog_facts"
	// batch is how many facts of a topic one write takes.
	batch = events.FactBatch
	// keepFor is how long a fact waits for the bus before it is dropped.
	keepFor = 7 * 24 * time.Hour
	// lockKey is the sender's session lock, its catalog's (the schema's).
	lockKey = `hashtext('katalog-facts/send/' || current_schema())`
)

// topics are the topics of the facts, by the name a fact keeps.
var topics = []struct {
	name  string
	topic func() string
}{
	{"catalog.step.ended", func() string { return events.TopicStepEnded }},
}

// Publisher writes records to a topic (events.Producer).
type Publisher interface {
	Enabled() bool
	Write(ctx context.Context, topic string, records []events.Record) []error
}

// Sender sends the facts that wait.
type Sender struct {
	st  *store.Store
	pub Publisher

	// How long the sender waits when nothing waits, after a write that
	// failed, for the lock another instance holds, between two drops of old
	// facts and two words about one topic; how long a write may take.
	idle, again, standBy, dropEvery, sayEvery, writeWithin time.Duration

	rests map[string]time.Time // until when a topic is left alone
	said  map[string]time.Time // when it was last said that a topic fails

	// remove is between the write of a batch and the removal of its facts, a
	// test's place to end the sender there.
	remove func() error
}

// NewSender is the sender of the facts of st through pub.
func NewSender(st *store.Store, pub Publisher) *Sender {
	return &Sender{st: st, pub: pub,
		idle: time.Second, again: 5 * time.Second, standBy: 5 * time.Second,
		dropEvery: time.Minute, sayEvery: 10 * time.Minute, writeWithin: events.FactWriteTimeout + 10*time.Second,
		rests: map[string]time.Time{}, said: map[string]time.Time{},
	}
}

// Run sends the facts that wait until ctx ends, while this instance holds the
// sender's lock; it starts again by itself once the bus or the database is
// back. Without a bus none is written, and Run only drops the ones that wait
// from a time with one.
func (s *Sender) Run(ctx context.Context) {
	if !s.pub.Enabled() {
		for {
			s.drop(ctx)
			if !wait(ctx, s.dropEvery) {
				return
			}
		}
	}
	for ctx.Err() == nil {
		if err := s.send(ctx); err != nil && ctx.Err() == nil {
			s.say("sender", fmt.Sprintf("catalog facts: the sender goes on later: %v", err))
		}
		if !wait(ctx, s.standBy) {
			return
		}
	}
}

// send takes the sender's lock and sends under it until it is lost or ctx
// ends. It returns at once when another instance holds it.
func (s *Sender) send(ctx context.Context) error {
	conn, err := dblock.Open(ctx, s.st.Pool(), dblock.Facts, 0)
	if err != nil {
		return err
	}
	defer conn.Close()
	var held bool
	for !held {
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+lockKey+`)`).Scan(&held); err != nil {
			return fmt.Errorf("the sender's lock: %w", err)
		}
		if !held && !wait(ctx, s.standBy) {
			return nil
		}
	}
	ctx = dblock.Under(ctx, conn)
	var dropped time.Time
	for ctx.Err() == nil {
		if time.Since(dropped) >= s.dropEvery {
			s.drop(ctx)
			dropped = time.Now()
		}
		full, err := s.Pass(ctx)
		if err != nil {
			return err
		}
		pause := s.idle
		if full {
			pause = 0
		}
		if !wait(ctx, pause) {
			break
		}
	}
	return nil
}

// wait waits d, and answers false once ctx has ended.
func wait(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Pass sends one batch of every topic that is not resting, and answers whether
// one of them may have more that can go now. Run makes its passes under the
// sender's lock.
func (s *Sender) Pass(ctx context.Context) (full bool, err error) {
	for _, t := range topics {
		if time.Now().Before(s.rests[t.name]) {
			continue
		}
		more, err := s.sendTopic(ctx, t.name, t.topic())
		if err != nil {
			return false, err
		}
		full = full || more
	}
	return full, nil
}

// waiting is a fact as it waits.
type waiting struct {
	id                       int64
	itemID, extraID, eventID string
	occurredAt               time.Time
	data                     data
}

// data is what the database keeps of a fact (migration 088).
type data struct {
	Step, Status, Error, Details, Code string
	Attempt                            int
	RunID, Type, VersionID, ParentID   string
}

// key is what the fact's message goes by: its title, or its extra.
func (w waiting) key() string {
	if w.extraID != "" {
		return w.extraID
	}
	return w.itemID
}

// stepEnded is the message of catalog.step.ended.
type stepEnded struct {
	EventID  string `json:"eventId"`
	ItemID   string `json:"itemId,omitempty"`
	ExtraID  string `json:"extraId,omitempty"`
	ParentID string `json:"parentId,omitempty"`
	Type     string `json:"type,omitempty"`
	events.Identity
	OccurredAt string `json:"occurredAt"`
	Source     string `json:"source"`
	Step       string `json:"step"`
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	Attempt    int    `json:"attempt"`
	RunID      string `json:"runId,omitempty"`
	VersionID  string `json:"versionId,omitempty"`
}

func (w waiting) message(identity events.Identity) stepEnded {
	d := w.data
	outcome, reason := processing.EndedStep{Step: d.Step, Status: d.Status, Code: d.Code, Error: d.Error,
		Details: d.Details}.Outcome()
	return stepEnded{
		EventID: w.eventID, ItemID: w.itemID, ExtraID: w.extraID, ParentID: d.ParentID,
		Type: strings.ToLower(strings.TrimSpace(d.Type)), Identity: identity,
		OccurredAt: w.occurredAt.UTC().Format(time.RFC3339), Source: "katalog-manager",
		Step: d.Step, Outcome: outcome, Reason: reason, Attempt: max(d.Attempt, 0), RunID: d.RunID, VersionID: d.VersionID,
	}
}

// read reads the oldest facts of the topic name, at most a batch.
func (s *Sender) read(ctx context.Context, name string) ([]waiting, error) {
	rows, err := s.st.Pool().Query(ctx, `SELECT id, COALESCE(itemid, ''), COALESCE(extraid, ''), COALESCE(eventid, ''),
			COALESCE(occurredat, now()), COALESCE(data, '{}')
		FROM `+tbl+` WHERE topic = $1 ORDER BY id LIMIT $2`, name, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waiting
	for rows.Next() {
		var w waiting
		var raw []byte
		if err := rows.Scan(&w.id, &w.itemID, &w.extraID, &w.eventID, &w.occurredAt, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &w.data); err != nil {
			return nil, fmt.Errorf("fact %d: %w", w.id, err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// sendTopic sends the oldest facts of the topic name to topic and removes the
// ones the bus has. It answers whether more may wait that can go now.
func (s *Sender) sendTopic(ctx context.Context, name, topic string) (more bool, err error) {
	facts, err := s.read(ctx, name)
	if err != nil {
		return false, fmt.Errorf("read the facts of %s: %w", name, err)
	}
	if len(facts) == 0 {
		return false, nil
	}
	records, err := s.records(ctx, facts)
	if err != nil {
		return false, err
	}
	// another instance may have the lock by now, and send
	if err := dblock.Lost(ctx); err != nil {
		return false, err
	}
	writing, cancel := context.WithTimeout(ctx, s.writeWithin)
	errs := s.pub.Write(writing, topic, records)
	cancel()

	// A fact behind one of its title's that failed waits with it, so that the
	// title's facts arrive in their order, at the end if not at once.
	var sent []int64
	failed := map[string]bool{}
	var first error
	for i, f := range facts {
		switch {
		case errs[i] != nil:
			failed[f.key()] = true
			if first == nil {
				first = errs[i]
			}
		case !failed[f.key()]:
			sent = append(sent, f.id)
		}
	}
	if len(sent) > 0 {
		if s.remove != nil {
			if err := s.remove(); err != nil {
				return false, err
			}
		}
		// the bus has them: they go also while the service stops
		removing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.writeWithin)
		defer cancel()
		if _, err := s.st.Pool().Exec(removing, `DELETE FROM `+tbl+` WHERE id = ANY($1)`, sent); err != nil {
			return false, fmt.Errorf("remove %d facts of %s the bus has, which are sent again: %w", len(sent), name, err)
		}
	}
	if first != nil {
		s.rests[name] = time.Now().Add(s.again)
		if ctx.Err() == nil {
			s.say(name, fmt.Sprintf("catalog facts: %s cannot be written, and its facts wait: %v", topic, first))
		}
		return false, nil
	}
	return len(facts) == batch, nil
}

// records are the messages of facts, each title's identities read as they are
// sent, in one go. They are optional fields: ones that can't be read are left
// out, and the fact goes all the same.
func (s *Sender) records(ctx context.Context, facts []waiting) ([]events.Record, error) {
	var ids []string
	seen := map[string]bool{}
	for _, f := range facts {
		if f.itemID != "" && !seen[f.itemID] {
			seen[f.itemID] = true
			ids = append(ids, f.itemID)
		}
	}
	identities, err := store.IdentitiesOf(ctx, s.st.Pool(), ids)
	if err != nil {
		s.say("identities", fmt.Sprintf("catalog facts: the identities of %d titles could not be read, and their facts name none: %v",
			len(ids), err))
	}
	records := make([]events.Record, len(facts))
	for i, f := range facts {
		var identity events.Identity
		if found, ok := identities[f.itemID]; ok {
			identity = found.Event()
		}
		records[i] = events.Record{Key: f.key(), Value: f.message(identity)}
	}
	return records, nil
}

// drop removes the facts that have waited longer than keepFor.
func (s *Sender) drop(ctx context.Context) {
	tag, err := s.st.Pool().Exec(ctx, `DELETE FROM `+tbl+` WHERE occurredat < now() - make_interval(secs => $1::float8)`,
		keepFor.Seconds())
	switch {
	case err != nil && ctx.Err() == nil:
		s.say("drop", fmt.Sprintf("catalog facts: the facts that waited too long could not be dropped: %v", err))
	case err == nil && tag.RowsAffected() > 0:
		log.Printf("catalog facts: dropped %d facts that waited more than 7 days for the bus", tag.RowsAffected())
	}
}

// say logs line about what, once in sayEvery.
func (s *Sender) say(what, line string) {
	if time.Since(s.said[what]) < s.sayEvery {
		return
	}
	s.said[what] = time.Now()
	log.Print(line)
}
