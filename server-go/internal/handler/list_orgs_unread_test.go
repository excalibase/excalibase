package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type unreadOrgs struct{ *adminOrgStore }

func (unreadOrgs) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) {
	return nil, errors.New("database silent")
}

// EXC-1412: a caller whose orgs could not be read is not a caller with no databases.
func TestListInstancesWhoseOrgsCannotBeReadIsAnErrorNotAnEmptyList(t *testing.T) {
	files, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &orgScopedStore{FileSystemStore: files}
	h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), nil), unreadOrgs{&adminOrgStore{}})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: testUser1, Role: "user", Active: true}))
	w := httptest.NewRecorder()
	h.ListInstances(w, req)
	if w.Code != http.StatusInternalServerError || len(store.asked) != 0 {
		t.Fatalf("%d %s asked %v", w.Code, w.Body, store.asked)
	}
}
