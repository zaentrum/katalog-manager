package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// An automation is no admin, no worker and no addon, and no route that takes a
// person's bearer is its: its commands are GraphQL operations.
func TestAnAutomationIsNobodyElse(t *testing.T) {
	pol := Policy{AdminRole: "zaentrum-admin", AddonRole: "zaentrum-addon"}
	a := Automation{Name: "ops.nightly", Run: "r1", Step: "s1", Call: 1}
	p := a.Principal()
	if pol.IsAdmin(p) || pol.IsService(p) || pol.IsAddon(p) {
		t.Error("an automation is taken for somebody else")
	}
	for _, access := range []Access{Viewer, Worker, Ingest, Addon} {
		if pol.Allows(p, access) {
			t.Errorf("an automation is allowed %v", access)
		}
	}
	for _, access := range []Access{Viewer, Admin, Worker, Ingest, Addon} {
		h := pol.Require(access)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Errorf("an automation reached a route for %v", access)
		}))
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%v: %d", access, w.Code)
		}
	}
}
