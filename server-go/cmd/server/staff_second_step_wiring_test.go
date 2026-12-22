package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// staffOnlyPath is a platform-admin-only read that answers on both kinds of install.
const staffOnlyPath = "/api/auth/users/"

// staffRouter is the matrix router; when held, the platform admin has no two-step sign-in.
func staffRouter(t *testing.T, cfg config.AppConfig, held bool) (http.Handler, callers, callers) {
	t.Helper()
	router, who, admins, _ := buildMatrixPlatform(t, cfg, func(_ *handlerDeps, platform *fakePlatform) {
		platform.noSecondStep = map[string]bool{matrixAdminID: held}
	})
	return router, who, admins
}

// heldAtEnrolment says the staff rule refused the call; any other answer is the route's own.
func heldAtEnrolment(w *httptest.ResponseRecorder) bool {
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code == http.StatusForbidden && body["code"] == auth.ErrCodeSecondStepEnrolmentRequired
}

func staffCall(router http.Handler, method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// EXC-990: on cloud, a platform admin without two-step sign-in reaches nothing but its set-up, with any credential.
func TestCloudHoldsAnAdminWithoutTwoStepAtEnrolment(t *testing.T) {
	router, who, admins := staffRouter(t, config.AppConfig{DeploymentMode: "cloud"}, true)
	for _, caller := range []string{callerAdminSession, callerAdminWrite, callerAdminReadOnly} {
		if w := staffCall(router, http.MethodGet, staffOnlyPath, admins[caller]); !heldAtEnrolment(w) {
			t.Fatalf("%s: want 403 %s, got %d %s", caller, auth.ErrCodeSecondStepEnrolmentRequired, w.Code, w.Body.String())
		}
	}
	w := staffCall(router, http.MethodGet, "/api/auth/me", admins[callerAdminSession])
	var me map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &me)
	if w.Code != http.StatusOK || me["mfaEnrollmentRequired"] != true {
		t.Fatalf("who-am-I stays open and says why: %d %s", w.Code, w.Body.String())
	}
	if w := staffCall(router, http.MethodGet, "/api/auth/mfa/", admins[callerAdminSession]); heldAtEnrolment(w) {
		t.Fatalf("the set-up status is reachable past the rule: %d %s", w.Code, w.Body.String())
	}
	if w := staffCall(router, http.MethodGet, "/api/orgs/", who[callerDeveloper]); heldAtEnrolment(w) {
		t.Fatalf("a customer is never held: %d %s", w.Code, w.Body.String())
	}
}

func TestCloudLetsAnAdminWithTwoStepThrough(t *testing.T) {
	router, _, admins := staffRouter(t, config.AppConfig{DeploymentMode: "cloud"}, false)
	if w := staffCall(router, http.MethodGet, staffOnlyPath, admins[callerAdminSession]); heldAtEnrolment(w) || w.Code == http.StatusServiceUnavailable {
		t.Fatalf("an enrolled admin passes: %d %s", w.Code, w.Body.String())
	}
}

func TestSelfHostKeepsTwoStepOptionalForAdmins(t *testing.T) {
	t.Setenv("STUDIO_STAFF_REQUIRE_TWO_STEP", "")
	router, _, admins := staffRouter(t, config.AppConfig{DeploymentMode: "selfhosted"}, true)
	if w := staffCall(router, http.MethodGet, staffOnlyPath, admins[callerAdminSession]); heldAtEnrolment(w) || w.Code == http.StatusServiceUnavailable {
		t.Fatalf("self-host without the switch keeps today's behaviour: %d %s", w.Code, w.Body.String())
	}
	t.Setenv("STUDIO_STAFF_REQUIRE_TWO_STEP", "true")
	router, _, admins = staffRouter(t, config.AppConfig{DeploymentMode: "selfhosted"}, true)
	if w := staffCall(router, http.MethodGet, staffOnlyPath, admins[callerAdminSession]); !heldAtEnrolment(w) {
		t.Fatalf("self-host with the switch on holds the admin: %d %s", w.Code, w.Body.String())
	}
}

// EXC-1125: a self-hosted install that sets the switch (single host and the chart now do) holds a password-only
// admin on the operator console too, not only on the auth routes; with the switch unset it is served as before.
func TestSelfHostSwitchHoldsPasswordOnlyAdminOnTheConsole(t *testing.T) {
	const consolePath = "/api/admin/projects"
	t.Setenv("STUDIO_STAFF_REQUIRE_TWO_STEP", "true")
	router, _, admins := staffRouter(t, config.AppConfig{DeploymentMode: "selfhosted"}, true)
	if w := staffCall(router, http.MethodGet, consolePath, admins[callerAdminSession]); !heldAtEnrolment(w) {
		t.Fatalf("password-only admin on %s with the switch on: want 403 %s, got %d %s", consolePath, auth.ErrCodeSecondStepEnrolmentRequired, w.Code, w.Body.String())
	}
	router, _, admins = staffRouter(t, config.AppConfig{DeploymentMode: "selfhosted"}, false)
	if w := staffCall(router, http.MethodGet, consolePath, admins[callerAdminSession]); heldAtEnrolment(w) {
		t.Fatalf("control: an enrolled admin on %s passes the rule: %d %s", consolePath, w.Code, w.Body.String())
	}
	t.Setenv("STUDIO_STAFF_REQUIRE_TWO_STEP", "false")
	router, _, admins = staffRouter(t, config.AppConfig{DeploymentMode: "selfhosted"}, true)
	if w := staffCall(router, http.MethodGet, consolePath, admins[callerAdminSession]); heldAtEnrolment(w) {
		t.Fatalf("the deliberate off switch leaves the console to its own rules: %d %s", w.Code, w.Body.String())
	}
}
