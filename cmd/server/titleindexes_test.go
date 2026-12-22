package main

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the service sets going at its start builds the indexes of the list of
// titles (migration 067): without that nothing does.
func TestTheServiceBuildsTheTitleIndexes_K_C3(t *testing.T) {
	st := storetest.Open(t)
	iss := authtest.NewIssuer(t)
	dir := t.TempDir()
	for k, v := range map[string]string{
		"OIDC_ISSUER": iss.URL, "AUTH_DISABLED": "false", "SCANNER_NFS_ROOT": dir + "/media",
		"PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir + "/library", "EXTRAS_ROOT": dir + "/extras",
		"KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	svc, err := wire(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	svc.start(ctx)
	for {
		ready, err := st.TitleIndexesReady(ctx)
		if err != nil {
			t.Fatalf("the indexes were not built: %v", err)
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("the indexes were not built")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
