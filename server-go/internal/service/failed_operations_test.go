package service

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1204: an operation that ends failed is counted by operation and cause.

// counted answers how much each count moved while run ran.
func counted(run func()) map[string]float64 {
	read := func() map[string]float64 {
		out := map[string]float64{}
		for _, operation := range []string{"create", "restore", "copy", "add_database", "plan_change"} {
			for _, cause := range []string{"platform", "customer"} {
				out[operation+"/"+cause] = metrics.FailedOperations(operation, cause)
			}
		}
		return out
	}
	before := read()
	run()
	moved := map[string]float64{}
	for key, after := range read() {
		if after != before[key] {
			moved[key] = after - before[key]
		}
	}
	return moved
}

func wantOnly(t *testing.T, moved map[string]float64, key string) {
	t.Helper()
	if len(moved) != 1 || moved[key] != 1 {
		t.Fatalf("counted %v, want one %s", moved, key)
	}
}

func TestAFailedCreateIsCountedOnce(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.CRDError = errors.New("cluster rejected")
	wantOnly(t, counted(func() {
		_, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
			ProjectName: "counted-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
		})
		if err != nil {
			t.Fatal(err)
		}
	}), "create/platform")
}

func TestARefusedCreateAndASucceededOneAreNotCounted(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	moved := counted(func() {
		if _, err := svc.Provision(context.Background(), domain.ProvisioningRequest{ProjectName: "x", OrgID: "org1", DBType: "nope"}); err == nil {
			t.Fatal("the request should be refused")
		}
		if _, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
			ProjectName: "fine-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
		}); err != nil {
			t.Fatal(err)
		}
	})
	if len(moved) != 0 {
		t.Fatalf("counted %v", moved)
	}
}

func TestAFailedRetryOfAProjectIsCounted(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.CRDError = errors.New("cluster rejected")
	wantOnly(t, counted(func() {
		if _, err := f.retry(); err != nil {
			t.Fatal(err)
		}
	}), "add_database/platform")
}

func TestAFailedRestoreIsCountedByWhoseFaultItWas(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		copy bool
		want string
	}{
		"ours":                 {errors.New("object store unreachable"), false, "restore/platform"},
		"a copy":               {errors.New("object store unreachable"), true, "copy/platform"},
		"a time in the future": {ErrRestoreTargetInFuture, false, "restore/customer"},
	} {
		t.Run(name, func(t *testing.T) {
			jobs := newFakeJobs()
			orch := NewRestoreOrchestrator(RestoreOrchestratorConfig{Jobs: jobs, Slots: &fixedSlots{}})
			orch.SetSteps([]RestoreStep{{Name: "fail", Run: func(context.Context, *domain.RestoreJob) error { return c.err }}})
			operation, cause, _ := strings.Cut(c.want, "/")
			before := metrics.FailedOperations(operation, cause)
			wantOnly(t, counted(func() {
				job, err := orch.Start(context.Background(), &domain.DatabaseInstance{ProjectID: "src"},
					domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst", Copy: c.copy})
				if err != nil {
					t.Fatal(err)
				}
				waitForJobStatus(t, jobs, "src", job.ID, domain.RestoreStatusFailed)
				// The count follows the write that recorded the failure.
				for deadline := time.Now().Add(2 * time.Second); metrics.FailedOperations(operation, cause) == before && time.Now().Before(deadline); {
					runtime.Gosched()
				}
			}), c.want)
		})
	}
}

func TestAnOperationStoppedByTheProjectsDeletionIsNotCounted(t *testing.T) {
	moved := counted(func() { countFailedOperation(metrics.OperationCreate, "p1", storage.ErrProjectStatusChanged) })
	if len(moved) != 0 {
		t.Fatalf("counted %v", moved)
	}
}

func TestAStartedPlanChangeThatFailsIsCounted(t *testing.T) {
	broken := started(errors.New("the cluster write failed"))
	wantOnly(t, counted(func() { _ = countPlanChange("p1", tierChoices{}, broken) }), "plan_change/platform")
	if moved := counted(func() {
		_ = countPlanChange("p1", tierChoices{}, ErrRestartNotAccepted)
		_ = countPlanChange("p1", tierChoices{}, nil)
	}); len(moved) != 0 {
		t.Fatalf("a refusal counted %v", moved)
	}
}

func TestAPlanChangeTheClusterRefusesIsCounted(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	mock.UpdateCRDError = errors.New("apiserver unavailable")
	wantOnly(t, counted(func() {
		if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err == nil {
			t.Fatal("the change should fail")
		}
	}), "plan_change/platform")
}

func TestAReplicaBuildThatFailsIsACopyThatFailed(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{err: errors.New("no capacity")})
	wantOnly(t, counted(func() {
		if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"}); err != nil {
			t.Fatal(err)
		}
	}), "copy/platform")
}
