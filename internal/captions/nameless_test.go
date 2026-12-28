package captions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// askNamed is ask of a worker that asks for names, with the volume media at share.
func (c *scanCatalog) askNamed(t *testing.T, share string) (cl Claim) {
	t.Helper()
	r := chi.NewRouter()
	r.With(filenames.Answers(config.Config{Share: share})).Post("/api/captions/claim", func(_ http.ResponseWriter, r *http.Request) {
		var err error
		if cl, err = c.svc.Ask(r.Context(), Asker{Worker: "analyzer-0", Limit: 1, Scan: true}); err != nil {
			t.Error(err)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/api/captions/claim", nil)
	req.Header.Set(filenames.Header, "1")
	r.ServeHTTP(httptest.NewRecorder(), req)
	return cl
}

// An original without a name is not handed out for a scan to who asks for names,
// and the one behind it is, in the same claim; nothing is noted of it.
func TestL_C38_NoScanOfAnOriginalWithoutANameIsHandedOut(t *testing.T) {
	c := newScanCatalog(t)
	c.set(t, SettingScan, "on")
	odd, good := c.film(t, "f1", "h264", true), c.film(t, "f2", "h264", true)
	c.readFirst(t, odd, good)
	at := filepath.Join(filepath.Dir(odd.media), "Caf\uFFFD.mkv")
	if err := os.Rename(odd.media, at); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $1 WHERE id = $2`, at, odd.source)
	before := odd.row(t)
	share := filepath.Dir(filepath.Dir(odd.media))

	cl := c.askNamed(t, share)
	if len(cl.Items) != 1 || !cl.Items[0].Scan || cl.Items[0].SourceID != good.source {
		t.Fatalf("the claim: %+v, want the scan of the one behind", cl)
	}
	if _, err := good.put(t, c.svc, cl.Items[0].Token, good.with); err != nil {
		t.Fatal(err)
	}
	if cl = c.askNamed(t, share); len(cl.Items) != 0 || !strings.Contains(cl.Idle, "no original waits for a scan") {
		t.Errorf("the claim: %+v, and only the one without a name is left", cl)
	}
	if now := odd.row(t); now != before {
		t.Errorf("noted of it: %+v, it was %+v", now, before)
	}
	if cl, err := c.svc.Ask(context.Background(), Asker{Worker: "analyzer-0", Limit: 1, Scan: true}); err != nil || len(cl.Items) != 1 ||
		cl.Items[0].Path != at {
		t.Errorf("with full paths: %+v, %v; want its scan", cl, err)
	}
}
