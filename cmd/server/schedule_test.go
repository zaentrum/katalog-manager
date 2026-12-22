package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C7 of the specification: the service as run wires it scans by itself.
// On an install without a library a film that lies in the default folder is a
// title of the first library, and nobody asked for a scan.
func TestLC7TheServiceScansByItself(t *testing.T) {
	st := storetest.Open(t)
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/media", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/media/Sintel (2010).mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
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
	const taken = `SELECT count(*) FROM com_nalet_katalog_items WHERE library_id = 'movies' AND type = 'movie'`
	for end := time.Now().Add(20 * time.Second); storetest.Count(t, st, taken) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the film is no title")
		}
	}
}
