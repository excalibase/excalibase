package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// Our database is older than the work done, or nobody can say: delete, delete taken back, major upgrade and restore are
// answered "try again later", and the restore files no job that would fail a minute later.
func TestARefusalWhileOurDatabaseIsOlderSaysTryAgain(t *testing.T) {
	for _, reason := range []error{service.ErrPlatformDatabaseOlder, fmt.Errorf("%w: the cluster does not answer", service.ErrOlderNotKnown)} {
		refused := fmt.Errorf("claim project p1: %w", reason)
		for name, answer := range map[string]func(http.ResponseWriter){
			"delete":                  func(w http.ResponseWriter) { writeDeprovisionError(w, refused) },
			"delete taken back":       func(w http.ResponseWriter) { writeCancelDeletionError(w, "p1", refused) },
			"major upgrade":           func(w http.ResponseWriter) { writeMajorUpgradeError(w, "p1", refused) },
			"retry of a failed build": func(w http.ResponseWriter) { writeRetryError(w, "p1", refused) },
		} {
			w := httptest.NewRecorder()
			if answer(w); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "try again later") || strings.Contains(w.Body.String(), "cluster") {
				t.Errorf("%s, %v: %d %s", name, reason, w.Code, w.Body)
			}
		}
	}
	for name, older := range map[string]func(context.Context) (bool, error){
		"older":     func(context.Context) (bool, error) { return true, nil },
		"not known": func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") },
		"all well":  func(context.Context) (bool, error) { return false, nil },
	} {
		h := newRestoreModesHarness(t, backedUpProject())
		h.svc.SetRemovalGate(older)
		w, body := h.post(`{"mode":"in_place","confirmReplace":true,"targetTime":"2026-10-07T12:00:00Z"}`)
		want := http.StatusServiceUnavailable
		if name == "all well" {
			want = http.StatusOK
			<-h.ran
		}
		if w.Code != want {
			t.Errorf("restore, %s: %d %v, want %d", name, w.Code, body, want)
		}
		if name != "all well" && len(h.ran) != 0 {
			t.Errorf("restore, %s: its job was filed", name)
		}
	}
}

// Staff drop a project while no delete may run: refused, and its protection against deletion is still on.
func TestARefusedDropLeavesTheProtectionOn(t *testing.T) {
	yes := true
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-x": {ProjectID: "proj-x", OrgID: "org-1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-x", DeletionProtection: &yes},
	}}
	svc := newDockerProvSvc(t, store)
	svc.SetOperationClaimer(&service.OpenJobClaimer{Older: func(context.Context) (bool, error) { return true, nil }})
	r := chi.NewRouter()
	r.Delete("/api/admin/projects/{projectId}", NewAdminHandler(svc, store, nil, &syncAudit{}, nil, "", nil).ForceDropProject)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/projects/proj-x", strings.NewReader(`{"reason":"abandoned"}`)))
	if got, _ := store.FindByProjectID("proj-x"); w.Code != http.StatusServiceUnavailable || got == nil || got.DeletionProtection == nil || !*got.DeletionProtection {
		t.Errorf("%d %s; left %+v", w.Code, w.Body, got)
	}
}
