// Package facts sends the facts that wait in the catalog onto the bus: how
// each step of a title or an extra ended, what became of an original, how a
// full check of a version ended, how a scan did, which match a movie or a
// series got and whose file is not what it was matched to (facts/v1 of the
// schemas: catalog.step.ended, catalog.original.settled,
// catalog.version.verified, catalog.scan.finished, catalog.item.matched,
// catalog.file.wrong). The database writes them, in the transaction that
// writes what they say (migrations 088, 089 and 092, and store.TellFileWrong);
// this package only sends them.
//
// One instance sends at a time, each topic by itself in the order its facts
// were written, so those of one title arrive in that order. Those of two topics
// have the order of their occurredAt alone. A fact is removed
// once the bus has it, so one is sent at least once, each time with the same
// eventId. One that can't be sent waits: a topic that is missing, or slow to
// take its facts, holds up its own alone. A fact that has waited keepFor is
// dropped, and the log says how many were.
package facts

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/events"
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

// Publisher writes records to a topic (events.Producer), of several topics at
// a time.
type Publisher interface {
	Enabled() bool
	Write(ctx context.Context, topic string, records []events.Record) []error
}

// Sender sends the facts that wait.
type Sender struct {
	st  *store.Store
	pub Publisher

	// How long the sender waits between two looks for facts, after a write
	// that failed, for the lock another instance holds, between two drops of
	// old facts and two words about one topic; how long a write may take.
	idle, again, standBy, dropEvery, sayEvery, writeWithin time.Duration

	mu    sync.Mutex           // of rests and said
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
	w := s.batches(dblock.Under(ctx, conn))
	defer w.stop() // before the lock goes
	var dropped time.Time
	look := time.NewTimer(0)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-w.ends:
			delete(w.busy, e.name)
			if e.err != nil {
				return e.err
			}
			if e.more {
				w.start(e.name)
			}
		case <-look.C:
			if time.Since(dropped) >= s.dropEvery {
				s.drop(w.ctx)
				dropped = time.Now()
			}
			if err := w.look(); err != nil {
				return err
			}
			look.Reset(s.idle)
		}
	}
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

// batches are those on their way to the bus, one of a topic at most, each by
// itself: none waits for another's.
type batches struct {
	s      *Sender
	ctx    context.Context
	cancel context.CancelFunc
	busy   map[string]bool // the topics a batch of is on its way
	ends   chan ended
}

// ended is how a batch of the topic name ended: whether more may wait that can
// go now, and an error that ends the sender.
type ended struct {
	name string
	more bool
	err  error
}

func (s *Sender) batches(ctx context.Context) *batches {
	ctx, cancel := context.WithCancel(ctx)
	return &batches{s: s, ctx: ctx, cancel: cancel, busy: map[string]bool{}, ends: make(chan ended, len(topics))}
}

// look starts a batch of every topic that has facts, but for one that rests or
// has a batch on its way: one question for all of them.
func (w *batches) look() error {
	var due []string
	w.s.mu.Lock()
	for _, t := range topics {
		if !w.busy[t.name] && !time.Now().Before(w.s.rests[t.name]) {
			due = append(due, t.name)
		}
	}
	w.s.mu.Unlock()
	if len(due) == 0 {
		return nil
	}
	rows, err := w.s.st.Pool().Query(w.ctx, `SELECT t FROM unnest($1::text[]) t
		WHERE EXISTS (SELECT 1 FROM `+tbl+` f WHERE f.topic = t)`, due)
	if err != nil {
		return fmt.Errorf("look for facts: %w", err)
	}
	with, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("look for facts: %w", err)
	}
	for _, name := range with {
		w.start(name)
	}
	return nil
}

// start has a batch of the topic name sent.
func (w *batches) start(name string) {
	for _, t := range topics {
		if t.name == name {
			w.busy[name] = true
			go func() {
				more, err := w.s.sendTopic(w.ctx, t)
				w.ends <- ended{name, more, err}
			}()
		}
	}
}

// stop gives up what is on its way and waits for its end: what the bus has by
// then is still removed.
func (w *batches) stop() {
	w.cancel()
	for len(w.busy) > 0 {
		delete(w.busy, (<-w.ends).name)
	}
}

// Pass looks once, sends a batch of every topic that has facts and waits for
// their ends. It answers whether one of them may have more that can go now.
func (s *Sender) Pass(ctx context.Context) (full bool, err error) {
	w := s.batches(ctx)
	defer w.stop()
	if err := w.look(); err != nil {
		return false, err
	}
	for len(w.busy) > 0 {
		e := <-w.ends
		delete(w.busy, e.name)
		if e.err != nil {
			return false, e.err
		}
		full = full || e.more
	}
	return full, nil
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

// sendTopic sends the oldest facts of the topic t and removes the ones the bus
// has. It answers whether more may wait that can go now.
func (s *Sender) sendTopic(ctx context.Context, t topic) (more bool, err error) {
	name, topic := t.name, t.topic()
	facts, err := s.read(ctx, name)
	if err != nil {
		return false, fmt.Errorf("read the facts of %s: %w", name, err)
	}
	if len(facts) == 0 {
		return false, nil
	}
	records := s.records(ctx, t, facts)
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
		if ctx.Err() == nil {
			s.mu.Lock()
			s.rests[name] = time.Now().Add(s.again)
			s.mu.Unlock()
			s.say(name, fmt.Sprintf("catalog facts: %s cannot be written, and its facts wait: %v", topic, first))
		}
		return false, nil
	}
	return len(facts) == batch, nil
}

// records are the messages of facts of the topic t, each title's identities
// read as they are sent, in one go. They are optional fields: ones that can't
// be read are left out, and the fact goes all the same.
func (s *Sender) records(ctx context.Context, t topic, facts []waiting) []events.Record {
	var ids []string
	seen := map[string]bool{}
	for _, f := range facts {
		if f.itemID != "" && !seen[f.itemID] {
			seen[f.itemID] = true
			ids = append(ids, f.itemID)
		}
	}
	var identities map[string]store.Identity
	if len(ids) > 0 {
		var err error
		if identities, err = store.IdentitiesOf(ctx, s.st.Pool(), ids); err != nil {
			s.say("identities", fmt.Sprintf("catalog facts: the identities of %d titles could not be read, and their facts name none: %v",
				len(ids), err))
		}
	}
	records := make([]events.Record, len(facts))
	for i, f := range facts {
		var identity events.Identity
		if found, ok := identities[f.itemID]; ok {
			identity = found.Event()
		}
		records[i] = events.Record{Key: f.key(), Value: t.message(f, f.head(identity))}
	}
	return records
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, ok := s.said[what]; ok && time.Since(at) < s.sayEvery {
		return
	}
	s.said[what] = time.Now()
	log.Print(line)
}
