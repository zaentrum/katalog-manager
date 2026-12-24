package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/captions"
)

// askedCaptions notes what it is asked and answers err.
type askedCaptions struct {
	asker  captions.Asker
	called string
	err    error
}

func (a *askedCaptions) Ask(_ context.Context, as captions.Asker) (captions.Claim, error) {
	a.asker = as
	return captions.Claim{Items: []captions.Job{{SourceID: "s1", Scan: as.Scan}}}, a.err
}

func (a *askedCaptions) Hold(_ context.Context, source, token string) (*captions.Read, error) {
	a.called = "hold " + source + " " + token
	return &captions.Read{}, a.err
}

func (a *askedCaptions) Record(_ context.Context, _ string, r captions.Report) (*captions.Read, error) {
	a.called = "record " + r.Token + " " + r.Reason
	return &captions.Read{}, a.err
}

// A claim says that its worker can make a scan with true alone, and its job
// asks for one so; one that says nothing gets a job as before.
func TestAClaimSaysThatItsWorkerCanScan(t *testing.T) {
	for body, can := range map[string]bool{`{"worker": "w", "limit": 1, "scan": true}`: true, `{"worker": "w", "limit": 1}`: false,
		`{"scan": false}`: false, `{"scan": "true"}`: false, `{"scan": 1}`: false, `{"scan": null}`: false} {
		a := &askedCaptions{}
		w := httptest.NewRecorder()
		(&Handlers{d: Deps{Captions: a}}).postCaptionsClaim(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK || a.asker.Scan != can || strings.Contains(w.Body.String(), `"scan"`) != can {
			t.Errorf("%s: %d %s, asked %+v; want scan %v", body, w.Code, w.Body, a.asker, can)
		}
	}
}

// The word that a scan goes on holds its claim, and is no report; the answers
// end the scan, or have its report sent again.
func TestTheWordOfAScanAndItsAnswers(t *testing.T) {
	for _, c := range []struct {
		body, called string
		err          error
		code         int
	}{
		{`{"token": "t", "scanning": true}`, "hold  t", nil, http.StatusOK},
		{`{"token": "t", "scanning": true}`, "hold  t", captions.ErrNotTheClaim, http.StatusConflict},
		{`{"token": "t", "scanning": true}`, "hold  t", captions.ErrScanOff, http.StatusGone},
		{`{"token": "t", "scanning": false}`, "record t ", nil, http.StatusOK},
		{`{"token": "t", "released": true, "reason": "away"}`, "record t away", nil, http.StatusOK},
		{`{"token": "t", "scanning": true, "original": {}}`, "record t ", captions.ErrLate, http.StatusRequestTimeout},
	} {
		a := &askedCaptions{err: c.err}
		w := httptest.NewRecorder()
		(&Handlers{d: Deps{Captions: a}}).putCaptions(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(c.body)))
		if w.Code != c.code || a.called != c.called {
			t.Errorf("%s: %d, %q; want %d, %q", c.body, w.Code, a.called, c.code, c.called)
		}
	}
}
