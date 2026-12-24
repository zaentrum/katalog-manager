package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// startedService is the service of the v2 layout over st, its library at lib,
// wired and started as run does it, and served.
func startedService(t *testing.T, st *store.Store, lib string) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	for k, v := range map[string]string{
		"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "TMDB_API_KEY": "", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
		"TMDB_REFRESH_INTERVAL": "off", "KATALOG_RETRY_INTERVAL": "off", "SCANNER_NFS_ROOT": dir + "/media",
		"PACKAGES_ROOT": dir + "/packages", "LIBRARY_ROOT": lib, "EXTRAS_ROOT": "", "WORK_ROOT": "", "ARRIVALS_ROOT": "",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	every := library.WorkTreeEvery
	library.WorkTreeEvery = 20 * time.Millisecond
	t.Cleanup(func() { library.WorkTreeEvery = every })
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
	srv := httptest.NewServer(svc.handler)
	t.Cleanup(srv.Close)
	return srv
}

func asked(t *testing.T, srv *httptest.Server, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A catalog that holds titles, started while the library's volume is away,
// makes no folder in its mount point, starts and answers, and says of the
// default folder that it can't be reached. Once the volume is back, the
// folders are made without a restart.
func TestACatalogInUseStartsBesideAVolumeThatIsAway(t *testing.T) {
	st := storetest.OpenBeforeLibraries(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	// The first libraries of a catalog that holds titles, and what comes after.
	for _, ensure := range []func(context.Context) error{st.EnsureLibraries, st.EnsureSourceFolders, st.EnsureLibraryScans,
		st.EnsureLibraryWatches, st.EnsureCollections, st.EnsureFilmSeries, st.EnsureSidecarFiles, st.EnsureHandedOver,
		st.EnsureTitleFields} {
		if err := ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	lib := t.TempDir() // the mount point, left empty
	srv := startedService(t, st, lib)

	nothing := func() {
		t.Helper()
		if in, err := os.ReadDir(lib); err != nil || len(in) != 0 {
			t.Fatalf("made in the mount point: %v, %v", in, err)
		}
	}
	nothing()
	if code, _ := asked(t, srv, http.MethodGet, "/healthz", ""); code != http.StatusOK {
		t.Errorf("/healthz: %d", code)
	}
	const folders = `{"query": "{ libraries { folders { isDefault reachable unreachableReason } } }"}`
	says := func(want string) {
		t.Helper()
		if _, got := asked(t, srv, http.MethodPost, "/query", folders); !strings.Contains(got, want) {
			t.Errorf("the folders: %s, want %s", got, want)
		}
	}
	says(`{"isDefault":true,"reachable":false,"unreachableReason":"The folder can't be reached."}`)
	time.Sleep(200 * time.Millisecond) // it is looked at again and again
	nothing()

	// The volume is back, with what it holds.
	if err := os.Mkdir(lib+"/movies", 0o775); err != nil {
		t.Fatal(err)
	}
	const back = `{"isDefault":true,"reachable":true,"unreachableReason":null}`
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, legacy := os.Stat(lib + "/.work/legacy") // the last one made
		if _, state := asked(t, srv, http.MethodPost, "/query", folders); legacy == nil && strings.Contains(state, back) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("once the volume is back: the last folder %v", legacy)
		}
	}
	if fi, err := os.Stat(lib + "/.work/incoming"); err != nil || !fi.IsDir() {
		t.Errorf("the arrivals: %v", err)
	}
}

// A new installation, its root empty, has its folders once it has started.
func TestANewCatalogStartsWithItsFolders(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	lib := t.TempDir()
	startedService(t, st, lib)
	for _, d := range []string{"incoming", "extras", "replace", "inbox", "staging", "trash", "quarantine", "migration", "legacy"} {
		if fi, err := os.Stat(lib + "/.work/" + d); err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", d, err)
		}
	}
}
