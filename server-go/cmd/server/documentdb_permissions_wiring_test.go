package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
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
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: "doc-proj", OrgID: "org1", Status: "ACTIVE",
		Namespace: "org1-doc-proj", PostgresVersion: "17", DocumentDB: true, DatabaseName: "appdb"}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(instances, provisioner.NewFactory(), nil)
	svc.SetVault(documentVault{data: map[string]map[string]string{}})
	svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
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
