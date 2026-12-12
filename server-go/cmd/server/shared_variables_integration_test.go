//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// EXC-868 against a real Postgres: values go through the real vault (encrypted in vault_secrets), the
// audit log is the real table, and an app's deploy resolves them through the real resolver and renderer.
// Run: go test -tags integration ./cmd/server -run TestSharedVariablesIntegration
const sharedProject = "proj-shared1"

type sharedWorld struct {
	t      *testing.T
	store  *postgres.Store
	router http.Handler
	vault  *vault.Vault
}

func newSharedWorld(t *testing.T) *sharedWorld {
	t.Helper()
	store := pgstore.New(t)
	local, err := newLocalVault(vault.NewPostgresStore(store.DB()), true, filepath.Join(t.TempDir(), "unseal.key"), "")
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Route("/api/projects/{projectId}/shared-variables", newSharedVariablesHandler(store, local, func(string) (bool, error) { return true, nil }).Routes)
	return &sharedWorld{t: t, store: store, router: router, vault: local}
}

func (w *sharedWorld) call(method, suffix, body, role string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/projects/"+sharedProject+"/shared-variables/"+suffix, strings.NewReader(body))
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "user-1", Active: true})
	ctx = custommw.WithProjectAccess(ctx, &custommw.ProjectAccess{Member: &domain.OrgMember{Role: role}})
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func (w *sharedWorld) render(env ...apphost.EnvVar) (*k8s.AppWorkload, error) {
	resolver := service.NewAppEnvResolver(w.vault, w.store)
	app := &apphost.App{ID: "app-01H", ProjectID: sharedProject, Name: "web", Image: "ghcr.io/acme/web:1", Port: 8080, Replicas: 1, Tier: domain.Free, Status: apphost.StatusCreated, Env: env}
	return k8s.RenderAppWorkload("ns-shared", app, resolver, k8s.AppRenderOptions{
		RuntimeClass: "gvisor", EnvRevision: "1", DeployID: "dep-1", TmpPercent: 25,
		Route: k8s.AppRouteOptions{Domain: "apps.example.com", IngressClass: "haproxy", IngressFromNamespace: "haproxy-controller"},
	})
}

func literalVar(name, value string) apphost.EnvVar {
	return apphost.EnvVar{Name: name, Kind: apphost.KindLiteral, Value: &value}
}

func TestSharedVariablesIntegrationValuesAreEncryptedAtRestAndAuditedByName(t *testing.T) {
	w := newSharedWorld(t)
	const secret = "marker-value-in-the-vault"
	if rec := w.call(http.MethodPut, "STRIPE_KEY", `{"value":"`+secret+`"}`, domain.OrgRoleDeveloper); rec.Code != http.StatusCreated {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	var stored []byte
	if err := w.store.DB().QueryRow(`SELECT entry FROM vault_secrets WHERE path = $1`, "projects/"+sharedProject+"/shared/STRIPE_KEY").Scan(&stored); err != nil {
		t.Fatalf("the variable is not in the vault table: %v", err)
	}
	if bytes.Contains(stored, []byte(secret)) {
		t.Fatal("the value is stored in the clear")
	}
	if rec := w.call(http.MethodGet, "", "", domain.OrgRoleDeveloper); !strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("a developer reads it back: %s", rec.Body)
	}
	if rec := w.call(http.MethodGet, "", "", domain.OrgRoleViewer); strings.Contains(rec.Body.String(), secret) || !strings.Contains(rec.Body.String(), "STRIPE_KEY") {
		t.Fatalf("a viewer reads names only: %s", rec.Body)
	}
	w.call(http.MethodPut, "STRIPE_KEY", `{"value":"`+secret+`2"}`, domain.OrgRoleDeveloper)
	w.call(http.MethodDelete, "STRIPE_KEY", "", domain.OrgRoleDeveloper)

	entries, err := w.store.QueryAudit(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Action, "project.shared_variable.") {
			actions = append(actions, entry.Action)
			if strings.Contains(entry.Details, "marker") || !strings.Contains(entry.Details, "STRIPE_KEY") {
				t.Errorf("audit details = %s", entry.Details)
			}
		}
	}
	if strings.Join(actions, ",") != "project.shared_variable.delete,project.shared_variable.update,project.shared_variable.create" {
		t.Fatalf("audit actions = %v", actions)
	}
}

func TestSharedVariablesIntegrationADeployResolvesThemFromTheVault(t *testing.T) {
	w := newSharedWorld(t)
	w.call(http.MethodPut, "REGION", `{"value":"eu-west"}`, domain.OrgRoleDeveloper)
	w.call(http.MethodPut, "STRIPE_KEY", `{"value":"sk_live_deploy"}`, domain.OrgRoleDeveloper)

	workload, err := w.render(
		literalVar("BILLING", "https://pay.test/${{ shared.REGION }}?k=${{shared.STRIPE_KEY}}"),
		literalVar("REGION", "own-region"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(workload.EnvSecret.Data["BILLING"]); got != "https://pay.test/eu-west?k=sk_live_deploy" {
		t.Errorf("BILLING = %q", got)
	}
	for _, variable := range workload.Deployment.Spec.Template.Spec.Containers[0].Env {
		if variable.Name == "REGION" && variable.Value != "own-region" {
			t.Errorf("the app's own REGION was replaced by %q", variable.Value)
		}
	}
}

func TestSharedVariablesIntegrationAnUnknownOrRemovedNameFailsTheDeploy(t *testing.T) {
	w := newSharedWorld(t)
	_, err := w.render(literalVar("TOKEN", "${{shared.NEVER_SET}}"))
	if !errors.Is(err, apphost.ErrSharedVariableUnknown) || !strings.Contains(err.Error(), "NEVER_SET") {
		t.Fatalf("err = %v", err)
	}
	w.call(http.MethodPut, "TOKEN_VALUE", `{"value":"x"}`, domain.OrgRoleDeveloper)
	if _, err := w.render(literalVar("TOKEN", "${{shared.TOKEN_VALUE}}")); err != nil {
		t.Fatal(err)
	}
	w.call(http.MethodDelete, "TOKEN_VALUE", "", domain.OrgRoleDeveloper)
	if _, err := w.render(literalVar("TOKEN", "${{shared.TOKEN_VALUE}}")); !errors.Is(err, apphost.ErrSharedVariableUnknown) {
		t.Fatalf("a removed variable still resolves: %v", err)
	}
}

func TestSharedVariablesIntegrationAnotherProjectsAppCannotReachThem(t *testing.T) {
	w := newSharedWorld(t)
	w.call(http.MethodPut, "STRIPE_KEY", `{"value":"mine"}`, domain.OrgRoleDeveloper)
	resolver := service.NewAppEnvResolver(w.vault, w.store)
	if _, err := resolver.ResolveShared("proj-other", "STRIPE_KEY"); !errors.Is(err, apphost.ErrSharedVariableUnknown) {
		t.Fatalf("err = %v", err)
	}
	if got, err := resolver.ResolveShared(sharedProject, "STRIPE_KEY"); err != nil || got != "mine" {
		t.Fatalf("got %q, %v", got, err)
	}
}
