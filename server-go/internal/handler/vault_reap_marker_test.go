package handler

import (
	"context"
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

// reapApp is an app with no variable and no deploy: the reaper's view of a secret nothing names any more.
type reapApp struct{ apphost.Store }

func (reapApp) Get(projectID, id string) (*apphost.App, error) {
	return &apphost.App{ID: id, ProjectID: projectID}, nil
}

type reapDeploys struct{ apphost.DeployStore }

func (reapDeploys) HasDeployedURL(string, string, string) (bool, error) { return false, nil }
func (reapDeploys) RanUnderOtherName(string, string, string) (bool, error) {
	return false, nil
}

func (reapDeploys) GetLastSucceeded(string, string) (*apphost.Deploy, error) { return nil, nil }
func (reapDeploys) ListUnfinished() ([]*apphost.Deploy, error)               { return nil, nil }
func (reapDeploys) ListCanaries() ([]*apphost.Deploy, error)                 { return nil, nil }

// A removed secret waits out a grace before it is deleted. Whatever the reaper keeps while it waits must not be
// visible through the vault routes: a customer would see a made-up entry, and a fingerprint of their value.
func TestTheReapersBookkeepingIsNeverListedOrReadThroughTheVaultRoutes(t *testing.T) {
	h := vaultScopeHandler(t)
	secret := apphost.AppSecretRef(vaultProjectA, "app1", "API_KEY").Path
	if err := h.v.Put(secret, map[string]string{"value": "sk-live-1234"}); err != nil {
		t.Fatal(err)
	}
	pathsBefore, namesBefore := allVaultPaths(t, h), customerNamesOf(t, h)
	reapOnce(t, h, secret)

	if got := allVaultPaths(t, h); !equalStrings(got, pathsBefore) {
		t.Errorf("the reaper put entries in the vault: before %v, after %v", pathsBefore, got)
	}
	if got := customerNamesOf(t, h); !equalStrings(got, namesBefore) {
		t.Errorf("a customer's secret names changed: before %v, after %v", namesBefore, got)
	}
	member := &domain.User{ID: vaultMemberA, Role: "platform_operator", Active: true}
	for _, prefix := range []string{"projects/" + vaultProjectA + "/", "projects/" + vaultProjectA + "/apps/app1/", "projects/" + vaultProjectA} {
		code, body := vaultGet(t, h, "/api/vault/secrets-list?prefix="+prefix, member, sessionToken())
		if code != http.StatusOK || strings.Contains(body, "unreferenced") || strings.Contains(body, "reaper") {
			t.Errorf("prefix %q lists a marker: %d %s", prefix, code, body)
		}
	}
	code, body := vaultGet(t, h, "/api/vault/secrets-list", adminUser(), sessionToken())
	if code != http.StatusOK || strings.Contains(body, "unreferenced") || strings.Contains(body, "reaper") {
		t.Errorf("the full listing shows a marker: %d %s", code, body)
	}
	for _, p := range []string{secret + ".unreferenced", strings.Replace(secret, "projects/", "platform/secret-reaper/", 1)} {
		if code, body := vaultGet(t, h, "/api/vault/secrets/"+p, member, sessionToken()); code == http.StatusOK {
			t.Errorf("a marker was read at %s: %s", p, body)
		}
	}
}

func equalStrings(a, b []string) bool {
	sort.Strings(a)
	sort.Strings(b)
	return strings.Join(a, "\n") == strings.Join(b, "\n")
}

func allVaultPaths(t *testing.T, h *VaultHandler) []string {
	t.Helper()
	paths, err := h.v.List("")
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func customerNamesOf(t *testing.T, h *VaultHandler) []string {
	t.Helper()
	r := chi.NewRouter()
	r.Get("/{projectId}/secrets", h.ListProjectSecretNames)
	req := httptest.NewRequest(http.MethodGet, "/"+vaultProjectA+"/secrets", nil)
	req = req.WithContext(auth.SetUser(context.Background(), &domain.User{ID: "u", Role: "user", Active: true}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out struct{ Paths []string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out.Paths)
	return out.Paths
}

// reapMarks is the reaper's bookkeeping in memory; the platform keeps it in its own table.
type reapMarks struct{ m map[string]apphost.ReapMark }

func (k *reapMarks) Get(_, _, path string) (*apphost.ReapMark, error) {
	if mark, ok := k.m[path]; ok {
		return &mark, nil
	}
	return nil, nil
}
func (k *reapMarks) Put(_, _, path string, mark apphost.ReapMark) error {
	k.m[path] = mark
	return nil
}
func (k *reapMarks) Delete(_, _, path string) error { delete(k.m, path); return nil }

func reapOnce(t *testing.T, h *VaultHandler, path string) {
	t.Helper()
	marks := &reapMarks{m: map[string]apphost.ReapMark{}}
	apphost.NewSecretReaper(h.v, marks, reapDeploys{}, reapApp{}).Reap(vaultProjectA, "app1", []string{path})
	if len(marks.m) != 1 {
		t.Fatalf("the reaper must have marked the removed secret, marks: %v", marks.m)
	}
}

func (reapDeploys) GetLatest(string, string) (*apphost.Deploy, error) { return nil, nil }
