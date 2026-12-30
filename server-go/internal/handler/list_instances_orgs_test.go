package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// orgScopedStore answers by org and refuses the read of the whole platform.
type orgScopedStore struct {
	*storage.FileSystemStore
	asked [][]string
	rows  []*domain.DatabaseInstance
	err   error
}

func (s *orgScopedStore) FindAll() ([]*domain.DatabaseInstance, error) {
	return nil, errors.New("the whole platform was read")
}

func (s *orgScopedStore) FindByOrgs(_ context.Context, orgIDs []string) ([]*domain.DatabaseInstance, error) {
	s.asked = append(s.asked, orgIDs)
	return s.rows, s.err
}

func listForOrgs(t *testing.T, store *orgScopedStore, orgs ...*domain.Org) *httptest.ResponseRecorder {
	t.Helper()
	files, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.FileSystemStore = files
	h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), nil), &adminOrgStore{member: orgs})
	r := chi.NewRouter()
	r.Get("/", func(w http.ResponseWriter, req *http.Request) {
		h.ListInstances(w, req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: testUser1, Role: "user", Active: true})))
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	return w
}

func TestListInstancesReadsOnlyTheCallersOrgsAndStillFilters(t *testing.T) {
	// The store answers one row too many: the handler's own filter still drops it.
	store := &orgScopedStore{rows: []*domain.DatabaseInstance{{ProjectID: "mine", OrgID: "org1"}, {ProjectID: "theirs", OrgID: "other"}}}

	w := listForOrgs(t, store, &domain.Org{ID: "org1"}, &domain.Org{ID: "org2"})

	var got []*domain.DatabaseInstance
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(got) != 1 || got[0].ProjectID != "mine" {
		t.Fatalf("listed %v", w.Body)
	}
	if len(store.asked) != 1 || !slices.Equal(store.asked[0], []string{"org1", "org2"}) {
		t.Fatalf("asked for %v", store.asked)
	}
}

func TestListInstancesOfACallerWithNoOrgListsNothing(t *testing.T) {
	store := &orgScopedStore{}
	w := listForOrgs(t, store)
	if w.Code != http.StatusOK || w.Body.String() != "[]\n" || len(store.asked) != 1 || len(store.asked[0]) != 0 {
		t.Fatalf("%d %q asked %v", w.Code, w.Body, store.asked)
	}
}

func TestListInstancesThatCannotBeReadIsAnErrorNotAnEmptyList(t *testing.T) {
	w := listForOrgs(t, &orgScopedStore{err: errors.New("database down")}, &domain.Org{ID: "org1"})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
