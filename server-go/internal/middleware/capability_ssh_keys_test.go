package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-966: the bastion pulls the key list with its own capability; it is a
// read, so only GET and HEAD name one.
func TestRequiredCapability_SSHBastionKeyList(t *testing.T) {
	got, ok := RequiredCapability(http.MethodGet, "/internal/ssh/keys")
	if !ok || got.String() != "sshbastion:keys:read" || got != SSHBastionKeysReadCapability() {
		t.Fatalf("GET = %v %v", got, ok)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if got, ok := RequiredCapability(method, "/internal/ssh/keys"); ok {
			t.Errorf("%s granted %v", method, got)
		}
	}
	for _, path := range []string{"/internal/ssh/keys/x", "/internal/ssh/key", "/internal/ssh/keysx"} {
		if got, ok := RequiredCapability(http.MethodGet, path); ok {
			t.Errorf("%s granted %v", path, got)
		}
	}
}

// The key-list grant opens the list and nothing else, and no other bastion
// grant opens the list.
func TestSSHBastionKeyListTokenReachesOnlyTheList(t *testing.T) {
	keys := &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{"sshbastion:keys:read"}}
	if code, reached := serveWithToken(t, keys, http.MethodGet, "/internal/ssh/keys"); code != http.StatusOK || !reached {
		t.Fatalf("its own call = %d reached=%v", code, reached)
	}
	if code, reached := serveWithToken(t, keys, http.MethodPost, "/internal/ssh/authorize"); code != http.StatusForbidden || reached {
		t.Errorf("the key-list grant opened a tunnel: %d", code)
	}
	authorize := &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{"sshbastion:authorize", "sshbastion:recheck", "sshbastion:report"}}
	if code, reached := serveWithToken(t, authorize, http.MethodGet, "/internal/ssh/keys"); code != http.StatusForbidden || reached {
		t.Errorf("the call grants read the key list: %d", code)
	}
}
