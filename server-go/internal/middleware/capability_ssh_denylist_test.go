package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-966: the bastion pulls the address deny-list with its own capability.
func TestRequiredCapability_SSHBastionDenyList(t *testing.T) {
	got, ok := RequiredCapability(http.MethodGet, "/internal/ssh/denylist")
	if !ok || got.String() != "sshbastion:denylist:read" || got != SSHBastionDenyListReadCapability() {
		t.Fatalf("GET = %v %v", got, ok)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if got, ok := RequiredCapability(method, "/internal/ssh/denylist"); ok {
			t.Errorf("%s granted %v", method, got)
		}
	}
	for _, path := range []string{"/internal/ssh/denylist/x", "/internal/ssh/denylis", "/internal/ssh/denylistx"} {
		if got, ok := RequiredCapability(http.MethodGet, path); ok {
			t.Errorf("%s granted %v", path, got)
		}
	}
}

func TestSSHBastionDenyListTokenReachesOnlyTheList(t *testing.T) {
	deny := &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{"sshbastion:denylist:read"}}
	if code, reached := serveWithToken(t, deny, http.MethodGet, "/internal/ssh/denylist"); code != http.StatusOK || !reached {
		t.Fatalf("its own call = %d reached=%v", code, reached)
	}
	if code, reached := serveWithToken(t, deny, http.MethodGet, "/internal/ssh/keys"); code != http.StatusForbidden || reached {
		t.Errorf("the deny-list grant read the key list: %d", code)
	}
	keys := &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{"sshbastion:keys:read", "sshbastion:authorize", "sshbastion:recheck", "sshbastion:report"}}
	if code, reached := serveWithToken(t, keys, http.MethodGet, "/internal/ssh/denylist"); code != http.StatusForbidden || reached {
		t.Errorf("another bastion grant read the deny-list: %d", code)
	}
}
