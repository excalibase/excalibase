package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const movedProject = "proj-moved"

// pauseBeginsAfterTheRead is a store whose project begins a pause right after staff's request read it.
type pauseBeginsAfterTheRead struct {
	*storage.FileSystemStore
	t     *testing.T
	pause *heldByAPause
}

func (s *pauseBeginsAfterTheRead) begin() {
	if s.pause.running || s.pause.over {
		return
	}
	s.pause.running = true
	s.setStatus(domain.StatusPausing)
}

func (s *pauseBeginsAfterTheRead) settle() {
	s.pause.running, s.pause.over = false, true
	s.setStatus(domain.StatusPaused)
}

func (s *pauseBeginsAfterTheRead) setStatus(status domain.ProvisioningStage) {
	s.t.Helper()
	inst, err := s.FileSystemStore.FindByProjectID(movedProject)
	if err != nil || inst == nil {
		s.t.Fatalf("read the row: %v %v", inst, err)
	}
	inst.Status = string(status)
	if err := s.Update(inst); err != nil {
		s.t.Fatal(err)
	}
}

func (s *pauseBeginsAfterTheRead) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	inst, err := s.FileSystemStore.FindByProjectID(id)
	s.begin()
	return inst, err
}

func (s *pauseBeginsAfterTheRead) FindAll() ([]*domain.DatabaseInstance, error) {
	all, err := s.FileSystemStore.FindAll()
	s.begin()
	return all, err
}

// heldByAPause refuses the delete of the project while its pause runs, as the lease does.
type heldByAPause struct{ running, over bool }

func (h *heldByAPause) Claim(_ context.Context, projectID string, _ service.ProjectOperation) (func(), bool, error) {
	if h.running && projectID == movedProject {
		return nil, false, nil
	}
	return func() {
		// nothing is held here
	}, true, nil
}

func movedProjectRouter(t *testing.T) (chi.Router, *pauseBeginsAfterTheRead) {
	t.Helper()
	files, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protected := true
	for _, id := range []string{movedProject, "proj-still"} {
		if err := files.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker,
			Namespace: "ctr-" + id, Status: string(domain.StatusActive), DeletionProtection: &protected}); err != nil {
			t.Fatal(err)
		}
	}
	store := &pauseBeginsAfterTheRead{FileSystemStore: files, t: t, pause: &heldByAPause{}}
	provSvc := service.NewProvisioningService(files, provisioner.NewFactory(provisioner.NewDockerPostgreSQLProvisioner(&adminDockerMock{})), k8s.NewMockClient())
	provSvc.SetOperationClaimer(store.pause)
	h := NewAdminHandler(provSvc, store, &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme"}}, &captureAudit{}, nil, "", nil)
	r := chi.NewRouter()
	r.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	return r, store
}

func dropRequest(r chi.Router, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, path, strings.NewReader(revokeReasonBody)))
	return w
}

// stillPausing fails when the drop put the state it had read over the pause, or left the project unprotected.
func stillPausing(t *testing.T, store *pauseBeginsAfterTheRead) {
	t.Helper()
	row, err := store.FileSystemStore.FindByProjectID(movedProject)
	if err != nil || row == nil {
		t.Fatalf("the row is gone: %v", err)
	}
	if row.Status != string(domain.StatusPausing) {
		t.Errorf("the row reads %s over a database that is being paused", row.Status)
	}
	if row.DeletionProtection == nil || !*row.DeletionProtection {
		t.Error("the refused drop took the deletion protection away")
	}
}

// EXC-1520: staff's drop does not write the state it read over a pause that began since.
func TestAdmin_ForceDropProject_LeavesAPauseThatBeganMeanwhile(t *testing.T) {
	r, store := movedProjectRouter(t)
	w := dropRequest(r, "/api/admin/projects/"+movedProject)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "nothing was deleted, try again") {
		t.Errorf("answered %d %s", w.Code, w.Body)
	}
	stillPausing(t, store)

	store.settle()
	if w := dropRequest(r, "/api/admin/projects/"+movedProject); w.Code != http.StatusOK {
		t.Fatalf("the second drop, after the pause: %d %s", w.Code, w.Body)
	}
}

// The revoke lists such a project under failed, goes on with the others, and finishes when it is run again.
func TestAdmin_RevokeOrg_LeavesAPauseThatBeganMeanwhile(t *testing.T) {
	r, store := movedProjectRouter(t)
	w := dropRequest(r, "/api/admin/orgs/org-9?cascade=true")
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), `"failed":["`+movedProject+`"]`) {
		t.Errorf("answered %d %s", w.Code, w.Body)
	}
	stillPausing(t, store)
	if other, _ := store.FileSystemStore.FindByProjectID("proj-still"); other != nil {
		t.Errorf("the other project was left as %s", other.Status)
	}

	store.settle()
	if w := dropRequest(r, "/api/admin/orgs/org-9?cascade=true"); w.Code != http.StatusOK {
		t.Fatalf("the second revoke, after the pause: %d %s", w.Code, w.Body)
	}
}

func (s *inMemoryInstanceStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if existing, ok := s.insts[inst.ProjectID]; ok && existing.Status != expected {
		return storage.ErrProjectStatusChanged
	}
	return s.Update(inst)
}
