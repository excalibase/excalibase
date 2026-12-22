package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1085: a project that exists only as a container (no database row) could not be force-deleted.

type containerDropRig struct {
	router     http.Handler
	containers *fakestore.Projects
	audit      *syncAudit
}

func newContainerDropRig(t *testing.T) *containerDropRig {
	t.Helper()
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	containers := fakestore.NewProjects()
	provSvc := newDockerProvSvc(t, store)
	provSvc.SetContainerStore(containers)
	audit := &syncAudit{}
	h := NewAdminHandler(provSvc, store, nil, audit, nil, "", nil)
	r := chi.NewRouter()
	r.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
	return &containerDropRig{router: r, containers: containers, audit: audit}
}

func (rig *containerDropRig) addContainer(t *testing.T, status domain.ProjectStatus) string {
	t.Helper()
	project := &domain.Project{OrgID: "org-1", OwnerID: "u1", Name: "Only a container", Namespace: "ns", Status: status}
	if err := rig.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	}); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func (rig *containerDropRig) drop(id, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/projects/"+id, strings.NewReader(body)))
	return w
}

func (rig *containerDropRig) exists(id string) bool {
	_, err := rig.containers.FindProject(context.Background(), id)
	return err == nil
}

func TestForceDropRemovesAContainerWithNoDatabase(t *testing.T) {
	for _, status := range []domain.ProjectStatus{domain.ProjectActive, domain.ProjectPendingDeletion} {
		rig := newContainerDropRig(t)
		id := rig.addContainer(t, status)
		w := rig.drop(id, `{"reason":"abandoned and holding a slot"}`)
		if w.Code != http.StatusOK || rig.exists(id) {
			t.Fatalf("%s: got %d %s, exists=%v; the container must be removed", status, w.Code, w.Body.String(), rig.exists(id))
		}
		entry := rig.audit.first(t)
		if entry.Action != "admin.force_drop_project" || entry.ResourceID != id || !strings.Contains(entry.Details, `reason="abandoned and holding a slot"`) {
			t.Fatalf("%s: audit = %+v, want the force-drop row with its reason", status, entry)
		}
	}
}

func TestForceDropContainerKeepsBackupsUnlessAskedToPurge(t *testing.T) {
	for body, want := range map[string]storage.BackupChoice{
		`{"reason":"abandoned"}`:                              storage.KeepBackups,
		`{"reason":"abandoned","confirmDeleteBackups":false}`: storage.KeepBackups,
		`{"reason":"abandoned","confirmDeleteBackups":true}`:  storage.DeleteBackups,
	} {
		rig := newContainerDropRig(t)
		id := rig.addContainer(t, domain.ProjectActive)
		rig.containers.HoldBackups(id)
		if w := rig.drop(id, body); w.Code != http.StatusOK {
			t.Fatalf("%s: got %d %s", body, w.Code, w.Body.String())
		}
		if got, ok := rig.containers.RetainedChoice(id); !ok || got != want {
			t.Fatalf("%s: backups choice = %v (%v), want %v", body, got, ok, want)
		}
	}
}

func TestForceDropContainerNeedsAReason(t *testing.T) {
	rig := newContainerDropRig(t)
	id := rig.addContainer(t, domain.ProjectActive)
	for _, body := range []string{``, `{}`, `{"reason":"  "}`} {
		if w := rig.drop(id, body); w.Code != http.StatusBadRequest || !rig.exists(id) {
			t.Fatalf("body %q: got %d, exists=%v; no reason, no delete", body, w.Code, rig.exists(id))
		}
	}
	if rig.audit.count() != 0 {
		t.Fatal("a refused drop wrote an audit row")
	}
}

func TestForceDropContainerThatHoldsServicesIs409(t *testing.T) {
	rig := newContainerDropRig(t)
	id := rig.addContainer(t, domain.ProjectActive)
	inst := &domain.DatabaseInstance{ProjectID: "db-held", OrgID: "org-1", Namespace: "ns-held"}
	if err := rig.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), inst, id)
	}); err != nil {
		t.Fatal(err)
	}
	w := rig.drop(id, `{"reason":"abandoned"}`)
	if w.Code != http.StatusConflict || !rig.exists(id) || !strings.Contains(w.Body.String(), "1 service") {
		t.Fatalf("got %d %s, exists=%v; a held container answers 409 with the count and stays", w.Code, w.Body.String(), rig.exists(id))
	}
	if rig.audit.count() != 0 {
		t.Fatal("a refused drop wrote an audit row")
	}
}

func TestForceDropUnknownIdIs404(t *testing.T) {
	rig := newContainerDropRig(t)
	for _, id := range []string{"prj-aaaaaaaaaaaa", "proj-nothing"} {
		if w := rig.drop(id, `{"reason":"abandoned"}`); w.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d, want the same 404 as before", id, w.Code)
		}
	}
}
