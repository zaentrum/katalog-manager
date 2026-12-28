package main

import (
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C40: what the service sets going at its start includes the pass that reads
// the episode lists. Without following the database's changes the pass says so
// at once and reads nothing, which is how this test sees it.
func TestK_C40_TheServiceStartsTheEpisodeListPass(t *testing.T) {
	st := storetest.Open(t)
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "TMDB_API_KEY": "", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
		"TMDB_REFRESH_INTERVAL": "off", "KATALOG_RETRY_INTERVAL": "off", "SCANNER_NFS_ROOT": dir + "/media",
		"PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir + "/library", "EXTRAS_ROOT": dir + "/extras",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	said := &syncLog{}
	log.SetOutput(said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := wire(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.stopScans()
		cancel()
		svc.close()
	})

	svc.start(ctx)

	const line = "tmdb: episode lists: read only as their series are"
	for end := time.Now().Add(20 * time.Second); !strings.Contains(said.String(), line); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the pass is not started; the log:\n%s", said.String())
		}
	}
}
