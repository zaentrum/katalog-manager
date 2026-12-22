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

// Consume is events.Consume for events that need the key hasKey looks for: the
// consumer runs while there is one, started and stopped as the key comes and
// goes, until ctx ends. An event read, or in hand, when there is none is left
// on the bus. Without brokers there is nothing to wait for.
func Consume(ctx context.Context, hasKey func() bool, brokers []string, certDir, groupID string, topics []string, h events.Handler) {
	if len(brokers) == 0 {
		events.Consume(ctx, brokers, certDir, groupID, topics, h) // says so, once
		return
	}
	run(ctx, hasKey, func(ctx context.Context) {
		events.Consume(ctx, brokers, certDir, groupID, topics, held(hasKey, h))
	})
}

// held is h for an event that needs the key: one read while there is none is
// held, and so is one h ran for while the key went, as what h did may have
// done without it.
func held(hasKey func() bool, h events.Handler) events.Handler {
	return func(ctx context.Context, topic string, ev events.ItemEvent) error {
		if !hasKey() {
			return events.ErrHold
		}
		err := h(ctx, topic, ev)
		if !hasKey() {
			return events.ErrHold
		}
		return err
	}
}

// run keeps consume running while hasKey answers true, until ctx ends, and
// returns once consume has. The key is looked for at once and then Every; one
// consume runs at a time, and one that returned by itself is started again at
// the next look. The log says once why new titles wait, until there is a key
// again.
func run(ctx context.Context, hasKey func() bool, consume func(context.Context)) {
	var (
		stop    func()        // ends the consume running and waits for it; nil: none runs
		done    chan struct{} // closed once that consume returns
		waiting bool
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
		switch {
		case !hasKey():
			halt()
			if !waiting {
				log.Printf("catalog: no TMDB key (the setting tmdb.api_key, or TMDB_API_KEY): new titles wait to be enriched, their events on the bus, until there is one")
				waiting = true
			}
		case stop == nil:
			if waiting {
				log.Printf("catalog: there is a TMDB key: the titles waiting are enriched")
				waiting = false
			}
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
