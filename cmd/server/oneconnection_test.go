package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/chaptersdb"
	"github.com/zaentrum/katalog-manager/internal/compliance"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
	"github.com/zaentrum/katalog-manager/internal/tmdb"
)

// noLists answers TMDB's requests with empty lists, and passes on every other
// request.
type noLists struct{ next http.RoundTripper }

func (n noLists) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.themoviedb.org" {
		return n.next.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Request: r, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"page":1,"total_pages":1,"results":[]}`))}, nil
}

// adopted is the item of the migration's unit: a unit's id names a folder.
const adopted = "5f0c2a9e-1111-4222-8333-944455566677"

// katalog-manager#132: the service runs on a pool of one connection. Its jobs
// held one for their lock and waited for a second, which there never is: a
// pool as large as the service's ran out the same way once enough of them
// did. Here the service as wired is started on such a pool, every job that
// holds a lock runs beside the others, over and over, and requests are
// answered meanwhile. One job that keeps the connection for its lock again
// waits for good, and everything here with it.
func TestAPoolOfOneAnswersWhileEveryJobIsAtWork(t *testing.T) {
	transport := http.DefaultTransport
	http.DefaultTransport = noLists{transport}
	t.Cleanup(func() { http.DefaultTransport = transport })

	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES
		('s1', 'library.layout', 'v2'), ('s2', 'library.originals', 'delete-after-package'), ('s3', 'tmdb.api_key', 'a-key')`)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.StatusView(t, st) // the platform's, which the title list reads
	one := storetest.OneConn(t, st)

	iss := authtest.NewIssuer(t)
	dir := t.TempDir()
	for k, v := range map[string]string{
		"OIDC_ISSUER": iss.URL, "AUTH_DISABLED": "false", "STREAM_SIGNING_KEY": base64.StdEncoding.EncodeToString(streamKey),
		"SCANNER_NFS_ROOT": dir + "/media", "PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": dir + "/library",
		"EXTRAS_ROOT": dir + "/extras", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := wire(ctx, cfg, one)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	t.Cleanup(cancel) // the jobs stop before the pool closes
	svc.start(ctx)
	srv := httptest.NewServer(svc.handler)
	t.Cleanup(srv.Close)

	// The jobs, each on the service's pool as wire makes them.
	pool := one.Pool()
	steps := processing.New(pool).WithPolicy(cfg.RetryPolicy())
	check := compliance.New(one, cfg)
	list := library.NewRetireList(pool, cfg, steps, check)
	enricher := tmdb.New(one, cfg, steps, chaptersdb.New(cfg), func(ctx context.Context, key string) (string, bool) {
		row, err := one.GetSettingByKey(ctx, key)
		if err != nil || row == nil {
			return "", false
		}
		return row.ValueText, true
	})
	queue := retry.New(one, cfg.RetryPolicy(), nil, time.Hour)
	// a run with one unit to adopt, which it looks up and refuses
	units := filepath.Join(library.PathsOf(cfg).MigrationDir("run1"), "units")
	if err := os.MkdirAll(units, 0o755); err != nil {
		t.Fatal(err)
	}
	unit := `{"schema": "` + library.UnitSchema + `", "run": "run1", "itemId": "` + adopted + `", "type": "movie"}`
	if err := os.WriteFile(filepath.Join(units, adopted+".json"), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, adopted, "movie", "Another Film", "")
	migration, err := library.NewMigration(pool, cfg, "run1")
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]func(context.Context) error{
		"the projector": func(ctx context.Context) error {
			_, _, err := library.NewProjector(pool, cfg).Pass(ctx)
			return err
		},
		"the verifier": func(ctx context.Context) error {
			_, err := library.NewVerifier(pool, cfg).Pass(ctx)
			return err
		},
		"the retire job": func(ctx context.Context) error {
			_, err := library.NewRetirer(pool, cfg, steps).Pass(ctx)
			return err
		},
		"a list of originals to retire": func(ctx context.Context) error {
			if _, err := list.Start(ctx, library.ListRequest{Items: []string{"m1"}, DryRun: true, By: "admin"}); err != nil {
				// the dry run of the pass before still runs
				if refused := (*library.ListRefused)(nil); !errors.As(err, &refused) {
					return fmt.Errorf("start: %w", err)
				}
			}
			return list.Work(ctx)
		},
		"the compliance check": func(ctx context.Context) error {
			_, err := check.Pass(ctx)
			return err
		},
		"the change lists": func(ctx context.Context) error {
			_, err := enricher.SyncChanges(ctx, time.Now())
			return err
		},
		"the series of films":     func(ctx context.Context) error { return enricher.FilmSeriesPass(ctx) },
		"what matches still lack": func(ctx context.Context) error { return enricher.DueMatchesPass(ctx) },
		"the re-encode queue": func(ctx context.Context) error {
			_, err := queue.DrainQueue(ctx)
			return err
		},
		"a library's adoption": func(ctx context.Context) error {
			_, err := migration.Adopt(ctx, nil)
			return err
		},
	}

	var wg sync.WaitGroup
	for name, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 3 {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				err := job(ctx)
				late := ctx.Err()
				cancel()
				// another instance of the service's own holds the lock just now
				if err != nil && strings.Contains(err.Error(), "another instance is reading") {
					err = nil
				}
				if err != nil || late != nil {
					t.Errorf("%s, pass %d on a pool of one: %v (%v)", name, i+1, err, late)
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	client := &http.Client{Timeout: 20 * time.Second}
	admin := iss.Admin(t)
	// Each job and each request has its own limit; this one is for all of
	// them. A job that waits past its context for a second connection keeps
	// the pool from closing, so a test that only failed would hang on until
	// go test's own limit: the run ends here, saying where each goroutine is.
	late := time.After(60 * time.Second)
	hung := func() {
		stacks := make([]byte, 1<<20)
		panic(fmt.Sprintf("the jobs are not done after 60 seconds on a pool of one:\n%s",
			stacks[:runtime.Stack(stacks, true)]))
	}
	for answered, finished := 0, false; !finished; answered++ {
		select {
		case <-done:
			finished = true // one more, after the last job
		case <-late:
			hung()
		default:
		}
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/manage/titles.csv", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+admin)
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("request %d while the jobs are at work: %v", answered+1, err)
			break
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "A Film") {
			t.Errorf("request %d while the jobs are at work: %d %v %s", answered+1, resp.StatusCode, err, body)
			break
		}
	}
	select {
	case <-done:
	case <-late:
		hung()
	}
}
