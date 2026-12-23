package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
	"github.com/zaentrum/katalog-manager/internal/tmdb"
)

// lookedUp is an enricher whose every look-up ends as it says.
type lookedUp string

func (l lookedUp) EnrichDiscovered(context.Context, string, string) (string, string, error) {
	return string(l), "", nil
}

// The handler of a discovered title, on the service's own enricher, without a
// key so that nothing is asked of TMDB: a title looked up since its event was
// sent goes on to be analyzed as it is, and one that cannot be read is held,
// its event not sent on.
func TestADiscoveredTitleGoesOnOrIsHeld(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Corrected By Hand", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a-m1', 'm1', '/media/a-film.mkv', true)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES ('t-m1', 'm1', 'tmdb', 'done')`)
	steps := processing.New(st.Pool())
	enricher := tmdb.New(st, config.Config{}, steps, nil, nil)
	b := &kafkaLog{}
	h := onDiscovered(st, config.Config{}, steps, enricher, events.ProducerOn(b))
	ctx := context.Background()
	ev := events.NewItemEvent("m1")
	ev.Type, ev.Step, ev.Source = "movie", "tmdb", "scan"

	if err := h(ctx, events.TopicDiscovered, ev); err != nil {
		t.Fatal(err)
	}
	msgs := b.take()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], events.TopicEnriched+" m1 ") {
		t.Fatalf("sent %v, want one enriched event", msgs)
	}
	var sent events.ItemEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(msgs[0], events.TopicEnriched+" m1 ")), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ItemID != "m1" || sent.Step != "analyze" || sent.Status != "done" || sent.Type != "movie" {
		t.Errorf("sent %+v", sent)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'm1' AND title = 'Corrected By Hand'`); n != 1 {
		t.Error("the title changed")
	}

	// The look-up of a title handed over after a scan took it sends it no
	// further: the scan's event did.
	found := onDiscovered(st, config.Config{}, steps, lookedUp("done"), events.ProducerOn(b))
	for source, want := range map[string]int{"handover": 0, "retry": 1} {
		ev.Source = source
		if err := found(ctx, events.TopicDiscovered, ev); err != nil {
			t.Fatal(err)
		}
		if msgs := b.take(); len(msgs) != want {
			t.Errorf("source %s: sent %v, want %d", source, msgs, want)
		}
	}

	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items RENAME TO items_away`)
	ev.Source = "retry"
	if err := h(ctx, events.TopicDiscovered, ev); !errors.Is(err, events.ErrHold) {
		t.Errorf("an item that cannot be read: %v, want the event held", err)
	}
	if msgs := b.take(); len(msgs) != 0 {
		t.Errorf("sent %v, want nothing more", msgs)
	}
}
