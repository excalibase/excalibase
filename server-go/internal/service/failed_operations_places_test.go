package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1204: every place an operation can end failed, each counted once. Each case prepares its own world and
// returns the step that fails; a new place belongs in this table.

type failurePlace struct {
	name, operation string
	prepare         func(t *testing.T) func()
}

func failurePlaces() []failurePlace {
	refused := errors.New("cluster rejected")
	ctx := context.Background()
	return []failurePlace{
		{"a database added to a project without one", "add_database", func(t *testing.T) func() {
			f := newRetryFixture(t)
			f.mock.CRDError = refused
			return func() { _, _ = f.retry() }
		}},
		{"a database added through the project's databases", "add_database", func(t *testing.T) func() {
			svc, _, mock, container := containerService(t)
			svc.SetBackgroundRunner(func(run func()) { run() })
			mock.CRDError = refused
			return func() { _, _ = svc.AddContainerDatabase(ctx, container, testUser1, addPostgres()) }
		}},
		{"an add a restart left behind", "add_database", func(t *testing.T) func() {
			svc, store, f, id := watchedAdd(t)
			store.stopAt = make(chan struct{})
			go func() { _, _ = svc.AddDatabase(ctx, id, addPostgres()) }()
			<-store.stopAt
			f.claims.die(id)
			store.stopAt = nil
			return func() { f.otherPod().RecoverInterruptedDatabaseAdds(ctx) }
		}},
		{"an add in a project's databases a restart left behind", "add_database", func(t *testing.T) func() {
			f := newContainerAddFixture(t)
			f.useHost(nil, nil)
			f.interruptedAdd(t, "proj-cut")
			return func() { f.svc.RecoverInterruptedContainerAdds(ctx) }
		}},
		{"a create a restart left behind", "create", func(t *testing.T) func() {
			f := newCreateFixture(t)
			other := f.otherPod()
			accepted, err := f.svc.ProvisionInBackground(ctx, postgresCreate())
			if err != nil {
				t.Fatal(err)
			}
			f.claims.die(accepted.ProjectID)
			return func() { other.RecoverInterruptedCreates(ctx) }
		}},
		{"a replica a restart left behind", "copy", func(t *testing.T) func() {
			f := newReplicaRecoveryFixture(t)
			replica := f.accept(t)
			f.claims.die(replicaBuildKey(replica.ProjectID))
			return func() { f.pod().RecoverInterruptedReplicas(ctx) }
		}},
		{"a restore that panics", "restore", func(t *testing.T) func() {
			jobs := newFakeJobs()
			orch := NewRestoreOrchestrator(RestoreOrchestratorConfig{Jobs: jobs, Slots: &fixedSlots{}})
			orch.SetSteps([]RestoreStep{{Name: "explodes", Run: func(context.Context, *domain.RestoreJob) error { panic("boom") }}})
			return func() {
				job := startedJob(t, orch)
				waitForJobStatus(t, jobs, "src", job.ID, domain.RestoreStatusFailed)
			}
		}},
		{"a restore whose owner stopped", "restore", func(t *testing.T) func() {
			f := newSettleFixture(t)
			f.orch.SetTargetSettler(nil)
			f.abandoned(t, domain.RestoreModeNewProject)
			return func() { _ = f.sweep() }
		}},
		{"a restore whose owner stopped, settled first", "restore", func(t *testing.T) func() {
			f := newSettleFixture(t)
			f.abandoned(t, domain.RestoreModeNewProject)
			return func() { _ = f.sweep() }
		}},
		{"a held backup that does not load", "restore", func(t *testing.T) func() {
			f := newRestoreFixture(t, heldBackupRecord())
			f.loader.err = refused
			if _, err := f.restore(t); err != nil {
				t.Fatal(err)
			}
			return func() { f.databases.built(ctx, restoreNewDB, true, func() {}) }
		}},
		{"a held backup restore whose database is not built", "restore", func(t *testing.T) func() {
			svc, _, mock, container := containerService(t)
			addToContainer(t, svc, container)
			svc.SetBackgroundRunner(func(run func()) { run() })
			mock.CRDError = refused
			req := addPostgres()
			req.ProjectName = "restored"
			built := &builtDatabase{}
			return func() { _, _ = svc.AddRestoringDatabase(ctx, container, testUser1, req, built.record) }
		}},
		{"a held backup restore a restart left behind", "restore", func(t *testing.T) func() {
			svc, _, _, container := containerService(t)
			addToContainer(t, svc, container)
			svc.SetBackgroundRunner(func(run func()) { run() })
			built := &builtDatabase{}
			req := addPostgres()
			req.ProjectName = "restored"
			if _, err := svc.AddRestoringDatabase(ctx, container, testUser1, req, built.record); err != nil || !built.ok {
				t.Fatalf("restoring add: %v", err)
			}
			built.release()
			return func() { svc.RecoverInterruptedHeldRestores(ctx) }
		}},
		{"a plan change the cluster refuses", "plan_change", func(t *testing.T) func() {
			svc, _, mock := setupClusterChangeTest(t)
			setOrgTier(svc, "org1", domain.Standard)
			mock.UpdateCRDError = refused
			return func() { _ = svc.ApplyOrgTier(ctx, testOpsDB, domain.Standard, AcceptRestart) }
		}},
		{"a plan change that cannot be recorded", "plan_change", func(t *testing.T) func() {
			svc, store, _ := setupClusterChangeTest(t)
			setOrgTier(svc, "org1", domain.Standard)
			svc.store = failingStatusStore{store}
			return func() { _ = svc.ApplyOrgTier(ctx, testOpsDB, domain.Standard, AcceptRestart) }
		}},
		{"a project without a database whose namespace is refused", "create", func(t *testing.T) func() {
			svc, _, mock := setupProvisioningTest(t)
			mock.NamespaceError = refused
			return func() {
				_, _ = svc.Provision(ctx, domain.ProvisioningRequest{ProjectName: "bare", OrgID: "org1", OwnerID: testUser1, NoDatabase: true})
			}
		}},
		{"a held backup restore whose removal stops part way", "restore", func(t *testing.T) func() {
			f := newRestoreFixture(t, heldBackupRecord())
			f.loader.err, f.databases.removeErr = refused, refused
			if _, err := f.restore(t); err != nil {
				t.Fatal(err)
			}
			return func() { f.databases.built(ctx, restoreNewDB, true, func() {}) }
		}},
		{"a MySQL plan change the cluster refuses", "plan_change", func(t *testing.T) func() {
			svc, _, mock, inst := setupMySQLCopiesTest(t)
			mock.UpdateCRDError = refused
			return func() { _ = svc.ApplyOrgTier(ctx, inst.ProjectID, domain.Standard, AcceptRestart) }
		}},
		{"a MySQL plan change whose backups do not move", "plan_change", func(t *testing.T) func() {
			svc, store, mock := setupMySQLTest(t)
			inst := provisionMySQL(t, svc, store, "")
			setOrgTier(svc, "org1", domain.Standard)
			delete(mock.CRDs, inst.Namespace+"/"+k8s.MySQLBackupPolicyName(inst.Infra))
			return func() { _ = svc.ApplyOrgTier(ctx, inst.ProjectID, domain.Standard, AcceptRestart) }
		}},
		{"a MySQL plan change that cannot be recorded", "plan_change", func(t *testing.T) func() {
			svc, store, _ := setupMySQLTest(t)
			inst := provisionMySQL(t, svc, store, "")
			setOrgTier(svc, "org1", domain.Standard)
			svc.store = failingStatusStore{store}
			return func() { _ = svc.ApplyOrgTier(ctx, inst.ProjectID, domain.Standard, AcceptRestart) }
		}},
		{"a planned plan change that is given up", "plan_change", func(t *testing.T) func() {
			svc, mock := setupPlanChangeTest(t)
			at := time.Now().UTC().Add(time.Hour)
			if err := svc.ScheduleTierChange(ctx, testOpsDB, domain.Standard, at); err != nil {
				t.Fatal(err)
			}
			mock.Capacity = fullNodes()
			svc.RunDuePlanChanges(ctx, at.Add(time.Minute))
			return func() { svc.RunDuePlanChanges(ctx, at.Add(61*time.Minute)) }
		}},
	}
}

