package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	stuckPath   = "/api/admin/projects/prj-stuckaaaaaaa/finish-teardown"
	stuckReason = `{"reason":"customer asked support to clear it"}`
)

type fakeTeardownStore struct {
	container *domain.Project
	services  []domain.StuckService
	swept     int
	sweeps    int
	err       error
	cleared   int
	sweepErr  error
	// reusedAfter turns the container ACTIVE once FindProject has been called this many times.
	reusedAfter int
	// failFindAfter makes FindProject fail once it has been called this many times.
	failFindAfter int
	finds         int
	backups       []string
}

func (f *fakeTeardownStore) FindProject(_ context.Context, id string) (*domain.Project, error) {
	if f.container == nil || f.container.ID != id {
		return nil, storage.ErrContainerNotFound
	}
	f.finds++
	if f.failFindAfter > 0 && f.finds > f.failFindAfter {
		return nil, errors.New("lookup failed")
	}
	if f.reusedAfter > 0 && f.finds > f.reusedAfter {
		reused := *f.container
		reused.Status = domain.ProjectActive
		return &reused, nil
	}
	return f.container, nil
}

func (f *fakeTeardownStore) StuckServices(context.Context, string) ([]domain.StuckService, error) {
	return f.services, f.err
}

func (f *fakeTeardownStore) ClearDerivedRows(context.Context, string) error {
	f.cleared++
	return nil
}

func (f *fakeTeardownStore) HoldingBackups(context.Context, string) ([]string, error) {
	return f.backups, nil
}

func (f *fakeTeardownStore) SweepContainer(context.Context, string) (bool, error) {
	f.sweeps++
	if f.sweepErr != nil {
		return false, f.sweepErr
	}
	if f.swept > 0 {
		f.container = nil
	}
	return f.swept > 0, nil
}

type fakeRemover struct {
	deleted  []string
	failures map[string]error
	disk     bool
}

func (f *fakeRemover) DeleteApp(_ context.Context, projectID, appID string, confirmDisk bool) error {
	f.disk = confirmDisk
	if err := f.failures[appID]; err != nil {
		return err
	}
	f.deleted = append(f.deleted, "app/"+projectID+"/"+appID)
	return nil
}

func (f *fakeRemover) DeleteSite(_ context.Context, projectID, siteID string) error {
	if err := f.failures[siteID]; err != nil {
		return err
	}
	f.deleted = append(f.deleted, "site/"+projectID+"/"+siteID)
	return nil
}

type auditChannel struct{ entries chan *domain.AuditEntry }

func (a auditChannel) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	a.entries <- e
	return nil
}

func finishRig(store *fakeTeardownStore, remover *fakeRemover) (*chi.Mux, auditChannel) {
	audit := auditChannel{entries: make(chan *domain.AuditEntry, 4)}
	h := NewAdminHandler(nil, nil, nil, audit, nil, "", nil)
	h.SetContainerTeardown(store, remover)
	r := chi.NewRouter()
	r.Post("/api/admin/projects/{projectId}/finish-teardown", h.FinishTeardown)
	return r, audit
}

func markedContainer() *domain.Project {
	return &domain.Project{ID: "prj-stuckaaaaaaa", OrgID: "org-1", Status: domain.ProjectDeleted}
}

func post(r http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestFinishTeardownAdminActionClearsStuckContainer(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), swept: 1, services: []domain.StuckService{
		{Kind: "app", ProjectID: "proj-old", ID: "a1"}, {Kind: "site", ProjectID: "proj-old", ID: "s1"}}}
	remover := &fakeRemover{}
	router, _ := finishRig(store, remover)
	w := post(router, stuckPath, `{"reason":"clear it","confirmDeleteDisk":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if got := strings.Join(remover.deleted, ","); got != "app/proj-old/a1,site/proj-old/s1" {
		t.Fatalf("removed %q", got)
	}
	if !remover.disk || store.sweeps != 1 || !strings.Contains(w.Body.String(), `"containerRemoved":true`) {
		t.Fatalf("disk=%v sweeps=%d body=%s", remover.disk, store.sweeps, w.Body.String())
	}
}

func TestFinishTeardownIsAudited(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), swept: 1}
	router, audit := finishRig(store, &fakeRemover{})
	if w := post(router, stuckPath, stuckReason); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var entry *domain.AuditEntry
	select {
	case entry = <-audit.entries:
	case <-time.After(5 * time.Second):
		t.Fatal("the action wrote no audit entry")
	}
	if entry.Action != "admin.finish_teardown" || entry.ResourceID != "prj-stuckaaaaaaa" || !strings.Contains(entry.Details, "customer asked support") {
		t.Fatalf("audit entry %+v", entry)
	}
}

func TestFinishTeardownNeedsAWrittenReason(t *testing.T) {
	router, _ := finishRig(&fakeTeardownStore{container: markedContainer()}, &fakeRemover{})
	if w := post(router, stuckPath, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
}

func TestFinishTeardownRefusesAContainerThatIsNotMarked(t *testing.T) {
	live := markedContainer()
	live.Status = domain.ProjectActive
	remover := &fakeRemover{}
	router, _ := finishRig(&fakeTeardownStore{container: live, services: []domain.StuckService{{Kind: "app", ProjectID: "p", ID: "a1"}}}, remover)
	if w := post(router, stuckPath, stuckReason); w.Code != http.StatusConflict || len(remover.deleted) != 0 {
		t.Fatalf("status %d, removed %v: a live container's apps are never touched", w.Code, remover.deleted)
	}
}

func TestFinishTeardownUnknownAndNonContainerIdsAre404(t *testing.T) {
	router, _ := finishRig(&fakeTeardownStore{container: markedContainer()}, &fakeRemover{})
	for _, path := range []string{"/api/admin/projects/prj-nothing/finish-teardown", "/api/admin/projects/proj-legacy/finish-teardown"} {
		if w := post(router, path, stuckReason); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", path, w.Code)
		}
	}
}

func TestFinishTeardownReportsAServiceThatWillNotGoAndKeepsGoing(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), services: []domain.StuckService{
		{Kind: "app", ProjectID: "p", ID: "a1"}, {Kind: "site", ProjectID: "p", ID: "s1"}}}
	remover := &fakeRemover{failures: map[string]error{"a1": errors.New("kube said: secret internal detail")}}
	router, _ := finishRig(store, remover)
	w := post(router, stuckPath, stuckReason)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"status":"partial"`) || !strings.Contains(body, `"a1"`) {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	if strings.Contains(body, "secret internal detail") {
		t.Fatalf("the response leaks the error: %s", body)
	}
	if len(remover.deleted) != 1 || remover.deleted[0] != "site/p/s1" {
		t.Fatalf("the site after the failed app is still removed: %v", remover.deleted)
	}
}

