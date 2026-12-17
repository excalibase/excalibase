package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// notEnrolled is a two-step store that says every account has the second step off.
type notEnrolled struct{ storage.StudioMFAStore }

func (notEnrolled) StudioMFA(context.Context, string) (*domain.StudioMFA, error) { return nil, nil }

const (
	bulkBase    = "/api/admin/console/credits/bulk-grants"
	bulkPreview = bulkBase + "/preview"
	bulkBody    = `{"filter":{"createdBefore":"2026-12-18T00:00:00Z"},"amountCents":10000,"reason":"December goodwill credit","campaign":"dec-2026-goodwill","stepUpCode":"123456"}`
)

// creditsStaffRouter is a router that holds staff without two-step, with credits on; when held, the platform admin has no two-step sign-in.
func creditsStaffRouter(t *testing.T, held bool) (http.Handler, callers) {
	t.Helper()
	t.Setenv("STUDIO_STAFF_REQUIRE_TWO_STEP", "true")
	router, _, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		platform.noSecondStep = map[string]bool{matrixAdminID: held}
		deps.features = features.NewStatic(features.Credits)
	})
	return router, admins
}

type bulkCall struct{ method, path, body string }

func bulkCalls() []bulkCall {
	return []bulkCall{
		{http.MethodPost, bulkPreview, `{"filter":{"createdBefore":"2026-12-18T00:00:00Z"}}`},
		{http.MethodPost, bulkBase, bulkBody},
		{http.MethodGet, bulkBase, ""},
	}
}

func doBulk(router http.Handler, call bulkCall, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(call.method, call.path, strings.NewReader(call.body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	// The admin routes answer on the internal listener, where the admin host's fence stands aside.
	custommw.MarkInternalListener(router).ServeHTTP(w, req)
	return w
}

// EXC-1006: the bulk grant is the platform admin's own session, and nobody else's.
func TestBulkGrantRoutesAreForAPlatformAdminSessionOnly(t *testing.T) {
	router, who, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(*handlerDeps, *fakePlatform) {})
	for _, call := range bulkCalls() {
		if w := doBulk(router, call, who[callerDeveloper]); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a customer: %d %s", call.method, call.path, w.Code, w.Body.String())
		}
		if w := doBulk(router, call, admins[callerAdminWrite]); w.Code != http.StatusForbidden {
			t.Errorf("%s %s with an admin access token: %d %s", call.method, call.path, w.Code, w.Body.String())
		}
		if w := doBulk(router, call, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with no credential: %d", call.method, call.path, w.Code)
		}
	}
	for _, call := range []bulkCall{bulkCalls()[0], bulkCalls()[2]} {
		if w := doBulk(router, call, admins[callerAdminSession]); w.Code != http.StatusOK {
			t.Errorf("%s %s as an admin session: %d %s", call.method, call.path, w.Code, w.Body.String())
		}
	}
}

// The paired control for the refusal below: the same routes answer an admin who has two-step sign-in on.
func TestBulkGrantRoutesAreHeldForAnAdminWithoutTwoStep(t *testing.T) {
	held, heldAdmins := creditsStaffRouter(t, true)
	open, openAdmins := creditsStaffRouter(t, false)
	for _, call := range bulkCalls() {
		if w := doBulk(held, call, heldAdmins[callerAdminSession]); !heldAtEnrolment(w) {
			t.Errorf("%s %s without two-step: want the enrolment hold, got %d %s", call.method, call.path, w.Code, w.Body.String())
		}
		if w := doBulk(open, call, openAdmins[callerAdminSession]); heldAtEnrolment(w) {
			t.Errorf("%s %s with two-step: held at enrolment: %d %s", call.method, call.path, w.Code, w.Body.String())
		}
	}
}

// With no verifier wired the grants are refused, and with the admin's own two-step handler wired they ask for
// its code: the message tells the two apart.
func TestGrantsAskTheStudioTwoStepHandlerForTheCode(t *testing.T) {
	const unchecked = "cannot be checked"
	router, _, admins, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(*handlerDeps, *fakePlatform) {})
	if w := doBulk(router, bulkCalls()[1], admins[callerAdminSession]); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), unchecked) {
		t.Fatalf("no verifier: %d %s", w.Code, w.Body.String())
	}
	router, _, admins, _ = buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, _ *fakePlatform) {
		deps.studioMFAHandler = handler.NewStudioMFAHandler(notEnrolled{}, nil, nil)
	})
	w := doBulk(router, bulkCalls()[1], admins[callerAdminSession])
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), unchecked) || !strings.Contains(w.Body.String(), "two-step code is required") {
		t.Fatalf("the two-step handler is not asked for the code: %d %s", w.Code, w.Body.String())
	}
}
