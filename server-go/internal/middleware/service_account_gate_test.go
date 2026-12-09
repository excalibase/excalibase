package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	serviceAccountRefusal = `{"error":"a service account may not call this endpoint"}`
	policedPath           = "/api/auth/me"
	publicPath            = "/healthz"
)

func asServiceAccount(r *http.Request) *http.Request {
	ctx := auth.WithServiceAccountPrincipal(r.Context(), auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: "org-1"})
	return r.WithContext(ctx)
}

type accountGateSeen struct {
	reached bool
	has     bool
}

func accountGateProbe(into *accountGateSeen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		into.reached = true
		_, into.has = auth.GetServiceAccountPrincipal(r.Context())
	})
}

func serveGate(method, path string, mutate func(*http.Request) *http.Request) (*httptest.ResponseRecorder, accountGateSeen) {
	var seen accountGateSeen
	req := httptest.NewRequest(method, path, nil)
	if mutate != nil {
		req = mutate(req)
	}
	rec := httptest.NewRecorder()
	ServiceAccountGate(accountGateProbe(&seen)).ServeHTTP(rec, req)
	return rec, seen
}

func TestServiceAccountGateRefusesAPolicedRowWithoutTheMark(t *testing.T) {
	rec, seen := serveGate(http.MethodGet, policedPath, asServiceAccount)
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != serviceAccountRefusal || seen.reached {
		t.Fatalf("%d %q reached=%v", rec.Code, rec.Body, seen.reached)
	}
}

func TestServiceAccountGateRefusesWhatNoRowNames(t *testing.T) {
	for _, path := range []string{"/api/nothing/here", "/", "/api/auth/me/../tokens", "/mcp/extra"} {
		if rec, seen := serveGate(http.MethodGet, path, asServiceAccount); rec.Code != http.StatusForbidden || seen.reached {
			t.Errorf("%s: %d reached=%v", path, rec.Code, seen.reached)
		}
	}
}

func TestServiceAccountGateRefusesEveryMethodOfAPolicedRow(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch, http.MethodPut, http.MethodHead} {
		if rec, seen := serveGate(method, "/mcp", asServiceAccount); rec.Code != http.StatusForbidden || seen.reached {
			t.Errorf("%s /mcp: %d reached=%v", method, rec.Code, seen.reached)
		}
	}
}

func TestServiceAccountGateLetsAPublicRowAnswerAsForAnyone(t *testing.T) {
	rec, seen := serveGate(http.MethodGet, publicPath, asServiceAccount)
	if rec.Code != http.StatusOK || !seen.reached {
		t.Fatalf("public route: %d reached=%v", rec.Code, seen.reached)
	}
	if seen.has {
		t.Fatal("a public route saw the service account")
	}
}

func TestServiceAccountGateReadsThePathTheRouterWillRoute(t *testing.T) {
	escaped := func(r *http.Request) *http.Request {
		r.URL.RawPath = "/api/auth%2Fme"
		return asServiceAccount(r)
	}
	if rec, seen := serveGate(http.MethodGet, policedPath, escaped); rec.Code != http.StatusForbidden || seen.reached {
		t.Fatalf("escaped path: %d reached=%v", rec.Code, seen.reached)
	}
	hidden := func(r *http.Request) *http.Request {
		r.URL.Path, r.URL.RawPath = publicPath, "/api/auth/me"
		return asServiceAccount(r)
	}
	if rec, seen := serveGate(http.MethodGet, publicPath, hidden); rec.Code != http.StatusForbidden || seen.reached {
		t.Fatalf("decoded path names a public row, the router routes the raw one: %d reached=%v", rec.Code, seen.reached)
	}
}

func TestServiceAccountGateLeavesEveryoneElseAlone(t *testing.T) {
	user := func(r *http.Request) *http.Request {
		return r.WithContext(auth.SetUser(r.Context(), &domain.User{ID: "u1"}))
	}
	for name, mutate := range map[string]func(*http.Request) *http.Request{"anonymous": nil, "user": user} {
		if rec, seen := serveGate(http.MethodGet, policedPath, mutate); rec.Code != http.StatusOK || !seen.reached {
			t.Errorf("%s: %d reached=%v", name, rec.Code, seen.reached)
		}
	}
}

func gateOverRows(rows map[string]routepolicy.Row, mutate func(*http.Request) *http.Request) (*httptest.ResponseRecorder, accountGateSeen) {
	var seen accountGateSeen
	lookup := func(_, path string) (routepolicy.Row, bool) {
		row, found := rows[path]
		return row, found
	}
	req := mutate(httptest.NewRequest(http.MethodGet, "/yes", nil))
	rec := httptest.NewRecorder()
	serviceAccountGateOver(lookup)(accountGateProbe(&seen)).ServeHTTP(rec, req)
	return rec, seen
}

func TestRowWithoutServiceAccountMarkAnswers403(t *testing.T) {
	rows := map[string]routepolicy.Row{
		"/yes":     {Auth: routepolicy.AuthSession, ServiceAccount: true},
		"/no":      {Auth: routepolicy.AuthSession},
		"/unclass": {},
	}
	for path, wantReached := range map[string]bool{"/yes": true, "/no": false, "/unclass": false, "/unknown": false} {
		rec, seen := gateOverRows(rows, func(r *http.Request) *http.Request {
			r.URL.Path = path
			return asServiceAccount(r)
		})
		if seen.reached != wantReached || (!wantReached && rec.Code != http.StatusForbidden) {
			t.Errorf("%s: %d reached=%v", path, rec.Code, seen.reached)
		}
		if wantReached && !seen.has {
			t.Errorf("%s: a row that says yes lost the principal", path)
		}
	}
}