func TestEveryPlaceAnOperationEndsFailedCountsItOnce(t *testing.T) {
	for _, place := range failurePlaces() {
		t.Run(place.name, func(t *testing.T) {
			run := place.prepare(t)
			key := place.operation + "/" + metrics.CausePlatform
			before := metrics.FailedOperations(place.operation, metrics.CausePlatform)
			moved := counted(func() {
				run()
				// A count follows the write that records the failure, which may run behind the call.
				for deadline := time.Now().Add(2 * time.Second); metrics.FailedOperations(place.operation, metrics.CausePlatform) == before && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
			})
			wantOnly(t, moved, key)
		})
	}
}

// failingFailedWrite refuses the write that records a failed build.
type failingFailedWrite struct{ *storage.FileSystemStore }

func (s failingFailedWrite) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if inst.Status == string(domain.StageFailed) {
		return errors.New("connection reset by peer")
	}
	return s.FileSystemStore.UpdateIfStatus(inst, expected)
}

// The build stays PROVISIONING and the recovery pass counts it, so it is not counted here too.
func TestABuildWhoseFailureWasNotRecordedIsNotCountedYet(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	svc.store = failingFailedWrite{store}
	mock.CRDError = errors.New("cluster rejected")
	moved := counted(func() {
		_, _ = svc.Provision(context.Background(), domain.ProvisioningRequest{
			ProjectName: "unsaved-db", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17",
		})
	})
	if len(moved) != 0 {
		t.Fatalf("counted %v", moved)
	}
}

// The recovery pass removes, and counts, a database still filed as being loaded.
func TestAHeldRestoreLeftForTheRecoveryPassIsNotCountedTwice(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	f.loader.err, f.databases.removeErr = errors.New("cluster rejected"), errors.New("cluster rejected")
	if _, err := f.restore(t); err != nil {
		t.Fatal(err)
	}
	loading := heldTestInstance(domain.ModeK8s)
	loading.ProjectID, loading.Status, loading.CurrentStep = restoreNewDB, string(domain.StatusRestoring), domain.RestoreStepLoadingHeldBackup
	f.restorer.instances = restoreInstances{loading}
	moved := counted(func() { f.databases.built(context.Background(), restoreNewDB, true, func() {}) })
	if len(moved) != 0 {
		t.Fatalf("counted %v", moved)
	}
}
