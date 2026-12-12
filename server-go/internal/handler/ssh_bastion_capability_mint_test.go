package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-966: the bastion's capabilities (its host key, its key list, its three
// calls, and the management of its tokens) are held by its own service
// principal alone, and only the bootstrap principal issues them. No human
// credential mints, widens or rotates its way to them.

const (
	svcSSHBastionName = domain.SSHBastionPrincipal
	permBastionKeys   = "sshbastion:keys:read"
)

func bastionReservedPermissions() []string {
	return []string{
		"vault:read:" + domain.SSHBastionHostKeyPath,
		"vault:read:ssh-bastion/other",
		"vault:list:ssh-bastion",
		permBastionKeys,
		"sshbastion:authorize",
		"sshbastion:recheck",
		"sshbastion:report",
		manage(svcSSHBastionName),
	}
}

// seedCapability registers name and stores a capability token for it directly,
// as the bootstrap adoption does, without passing through any mint route.
func (f *identityFixture) seedCapability(t *testing.T, name string, permissions []string) string {
	t.Helper()
	user := f.createServiceAccount(t, name)
	raw := testutil.FixtureToken(name)
	now := time.Now()
	f.ts.tokens[auth.HashToken(raw)] = &domain.AccessToken{
		TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw),
		UserID: user.ID, Name: name, Permissions: permissions, CreatedAt: &now,
	}
	return raw
}

// The reviewer's path: an admin names a service account and asks for the host
// key capability, then reads the key with the minted token.
func TestAdminCannotMintTheBastionsCapabilities(t *testing.T) {
	f := newIdentityFixture(t)
	subjects := map[string]string{
		"another service account": f.createServiceAccount(t, svcOtherName).ID,
		"the bastion's principal": f.createServiceAccount(t, svcSSHBastionName).ID,
	}
	for subjectName, subjectID := range subjects {
		for _, permission := range bastionReservedPermissions() {
			t.Run(subjectName+"/"+permission, func(t *testing.T) {
				if code := f.mintAs(t, f.admin, subjectID, []string{permission}); code != http.StatusForbidden {
					t.Fatalf("admin mint of %s for %s = %d, want 403", permission, subjectName, code)
				}
				if code := f.mintAs(t, f.admin, subjectID, []string{permProjectInfo, permission}); code != http.StatusForbidden {
					t.Fatalf("admin mint of %s beside another permission = %d, want 403", permission, code)
				}
			})
		}
	}
}

func bastionBootstrapFixture(t *testing.T) (*identityFixture, string) {
	t.Helper()
	f := newIdentityFixture(t)
	raw := f.seedCapability(t, svcBootstrapName, []string{manage(svcSSHBastionName), manage(svcOtherName)})
	f.auth.SetServiceTokenCeilings(map[string][]string{
		svcSSHBastionName: {hostKeyCapability, permBastionKeys},
		// A misconfigured ceiling must not hand another principal the bastion's grants.
		svcOtherName: {hostKeyCapability, permBastionKeys, permPolicies},
	})
	return f, raw
}

func TestBootstrapIssuesTheBastionsCapabilitiesToTheBastionAlone(t *testing.T) {
	f, raw := bastionBootstrapFixture(t)
	bastion := f.createServiceAccount(t, svcSSHBastionName)
	other := f.createServiceAccount(t, svcOtherName)

	if code := f.mintAs(t, raw, bastion.ID, []string{hostKeyCapability, permBastionKeys}); code != http.StatusCreated {
		t.Fatalf("bootstrap mint for the bastion = %d, want 201", code)
	}
	for _, permission := range []string{hostKeyCapability, permBastionKeys} {
		if code := f.mintAs(t, raw, other.ID, []string{permission}); code != http.StatusForbidden {
			t.Errorf("bootstrap mint of %s for another principal = %d, want 403", permission, code)
		}
	}
	if code := f.mintAs(t, raw, other.ID, []string{permPolicies}); code != http.StatusCreated {
		t.Fatalf("bootstrap mint of an ordinary grant = %d, want 201", code)
	}
}

// Rotation hands back a fresh secret for the same grants, so it is a mint too.
func TestOnlyTheBootstrapRotatesTheBastionsToken(t *testing.T) {
	f, raw := bastionBootstrapFixture(t)
	bastionToken := f.seedCapability(t, svcSSHBastionName, []string{hostKeyCapability})
	rotate := routeAuthTokens + "/" + auth.HashToken(bastionToken) + rotateSuffix

	if w := f.do(http.MethodPost, rotate, f.admin, ""); w.Code != http.StatusForbidden {
		t.Fatalf("admin rotation of the bastion's token: "+bodyFmt, w.Code, w.Body.String())
	}
	if w := f.do(http.MethodPost, rotate, raw, ""); w.Code != http.StatusCreated {
		t.Fatalf("bootstrap rotation of the bastion's token: "+bodyFmt, w.Code, w.Body.String())
	}
	// A token that carries a bastion grant on the wrong principal is not
	// rotated by anyone: rotation would keep it alive.
	stray := f.seedCapability(t, svcOtherName, []string{hostKeyCapability})
	strayRotate := routeAuthTokens + "/" + auth.HashToken(stray) + rotateSuffix
	for caller, bearer := range map[string]string{"admin": f.admin, "bootstrap": raw} {
		if w := f.do(http.MethodPost, strayRotate, bearer, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s rotation of a stray bastion grant: "+bodyFmt, caller, w.Code, w.Body.String())
		}
	}
}

// A grant that reached another principal before this rule (or by a direct
// write) still reads nothing.
func TestTheHostKeyIsReadOnlyByTheBastionsPrincipal(t *testing.T) {
	h := hostKeyVault(t)
	stray := &domain.User{ID: "svc-other-1", Username: svcOtherName, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	code, body := vaultGet(t, h, hostKeyURL, stray, &domain.AccessToken{Permissions: []string{hostKeyCapability}})
	if code != http.StatusNotFound {
		t.Fatalf("another principal read the host key: %d %s", code, body)
	}
	human := &domain.User{ID: "h", Username: svcSSHBastionName, Role: "platform_admin", Active: true, Kind: domain.UserKindHuman}
	code, body = vaultGet(t, h, hostKeyURL, human, &domain.AccessToken{Permissions: []string{hostKeyCapability}})
	if code != http.StatusNotFound {
		t.Fatalf("a human named like the bastion read the host key: %d %s", code, body)
	}
}
