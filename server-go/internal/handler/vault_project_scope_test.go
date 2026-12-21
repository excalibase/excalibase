package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/go-chi/chi/v5"
)

const secretListProject = "prj-abcdefghijkl"

// platformPaths are written by the platform itself; a customer must never see them.
func platformPaths(t *testing.T) []string {
	t.Helper()
	svc, err := domain.ServiceVaultPath(secretListProject, "pg", "svc1", "password")
	if err != nil {
		t.Fatal(err)
	}
	p := "projects/" + secretListProject + "/"
	return []string{
		p + "credentials/auth_admin",
		p + "credentials/cdc_watcher", p + "credentials/excalibase_scheduler",
		p + "credentials/excalibase_document", p + "credentials/jwt_keys/anon_token",
		p + "internal-registry", p + "buckets/b1/key", svc, domain.MFAKeyPath(secretListProject),
		p + "newthing/x",
	}
}

func customerPaths() []string {
	id := secretListProject
	return []string{
		apphost.AppSecretPrefix(id, "app1") + "env/API_KEY",
		apphost.AppSecretPrefix(id, "app1") + "preview-env/TOKEN",
		sharedvars.Prefix(id) + "DB_URL",
		"projects/" + id + "/edgefn/secrets",
		domain.AuthProviderSecretPath(id, "google"),
		domain.AuthHooksSecretPath(id),
		domain.GuestCaptchaSecretPath(id),
		apphost.RegistryCredentialPrefix(id) + "ghcr.io",
		"projects/" + id + "/credentials/admin", "projects/" + id + "/credentials/excalibase_app",
		"projects/" + id + "/credentials/excalibase_runtime", "projects/" + id + "/credentials/excalibase_reader",
		"projects/" + id + "/credentials/reporting_login",
		"projects/" + id + "/logdrains/d1",
		"projects/" + id + "/storage-s3/AKIA1",
	}
}

func listAs(t *testing.T, role string) []string {
	t.Helper()
	h := vaultScopeHandler(t)
	for _, p := range append(platformPaths(t), customerPaths()...) {
		if err := h.v.Put(p, map[string]string{"k": "v"}); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	r.Get("/{projectId}/secrets", h.ListProjectSecretNames)
	req := httptest.NewRequest(http.MethodGet, "/"+secretListProject+"/secrets", nil)
	req = req.WithContext(auth.SetUser(context.Background(), &domain.User{ID: "u", Role: role, Active: true}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var out struct{ Paths []string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out.Paths)
	return out.Paths
}

func TestListProjectSecretNames_ACustomerSeesOnlyTheirOwn(t *testing.T) {
	got := strings.Join(listAs(t, "user"), "\n")
	for _, p := range platformPaths(t) {
		if strings.Contains(got, p) {
			t.Errorf("customer sees platform path %s", p)
		}
	}
	for _, p := range customerPaths() {
		if !strings.Contains(got, p) {
			t.Errorf("customer lost own path %s", p)
		}
	}
}

func TestListProjectSecretNames_PlatformStaffSeeEverything(t *testing.T) {
	got := strings.Join(listAs(t, "platform_admin"), "\n")
	for _, p := range append(platformPaths(t), customerPaths()...) {
		if !strings.Contains(got, p) {
			t.Errorf("staff misses %s", p)
		}
	}
}

func TestCustomerSecretPath_PinsEveryKindOnPurpose(t *testing.T) {
	for _, p := range customerPaths() {
		if !customerSecretPath(secretListProject, p) {
			t.Errorf("%s should be a customer path", p)
		}
	}
	for _, p := range platformPaths(t) {
		if customerSecretPath(secretListProject, p) {
			t.Errorf("%s should be a platform path", p)
		}
	}
	if customerSecretPath(secretListProject, "projects/other/apps/a/env/X") {
		t.Error("another project's path must not match")
	}
}
