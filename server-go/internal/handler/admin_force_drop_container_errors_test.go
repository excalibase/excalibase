package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1085: the refusal and error paths of the force drop of a container with no database row.

const (
	dropBody       = `{"reason":"abandoned"}`
	storeBoomText  = "pq: connection refused to 10.1.2.3"
	containerAdmin = "admin-7"
)

// faultyContainers is the fake container store with a failure that can be set per call.
type faultyContainers struct {
	*fakestore.Projects
	findErr     error
	writerErr   error
	servicesErr error
}

func (f *faultyContainers) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.Projects.FindProject(ctx, id)
}

func (f *faultyContainers) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	if f.writerErr != nil {
		return f.writerErr
	}
	return f.Projects.WithV2Writer(ctx, fn)
}

func (f *faultyContainers) ServicesOfProject(ctx context.Context, id string) ([]domain.ProjectService, error) {
	if f.servicesErr != nil {
		return nil, f.servicesErr
	}
	return f.Projects.ServicesOfProject(ctx, id)
}

type faultyDropRig struct {
	router http.Handler
	store  *faultyContainers
	audit  *syncAudit
	id     string
}

// newFaultyDropRig serves the force drop with a container present in a store that fails on demand. The
// admin is signed in, so the audit row can name them.
func newFaultyDropRig(t *testing.T) *faultyDropRig {
	t.Helper()
	plain := newContainerDropRig(t)
	id := plain.addContainer(t, domain.ProjectActive)
	store := &faultyContainers{Projects: plain.containers}
	instances := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	provSvc := newDockerProvSvc(t, instances)
	provSvc.SetContainerStore(store)
	audit := &syncAudit{}
	h := NewAdminHandler(provSvc, instances, nil, audit, nil, "", nil)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), &domain.User{ID: containerAdmin, Role: "platform_admin", Active: true})))
		})
	})
	router.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
	return &faultyDropRig{router: router, store: store, audit: audit, id: id}
}

func (rig *faultyDropRig) drop(body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rig.router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/projects/"+rig.id, strings.NewReader(body)))
	return w
}

func (rig *faultyDropRig) stays(t *testing.T) {
	t.Helper()
	if _, err := rig.store.Projects.FindProject(context.Background(), rig.id); err != nil {
		t.Fatalf("the container is gone after a refused drop: %v", err)
	}
	if rig.audit.count() != 0 {
		t.Fatal("a refused drop wrote an audit row")
	}
}

func assertNoInternals(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(w.Body.String(), "10.1.2.3") || strings.Contains(w.Body.String(), "connection refused") {
		t.Fatalf("the answer shows the store's error: %s", w.Body.String())
	}
}

func TestForceDropContainerReadFailureIs500WithoutInternals(t *testing.T) {
	rig := newFaultyDropRig(t)
	rig.store.findErr = errors.New(storeBoomText)
	w := rig.drop(dropBody)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), errContainerFailed) {
		t.Fatalf("got %d %s; a store that cannot be read is a 500, never a 404 that hides the drop", w.Code, w.Body.String())
	}
	assertNoInternals(t, w)
	rig.stays(t)
}

func TestForceDropContainerWithoutAContainerStoreIs404(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	h := NewAdminHandler(newDockerProvSvc(t, store), store, nil, &syncAudit{}, nil, "", nil)
	router := chi.NewRouter()
	router.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/projects/prj-aaaaaaaaaaaa", strings.NewReader(dropBody)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("got %d; a service with no container store answers the same 404 as an unknown id", w.Code)
	}
}

func TestForceDropContainerRefusesAnUnreadableBody(t *testing.T) {
	rig := newFaultyDropRig(t)
	for _, body := range []string{`{"reason":`, `not json`, `{"reason":5}`} {
		if w := rig.drop(body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), backfillBodyInvalid) {
			t.Fatalf("body %q: got %d %s, want 400", body, w.Code, w.Body.String())
		}
	}
	rig.stays(t)
}

func TestForceDropContainerAuditNamesTheAdmin(t *testing.T) {
	rig := newFaultyDropRig(t)
	if w := rig.drop(dropBody); w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	entry := rig.audit.first(t)
	if entry.UserID != containerAdmin || entry.ResourceID != rig.id || !strings.Contains(entry.Details, "org=org-1") {
		t.Fatalf("audit = %+v, want the signed-in admin, the container and its org", entry)
	}
}

func TestForceDropContainerGoneBeforeTheRemovalIs404(t *testing.T) {
	rig := newFaultyDropRig(t)
	rig.store.writerErr = storage.ErrContainerNotFound
	if w := rig.drop(dropBody); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), errProjectNotFound) {
		t.Fatalf("got %d %s; a container removed by someone else meanwhile is the usual 404", w.Code, w.Body.String())
	}
	rig.stays(t)
}

func TestForceDropContainerHeldAnswers409EvenWhenTheCountCannotBeRead(t *testing.T) {
	cases := map[string]error{
		"count unreadable":         errors.New(storeBoomText),
		"nothing counted (a race)": nil,
	}
	for name, servicesErr := range cases {
		rig := newFaultyDropRig(t)
		rig.store.writerErr = storage.ErrContainerNotEmpty
		rig.store.servicesErr = servicesErr
		w := rig.drop(dropBody)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), errContainerNotEmpty) {
			t.Fatalf("%s: got %d %s, want 409 with the general text", name, w.Code, w.Body.String())
		}
		assertNoInternals(t, w)
		rig.stays(t)
	}
}

func TestForceDropContainerRemovalFailureIs500WithoutInternals(t *testing.T) {
	rig := newFaultyDropRig(t)
	rig.store.writerErr = errors.New(storeBoomText)
	w := rig.drop(dropBody)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), errContainerFailed) {
		t.Fatalf("got %d %s, want 500", w.Code, w.Body.String())
	}
	assertNoInternals(t, w)
	rig.stays(t)
}

// A database project whose teardown fails answers the error and writes no audit row (the log line of that
// path names the failure through the shared constant).
func TestForceDropDatabaseProjectTeardownFailureWritesNoAudit(t *testing.T) {
	store := &inMemoryInstanceStore{
		insts: map[string]*domain.DatabaseInstance{
			"proj-x": {ProjectID: "proj-x", OrgID: "org-1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-x"},
		},
		hooks: &deleteHooks{failFor: map[string]error{"proj-x": errors.New(storeBoomText)}, deletes: map[string]int{}},
	}
	audit := &syncAudit{}
	h := NewAdminHandler(newDockerProvSvc(t, store), store, nil, audit, nil, "", nil)
	router := chi.NewRouter()
	router.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/projects/proj-x", strings.NewReader(revokeReasonBody)))
	if w.Code < 400 || audit.count() != 0 {
		t.Fatalf("got %d %s with %d audit rows; a failed teardown is an error and is not audited as done", w.Code, w.Body.String(), audit.count())
	}
	assertNoInternals(t, w)
}
