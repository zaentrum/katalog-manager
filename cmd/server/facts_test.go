package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/events/brokertest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The service as run wires and starts it, with an event bus, sends the fact of
// a step's end to the bus and keeps it no longer.
func TestTheServiceSendsTheFacts(t *testing.T) {
	st := storetest.Open(t)
	broker := brokertest.New(t, 1, events.TopicStepEnded)
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "TMDB_API_KEY": "", "KAFKA_BROKERS": broker.Addr(),
		"CATALOG_EVENTS_ENABLED": "true", "KAFKA_CERT_DIR": dir + "/none", "TMDB_REFRESH_INTERVAL": "off",
		"KATALOG_RETRY_INTERVAL": "off", "SCANNER_NFS_ROOT": dir + "/media", "PACKAGES_ROOT": dir + "/packages",
		"LIBRARY_ROOT": dir + "/library", "EXTRAS_ROOT": "", "WORK_ROOT": "", "ARRIVALS_ROOT": "",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := wire(ctx, cfg, st)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.stopScans()
		cancel()
		svc.close()
	})
	svc.start(ctx)

	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	if err := processing.New(st.Pool()).Upsert(ctx, "m1", "transcode", processing.StatusDone, nil, nil); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		taken := broker.Taken(events.TopicStepEnded)
		if len(taken) > 0 && storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_facts`) == 0 {
			var fact struct{ ItemID, Step, Outcome string }
			if err := json.Unmarshal([]byte(taken[0]), &fact); err != nil || fact.ItemID != "m1" || fact.Step != "transcode" ||
				fact.Outcome != processing.OutcomeDone {
				t.Errorf("the message: %s (%v)", taken[0], err)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the fact is not sent within 30s: %d taken, %d waiting", len(taken),
				storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_facts`))
		}
	}
}
