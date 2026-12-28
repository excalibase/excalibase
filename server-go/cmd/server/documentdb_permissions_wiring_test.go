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
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

// EXC-930: the permission handler and the provisioning service judge each other.
// Left unwired, a permission naming an undeclared collection would be saved and
// a declaration would orphan rules without a word, and the project would answer
// 503 on its first request.

type documentVault struct {
	vaultclient.VaultClient
	data map[string]map[string]string
}

func (v documentVault) Sealed() bool { return false }
func (v documentVault) Get(path string) (map[string]string, error) {
	record, ok := v.data[path]
	if !ok {
		return nil, vault.ErrNotFound
	}
	return record, nil
}
func (v documentVault) Put(path string, data map[string]string) error {
	v.data[path] = data
	return nil
}

// savedPermissions is a permission store that keeps what it is given.
type savedPermissions struct {
	storage.PermissionStore
	saved []domain.TablePermission
}

func (s *savedPermissions) PutPermission(_ context.Context, p domain.TablePermission) (bool, error) {
	s.saved = append(s.saved, p)
	return true, nil
}

func (s *savedPermissions) Document(context.Context, string) (*domain.PermissionDocument, error) {
	doc := &domain.PermissionDocument{}
	for _, p := range s.saved {
		doc.Tables = append(doc.Tables, domain.TablePermissions{Table: p.Table, Role: p.Role, Select: p.Definition})
	}
	return doc, nil
}

func TestDocumentPermissionsAreWiredBothWays(t *testing.T) {
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "doc-proj", OrgID: "org1", Status: "ACTIVE",
		Namespace: "org1-doc-proj", PostgresVersion: "17", DocumentDB: true, DatabaseName: "appdb", DeploymentMode: domain.ModeK8s}
	domain.BackfillInfra(inst)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	// The first declaration asks the database for SQL tables (EXC-1372); this one has none.
	kube := k8s.NewMockClient()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{Infra: inst.Infra, ProjectID: inst.ProjectID, Namespace: inst.Namespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	cluster.Object["status"] = map[string]interface{}{"currentPrimary": inst.Infra.PostgresPrimaryPod()}
	if err := kube.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(instances, provisioner.NewFactory(), kube)
	svc.SetVault(documentVault{data: map[string]map[string]string{}})
	svc.SetFeatures(features.NewStatic())
	store := &savedPermissions{}
	permissionHandler := handler.NewPermissionHandler(store, instances, nil)
	wireDocumentPermissions(svc, permissionHandler, store)

	if err := svc.DeclareDocumentCollections(context.Background(), "doc-proj", `[{"name":"orders"}]`); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/permissions", permissionHandler.PermissionRoutes)
	put := func(table string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPut,
			"/api/provision/doc-proj/permissions/tables/appdb."+table+"/roles/user/select",
			strings.NewReader(`{"filter":{},"columns":"*"}`)))
		return w
	}
	if w := put("ghost"); w.Code != http.StatusUnprocessableEntity || len(store.saved) != 0 {
		t.Fatalf("a permission on an undeclared collection: %d %s", w.Code, w.Body.String())
	}
	if w := put("orders"); w.Code != http.StatusOK {
		t.Fatalf("a permission on a declared collection: %d %s", w.Code, w.Body.String())
	}
	err = svc.DeclareDocumentCollections(context.Background(), "doc-proj", `[{"name":"items"}]`)
	if err == nil || !strings.Contains(err.Error(), "orders") {
		t.Fatalf("a declaration that orphans the saved rule: %v", err)
	}
}
