package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Each of the SSH bastion's calls has its own capability (EXC-966).
func TestRequiredCapability_SSHBastionCalls(t *testing.T) {
	for path, want := range map[string]string{
		"/internal/ssh/authorize": "sshbastion:authorize",
		"/internal/ssh/recheck":   "sshbastion:recheck",
		"/internal/ssh/report":    "sshbastion:report",
	} {
		got, ok := RequiredCapability(http.MethodPost, path)
		if !ok || got.String() != want {
			t.Errorf("%s: %v %v", path, got, ok)
		}
		if got, ok := RequiredCapability(http.MethodGet, path); ok {
			t.Errorf("GET %s granted %v", path, got)
		}
	}
	for want, got := range map[string]auth.Capability{
		"sshbastion:authorize": SSHBastionAuthorizeCapability(),
		"sshbastion:recheck":   SSHBastionRecheckCapability(),
		"sshbastion:report":    SSHBastionReportCapability(),
	} {
		if got.String() != want {
			t.Errorf("%s = %s", want, got)
		}
	}
}

// The long-poll is a GET and needs the recheck capability; nothing else reads it.
func TestRequiredCapability_SSHBastionEventsIsAGetOnly(t *testing.T) {
	if got, ok := RequiredCapability(http.MethodGet, "/internal/ssh/events"); !ok || got.String() != "sshbastion:recheck" {
		t.Errorf("GET events: %v %v", got, ok)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if got, ok := RequiredCapability(method, "/internal/ssh/events"); ok {
			t.Errorf("%s events granted %v", method, got)
		}
	}
	for _, path := range []string{"/internal/ssh/other", "/internal/ssh", "/internal/ssh/authorize/x"} {
		if got, ok := RequiredCapability(http.MethodPost, path); ok {
			t.Errorf("%s granted %v", path, got)
		}
	}
}

// The bastion's token reaches its own calls and nothing else; one capability
// does not open another call.
func TestSSHBastionTokenIsAdmittedOnlyToItsCalls(t *testing.T) {
	bastion := &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{"sshbastion:authorize"}}
	if code, reached := serveWithToken(t, bastion, http.MethodPost, "/internal/ssh/authorize"); code != http.StatusOK || !reached {
		t.Fatalf("its own call = %d reached=%v", code, reached)
	}
	for _, path := range []string{"/internal/ssh/recheck", "/internal/ssh/report", "/internal/s3gateway/authorize", "/internal/email/send"} {
		if code, reached := serveWithToken(t, bastion, http.MethodPost, path); code != http.StatusForbidden || reached {
			t.Errorf("%s = %d reached=%v", path, code, reached)
		}
	}
}
