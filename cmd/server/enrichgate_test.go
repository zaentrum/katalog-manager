package main

import (
	"context"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/enrichgate"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// syncLog collects what the log says.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const (
	enricherReads = "catalog events consumer(katalog-enricher) active"
	titlesWait    = "new titles wait to be enriched"
)

// The service as run wires it reads the discovered titles while there is a
// TMDB key, the environment's or the setting's, and a key saved or taken away
// while it runs starts or stops that without a restart.
func TestTheDiscoveredTitlesAreReadWhileThereIsAKey(t *testing.T) {
	old := enrichgate.Every
	enrichgate.Every = 10 * time.Millisecond
	t.Cleanup(func() { enrichgate.Every = old })

	eventually := func(t *testing.T, what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); {
			if time.Now().After(end) {
				t.Fatalf("never: %s", what)
			}
			<-time.After(5 * time.Millisecond)
		}
	}
	// serve starts the service without a broker to reach, with env as its
	// TMDB_API_KEY and set as what the store holds before its start.
	serve := func(t *testing.T, env string, set func(*store.Store)) (*store.Store, *syncLog) {
		t.Helper()
		st := storetest.Open(t)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		nobody := l.Addr().String()
		l.Close()
		dir := t.TempDir()
		for k, v := range map[string]string{
			"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "TMDB_API_KEY": env, "KAFKA_BROKERS": nobody,
			"CATALOG_EVENTS_ENABLED": "true", "KAFKA_CERT_DIR": dir + "/certs", "KAFKA_ENRICHER_GROUP": "",
			"TMDB_REFRESH_INTERVAL": "off", "KATALOG_RETRY_INTERVAL": "off", "SCANNER_NFS_ROOT": dir + "/media",
			"PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir + "/library", "EXTRAS_ROOT": dir + "/extras",
		} {
			t.Setenv(k, v)
		}
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		if set != nil {
			set(st)
		}
		said := &syncLog{}
		log.SetOutput(said)
		ctx, cancel := context.WithCancel(context.Background())
		svc, err := wire(ctx, cfg, st)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cancel()
			svc.close()
			log.SetOutput(os.Stderr)
		})
		svc.start(ctx)
		return st, said
	}
	save := func(st *store.Store) {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s-tmdb', 'tmdb.api_key', 'a-token')`)
	}

	t.Run("from the environment", func(t *testing.T) {
		_, said := serve(t, "a-token", nil)
		eventually(t, "the enricher reads", func() bool { return strings.Contains(said.String(), enricherReads) })
		if strings.Contains(said.String(), titlesWait) {
			t.Error("with a key in the environment the log says new titles wait")
		}
	})

	t.Run("from the setting", func(t *testing.T) {
		_, said := serve(t, "", save)
		eventually(t, "the enricher reads", func() bool { return strings.Contains(said.String(), enricherReads) })
		if strings.Contains(said.String(), titlesWait) {
			t.Error("with a key in the settings the log says new titles wait")
		}
	})

	t.Run("from neither, then saved and taken away", func(t *testing.T) {
		st, said := serve(t, "", nil)
		count := func(s string) int { return strings.Count(said.String(), s) }
		eventually(t, "the log says why new titles wait", func() bool { return count(titlesWait) == 1 })
		<-time.After(200 * time.Millisecond)
		if count(enricherReads) != 0 || count(titlesWait) != 1 {
			t.Fatalf("without a key: the enricher started %d times, the log said why %d times, want 0 and 1",
				count(enricherReads), count(titlesWait))
		}
		save(st)
		eventually(t, "the enricher reads once the key is saved", func() bool { return count(enricherReads) == 1 })
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_settings WHERE key = 'tmdb.api_key'`)
		eventually(t, "the log says again why new titles wait", func() bool { return count(titlesWait) == 2 })
		save(st)
		eventually(t, "the enricher reads again", func() bool { return count(enricherReads) == 2 })
	})
}
