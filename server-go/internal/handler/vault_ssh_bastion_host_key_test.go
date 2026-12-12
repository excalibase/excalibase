package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	hostKeyURL         = "/api/vault/secrets/" + domain.SSHBastionHostKeyPath
	hostKeyCapability  = "vault:read:" + domain.SSHBastionHostKeyPath
	hostKeyPrivateMark = "host-private-material"
)

func hostKeyVault(t *testing.T) *VaultHandler {
	t.Helper()
	v := mustUnsealedVault(t)
	if err := v.Put(domain.SSHBastionHostKeyPath, map[string]string{"private_key": hostKeyPrivateMark}); err != nil {
		t.Fatal(err)
	}
	return NewVaultHandler(v)
}

func bastionService() *domain.User {
	return &domain.User{ID: "svc-ssh-bastion", Username: domain.SSHBastionPrincipal, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
}

// EXC-966: the bastion's host key is served to the token granted exactly that
// secret, and to nobody else: no human admin, no wider service grant.
func TestSSHBastionHostKeyIsReadOnlyWithItsExactCapability(t *testing.T) {
	h := hostKeyVault(t)
	code, body := vaultGet(t, h, hostKeyURL, bastionService(), &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: []string{hostKeyCapability}})
	if code != http.StatusOK || !strings.Contains(body, hostKeyPrivateMark) {
		t.Fatalf("the bastion's own read = %d %s", code, body)
	}
	refused := map[string]struct {
		user  *domain.User
		token *domain.AccessToken
	}{
		"platform admin session": {adminUser(), sessionToken()},
		"platform operator":      {operatorUser(), sessionToken()},
		"unrestricted admin PAT": {adminUser(), &domain.AccessToken{}},
		"wildcard service grant": {bastionService(), &domain.AccessToken{Permissions: []string{"vault:read:ssh-bastion/*"}}},
		"other secret grant":     {bastionService(), serviceVaultToken()},
		"bastion call grant":     {bastionService(), &domain.AccessToken{Permissions: []string{"sshbastion:authorize"}}},
		"sibling secret grant":   {bastionService(), &domain.AccessToken{Permissions: []string{"vault:read:ssh-bastion/host-key-old"}}},
	}
	for name, caller := range refused {
		code, body := vaultGet(t, h, hostKeyURL, caller.user, caller.token)
		if code != http.StatusNotFound || strings.Contains(body, hostKeyPrivateMark) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
}

// Nothing under the bastion's part of the vault is readable without the
// exact grant, so a sibling secret added later is covered too.
func TestSSHBastionSecretsBelowThePrefixNeedTheirExactCapability(t *testing.T) {
	h := hostKeyVault(t)
	if err := h.v.Put("ssh-bastion/other", map[string]string{"k": hostKeyPrivateMark}); err != nil {
		t.Fatal(err)
	}
	code, _ := vaultGet(t, h, "/api/vault/secrets/ssh-bastion/other", adminUser(), sessionToken())
	if code != http.StatusNotFound {
		t.Fatalf("admin read a bastion secret: %d", code)
	}
	code, _ = vaultGet(t, h, "/api/vault/secrets/ssh-bastion/other", bastionService(), &domain.AccessToken{Permissions: []string{"vault:read:ssh-bastion/other"}})
	if code != http.StatusOK {
		t.Fatalf("exact grant = %d", code)
	}
}

// The key is never overwritten or deleted through the generic secret routes:
// a new host key shows every customer a changed-key warning, and a deleted one
// would be replaced by a fresh key at the next boot.
func TestSSHBastionHostKeyCannotBeChangedThroughTheSecretRoutes(t *testing.T) {
	h := hostKeyVault(t)
	for _, call := range []struct{ method, url, body string }{
		{http.MethodPut, hostKeyURL, `{"private_key":"attacker"}`},
		{http.MethodDelete, hostKeyURL, ""},
		{http.MethodDelete, "/api/vault/secrets-list?prefix=ssh-bastion/", ""},
		{http.MethodDelete, "/api/vault/secrets-list?prefix=ssh", ""},
	} {
		w := httptest.NewRecorder()
		vaultAs(h, adminUser(), &domain.AccessToken{}).ServeHTTP(w, httptest.NewRequest(call.method, call.url, strings.NewReader(call.body)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d %s", call.method, call.url, w.Code, w.Body.String())
		}
	}
	stored, err := h.v.Get(domain.SSHBastionHostKeyPath)
	if err != nil || stored["private_key"] != hostKeyPrivateMark {
		t.Fatalf("the host key changed: %v %v", stored, err)
	}
}
