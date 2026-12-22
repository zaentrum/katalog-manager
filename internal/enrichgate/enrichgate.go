// Package enrichgate runs the consumer of the discovered titles only while
// there is a key for the reference database. Without one a title could only
// be skipped, and its event committed: it stays on the bus instead, as long
// as the bus keeps it, and is enriched once there is a key.
package enrichgate

import (
	"context"
	"log"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
)

// Every is how often the key is looked for. A variable for the tests.
var Every = 15 * time.Second

// askTimeout is how long a look for the key waits for its answer.
const askTimeout = 5 * time.Second

// Key says whether there is a key now. An error is no answer: it could not be
// read, which is not the same as none.
type Key func(ctx context.Context) (bool, error)

// Consume is events.Consume for events that need the key hasKey looks for: the
// consumer runs while there is one, started and stopped as the key comes and
// goes, until ctx ends. A look that gets no answer changes nothing. An event
// read, or in hand, when there is no key is left on the bus. Without brokers
// there is nothing to wait for.
func Consume(ctx context.Context, hasKey Key, brokers []string, certDir, groupID string, topics []string, h events.Handler) {
	if len(brokers) == 0 {
		events.Consume(ctx, brokers, certDir, groupID, topics, h) // says so, once
		return
	}
	unreadable := "" // why the certificates could not be read, as said last
	run(ctx, hasKey, func(ctx context.Context) {
		// A consumer that cannot read them returns, and is started again at
		// every look: what keeps it from starting is said once.
		if _, err := events.MaybeTLS(certDir); err != nil {
			if why := err.Error(); why != unreadable {
				log.Printf("catalog events consumer(%s): certs present but unreadable in %s (%v); not started until they can be read", groupID, certDir, err)
				unreadable = why
			}
			return
		}
		unreadable = ""
		events.Consume(ctx, brokers, certDir, groupID, topics, held(hasKey, h))
	})
}

// held is h for an event that needs the key: one read when there is none is
// held, and so is one h ran for unless there still is a key after it, as what
// h did may have done without.
func held(hasKey Key, h events.Handler) events.Handler {
	return func(ctx context.Context, topic string, ev events.ItemEvent) error {
		if there, err := ask(ctx, hasKey); err == nil && !there {
			return events.ErrHold
		}
		err := h(ctx, topic, ev)
		if there, kerr := ask(ctx, hasKey); kerr != nil || !there {
			return events.ErrHold
		}
		return err
	}
}

// ask is hasKey, waited for no longer than askTimeout.
func ask(ctx context.Context, hasKey Key) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	return hasKey(ctx)
}

// run keeps consume running while there is a key, until ctx ends, and returns
// once consume has. The key is looked for at once and then Every, and a look
// without an answer leaves things as they were. One consume runs at a time,
// and one that returned by itself is started again at the next look. The log
// says once why new titles wait, until there is a key again, and once when the
// looks get no answer, until one does.
func run(ctx context.Context, hasKey Key, consume func(context.Context)) {
	var (
		stop             func()        // ends the consume running and waits for it; nil: none runs
		done             chan struct{} // closed once that consume returns
		wanted           bool          // as the last answer said
		waiting, unknown bool          // said
	)
	halt := func() {
		if stop != nil {
			stop()
			stop, done = nil, nil
		}
	}
	defer halt()
	look := time.NewTicker(Every)
	defer look.Stop()
	for ctx.Err() == nil {
		there, err := ask(ctx, hasKey)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			if !unknown {
				state := "stopped"
				if wanted {
					state = "running"
				}
				log.Printf("catalog: whether there is a TMDB key could not be read (%v): the consumer of new titles stays %s until it can", err, state)
				unknown = true
			}
		case !there:
			wanted, unknown = false, false
			if !waiting {
				log.Printf("catalog: no TMDB key (the setting tmdb.api_key, or TMDB_API_KEY): new titles wait to be enriched, their events on the bus, until there is one")
				waiting = true
			}
		default:
			wanted, unknown = true, false
			if waiting {
				log.Printf("catalog: there is a TMDB key: the titles waiting are enriched")
				waiting = false
			}
		}
		switch {
		case !wanted:
			halt()
		case stop == nil:
			running, cancel := context.WithCancel(ctx)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				consume(running)
			}()
			done, stop = ended, func() {
				cancel()
				<-ended
			}
		}
		select {
		case <-ctx.Done():
		case <-look.C:
		case <-done:
			halt()
			select {
			case <-ctx.Done():
			case <-look.C:
			}
		}
	}
}
