package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// EXC-930: a DocumentDB project declares its collections through the API.

// sqlAnswer is what the project's database answers when asked for its SQL tables.
var sqlAnswer string

const collectionsPath = "/api/provision/doc-proj/documentdb/collections"

func collectionsRouter(t *testing.T, documentDB bool) chi.Router {
	t.Helper()
	return collectionsRouterWith(t, documentDB, newFakeVault())
}

// collectionsRouterWith is collectionsRouter over the vault the caller gives, which may be nil.
func collectionsRouterWith(t *testing.T, documentDB bool, vault vaultclient.VaultClient) chi.Router {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "doc-proj", OrgID: "org1", Status: "ACTIVE", DatabaseName: "app",
		Namespace: "org1-doc-proj", PostgresVersion: "17", DocumentDB: documentDB, DeploymentMode: domain.ModeK8s}
	domain.BackfillInfra(inst)
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	kube := sqlDatabaseFor(t, inst)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), kube)
	svc.SetVault(vault)
	svc.SetDocumentPermissions(noPermissionDocs{})
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/documentdb/collections", NewProvisioningHandler(svc, &adminOrgStore{}).DocumentCollectionRoutes)
	return r
}

func TestAProjectDeclaresItsCollectionsAndReadsThemBack(t *testing.T) {
	r := collectionsRouter(t, true)
	declared := `[{"name":"orders","fields":{"owner":"string"}}]`
	if w := serveMongo(r, http.MethodPut, collectionsPath, declared); w.Code != http.StatusOK {
		t.Fatalf("PUT %d %s", w.Code, w.Body.String())
	}
	w := serveMongo(r, http.MethodGet, collectionsPath, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Collections json.RawMessage `json:"collections"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || string(body.Collections) != declared {
		t.Errorf("body %s err %v", w.Body.String(), err)
	}
}

func TestAProjectThatDeclaredNothingReadsAnEmptyList(t *testing.T) {
	w := serveMongo(collectionsRouter(t, true), http.MethodGet, collectionsPath, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collections":[]`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestCollectionDeclarationRefusalsHaveTheirOwnStatus(t *testing.T) {
	cases := []struct {
		name       string
		documentDB bool
		body       string
		status     int
	}{
		{"not documentdb", false, `[{"name":"orders"}]`, http.StatusConflict},
		{"invalid", true, `[{"name":"or ders"}]`, http.StatusBadRequest},
		{"not json", true, `nope`, http.StatusBadRequest},
		{"too large", true, `[` + strings.Repeat(" ", 300<<10) + `]`, http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		w := serveMongo(collectionsRouter(t, c.documentDB), http.MethodPut, collectionsPath, c.body)
		if w.Code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body.String(), c.status)
		}
	}
}

func TestCollectionsNeedTheVault(t *testing.T) {
	r := collectionsRouterWith(t, true, nil)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := serveMongo(r, method, collectionsPath, `[{"name":"orders"}]`)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
}

// sqlDatabaseFor is the project's cluster, answering the SQL table listing with sqlAnswer.
func sqlDatabaseFor(t *testing.T, inst *domain.DatabaseInstance) *k8s.MockClient {
	t.Helper()
	kube := k8s.NewMockClient()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{Infra: inst.Infra, ProjectID: inst.ProjectID, Namespace: inst.Namespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	cluster.Object["status"] = map[string]interface{}{"currentPrimary": inst.Infra.PostgresPrimaryPod()}
	if err := kube.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
	kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_class") {
			return sqlAnswer, nil
		}
		return "", nil
	}
	return kube
}

// noPermissionDocs is a project with no saved permission, so a declaration leaves none orphaned.
type noPermissionDocs struct{}

func (noPermissionDocs) DeletePermission(context.Context, string, string, string, string) error {
	return nil
}

func (noPermissionDocs) BumpPermissionVersion(context.Context, string) error { return nil }

func (noPermissionDocs) ReplaceReadRules(context.Context, string, string, []domain.TablePermission) error {
	return nil
}

func (noPermissionDocs) Document(context.Context, string) (*domain.PermissionDocument, error) {
	return &domain.PermissionDocument{}, nil
}

// EXC-1372: one collection is switched on and off through its own route.
func TestOneCollectionIsSwitchedOnAndOff(t *testing.T) {
	r := collectionsRouter(t, true)
	w := serveMongo(r, http.MethodPut, collectionsPath+"/orders", `{"fields":{"owner":"string"}}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"orders"`) {
		t.Fatalf("PUT %d %s", w.Code, w.Body.String())
	}
	if w = serveMongo(r, http.MethodDelete, collectionsPath+"/orders", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"collections":[]`) {
		t.Fatalf("DELETE %d %s", w.Code, w.Body.String())
	}
}

func TestOneCollectionRefusals(t *testing.T) {
	r := collectionsRouter(t, true)
	if w := serveMongo(r, http.MethodPut, collectionsPath+"/my-orders", `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("bad name %d %s", w.Code, w.Body.String())
	}
	if w := serveMongo(r, http.MethodPut, collectionsPath+"/orders", strings.Repeat(" ", 300<<10)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("huge body %d", w.Code)
	}
	sqlAnswer = "table:public.customers\n"
	t.Cleanup(func() { sqlAnswer = "" })
	if w := serveMongo(r, http.MethodPut, collectionsPath+"/orders", `{}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "public.customers") {
		t.Errorf("SQL in use %d %s", w.Code, w.Body.String())
	}
}

// EXC-1372: who reads is one call, and switching on twice is a conflict.
func TestWhoReadsACollectionIsSetByOneCall(t *testing.T) {
	wire := newDocumentWire(t)
	collections := docPermBase + "/documentdb/collections"
	if code, body := wire.put(collections+"/orders", `{}`); code != http.StatusOK {
		t.Fatalf("on: %d %s", code, body)
	}
	if code, body := wire.put(collections+"/orders", `{}`); code != http.StatusConflict || !strings.Contains(body, "switched on already") {
		t.Fatalf("on twice: %d %s", code, body)
	}
	readers := collections + "/orders/readers/"
	if code, body := wire.put(readers, `{"readers":"public"}`); code != http.StatusNoContent || len(wire.perms.perms) != 2 {
		t.Fatalf("public: %d %s %v", code, body, wire.perms.perms)
	}
	for path, c := range map[string]struct {
		body string
		want int
	}{readers: {`not json`, http.StatusBadRequest}, collections + "/ghost/readers/": {`{"readers":"nobody"}`, http.StatusNotFound}} {
		if code, body := wire.put(path, c.body); code != c.want {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, body := wire.put(readers, strings.Repeat(" ", 300<<10)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("huge: %d %s", code, body)
	}
	wire.perms.failWith = errors.New("pq: could not extend file: No space left on device")
	if code, body := wire.put(readers, `{"readers":"nobody"}`); code != http.StatusInternalServerError || strings.Contains(body, "pq:") || len(wire.perms.perms) != 2 {
		t.Fatalf("full disk: %d %s %v", code, body, wire.perms.perms)
	}
}
