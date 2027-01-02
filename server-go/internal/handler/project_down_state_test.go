package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// EXC-1296: the 404 of a project that is down says so to auth and the engine,
// which answer "unavailable" from it. Every other 404 stays one and the same.

type downCase struct {
	name, status, step string
	suspended          bool
	want               string
}

var downCases = []downCase{
	{name: "being restored", status: string(domain.StatusRestoring), want: "restoring"},
	{name: "stopped by a restore", status: string(domain.StatusRestoring), step: domain.RestoreStepRestoreStopped, want: "unavailable"},
	{name: "deleting", status: string(domain.StatusDeleting)},
	{name: "waiting for its deletion", status: string(domain.StatusPendingDeletion), want: "unavailable"},
	{name: "waiting under a suspended owner", status: string(domain.StatusPendingDeletion), suspended: true},
	{name: "restoring under a suspended owner", status: string(domain.StatusRestoring), suspended: true},
}

func suspensionOf(instances storage.InstanceStore, suspended bool) *orgguard.Guard {
	return orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"o1": suspended}, nil
	}).WithServingTTL(time.Millisecond)
}

func downContext(token *domain.AccessToken, role string) context.Context {
	ctx := auth.SetUser(context.Background(), &domain.User{ID: "caller", Role: role, Active: true})
	return auth.SetToken(ctx, token)
}

func downService() context.Context { return downContext(serviceVaultToken(), "platform_admin") }

// downOthers are callers that are not a platform service: a signed-in person,
// and a customer's own token restricted to a permission list.
func downOthers() map[string]context.Context {
	return map[string]context.Context{
		"a person":                  downContext(&domain.AccessToken{Scopes: auth.ScopeSession}, "platform_admin"),
		"a customer's scoped token": downContext(serviceVaultToken(), "user"),
	}
}

// infoAnswer asks /info of p1, or of another id, as the caller.
func infoAnswer(t *testing.T, c downCase, id string, caller context.Context) *httptest.ResponseRecorder {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: c.status, CurrentStep: c.step}); err != nil {
		t.Fatal(err)
	}
	h := NewProvisioningHandler(service.NewProvisioningService(store, nil, nil),
		&adminOrgStore{org: &domain.Org{ID: "o1", Slug: "acme", Name: "Acme"}})
	h.SetServingGuard(suspensionOf(store, c.suspended))
	h.SetCorsStore(&memCorsStore{origins: map[string][]string{"p1": {"https://app.example.com"}}})
	r := chi.NewRouter()
	r.Get("/api/projects/{projectId}/info", h.GetProjectInfo)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/projects/"+id+"/info", nil).WithContext(caller))
	return w
}

func TestInfoOfAProjectThatIsDownSaysSoToAService(t *testing.T) {
	for _, c := range downCases {
		t.Run(c.name, func(t *testing.T) {
			w := infoAnswer(t, c, "p1", downService())
			key, org := "", ""
			if c.want != "" {
				key, org = "p1", "acme"
			}
			got := []string{w.Header().Get(projectStateHeader), w.Header().Get(projectKeyHeader), w.Header().Get(projectOrgHeader)}
			if w.Code != http.StatusNotFound || got[0] != c.want || got[1] != key || got[2] != org {
				t.Fatalf("%d, headers %v; want 404 %q %q %q", w.Code, got, c.want, key, org)
			}
			// The allowlist goes with the mark, so a browser app can read the 503.
			if listed := strings.Contains(w.Body.String(), "https://app.example.com"); listed != (c.want != "") {
				t.Fatalf("allowlist in %q: %v, want %v", w.Body.String(), listed, c.want != "")
			}
		})
	}
}

func TestInfoSaysNothingOfAStateToAnyoneElse(t *testing.T) {
	answers := map[string]*httptest.ResponseRecorder{"an unknown id": infoAnswer(t, downCases[0], "p-none", downService())}
	for name, caller := range downOthers() {
		answers[name] = infoAnswer(t, downCases[0], "p1", caller)
	}
	for name, answer := range answers {
		if answer.Code != http.StatusNotFound || answer.Header().Get(projectStateHeader) != "" ||
			answer.Header().Get(projectOrgHeader) != "" || strings.Contains(answer.Body.String(), "https://") {
			t.Errorf("%s: %d %v", name, answer.Code, answer.Header())
		}
	}
}

func TestSecretOfAProjectThatIsDownSaysSoToAService(t *testing.T) {
	for _, c := range downCases {
		t.Run(c.name, func(t *testing.T) {
			instances := fakestore.NewInstances()
			instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: c.status, CurrentStep: c.step}
			h := &VaultHandler{instances: instances, servingGuard: suspensionOf(instances, c.suspended)}
			wants := map[context.Context]string{downService(): c.want}
			for _, other := range downOthers() {
				wants[other] = ""
			}
			for caller, want := range wants {
				w := httptest.NewRecorder()
				h.refuseSecretOfUnservableProject(caller, w, "projects/p1/credentials/auth_admin")
				if w.Code != http.StatusNotFound || w.Header().Get(projectStateHeader) != want {
					t.Errorf("%d, state %q; want 404 %q", w.Code, w.Header().Get(projectStateHeader), want)
				}
			}
		})
	}
}

// The tokens the chart and the single-host bootstrap mint for auth and the
// engine, through the real mint and the real gate: both are told the state.
func TestTheChartsServiceTokensAreToldTheState(t *testing.T) {
	f := newIdentityFixture(t)
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: string(domain.StatusRestoring)}
	v, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	secrets := NewVaultHandler(v)
	secrets.SetInstanceStore(instances)
	f.r.With(auth.RequireAuth).Get("/api/vault/secrets/*", secrets.GetSecret)

	for name, chart := range map[string]struct{ role, permission string }{
		svcAuthName:    {"auth_admin", "vault:read:projects/*/credentials/auth_admin"},
		svcGraphqlName: {"excalibase_app", "vault:read:projects/*/credentials/excalibase_app"},
	} {
		token := f.mintCapability(t, name, []string{chart.permission, permProjectInfo})

		w := f.do(http.MethodGet, "/api/vault/secrets/projects/p1/credentials/"+chart.role, token, "")

		if w.Code != http.StatusNotFound || w.Header().Get(projectStateHeader) != projectStateRestoring {
			t.Errorf("%s: %d %s, state %q", name, w.Code, w.Body.String(), w.Header().Get(projectStateHeader))
		}
	}
}

// An org that cannot be read must not cost the key: a db- id would be kept as
// unknown.
func TestInfoOfADownProjectNamesItsKeyWhenTheOrgCannotBeRead(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: string(domain.StatusRestoring)}); err != nil {
		t.Fatal(err)
	}
	h := NewProvisioningHandler(service.NewProvisioningService(store, nil, nil), &adminOrgStore{org: &domain.Org{ID: "other"}})
	r := chi.NewRouter()
	r.Get("/api/projects/{projectId}/info", h.GetProjectInfo)
	w := httptest.NewRecorder()

	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/projects/p1/info", nil).WithContext(downService()))

	if w.Header().Get(projectKeyHeader) != "p1" || w.Header().Get(projectOrgHeader) != "" {
		t.Fatalf("headers %v, want the key and no org", w.Header())
	}
}
