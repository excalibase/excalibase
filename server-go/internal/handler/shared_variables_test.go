package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

type sharedMemVault struct {
	secrets map[string]map[string]string
	putErr  error
}

func newSharedMemVault() *sharedMemVault {
	return &sharedMemVault{secrets: map[string]map[string]string{}}
}

func (m *sharedMemVault) Get(path string) (map[string]string, error) {
	if record, found := m.secrets[path]; found {
		return record, nil
	}
	return nil, vault.ErrNotFound
}

func (m *sharedMemVault) Put(path string, data map[string]string) error {
	if m.putErr != nil {
		return m.putErr
	}
	m.secrets[path] = data
	return nil
}

func (m *sharedMemVault) Delete(path string) error { delete(m.secrets, path); return nil }

func (m *sharedMemVault) List(prefix string) ([]string, error) {
	var paths []string
	for path := range m.secrets {
		if strings.HasPrefix(path, prefix) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

const sharedRoutePrefix = "/api/projects/proj-a/shared-variables/"

func sharedRouter(store SharedVariablesAPI, audit auditWriter) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/shared-variables", NewSharedVariablesHandler(store, audit).Routes)
	return r
}

func callShared(router http.Handler, method, suffix, body, role, scopes string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, sharedRoutePrefix+suffix, strings.NewReader(body))
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "user-1", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})
	ctx = custommw.WithProjectAccess(ctx, &custommw.ProjectAccess{Member: &domain.OrgMember{Role: role}})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

type sharedWire struct {
	ProjectID     string `json:"projectId"`
	ValuesVisible bool   `json:"valuesVisible"`
	CanChange     bool   `json:"canChange"`
	Max           int    `json:"max"`
	Variables     []struct {
		Name  string  `json:"name"`
		Value *string `json:"value"`
	} `json:"variables"`
}

func decodeShared(t *testing.T, rec *httptest.ResponseRecorder) sharedWire {
	t.Helper()
	var wire sharedWire
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return wire
}

func seededShared(t *testing.T) (*sharedvars.Store, *sharedMemVault) {
	t.Helper()
	memory := newSharedMemVault()
	store := sharedvars.New(memory, servingAlways)
	for name, value := range map[string]string{"STRIPE_KEY": "sk_live_1", "API_URL": "https://api.test"} {
		if _, err := store.Put("proj-a", name, value); err != nil {
			t.Fatal(err)
		}
	}
	return store, memory
}

func TestSharedVariablesDeveloperSeesNamesAndValues(t *testing.T) {
	store, _ := seededShared(t)
	for _, role := range []string{domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner} {
		rec := callShared(sharedRouter(store, nil), http.MethodGet, "", "", role, "")
		wire := decodeShared(t, rec)
		if rec.Code != http.StatusOK || !wire.ValuesVisible || !wire.CanChange || wire.Max != sharedvars.MaxVariables || len(wire.Variables) != 2 {
			t.Fatalf("%s: %d %s", role, rec.Code, rec.Body)
		}
		if wire.Variables[0].Name != "API_URL" || wire.Variables[0].Value == nil || *wire.Variables[0].Value != "https://api.test" {
			t.Errorf("%s: variables = %+v", role, wire.Variables)
		}
	}
}

func TestSharedVariablesViewerSeesNamesOnly(t *testing.T) {
	store, _ := seededShared(t)
	rec := callShared(sharedRouter(store, nil), http.MethodGet, "", "", domain.OrgRoleViewer, "")
	wire := decodeShared(t, rec)
	if rec.Code != http.StatusOK || wire.ValuesVisible || wire.CanChange || len(wire.Variables) != 2 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, variable := range wire.Variables {
		if variable.Value != nil {
			t.Errorf("%s: a Viewer was given a value", variable.Name)
		}
	}
	if strings.Contains(rec.Body.String(), "sk_live_1") || strings.Contains(rec.Body.String(), "api.test") {
		t.Fatalf("a value is in the body: %s", rec.Body)
	}
}

