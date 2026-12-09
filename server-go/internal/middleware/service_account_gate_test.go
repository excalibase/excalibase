package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	serviceAccountRefusal = `{"error":"a service account may not call this endpoint"}`
	policedPath           = "/api/postgres/catalog"
	publicPath            = "/healthz"
)

func asServiceAccount(r *http.Request) *http.Request {
	ctx := auth.WithServiceAccountPrincipal(r.Context(), auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: "org-1"})
	return r.WithContext(ctx)
}

// answerOf is a decider that gives one fixed answer and remembers what it was asked.
type answerOf struct {
	answer decision.Decision
	asked  []decision.AccountRequest
}

func (a *answerOf) Decide(_ context.Context, req decision.AccountRequest) decision.Decision {
	a.asked = append(a.asked, req)
	return a.answer
}

var allowed = decision.Decision{Allowed: true, Action: "app:Deploy", Target: decision.Resource{ProjectID: "prj-1", PathID: "proj-key"}}

type accountGateSeen struct {
	reached bool
	has     bool
	permit  auth.ServiceAccountPermit
}

func accountGateProbe(into *accountGateSeen) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		into.reached = true
		_, into.has = auth.GetServiceAccountPrincipal(r.Context())
		into.permit, _ = auth.ServiceAccountPermitOf(r.Context())
	})
}

func serveGate(decider AccountDecider, method, path string, mutate func(*http.Request) *http.Request) (*httptest.ResponseRecorder, accountGateSeen) {
	var seen accountGateSeen
	req := httptest.NewRequest(method, path, nil)
	if mutate != nil {
		req = mutate(req)
	}
	rec := httptest.NewRecorder()
	ServiceAccountGate(decider)(accountGateProbe(&seen)).ServeHTTP(rec, req)
	return rec, seen
}

func TestServiceAccountGateRefusesAPolicedRowWithoutTheMark(t *testing.T) {
	decider := &answerOf{answer: allowed}
	rec, seen := serveGate(decider, http.MethodGet, "/api/auth/tokens/", asServiceAccount)
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != serviceAccountRefusal || seen.reached || len(decider.asked) != 0 {
		t.Fatalf("%d %q reached=%v asked=%d", rec.Code, rec.Body, seen.reached, len(decider.asked))
	}
}

func TestServiceAccountGateRefusesWhatNoRowNames(t *testing.T) {
	for _, path := range []string{"/api/nothing/here", "/", "/api/auth/me/../tokens", "/mcp/extra"} {
		if rec, seen := serveGate(&answerOf{answer: allowed}, http.MethodGet, path, asServiceAccount); rec.Code != http.StatusForbidden || seen.reached {
			t.Errorf("%s: %d reached=%v", path, rec.Code, seen.reached)
		}
	}
}

func TestServiceAccountGateRefusesEveryMethodOfAPolicedRow(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch, http.MethodPut, http.MethodHead} {
		if rec, seen := serveGate(&answerOf{answer: allowed}, method, "/mcp", asServiceAccount); rec.Code != http.StatusForbidden || seen.reached {
			t.Errorf("%s /mcp: %d reached=%v", method, rec.Code, seen.reached)
		}
	}
}

func TestServiceAccountGateLetsAPublicRowAnswerAsForAnyone(t *testing.T) {
	rec, seen := serveGate(&answerOf{}, http.MethodGet, publicPath, asServiceAccount)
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
	if rec, seen := serveGate(&answerOf{answer: allowed}, http.MethodGet, policedPath, escaped); rec.Code != http.StatusForbidden || seen.reached {
		t.Fatalf("escaped path: %d reached=%v", rec.Code, seen.reached)
	}
	hidden := func(r *http.Request) *http.Request {
		r.URL.Path, r.URL.RawPath = publicPath, "/api/auth/me"
		return asServiceAccount(r)
	}
	if rec, seen := serveGate(&answerOf{answer: allowed}, http.MethodGet, publicPath, hidden); rec.Code != http.StatusForbidden || seen.reached {
		t.Fatalf("decoded path names a public row, the router routes the raw one: %d reached=%v", rec.Code, seen.reached)
	}
}

