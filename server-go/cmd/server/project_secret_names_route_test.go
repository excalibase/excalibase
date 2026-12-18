package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	projectSecretsPath  = "/api/provision/proj-a/secrets"
	projectSecretName   = "projects/proj-a/credentials/admin"
	neighbourSecretName = "projects/proj-a2/credentials/admin"
)

// The project's own Secrets page: its owner reads which secrets are stored (bug 7), never a value.
func TestAProjectAdminReadsTheNamesOfTheirProjectsSecrets(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, _, platform := buildMatrixPlatform(t, cfg, func(deps *handlerDeps, _ *fakePlatform) {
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
	who[callerOrgAdmin] = addOrgAdmin(platform)

	code, body := bodyOf(router, http.MethodGet, projectSecretsPath, who[callerOrgAdmin])
	if code != http.StatusOK || !strings.Contains(body, projectSecretName) {
		t.Fatalf("project admin: got %d (%s), want 200 with %s", code, body, projectSecretName)
	}
	if strings.Contains(body, storedOwnerSecret) || strings.Contains(body, neighbourSecretName) {
		t.Errorf("the listing carries a value or another project's name: %s", body)
	}
	refusedTheSecretNames(t, router, who)
	// The vault's own routes stay the platform's.
	if code, _ := bodyOf(router, http.MethodGet, "/api/vault/secrets-list?prefix=projects/proj-a/", who[callerOrgAdmin]); code != http.StatusForbidden {
		t.Errorf("vault listing as a project admin: got %d, want 403", code)
	}
}

func refusedTheSecretNames(t *testing.T, router http.Handler, who callers) {
	t.Helper()
	for _, caller := range []string{callerDeveloper, callerReadOnly, callerOtherOrg, callerBoundElsewhere, callerAnonymous} {
		code, body := bodyOf(router, http.MethodGet, projectSecretsPath, who[caller])
		if code < http.StatusBadRequest || strings.Contains(body, projectSecretName) {
			t.Errorf("%s: got %d (%s), want a refusal", caller, code, body)
		}
	}
}
