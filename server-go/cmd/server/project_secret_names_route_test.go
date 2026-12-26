package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	projectSecretsPath  = "/api/provision/proj-a/secrets"
	projectSecretName   = "projects/proj-a/credentials/admin"
	neighbourSecretName = "projects/proj-a2/credentials/admin"
)

// The names are the platform's internals (EXC-1070): only a platform admin's session reads them.
// Every other caller, the project's own owner and admin among them, gets the answer of a route that
// does not exist, under the role check and under the policies alike.
func TestTheSecretNamesLookUnmountedToEveryoneButStaff(t *testing.T) {
	t.Run("roles", func(t *testing.T) { secretNamesAreStaffOnly(t, false) })
	t.Run("policies", func(t *testing.T) { secretNamesAreStaffOnly(t, true) })
}

func secretNamesPlatform(t *testing.T, policies bool) (http.Handler, callers, callers, *fakePlatform) {
	t.Helper()
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	return buildMatrixPlatform(t, cfg, func(deps *handlerDeps, platform *fakePlatform) {
		withStaffRoles(deps, platform)
		if policies {
			source := newEnforceSource()
			source.matrixIAM.platform = platform
			deps.iamEnforce = enforce.New(enforce.Options{Directory: source, Grants: source, Observe: (&outcomeSink{}).add})
		}
		store := fakestore.NewInstances()
		store.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
		localVault, err := newLocalVault(vault.NewMemoryStore(), true, t.TempDir()+"/unseal.key", "")
		if err != nil {
			t.Fatalf("newLocalVault: %v", err)
		}
		t.Cleanup(func() { localVault.Close() })
		for _, path := range []string{projectSecretName, neighbourSecretName} {
			if err := localVault.Put(path, map[string]string{"password": storedOwnerSecret}); err != nil {
				t.Fatalf("put %s: %v", path, err)
			}
		}
		deps.vaultHandler = handler.NewVaultHandler(localVault)
	})
}

func secretNamesAreStaffOnly(t *testing.T, policies bool) {
	router, who, admins, platform := secretNamesPlatform(t, policies)
	who[callerOrgAdmin] = addOrgAdmin(platform)
	// Staff who are a member of the project.
	platform.AddMember(matrixOrgA, matrixAdminID, domain.OrgRoleOwner)
	owner := testutil.FixtureToken("secretsOwner")
	platform.Users["owner-a"] = &domain.User{ID: "owner-a", Role: "user", Active: true}
	platform.ByHash[auth.HashToken(owner)] = &domain.AccessToken{TokenHash: auth.HashToken(owner), UserID: "owner-a", Scopes: auth.ScopeSession}
	platform.AddMember(matrixOrgA, "owner-a", domain.OrgRoleOwner)

	code, body := bodyOf(router, http.MethodGet, projectSecretsPath, admins[callerAdminSession])
	if code != http.StatusOK || !strings.Contains(body, projectSecretName) {
		t.Fatalf("platform admin: got %d (%s), want 200 with %s", code, body, projectSecretName)
	}
	if strings.Contains(body, storedOwnerSecret) || strings.Contains(body, neighbourSecretName) {
		t.Errorf("the listing carries a value or another project's name: %s", body)
	}
	looksUnmounted(t, router, map[string]string{
		"owner": owner, "org admin": who[callerOrgAdmin], "developer": who[callerDeveloper],
		"read only": who[callerReadOnly], "operator": staffSessionToken(matrixOperatorID),
		"viewer": staffSessionToken(matrixViewerID), "admin's write token": admins[callerAdminWrite],
	})
	for _, caller := range []string{callerOtherOrg, callerBoundElsewhere, callerAnonymous} {
		code, body := bodyOf(router, http.MethodGet, projectSecretsPath, who[caller])
		if code < http.StatusBadRequest || strings.Contains(body, projectSecretName) {
			t.Errorf("%s: got %d (%s), want a refusal", caller, code, body)
		}
	}
}

// looksUnmounted holds each caller's answer on the secret names against a route that does not exist.
func looksUnmounted(t *testing.T, router http.Handler, tokens map[string]string) {
	t.Helper()
	unmounted := strings.Replace(projectSecretsPath, "secrets", "nothing-mounted-here", 1)
	for caller, token := range tokens {
		want := matrixAnswer(router, http.MethodGet, unmounted, token)
		if got := matrixAnswer(router, http.MethodGet, projectSecretsPath, token); got != want || want.code != http.StatusNotFound {
			t.Errorf("%s = %+v, want the unmounted 404 %+v", caller, got, want)
		}
	}
}