func TestServiceAccountGateRefusesAPathWithADotSegmentOrAnEscapedId(t *testing.T) {
	for _, path := range []string{"/api/projects/prj-1/./services", "/api/projects/prj-1/%2e%2e/services", "/api/projects/prj-1%2Fx/services"} {
		decider := &answerOf{answer: allowed}
		rec, seen := serveGate(decider, http.MethodGet, path, func(r *http.Request) *http.Request {
			r.URL.RawPath = path
			return asServiceAccount(r)
		})
		if seen.reached || len(decider.asked) != 0 || rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d reached=%v asked=%d", path, rec.Code, seen.reached, len(decider.asked))
		}
	}
}

func TestServiceAccountGateLeavesEveryoneElseAlone(t *testing.T) {
	user := func(r *http.Request) *http.Request {
		return r.WithContext(auth.SetUser(r.Context(), &domain.User{ID: "u1"}))
	}
	for name, mutate := range map[string]func(*http.Request) *http.Request{"anonymous": nil, "user": user} {
		decider := &answerOf{}
		if rec, seen := serveGate(decider, http.MethodGet, policedPath, mutate); rec.Code != http.StatusOK || !seen.reached || len(decider.asked) != 0 {
			t.Errorf("%s: %d reached=%v", name, rec.Code, seen.reached)
		}
	}
}

func TestServiceAccountGateReachesTheHandlerOnlyOnAnAllowAndGivesItThePermit(t *testing.T) {
	decider := &answerOf{answer: allowed}
	rec, seen := serveGate(decider, http.MethodGet, policedPath, asServiceAccount)
	if rec.Code != http.StatusOK || !seen.reached || !seen.has {
		t.Fatalf("allowed: %d reached=%v", rec.Code, seen.reached)
	}
	want := auth.ServiceAccountPermit{AccountID: "sa-1", OrgID: "org-1", ProjectID: "prj-1", TargetID: "proj-key", Action: "app:Deploy"}
	if seen.permit != want {
		t.Errorf("permit %+v, want %+v", seen.permit, want)
	}
	if len(decider.asked) != 1 || decider.asked[0].AccountID != "sa-1" || decider.asked[0].OrgID != "org-1" || decider.asked[0].Match.Row.Pattern != policedPath {
		t.Errorf("the decider was asked %+v", decider.asked)
	}
}

func TestServiceAccountGateAnswersADenyInAPersonsWordsAndNeverReachesTheHandler(t *testing.T) {
	cases := map[int]string{
		http.StatusNotFound:           `{"error":"project not found"}`,
		http.StatusForbidden:          `{"error":"insufficient permissions"}`,
		http.StatusServiceUnavailable: `{"error":"service temporarily unavailable"}`,
	}
	for status, body := range cases {
		rec, seen := serveGate(&answerOf{answer: decision.Decision{Status: status, Reason: decision.ReasonExplicitDeny}}, http.MethodGet, policedPath, asServiceAccount)
		if rec.Code != status || strings.TrimSpace(rec.Body.String()) != body || seen.reached {
			t.Errorf("%d: got %d %q reached=%v", status, rec.Code, rec.Body, seen.reached)
		}
	}
}

func TestServiceAccountGateWithNoDeciderRefusesEveryAccount(t *testing.T) {
	rec, seen := serveGate(nil, http.MethodGet, policedPath, asServiceAccount)
	if rec.Code != http.StatusServiceUnavailable || seen.reached {
		t.Fatalf("%d reached=%v", rec.Code, seen.reached)
	}
}

func gateOverRows(rows map[string]routepolicy.Row, mutate func(*http.Request) *http.Request) (*httptest.ResponseRecorder, accountGateSeen) {
	var seen accountGateSeen
	lookup := func(_, path string) (routepolicy.Match, bool) {
		row, found := rows[path]
		return routepolicy.Match{Row: row}, found
	}
	req := mutate(httptest.NewRequest(http.MethodGet, "/yes", nil))
	rec := httptest.NewRecorder()
	serviceAccountGateOver(lookup, &answerOf{answer: allowed})(accountGateProbe(&seen)).ServeHTTP(rec, req)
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
