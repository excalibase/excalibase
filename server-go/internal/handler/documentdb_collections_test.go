package handler

import (
	"context"
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// EXC-930: a DocumentDB project declares its collections through the API.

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
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "doc-proj", OrgID: "org1", Status: "ACTIVE",
		Namespace: "org1-doc-proj", PostgresVersion: "17", DocumentDB: documentDB}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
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

// noPermissionDocs is a project with no saved permission, so a declaration leaves none orphaned.
type noPermissionDocs struct{}

func (noPermissionDocs) Document(context.Context, string) (*domain.PermissionDocument, error) {
	return &domain.PermissionDocument{}, nil
}
