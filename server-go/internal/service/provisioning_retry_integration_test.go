//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-762 against a real platform database: the row moves FAILED -> built
// through the real store's own writes, and the attempt cap is the database's.

func retryServiceOn(t *testing.T, pg *postgres.Store, mock *k8s.MockClient, now *time.Time) *ProvisioningService {
	t.Helper()
	svc := NewProvisioningService(pg, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetOrgStore(testOrgs())
	svc.SetVault(newFakeVault())
	withBackupTarget(t, svc)
	deleter := newFakeObjectDeleter()
	svc.SetBackupPurger(newTestPurger(deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, deleter))
	svc.SetFailedRetry(pg, pg)
	svc.SetContainerStore(pg)
	svc.SetRetryClock(func() time.Time { return *now })
	return svc
}

func TestRetryOfAFailedProjectOnARealPlatformDatabase(t *testing.T) {
	pg := pgstore.New(t)
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	mock.Capacity = roomyNodes(5)
	mock.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("testpassword123"), "dbname": []byte("app")}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	svc := retryServiceOn(t, pg, mock, &now)

	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "retry-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}

	resp, err := svc.RetryFailedProject(context.Background(), failed.ProjectID, testUser1, "")
	if err != nil || resp.Status != rowActive {
		t.Fatalf("retry: %+v %v", resp, err)
	}
	row, _ := pg.FindByProjectID(failed.ProjectID)
	if row.Status != rowActive || row.NoDatabase || row.Host == "" || row.FailureReason != "" {
		t.Fatalf("row %+v, want the project built", row)
	}
	attempts, _ := pg.RetryAttemptsSince(context.Background(), failed.ProjectID, now.Add(-time.Hour))
	audit, _ := pg.ProjectAudit(context.Background(), failed.ProjectID)
	if len(attempts) != 1 || len(audit) != 2 || audit[1].Outcome != "active" {
		t.Fatalf("attempts %v, audit %+v", attempts, audit)
	}
}

// A new service on the same database, as after a restart or on a second
// replica, still refuses an attempt past the cap, and a failed retry returns
// the project to FAILED through the real store.
func TestTheCapAndTheRevertHoldOnARealPlatformDatabase(t *testing.T) {
	pg := pgstore.New(t)
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.Capacity = roomyNodes(5)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	svc := retryServiceOn(t, pg, mock, &now)
	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "retry-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}
	mock.CRDError = nil
	mock.Capacity = tinyCluster()

	for i := 0; i < RetryAttemptLimit; i++ {
		if _, err := svc.RetryFailedProject(context.Background(), failed.ProjectID, testUser1, ""); err == nil {
			t.Fatal("the build was not refused")
		}
		row, _ := pg.FindByProjectID(failed.ProjectID)
		if row.Status != rowFailed || row.NoDatabase || mock.Namespaces["org1-"+failed.ProjectID] {
			t.Fatalf("after a refused retry: %+v, namespace %v", row, mock.Namespaces["org1-"+failed.ProjectID])
		}
		now = now.Add(RetryCooldown + time.Second)
	}

	restarted := retryServiceOn(t, pg, mock, &now)
	var limit *RetryLimitError
	if _, err := restarted.RetryFailedProject(context.Background(), failed.ProjectID, testUser1, ""); !errors.As(err, &limit) {
		t.Fatalf("got %v, want *RetryLimitError", err)
	}
}
