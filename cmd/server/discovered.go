package main

import (
	"context"
	"fmt"
	"log"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// discoveredEnricher looks up the title of a discovered event (tmdb.Service).
type discoveredEnricher interface {
	EnrichDiscovered(ctx context.Context, id, source string) (status, message string, err error)
}

// onDiscovered handles catalog.item.discovered: the title is looked up, and
// catalog.item.enriched sends it on to be analyzed. A title that could not be
// looked up now keeps its event on the bus, to be read again.
func onDiscovered(st *store.Store, cfg config.Config, steps *processing.Steps, enricher discoveredEnricher, producer *events.Producer) events.Handler {
	return func(ctx context.Context, _ string, ev events.ItemEvent) error {
		status, _, err := enricher.EnrichDiscovered(ctx, ev.ItemID, ev.Source)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("catalog: item %s is not looked up, its event is held and read again: %v", ev.ItemID, err)
			}
			return fmt.Errorf("%w: %w", events.ErrHold, err)
		}
		// done|not_found both mean "enrichment finished, proceed to analyze".
		// failed|skipped do not advance the pipeline. A series parent is
		// metadata-only (no primary playback asset) — it enriches but must
		// NOT enter analyze/transcode/package, so gate on a playable file.
		// So is an episode another's file covers (that one's run is
		// its), and a title whose file is a disc image runs nothing of
		// it: its steps fail, saying why.
		switch status {
		case "done", "not_found":
			// With the library's v2 layout the item's identity is
			// settled now: its record is written before the
			// pipeline goes on (a series' too, before its first
			// episode's).
			recordItem(ctx, st, cfg, ev.ItemID)
			if discImage(ctx, st, steps, ev.ItemID) {
				return nil
			}
			// The identity a title was handed over with after a scan took
			// it: its own discovered event sends it on.
			if ev.Source == "handover" {
				return nil
			}
			if hasPrimaryAsset(ctx, st, ev.ItemID) {
				out := events.NewItemEvent(ev.ItemID)
				out.Type = ev.Type
				out.Step = "analyze"
				out.Status = status
				producer.EmitItem(ctx, events.TopicEnriched, out)
			}
		}
		return nil
	}
}