func TestFinishTeardownIsOffWithoutTheTeardownWiring(t *testing.T) {
	h := NewAdminHandler(nil, nil, nil, nil, nil, "", nil)
	r := chi.NewRouter()
	r.Post("/api/admin/projects/{projectId}/finish-teardown", h.FinishTeardown)
	if w := post(r, stuckPath, stuckReason); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", w.Code)
	}
}

func TestFinishTeardownNeverDeletesBackupsAndNamesWhatHoldsTheContainer(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), backups: []string{"bk-1", "bk-2"}}
	router, _ := finishRig(store, &fakeRemover{})
	w := post(router, stuckPath, stuckReason)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"status":"partial"`) || !strings.Contains(body, `"bk-1","bk-2"`) ||
		!strings.Contains(body, "retention") || !strings.Contains(body, `"containerRemoved":false`) {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	if store.cleared != 1 {
		t.Fatalf("metrics and pauses are cleared once: %d", store.cleared)
	}
}

func TestFinishTeardownStopsWhenTheContainerIsReusedMidWay(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), reusedAfter: 2, services: []domain.StuckService{
		{Kind: "app", ProjectID: "p", ID: "a1"}, {Kind: "app", ProjectID: "p", ID: "a2"}}}
	remover := &fakeRemover{}
	router, _ := finishRig(store, remover)
	w := post(router, stuckPath, stuckReason)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"status":"partial"`) || !strings.Contains(body, "reused") {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	if len(remover.deleted) != 1 || store.sweeps != 0 || store.cleared != 0 {
		t.Fatalf("removed %v, swept %d, cleared %d: once the project is active again its apps are live and nothing more is touched", remover.deleted, store.sweeps, store.cleared)
	}
}

func TestFinishTeardownAuditsEvenWhenALaterStepFails(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), sweepErr: errors.New("boom"), services: []domain.StuckService{{Kind: "app", ProjectID: "p", ID: "a1"}}}
	remover := &fakeRemover{}
	router, audit := finishRig(store, remover)
	if w := post(router, stuckPath, stuckReason); w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", w.Code)
	}
	select {
	case entry := <-audit.entries:
		if !strings.Contains(entry.Details, "apps=1") || !strings.Contains(entry.Details, "error=true") {
			t.Fatalf("audit entry %+v", entry)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("apps were removed and nothing was audited")
	}
}

func TestFinishTeardownSaysWhenAnAppNeedsTheDiskConfirmed(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), services: []domain.StuckService{
		{Kind: "app", ProjectID: "p", ID: "a1"}, {Kind: "app", ProjectID: "p", ID: "a2"}}}
	remover := &fakeRemover{failures: map[string]error{"a1": service.ErrAppDiskDeleteUnconfirmed, "a2": errors.New("other")}}
	router, _ := finishRig(store, remover)
	body := post(router, stuckPath, stuckReason).Body.String()
	if !strings.Contains(body, `{"kind":"app","id":"a1","reason":"disk_unconfirmed"}`) || !strings.Contains(body, `{"kind":"app","id":"a2","reason":"failed"}`) {
		t.Fatalf("body %s", body)
	}
}

func TestFinishTeardownSaysSoWhenTheContainerIsReusedBeforeTheSweep(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), reusedAfter: 1}
	router, _ := finishRig(store, &fakeRemover{})
	body := post(router, stuckPath, stuckReason).Body.String()
	if !strings.Contains(body, `"status":"partial"`) || !strings.Contains(body, "reused") || !strings.Contains(body, `"containerRemoved":false`) {
		t.Fatalf("body %s", body)
	}
}

func TestFinishTeardownDoesNotClaimAReuseWhenTheLookupFails(t *testing.T) {
	store := &fakeTeardownStore{container: markedContainer(), failFindAfter: 1}
	router, _ := finishRig(store, &fakeRemover{})
	body := post(router, stuckPath, stuckReason).Body.String()
	if strings.Contains(body, "reused") || !strings.Contains(body, `"containerRemoved":false`) {
		t.Fatalf("a failed lookup is not a reuse: %s", body)
	}
}
