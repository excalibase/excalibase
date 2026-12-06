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
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

type emptySSHKeys struct{}

func (emptySSHKeys) List(context.Context, string) ([]*sshkeys.Key, error) {
	return []*sshkeys.Key{}, nil
}

func (emptySSHKeys) Revoke(_ context.Context, userID, id string) (*sshkeys.Key, error) {
	return &sshkeys.Key{ID: id, UserID: userID}, nil
}

const sshKeysRoute = "/api/auth/ssh-keys/"

// A signed-in session may list its own keys; an API token of any kind never may,
// since a key is a credential the account holder manages by hand.
func TestSSHKeyRoutes_RefuseEveryCredentialButASession(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, admins := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.features = features.NewStatic(features.SSHBastion)
	})
	probe := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, sshKeysRoute, strings.NewReader(""))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := probe(who[callerDeveloper]); rec.Code != http.StatusOK {
		t.Fatalf("a session = %d %s", rec.Code, rec.Body)
	}
	if rec := probe(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", rec.Code)
	}
	for _, name := range []string{callerBoundElsewhere, callerReadOnly} {
		if rec := probe(who[name]); rec.Code != http.StatusForbidden {
			t.Errorf("token %s = %d, want 403", name, rec.Code)
		}
	}
	for _, name := range []string{callerAdminReadOnly, callerAdminWrite} {
		if rec := probe(admins[name]); rec.Code != http.StatusForbidden {
			t.Errorf("admin token %s = %d, want 403", name, rec.Code)
		}
	}
	for _, name := range []string{callerOtherOrg} {
		if rec := probe(who[name]); rec.Code != http.StatusOK {
			t.Errorf("session %s = %d", name, rec.Code)
		}
	}
	if rec := probe(admins[callerAdminSession]); rec.Code != http.StatusOK {
		t.Errorf("admin session = %d", rec.Code)
	}
}

func TestSSHKeySweeper_ExistsOnlyWithTheFeatureOn(t *testing.T) {
	store := sshkeys.NewPostgresStore(nil, domain.DefaultSSHKeyLimits())
	off := config.AppConfig{ProvisionerMode: "k8s"}
	if sshKeySweeperFor(off, store) != nil {
		t.Fatal("a sweeper runs with the feature off")
	}
	on := config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: []features.Feature{features.SSHBastion}}
	if sshKeySweeperFor(on, store) == nil {
		t.Fatal("no sweeper with the feature on")
	}
	singleHost := config.AppConfig{ProvisionerMode: "docker", DarkFeatures: []features.Feature{features.SSHBastion}}
	if sshKeySweeperFor(singleHost, store) != nil {
		t.Fatal("a sweeper runs on a single host, where the feature is unavailable")
	}
}

func TestSSHKeyRevoke_RefusesEveryTokenButASession(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	router, who, admins := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.features = features.NewStatic(features.SSHBastion)
	})
	revoke := func(token string) int {
		req := httptest.NewRequest(http.MethodDelete, sshKeysRoute+"sshk_0123456789abcdef0123456789abcdef", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := revoke(who[callerDeveloper]); code != http.StatusNoContent {
		t.Fatalf("a session = %d", code)
	}
	for name, token := range map[string]string{
		callerBoundElsewhere: who[callerBoundElsewhere], callerReadOnly: who[callerReadOnly],
		callerAdminReadOnly: admins[callerAdminReadOnly], callerAdminWrite: admins[callerAdminWrite],
	} {
		if code := revoke(token); code != http.StatusForbidden {
			t.Errorf("token %s revoked a key: %d", name, code)
		}
	}
}
