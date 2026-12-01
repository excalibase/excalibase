package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// EXC-762: POST /api/provision/{projectId}/retry builds infrastructure on a
// failed project. Each rule is stated here beside the test, not read from the
// route table.

const retryPath = "/api/provision/" + matrixProjectA + "/retry"

func failedProjectHarness(t *testing.T) (*regressionHarness, func(name string) principal) {
	t.Helper()
	h, principals := policyRouterWith(t, func(inst *domain.DatabaseInstance) {
		inst.Status, inst.CurrentStage = "FAILED", domain.StageFailed
		inst.DBType, inst.DeploymentMode = domain.PostgreSQL, domain.ModeK8s
	})
	harness := &regressionHarness{policyHarness: h, principals: principals}
	return harness, func(name string) principal { return harness.who(t, name) }
}

func TestOnlyAnAdminOfTheOwningOrgReachesTheRetry(t *testing.T) {
	h, who := failedProjectHarness(t)
	refused := map[string]int{
		"anonymous":                http.StatusUnauthorized,
		"orgViewer":                http.StatusForbidden,
		"orgDeveloper":             http.StatusForbidden,
		"orgAdminReadOnlyPAT":      http.StatusForbidden,
		"otherOrgMember":           http.StatusNotFound,
		"platformAdmin":            http.StatusNotFound,
		"platformAdminReadOnlyPAT": http.StatusForbidden,
	}
	for name, want := range refused {
		code, body := h.send(http.MethodPost, retryPath, who(name).token, nil)
		if !refusedAs(want, code, body) {
			t.Errorf("%s: got %d %.80q, want a gate refusal with %d", name, code, body, want)
		}
	}
	for _, name := range []string{"orgAdmin", "orgOwner"} {
		code, body := h.send(http.MethodPost, retryPath, who(name).token, nil)
		if refusedByGate(code, body) {
			t.Errorf("%s: the gate refused an admin of the owning org: %d %.80q", name, code, body)
		}
	}
}

func TestACallerOfAnotherOrgCannotTellWhetherAProjectFailed(t *testing.T) {
	h, who := failedProjectHarness(t)
	failed, failedBody := h.send(http.MethodPost, retryPath, who("otherOrgMember").token, nil)
	missing, missingBody := h.send(http.MethodPost, "/api/provision/no-such-project/retry", who("otherOrgMember").token, nil)
	if failed != missing || failedBody != missingBody {
		t.Fatalf("a failed project answers %d %q, a missing one %d %q: the outsider learns which exists", failed, failedBody, missing, missingBody)
	}
}

func TestASuspendedAccountCannotRetry(t *testing.T) {
	h, who := failedProjectHarness(t)
	reseed := h.reseed
	h.reseed = func() {
		reseed()
		for _, user := range h.platform.Users {
			user.Active = false
		}
	}
	for _, name := range []string{"orgAdmin", "orgOwner", "platformAdmin"} {
		code, body := h.send(http.MethodPost, retryPath, who(name).token, nil)
		if !unauthenticated(code, body) {
			t.Errorf("suspended %s: got %d %.80q, want 401", name, code, body)
		}
	}
}

func TestAMemberOfASuspendedOwnersOrgCannotRetry(t *testing.T) {
	suspended, token := suspendedMatrix(t, true)
	code, body := suspendedRequest(suspended, http.MethodPost, retryPath, token)
	if code != http.StatusForbidden || !strings.Contains(body, orgguard.Message) {
		t.Fatalf("got %d %q, want 403 %q", code, body, orgguard.Message)
	}
	good, goodToken := suspendedMatrix(t, false)
	if _, body := suspendedRequest(good, http.MethodPost, retryPath, goodToken); strings.Contains(body, orgguard.Message) {
		t.Fatalf("an org in good standing was refused as suspended: %q", body)
	}
}

// The retry takes no project from its body: the path names the project, and an
// id of another tenant in the body changes nothing.
func TestTheRetryIgnoresAProjectNamedInItsBody(t *testing.T) {
	h, who := failedProjectHarness(t)
	code, body := h.send(http.MethodPost, "/api/provision/"+matrixProjectB+"/retry", who("orgAdmin").token, nil)
	if !refusedAs(http.StatusNotFound, code, body) {
		t.Fatalf("org A's admin on org B's project: got %d %.80q, want 404", code, body)
	}
}
