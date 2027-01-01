package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// filesGate purges a project's files unless told to refuse.
type filesGate struct{ err error }

func (g *filesGate) PurgeProjectObjects(context.Context, string) (int, error) { return 0, g.err }

// leaseGate hands out the lease unless told the project is busy.
type leaseGate struct{ busy bool }

func (g *leaseGate) Claim(context.Context, string, service.ProjectOperation) (func(), bool, error) {
	return func() {
		// Nothing to give back: one request at a time.
	}, !g.busy, nil
}

// The purge answers 409 for a busy project and 500 while a later step refuses, with the record kept both times.
func TestPurgeBackupsEndpointAnswersForTheWholeDelete(t *testing.T) {
	const id, url = "proj-9", "/api/provision/proj-9/backups/purge"
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mock, files, lease := k8s.NewMockClient(), &filesGate{}, &leaseGate{}
	bucket := &recordingDeleter{keys: []string{id + "/cloud/base/b1/data.tar.gz"}}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(&domain.S3Credentials{AccessKeyID: "k", SecretAccessKey: "s", Bucket: "b"}), "backups/",
		func(context.Context, *domain.S3Credentials) (service.ObjectDeleter, error) { return bucket, nil }))
	svc.SetObjectPurger(files)
	svc.SetOperationClaimer(lease)
	r := chi.NewRouter()
	r.Route("/api/provision", func(r chi.Router) { NewProvisioningHandler(svc, &adminOrgStore{}).Routes(r) })
	if err := store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StageFailed)}); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name   string
		busy   bool
		refuse error
		want   int
		kept   bool
	}{
		{"busy", true, nil, http.StatusConflict, true},
		{"a later step refuses", false, errors.New("files refused"), http.StatusInternalServerError, true},
		{"all done", false, nil, http.StatusOK, false},
	} {
		if _, err := store.BeginDeletion(id, service.DeleteBackupsOption(true)); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordDeletionFailure(id, domain.StatusBackupsPendingDelete, domain.DeletionStepDeleteBackups, "refused"); err != nil {
			t.Fatal(err)
		}
		lease.busy, files.err = step.busy, step.refuse
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, url, nil))
		if row, _ := store.FindByProjectID(id); w.Code != step.want || (row != nil) != step.kept {
			t.Fatalf("%s: status %d, want %d; record kept %t, want %t: %s", step.name, w.Code, step.want, row != nil, step.kept, w.Body)
		}
	}
}
