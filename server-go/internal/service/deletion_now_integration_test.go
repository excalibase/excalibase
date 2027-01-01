//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1111b on a real platform database: the claim, the teardown and the record's removal are the store's own.

type deleteNowWorld struct {
	svc     *ProvisioningService
	pg      *postgres.Store
	bucket  *fakeObjectDeleter
	project string
}

func newDeleteNowWorld(t *testing.T) *deleteNowWorld {
	t.Helper()
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg)
	created, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "gone-now", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || created.Status != rowActive {
		t.Fatalf("setup: %+v %v", created, err)
	}
	bucket := newFakeObjectDeleter(created.ProjectID + "/cloud/base/b1/data.tar.gz")
	svc.SetBackupPurger(newTestPurger(bucket))
	svc.SetDeletionPauser(&stoppingPauser{store: pg})
	return &deleteNowWorld{svc: svc, pg: pg, bucket: bucket, project: created.ProjectID}
}

func (w *deleteNowWorld) rowStatus() string {
	row, _ := w.pg.FindByProjectID(w.project)
	if row == nil {
		return "GONE"
	}
	return row.Status
}

func TestDeleteNowRemovesARunningProjectAndItsBackupsFromARealStore(t *testing.T) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)

	if err := w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	if got := w.rowStatus(); got != "GONE" {
		t.Fatalf("row is %s, want gone with no 7-day wait", got)
	}
	if len(w.bucket.remaining()) != 0 {
		t.Fatalf("backups left: %v", w.bucket.remaining())
	}
}

func TestDeleteNowEndsAGracePeriodOnARealStore(t *testing.T) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	if _, err := w.svc.ScheduleDeletion(context.Background(), w.project, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := w.rowStatus(); got != string(domain.StatusPendingDeletion) {
		t.Fatalf("setup: row is %s, want PENDING_DELETION", got)
	}

	if err := w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	if got := w.rowStatus(); got != "GONE" || len(w.bucket.remaining()) != 0 {
		t.Fatalf("row %s, backups %v; want gone and no backups", got, w.bucket.remaining())
	}
}

func TestDeleteNowRefusesAProtectedProjectOnARealStore(t *testing.T) {
	w := newDeleteNowWorld(t)
	row, _ := w.pg.FindByProjectID(w.project)
	if row.DeletionProtection == nil || !*row.DeletionProtection {
		t.Skip("a new project is not protected here; the unit tests cover the refusal")
	}

	err := w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionProtected) || w.rowStatus() != rowActive || len(w.bucket.remaining()) != 1 {
		t.Fatalf("got %v, row %s, backups %v; want refused and untouched", err, w.rowStatus(), w.bucket.remaining())
	}
}

func TestDeleteNowOfAFirstDatabaseBesideAnotherIsRefusedLikeAnyDelete(t *testing.T) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	container, err := w.pg.ProjectForDatabase(context.Background(), w.project)
	if err != nil {
		t.Fatal(err)
	}
	addToContainer(t, w.svc, container.ID)

	err = w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{})
	if !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("got %v, want ErrDatabaseHoldsProjectApps: the first database goes last", err)
	}
	if w.rowStatus() != rowActive || len(w.bucket.remaining()) != 1 {
		t.Fatalf("row %s, backups %v; a refused delete changes nothing", w.rowStatus(), w.bucket.remaining())
	}
}

func TestDeleteNowTheStoreRefusesStopsNothing(t *testing.T) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	building := domain.StatusProvisioning
	if _, err := w.pg.DB().Exec(`UPDATE database_instances SET status = $2, updated_at = NOW() WHERE project_id = $1`, w.project, building); err != nil {
		t.Fatal(err)
	}
	stopper := &recordingStopper{pauser: &stoppingPauser{}}
	w.svc.SetProjectWorkloadStopper(stopper)

	err := w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{})
	if !errors.Is(err, storage.ErrProjectBusy) {
		t.Fatalf("got %v, want ErrProjectBusy: it is still being built", err)
	}
	if len(stopper.stops) != 0 || w.rowStatus() != building || len(w.bucket.remaining()) != 1 {
		t.Fatalf("stops %v, row %s, backups %v; a refused delete changes nothing", stopper.stops, w.rowStatus(), w.bucket.remaining())
	}
}
