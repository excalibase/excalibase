package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// EXC-1111b: DELETE with deleteNow and the project's id typed deletes the project at once, backups too.

type deleteNowRig struct {
	router chi.Router
	store  *storage.FileSystemStore
	audit  *captureAudit
	runs   *[]func()
	bucket *recordingDeleter
	svc    *service.ProvisioningService
}

func newDeleteNowRig(t *testing.T) *deleteNowRig {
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
	bucket := &recordingDeleter{keys: []string{graceHandlerProject + "/cloud/base/b1/data.tar.gz", "other-project/cloud/base/b1/data.tar.gz"}}
	creds := &domain.S3Credentials{AccessKeyID: "k", SecretAccessKey: "s", Bucket: "b"}
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(creds), "backups/",
		func(_ context.Context, _ *domain.S3Credentials) (service.ObjectDeleter, error) { return bucket, nil }))
	svc.SetDeletionPauser(&pausingStub{store: store})
	runs := &[]func(){}
	svc.SetBackgroundRunner(func(run func()) { *runs = append(*runs, run) })
	_ = store.Create(&domain.DatabaseInstance{
		ProjectID: graceHandlerProject, OrgID: "org1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Namespace: "org1-" + graceHandlerProject, Status: "ACTIVE",
	})
	h := NewProvisioningHandler(svc, nil)
	audit := &captureAudit{}
	h.SetAuditLog(audit)
	r := chi.NewRouter()
	r.Route("/api/provision", h.Routes)
	return &deleteNowRig{router: r, store: store, audit: audit, runs: runs, bucket: bucket, svc: svc}
}

func (g *deleteNowRig) delete(body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("DELETE", "/api/provision/"+graceHandlerProject, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	g.router.ServeHTTP(w, req)
	return w
}

func (g *deleteNowRig) status() string {
	inst, _ := g.store.FindByProjectID(graceHandlerProject)
	if inst == nil {
		return "GONE"
	}
	return inst.Status
}

func TestDeleteNowWithTheTypedIdDeletesTheProjectAtOnce(t *testing.T) {
	g := newDeleteNowRig(t)

	w := g.delete(`{"deleteNow": true, "confirm": "` + graceHandlerProject + `"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("delete now: %d %s, want 200", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["status"] != "DELETED" {
		t.Fatalf("body = %v, want DELETED", body)
	}
	if got := g.status(); got != "GONE" {
		t.Fatalf("row is %s, want gone: there is no 7-day wait", got)
	}
	if _, kept := body["retainedBackupPrefix"]; kept {
		t.Fatal("the backups were deleted, so no kept prefix is named")
	}
	if got := g.bucket.deletedKeys(); len(got) != 1 || got[0] != graceHandlerProject+"/cloud/base/b1/data.tar.gz" {
		t.Fatalf("backup objects deleted = %v, want only this project's", got)
	}
}

func TestDeleteNowWithoutTheTypedIdIsRefusedAndNothingChanges(t *testing.T) {
	for name, body := range map[string]string{
		"no confirm":    `{"deleteNow": true}`,
		"empty confirm": `{"deleteNow": true, "confirm": ""}`,
		"wrong confirm": `{"deleteNow": true, "confirm": "other-project"}`,
		"case differs":  `{"deleteNow": true, "confirm": "GRACE-H"}`,
		"padded":        `{"deleteNow": true, "confirm": " grace-h"}`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeleteNowRig(t)
			w := g.delete(body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got %d %s, want 400", w.Code, w.Body.String())
			}
			if g.status() != "ACTIVE" || len(g.audit.entries) != 0 {
				t.Fatalf("a refused request changed the project (%s) or was audited", g.status())
			}
		})
	}
}

func TestDeleteNowCannotKeepTheBackups(t *testing.T) {
	g := newDeleteNowRig(t)
	w := g.delete(`{"deleteNow": true, "confirm": "grace-h", "confirmDeleteBackups": false}`)
	if w.Code != http.StatusBadRequest || g.status() != "ACTIVE" {
		t.Fatalf("got %d, row %s; want 400 and the project untouched", w.Code, g.status())
	}
}

func TestDeleteNowOfAProtectedProjectIsRefused(t *testing.T) {
	g := newDeleteNowRig(t)
	inst, _ := g.store.FindByProjectID(graceHandlerProject)
	on := true
	inst.DeletionProtection = &on
	_ = g.store.Update(inst)

	w := g.delete(`{"deleteNow": true, "confirm": "grace-h"}`)
	if w.Code != http.StatusBadRequest || g.status() != "ACTIVE" || len(g.audit.entries) != 0 {
		t.Fatalf("got %d, row %s, audits %d; want 400, ACTIVE, none", w.Code, g.status(), len(g.audit.entries))
	}
}

func TestDeleteNowAnswersDeletingWhenAskedNotToWait(t *testing.T) {
	g := newDeleteNowRig(t)

	w := g.delete(`{"deleteNow": true, "confirm": "grace-h"}`, "Prefer", "respond-async")
	if w.Code != http.StatusAccepted {
		t.Fatalf("got %d %s, want 202", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["status"] != string(domain.StatusDeleting) || body["deletionDueAt"] != nil {
		t.Fatalf("body = %v, want DELETING and no due date", body)
	}
	if len(*g.runs) != 1 {
		t.Fatalf("teardown runs = %d, want 1", len(*g.runs))
	}
	(*g.runs)[0]()
	if got := g.status(); got != "GONE" {
		t.Fatalf("after the teardown the row is %s, want gone", got)
	}
}

func TestDeleteNowEndsAPendingDeletion(t *testing.T) {
	g := newDeleteNowRig(t)
	if w := g.delete(""); w.Code != http.StatusAccepted || g.status() != string(domain.StatusPendingDeletion) {
		t.Fatalf("setup: %d, row %s, want a pending deletion", w.Code, g.status())
	}
	if w := g.delete(`{"deleteNow": true, "confirm": "grace-h"}`); w.Code != http.StatusOK || g.status() != "GONE" {
		t.Fatalf("delete now of a pending project: %d, row %s; want 200 and gone", w.Code, g.status())
	}
}

func TestDeleteNowIsAuditedWithTheActor(t *testing.T) {
	g := newDeleteNowRig(t)
	g.delete(`{"deleteNow": true, "confirm": "grace-h"}`)
	if len(g.audit.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(g.audit.entries))
	}
	if e := g.audit.entries[0]; e.Action != "project.delete_now" || e.ProjectID != graceHandlerProject {
		t.Fatalf("entry = %+v", e)
	}
}

func TestAPlainDeleteStillSchedulesSevenDaysWhenDeleteNowIsFalse(t *testing.T) {
	g := newDeleteNowRig(t)
	w := g.delete(`{"deleteNow": false}`)
	if w.Code != http.StatusAccepted || g.status() != string(domain.StatusPendingDeletion) || len(g.audit.entries) != 0 {
		t.Fatalf("got %d, row %s; want the default 7-day wait and no delete-now audit", w.Code, g.status())
	}
}
