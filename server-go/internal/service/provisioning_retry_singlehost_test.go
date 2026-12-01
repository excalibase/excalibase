package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-762: a failed single-host project is built again under its own id; the
// failed build's removal is its whole cleanup.

// hostProvisioner stands in for the container provisioner: it fails while told
// to and records the removals the rollback and a build ask for.
type hostProvisioner struct {
	mu       sync.Mutex
	failWith error
	built    int
	removed  []string
	removeIs error
}

func (h *hostProvisioner) Provision(_ context.Context, _ domain.ProvisioningRequest, _ config.TierConfig, _ provisioner.StageCallback) (*provisioner.ProvisioningResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failWith != nil {
		return nil, h.failWith
	}
	h.built++
	return &provisioner.ProvisioningResult{Host: "host-db", Port: 5433, DatabaseName: "app", Username: "app", Password: "pw", Namespace: "container-1"}, nil
}

func (h *hostProvisioner) Deprovision(_ context.Context, _, projectID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removed = append(h.removed, projectID)
	return h.removeIs
}

func (h *hostProvisioner) GetStatus(context.Context, string, string) (*provisioner.ProvisioningStatus, error) {
	return &provisioner.ProvisioningStatus{Ready: true}, nil
}
func (h *hostProvisioner) ConfigureBackup(context.Context, string, string, string, int) error {
	return nil
}
func (h *hostProvisioner) SupportedType() domain.DatabaseType { return domain.PostgreSQL }

func newHostRetryFixture(t *testing.T, rollbackErr error) (*retryFixture, *hostProvisioner) {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	host := &hostProvisioner{failWith: errors.New("container did not become healthy"), removeIs: rollbackErr}
	svc.factory = provisioner.NewFactory(host)
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	f := &retryFixture{svc: svc, store: store, mock: mock, ledger: fakestore.NewRetryLedger(),
		deleter: newFakeObjectDeleter(), now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	svc.SetFailedRetry(f.ledger, f.ledger)
	svc.SetRetryClock(func() time.Time { return f.now })
	svc.SetBackupPurger(newTestPurger(f.deleter))
	svc.SetBackupSchedules(newRecordingSchedules())

	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "host-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
	})
	if err != nil || resp.Status != rowFailed {
		t.Fatalf("setup: the create should have failed: %+v %v", resp, err)
	}
	f.projectID = resp.ProjectID
	host.removed = nil
	return f, host
}

func TestAFailedSingleHostProjectIsBuiltAgainUnderItsOwnID(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil

	resp, err := f.retry()
	if err != nil || resp.Status != rowActive || resp.NoDatabase {
		t.Fatalf("retry: %+v %v, want the project built", resp, err)
	}
	row := f.row(t)
	if row.ProjectID != f.projectID || row.FailureReason != "" || row.RollbackLog != "" || row.NoDatabase || host.built != 1 {
		t.Fatalf("row %+v built %d, want the same project, built once, failure cleared", row, host.built)
	}
	if f.attempts(t) != 1 {
		t.Fatalf("%d attempts, want 1", f.attempts(t))
	}
	if got := f.auditActions(t); len(got) != 2 {
		t.Fatalf("audit %v, want the request and its end", got)
	}
}

func TestASingleHostRetryThatFailsAgainEndsFailedWithItsRollbackProven(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)

	if _, err := f.retry(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	row := f.row(t)
	if row.Status != rowFailed || row.FailureReason == "" || !rollbackProven(row, removeFailedBuildCleanup(f.projectID)) {
		t.Fatalf("row %+v, want FAILED again with its removal proven", row)
	}
	if len(host.removed) != 1 {
		t.Fatalf("removals %v, want the failed build removed once", host.removed)
	}
	host.failWith = nil
	f.now = f.now.Add(RetryCooldown + time.Second)
	if resp, err := f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("second retry: %+v %v", resp, err)
	}
}

func TestASingleHostRollbackThatDidNotFinishIsNotRetried(t *testing.T) {
	f, host := newHostRetryFixture(t, errors.New("remove container: busy"))
	host.failWith = nil

	if _, err := f.retry(); !errors.Is(err, ErrRetryNotRecoverable) {
		t.Fatalf("got %v, want ErrRetryNotRecoverable", err)
	}
	if f.row(t).Status != rowFailed || host.built != 0 || f.attempts(t) != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

func TestASingleHostRetryIsCappedLikeAnyOther(t *testing.T) {
	f, _ := newHostRetryFixture(t, nil)
	for i := 0; i < RetryAttemptLimit; i++ {
		if _, err := f.retry(); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		f.now = f.now.Add(RetryCooldown + time.Second)
	}
	var limit *RetryLimitError
	if _, err := f.retry(); !errors.As(err, &limit) {
		t.Fatalf("got %v, want *RetryLimitError", err)
	}
}

func TestASingleHostRetryRefusedByThePlanLeavesTheProjectFailed(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.change(t, func(row *domain.DatabaseInstance) { row.PostgresVersion = "9" })

	if _, err := f.retry(); !errors.Is(err, ErrDatabaseRequestInvalid) {
		t.Fatalf("got %v, want ErrDatabaseRequestInvalid", err)
	}
	if f.row(t).Status != rowFailed || f.attempts(t) != 0 || host.built != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}

func TestASingleHostRetryWaitsForTheFailedAttemptsBackupsToBeCleared(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	f.svc.SetBackupPurger(nil)

	if _, err := f.retry(); !errors.Is(err, ErrRetryBackupsPending) {
		t.Fatalf("got %v, want ErrRetryBackupsPending", err)
	}
	if f.row(t).Status != rowFailed || f.attempts(t) != 0 || host.built != 0 {
		t.Fatal("a refused retry changed the project or counted an attempt")
	}
}