func TestSharedVariablesReadOnlyTokenSeesNamesOnlyEvenAsDeveloper(t *testing.T) {
	store, _ := seededShared(t)
	rec := callShared(sharedRouter(store, nil), http.MethodGet, "", "", domain.OrgRoleDeveloper, auth.ScopeRead)
	if wire := decodeShared(t, rec); wire.ValuesVisible || strings.Contains(rec.Body.String(), "sk_live_1") {
		t.Fatalf("a token that cannot write read values: %s", rec.Body)
	}
}

func TestSharedVariablesListIsEmptyNotNull(t *testing.T) {
	rec := callShared(sharedRouter(sharedvars.New(newSharedMemVault(), servingAlways), nil), http.MethodGet, "", "", domain.OrgRoleViewer, "")
	if !strings.Contains(rec.Body.String(), `"variables":[]`) {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestSharedVariablesPutCreatesThenReplacesAndAuditsByNameOnly(t *testing.T) {
	memory := newSharedMemVault()
	audit := &memoryAudit{}
	router := sharedRouter(sharedvars.New(memory, servingAlways), audit)

	rec := callShared(router, http.MethodPut, "STRIPE_KEY", `{"value":"sk_live_secret"}`, domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "sk_live_secret") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	rec = callShared(router, http.MethodPut, "STRIPE_KEY", `{"value":"sk_live_secret2"}`, domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "secret2") {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body)
	}
	if memory.secrets["projects/proj-a/shared/STRIPE_KEY"]["value"] != "sk_live_secret2" {
		t.Fatalf("vault = %v", memory.secrets)
	}
	if len(audit.entries) != 2 || audit.entries[0].Action != "project.shared_variable.create" || audit.entries[1].Action != "project.shared_variable.update" {
		t.Fatalf("audit = %+v", audit.entries)
	}
	for _, entry := range audit.entries {
		if entry.ProjectID != "proj-a" || entry.UserID != "user-1" || !strings.Contains(entry.Details, `"STRIPE_KEY"`) || strings.Contains(entry.Details, "sk_live") {
			t.Errorf("entry = %+v", entry)
		}
	}
}

func TestSharedVariablesDeleteRemovesAndAudits(t *testing.T) {
	store, memory := seededShared(t)
	audit := &memoryAudit{}
	router := sharedRouter(store, audit)
	if rec := callShared(router, http.MethodDelete, "STRIPE_KEY", "", domain.OrgRoleDeveloper, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, found := memory.secrets["projects/proj-a/shared/STRIPE_KEY"]; found {
		t.Fatal("the value is still stored")
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "project.shared_variable.delete" || !strings.Contains(audit.entries[0].Details, "STRIPE_KEY") {
		t.Fatalf("audit = %+v", audit.entries)
	}
	if rec := callShared(router, http.MethodDelete, "STRIPE_KEY", "", domain.OrgRoleDeveloper, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("deleting again: %d", rec.Code)
	}
	if len(audit.entries) != 1 {
		t.Fatal("a delete that removed nothing was audited as a change")
	}
}

func TestSharedVariablesRefuseBadInput(t *testing.T) {
	memory := newSharedMemVault()
	router := sharedRouter(sharedvars.New(memory, servingAlways), &memoryAudit{})
	cases := []struct {
		name, path, body string
	}{
		{"a name with a dash", "a-b", `{"value":"x"}`},
		{"a name starting with a digit", "1A", `{"value":"x"}`},
		{"no value", "OK_NAME", `{}`},
		{"an empty value", "OK_NAME", `{"value":""}`},
		{"not json", "OK_NAME", `nope`},
		{"a control character", "OK_NAME", `{"value":"a\u0000b"}`},
		{"a value over the limit", "OK_NAME", `{"value":"` + strings.Repeat("x", 70000) + `"}`},
	}
	for _, tc := range cases {
		if rec := callShared(router, http.MethodPut, tc.path, tc.body, domain.OrgRoleDeveloper, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	if len(memory.secrets) != 0 {
		t.Fatalf("a refused write stored %v", memory.secrets)
	}
}

func TestSharedVariablesPutPastTheLimitIsAConflict(t *testing.T) {
	memory := newSharedMemVault()
	store := sharedvars.New(memory, servingAlways)
	for i := 0; i < sharedvars.MaxVariables; i++ {
		memory.secrets[sharedvars.Prefix("proj-a")+"V"+strings.Repeat("A", i+1)] = map[string]string{"value": "x"}
	}
	rec := callShared(sharedRouter(store, nil), http.MethodPut, "ONE_MORE", `{"value":"x"}`, domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSharedVariablesAVaultFailureIsAnOpaqueErrorAndNeverLogsTheValue(t *testing.T) {
	memory := newSharedMemVault()
	memory.putErr = errors.New("dial tcp 10.0.0.9:8200: connection refused")
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	rec := callShared(sharedRouter(sharedvars.New(memory, servingAlways), &memoryAudit{}), http.MethodPut, "TOKEN", `{"value":"hunter2-value"}`, domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "10.0.0.9") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(logged.String(), "hunter2-value") {
		t.Fatalf("the value was logged: %s", logged.String())
	}
}

func TestSharedVariablesWithNoStoreAnswers503(t *testing.T) {
	rec := callShared(sharedRouter(nil, nil), http.MethodGet, "", "", domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSharedVariablesAnInvalidProjectIdIsRefused(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/projects/..%2Fx/shared-variables/", nil)
	rec := httptest.NewRecorder()
	sharedRouter(sharedvars.New(newSharedMemVault(), servingAlways), nil).ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSharedVariablesAProjectContainerIdIsNotFoundOnEveryRoute(t *testing.T) {
	memory := newSharedMemVault()
	router := sharedRouter(sharedvars.New(memory, servingAlways), nil)
	const container = "/api/projects/prj-abcdefghijkl/shared-variables/"
	for method, suffix := range map[string]string{http.MethodGet: "", http.MethodPut: "K", http.MethodDelete: "K"} {
		req := httptest.NewRequest(method, container+suffix, strings.NewReader(`{"value":"v"}`))
		ctx := custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleOwner}})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s, want 404", method, rec.Code, rec.Body)
		}
	}
	if len(memory.secrets) != 0 {
		t.Errorf("a value was stored under a container id: %v", memory.secrets)
	}
}

// vanishingStore deletes a variable after the list of names was taken, as another user's delete would.
type vanishingStore struct {
	*sharedvars.Store
	vanish string
}

func (v *vanishingStore) Names(projectID string) ([]string, error) {
	names, err := v.Store.Names(projectID)
	if err == nil {
		err = v.Store.Delete(projectID, v.vanish)
	}
	return names, err
}

func TestSharedVariablesAListSkipsAVariableDeletedWhileItRuns(t *testing.T) {
	store, _ := seededShared(t)
	rec := callShared(sharedRouter(&vanishingStore{Store: store, vanish: "API_URL"}, nil), http.MethodGet, "", "", domain.OrgRoleDeveloper, "")
	wire := decodeShared(t, rec)
	if rec.Code != http.StatusOK || len(wire.Variables) != 1 || wire.Variables[0].Name != "STRIPE_KEY" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

type busyStore struct{ SharedVariablesAPI }

func (busyStore) Put(string, string, string) (bool, error) {
	return false, fmt.Errorf("shared variables of the project are busy: %w", edgefn.ErrSecretsBusy)
}

func TestSharedVariablesABusyProjectAnswers503(t *testing.T) {
	rec := callShared(sharedRouter(busyStore{}, nil), http.MethodPut, "K", `{"value":"v"}`, domain.OrgRoleDeveloper, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func servingAlways(string) (bool, error) { return true, nil }
