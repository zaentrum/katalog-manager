package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The service as run wires it keeps the key of a call of a command that
// declares one: an administrator's call made twice with one key is carried out
// once, and answered alike; without a key it is carried out each time.
func TestTheServiceKeepsTheKeyOfACall(t *testing.T) {
	st := storetest.Open(t)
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
	t.Cleanup(cancel)
	svc, err := wire(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	srv := httptest.NewServer(svc.handler)
	t.Cleanup(srv.Close)
	admin := iss.Admin(t)

	// The command's call as it is declared.
	var declared struct {
		Commands []struct {
			Name string `json:"name"`
			Body struct {
				Query string `json:"query"`
			} `json:"body"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(capability.Descriptor(), &declared); err != nil {
		t.Fatal(err)
	}
	var document string
	for _, c := range declared.Commands {
		if c.Name == "retry all" {
			document = c.Body.Query
		}
	}
	quoted, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	call := func(key string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/manage/query",
			strings.NewReader(`{"query":`+string(quoted)+`,"variables":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+admin)
		if key != "" {
			req.Header.Set(automation.KeyHeader, key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	failed := func() {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'failed' WHERE item_id = 'm1'`)
	}
	storetest.AddItem(t, st, "m1", "movie", "A Film That Failed", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, attempts, createdat, modifiedat)
		VALUES ('s1', 'm1', 'enrich', 'failed', 1, now(), now())`)

	code, first := call("k1")
	if code != http.StatusOK || !strings.Contains(first, `"retried":1`) {
		t.Fatalf("the first call: %d %s", code, first)
	}
	failed()
	if code, again := call("k1"); code != http.StatusOK || again != first {
		t.Errorf("made again with the key: %d %s", code, again)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE status = 'failed'`); n != 1 {
		t.Errorf("the second call retried: %d steps are failed", n)
	}
	for range 2 {
		if code, b := call(""); code != http.StatusOK || !strings.Contains(b, `"retried":1`) {
			t.Errorf("without a key: %d %s", code, b)
		}
		failed()
	}
}
