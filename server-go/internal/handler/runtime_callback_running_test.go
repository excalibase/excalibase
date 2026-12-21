package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// A project's runtime calls back with its token. A runtime pod that outlives
// its project's right to run (owner suspended, project being deleted or
// restored) must be refused on every callback route with the answer invoke
// gives, and a project that is running, pausing or resuming must not be.

const (
	cbSecret    = "callback-secret"
	cbProjectID = "proj_cb1"
	cbOrgID     = "org-cb1"
)

type callbackRig struct {
	instances *fakestore.Instances
	suspended map[string]bool
	guard     *orgguard.Guard
}

func newCallbackRig(status string) *callbackRig {
	rig := &callbackRig{instances: fakestore.NewInstances(), suspended: map[string]bool{}}
	rig.instances.Items[cbProjectID] = &domain.DatabaseInstance{ProjectID: cbProjectID, OrgID: cbOrgID, Status: status}
	rig.guard = orgguard.New(rig.instances, func(context.Context) (map[string]bool, error) {
		return rig.suspended, nil
	}).WithServingTTL(0)
	return rig
}

func cbToken() string { return edgefn.DeriveRuntimeSecret(cbSecret, cbProjectID) }

// callbackCase is one runtime callback route, built over the rig's project.
type callbackCase struct {
	name string
	// serve sends the route one authenticated request and answers its status.
	serve func(t *testing.T, rig *callbackRig) int
}

func scheduleCallback(t *testing.T, rig *callbackRig) int {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.MatchExpectationsInOrder(false)
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, rig.instances, nil, "")
	h.runtimeSecret = cbSecret
	h.SetOrgGuard(rig.guard)
	h.SetSchedulerDBFn(func(context.Context, string) (*sql.DB, error) { return db, nil })
	r := chi.NewRouter()
	r.Post("/internal/runtime/projects/{projectId}/scheduler", h.InternalSchedule)
	req := httptest.NewRequest(http.MethodPost, "/internal/runtime/projects/"+cbProjectID+"/scheduler",
		strings.NewReader(`{"ops":[{"op":"cancel","id":"abc"}]}`))
	req.Header.Set(runtimeTokenHeader, cbToken())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func metadataCallback(t *testing.T, rig *callbackRig) int {
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, rig.instances, nil, "")
	h.runtimeSecret = cbSecret
	h.SetOrgGuard(rig.guard)
	r := chi.NewRouter()
	r.Post("/internal/runtime/functions/{fnId}/metadata", h.ReceiveExportMetadata)
	body, _ := json.Marshal(map[string]any{"projectId": cbProjectID, "exports": []any{}})
	req := httptest.NewRequest(http.MethodPost, "/internal/runtime/functions/users/metadata", bytes.NewReader(body))
	req.Header.Set(runtimeTokenHeader, cbToken())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func storageCallback(method, path, body string) func(t *testing.T, rig *callbackRig) int {
	return func(t *testing.T, rig *callbackRig) int {
		store := newInMemoryBucketStoreForTest()
		h := NewStorageHandler(newStubbedStorageService(t, store, newStorageBackendStub(), nil), rig.instances)
		h.SetRuntimeSecret(cbSecret)
		h.SetOrgGuard(rig.guard)
		r := chi.NewRouter()
		h.InternalRoutes(r)
		req := httptest.NewRequest(method, "/internal/storage/"+cbProjectID+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(runtimeTokenHeader, cbToken())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if len(store.buckets) != 0 && w.Code >= 400 {
			t.Errorf("%s %s answered %d yet provisioned a bucket", method, path, w.Code)
		}
		return w.Code
	}
}

func callbackCases() []callbackCase {
	return []callbackCase{
		{"scheduler", scheduleCallback},
		{"export metadata", metadataCallback},
		{"storage upload-url", storageCallback(http.MethodPost, "/upload-url", `{"contentType":"image/png","size":16}`)},
		{"storage confirm-upload", storageCallback(http.MethodPost, "/confirm-upload", `{"storageId":"kg2_x","uploadId":"u"}`)},
		{"storage download-url", storageCallback(http.MethodPost, "/download-url", `{"storageId":"kg2_x"}`)},
		{"storage metadata", storageCallback(http.MethodGet, "/metadata/kg2_x", ``)},
		{"storage delete", storageCallback(http.MethodDelete, "/kg2_x", ``)},
	}
}

func TestRuntimeCallbacks_RefuseAProjectThatMayNotRun(t *testing.T) {
	refused := map[string]int{
		string(domain.StatusDeleting):             http.StatusConflict,
		string(domain.StatusBackupsPendingDelete): http.StatusConflict,
		string(domain.StatusPendingDeletion):      http.StatusConflict,
		string(domain.StatusRestoring):            http.StatusConflict,
	}
	for _, c := range callbackCases() {
		for status, want := range refused {
			if got := c.serve(t, newCallbackRig(status)); got != want {
				t.Errorf("%s with the project %s: status %d, want %d", c.name, status, got, want)
			}
		}
		suspended := newCallbackRig(string(domain.StatusActive))
		suspended.suspended[cbOrgID] = true
		if got := c.serve(t, suspended); got != http.StatusForbidden {
			t.Errorf("%s with the owner suspended: status %d, want 403", c.name, got)
		}
	}
}

// The control: the same routes, same token, same project, are not refused
// while it runs, is pausing, or is resuming (the scheduler's own sweep after
// a resume depends on the last one).
func TestRuntimeCallbacks_ServeAProjectThatMayRun(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusActive, domain.StatusResuming, domain.StatusPausing} {
		for _, c := range callbackCases() {
			got := c.serve(t, newCallbackRig(string(status)))
			if got == http.StatusForbidden || got == http.StatusConflict || got == http.StatusServiceUnavailable {
				t.Errorf("%s with the project %s: status %d, want it served", c.name, status, got)
			}
		}
	}
	if got := scheduleCallback(t, newCallbackRig(string(domain.StatusActive))); got != http.StatusNoContent {
		t.Errorf("scheduler on an active project: status %d, want 204", got)
	}
	if got := metadataCallback(t, newCallbackRig(string(domain.StatusActive))); got != http.StatusNotFound {
		t.Errorf("metadata on an active project with no such function: status %d, want 404 from the route itself", got)
	}
}

// A refusal must not tell an unauthenticated caller anything about the
// project: the token is checked first.
func TestRuntimeCallbacks_BadTokenStillAnswers401ForADeletingProject(t *testing.T) {
	rig := newCallbackRig(string(domain.StatusDeleting))
	store := newInMemoryBucketStoreForTest()
	h := NewStorageHandler(newStubbedStorageService(t, store, newStorageBackendStub(), nil), rig.instances)
	h.SetRuntimeSecret(cbSecret)
	h.SetOrgGuard(rig.guard)
	r := chi.NewRouter()
	h.InternalRoutes(r)
	req := httptest.NewRequest(http.MethodPost, "/internal/storage/"+cbProjectID+"/upload-url", strings.NewReader(`{}`))
	req.Header.Set(runtimeTokenHeader, "wrong")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", w.Code)
	}
}
