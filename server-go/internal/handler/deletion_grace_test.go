package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

const graceHandlerProject = "grace-h"

type pausingStub struct {
	store *storage.FileSystemStore
	err   error
}

func (p *pausingStub) useStore(store *storage.FileSystemStore) { p.store = store }

func (p *pausingStub) PauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error) error {
	if p.err != nil {
		return p.err
	}
	if err := stopApps(ctx); err != nil {
		return err
	}
	inst, _ := p.store.FindByProjectID(projectID)
	inst.Status = string(domain.StatusPaused)
	return p.store.Update(inst)
}

func (p *pausingStub) StopOpenUpgrade(context.Context, *domain.DatabaseInstance) error {
	return p.err
}

func graceRouter(t *testing.T, pauser service.DeletionPauser) (chi.Router, *storage.FileSystemStore) {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock := k8s.NewMockClient()
	mock.SetupPostgreSQLMock(graceHandlerProject, "org1-"+graceHandlerProject, 1)
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetVault(newFakeVault())
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Free)
	svc.SetOrgStore(orgs)
	withBackupTarget(t, svc)
	if stub, ok := pauser.(interface {
		useStore(*storage.FileSystemStore)
	}); ok {
		stub.useStore(store)
	}
	if pauser != nil {
		svc.SetDeletionPauser(pauser)
	}
	_ = store.Create(&domain.DatabaseInstance{
		ProjectID: graceHandlerProject, OrgID: "org1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Namespace: "org1-" + graceHandlerProject, Status: "ACTIVE",
	})
	r := chi.NewRouter()
	r.Route("/api/provision", NewProvisioningHandler(svc, nil).Routes)
	return r, store
}

func TestDeleteSchedulesAProjectHoldingData(t *testing.T) {
	r, store := graceRouter(t, &pausingStub{})

	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("delete: %d %s, want 202", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["status"] != string(domain.StatusPendingDeletion) || body["deletionDueAt"] == nil {
		t.Fatalf("body = %v", body)
	}
	if inst, _ := store.FindByProjectID(graceHandlerProject); inst == nil || inst.Status != string(domain.StatusPendingDeletion) {
		t.Fatal("the row must stay, PENDING_DELETION")
	}
}

func TestDeleteWithoutAPauserIsRefusedAndNothingChanges(t *testing.T) {
	r, store := graceRouter(t, nil)
	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
	if inst, _ := store.FindByProjectID(graceHandlerProject); inst.Status != "ACTIVE" {
		t.Fatal("project must be untouched")
	}
}

func TestDeleteThatCannotStopTheProjectSaysSo(t *testing.T) {
	r, store := graceRouter(t, &pausingStub{err: errors.New("backup did not complete")})
	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", w.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["error"] != errDeletionStopFailed {
		t.Fatalf("error = %q", body["error"])
	}
	if inst, _ := store.FindByProjectID(graceHandlerProject); inst == nil {
		t.Fatal("nothing may be deleted")
	}
}

func TestCancelDeletionRoute(t *testing.T) {
	r, store := graceRouter(t, &pausingStub{})
	if w := doRequest(r, "POST", "/api/provision/"+graceHandlerProject+"/deletion/cancel", ""); w.Code != http.StatusConflict {
		t.Fatalf("cancel with nothing scheduled: %d, want 409", w.Code)
	}
	doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")

	w := doRequest(r, "POST", "/api/provision/"+graceHandlerProject+"/deletion/cancel", "")
	if w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	if inst, _ := store.FindByProjectID(graceHandlerProject); inst.Status != string(domain.StatusPaused) {
		t.Fatalf("status %s, want PAUSED", inst.Status)
	}
	if w := doRequest(r, "POST", "/api/provision/nope/deletion/cancel", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d, want 404", w.Code)
	}
}

// A restore that would take the org past its plan is a 409 the Studio shows
// as is: it says what the plan allows and what the user can do.
func TestCancelDeletionAtThePlanLimitIsAConflict(t *testing.T) {
	r, store := graceRouter(t, &pausingStub{})
	doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	_ = store.Create(&domain.DatabaseInstance{ProjectID: "grace-new", ProjectName: "replacement", OrgID: "org1", Status: "ACTIVE"})

	w := doRequest(r, "POST", "/api/provision/"+graceHandlerProject+"/deletion/cancel", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("cancel at the limit: %d %s, want 409", w.Code, w.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	row, _ := store.FindByProjectID(graceHandlerProject)
	want := `Your plan allows 1 project and it is in use by "replacement" (running); delete one to free a slot, or move to a larger plan` +
		", then cancel the deletion again before " + row.DeletionDueAt.UTC().Format("2 January 2006 15:04 UTC")
	if body["error"] != want {
		t.Fatalf("error = %q, want %q", body["error"], want)
	}
}

func TestProtectionCannotBeToggledWhileScheduled(t *testing.T) {
	r, _ := graceRouter(t, &pausingStub{})
	doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	w := doRequest(r, "PATCH", "/api/provision/"+graceHandlerProject+"/deletion-protection", `{"enabled":true}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409", w.Code)
	}
}

// The due date is an instant: it carries its zone, so a browser in any time
// zone reads the same moment.
func TestDeletionDueAtCarriesItsZone(t *testing.T) {
	r, _ := graceRouter(t, &pausingStub{})
	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	raw, _ := body["deletionDueAt"].(string)
	if _, err := time.Parse(time.RFC3339Nano, raw); err != nil {
		t.Fatalf("deletionDueAt %q is not RFC 3339 with a zone: %v", raw, err)
	}
}

// EXC-946: a database added beside the project's own one while its DELETE was on the way refuses the stop;
// the caller is told which database to delete first, in the store's words.
func TestDeleteRefusedForADatabaseAddedMeanwhileIsAConflictNamingIt(t *testing.T) {
	held := &storage.AppsNamespaceHeldError{ProjectID: graceHandlerProject, HeldBy: "grace-late"}
	r, store := graceRouter(t, &pausingStub{err: fmt.Errorf("persist PAUSING state for %s: %w", graceHandlerProject, held)})

	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")

	if w.Code != http.StatusConflict {
		t.Fatalf("got %d %s, want 409", w.Code, w.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["error"] != held.Error() {
		t.Fatalf("error = %q, want %q", body["error"], held.Error())
	}
	if inst, _ := store.FindByProjectID(graceHandlerProject); inst == nil || inst.Status != "ACTIVE" {
		t.Fatalf("row %+v, want it untouched", inst)
	}
}

func TestCancelDeletionErrorStatuses(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"not found", fmt.Errorf("%w: p", service.ErrProjectNotFound), http.StatusNotFound},
		{"plan limit", &service.RestoreProjectLimitError{Limit: 1}, http.StatusConflict},
		{"not scheduled", fmt.Errorf("%w: p is ACTIVE", service.ErrNotScheduledForDeletion), http.StatusConflict},
		{"the project's own database is being deleted", fmt.Errorf("%w: p", storage.ErrProjectDeleting), http.StatusConflict},
		{"anything else", errors.New("dial tcp: refused"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeCancelDeletionError(w, "p", tc.err)
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
}

func TestTheSiblingHoldingADeletionIsShownToTheCustomer(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "org1-p1", DeletionHeldBy: "p2"}
	got := visibleTo(userContext("user"), inst).DeletionHeldBy
	if got != "p2" {
		t.Fatalf("deletionHeldBy %q, want the sibling's id", got)
	}
}
