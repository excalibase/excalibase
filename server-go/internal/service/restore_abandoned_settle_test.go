package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1036: a restore into a new project whose process stopped is settled by the sweep: what it made is
// removed, the job fails with a reason that says to start it again, and the source is never touched.

const (
	settleSource = "proj-settle-src"
	settleTarget = "proj-settle-new"
)

type settleFixture struct {
	svc    *ProvisioningService
	mock   *k8s.MockClient
	jobs   *fakeRestoreJobStore
	orch   *RestoreOrchestrator
	clock  *movableClock
	source *domain.DatabaseInstance
}

func newSettleFixture(t *testing.T) *settleFixture {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	source := &domain.DatabaseInstance{ProjectID: settleSource, ProjectName: "shop", OrgID: "org1", OwnerID: "u1", Tier: domain.Standard,
		DBType: domain.PostgreSQL, Status: string(domain.StatusActive), DeploymentMode: domain.ModeK8s,
		Namespace: "org1-" + settleSource, Infra: domain.NewInfraNames(settleSource)}
	if err := store.Create(source); err != nil {
		t.Fatal(err)
	}
	mock.Namespaces[source.Namespace] = true
	jobs := newFakeJobs()
	clock := &movableClock{t: time.Unix(2_000_000, 0)}
	jobs.clock = clock.now
	orch := ownedOrchestrator(jobs, "live-replica", clock)
	orch.SetTargetSettler(svc)
	return &settleFixture{svc: svc, mock: mock, jobs: jobs, orch: orch, clock: clock, source: source}
}

// abandoned files a RUNNING job of a dead process and lets the heartbeat go stale.
func (f *settleFixture) abandoned(t *testing.T, mode string) {
	t.Helper()
	err := f.jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: "job1", SourceProjectID: settleSource,
		NewProjectID: settleTarget, Mode: mode, Status: domain.RestoreStatusRunning, CurrentStep: "restoring", Owner: "dead-replica"})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.advance(2 * defaultRestoreHeartbeatStale)
}

func (f *settleFixture) job(t *testing.T) *domain.RestoreJob {
	t.Helper()
	got, err := f.jobs.FindRestoreJob(context.Background(), settleSource, "job1")
	if err != nil || got == nil {
		t.Fatalf("job: %v %v", got, err)
	}
	return got
}

func (f *settleFixture) targetRow(status domain.ProvisioningStage, from string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: settleTarget, OrgID: "org1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s,
		Namespace: "org1-" + settleTarget, Status: string(status), RestoredFromProjectID: from, Infra: domain.NewInfraNames(settleTarget)}
}

func TestAnAbandonedRestoreBeforeItsRowRemovesTheNamespaceItMade(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true // the namespace and cluster, no row yet
	f.abandoned(t, domain.RestoreModeNewProject)

	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.mock.Namespaces["org1-"+settleTarget] {
		t.Error("the namespace the restore made stayed")
	}
	if !f.mock.Namespaces[f.source.Namespace] {
		t.Error("the source's namespace was touched")
	}
	got := f.job(t)
	if got.Status != domain.RestoreStatusFailed || got.FailureReason != abandonedNewProjectReason {
		t.Fatalf("job %s / %q", got.Status, got.FailureReason)
	}
	if !strings.Contains(got.FailureReason, "start the restore again") {
		t.Errorf("the reason does not say what to do: %q", got.FailureReason)
	}
	for _, call := range f.mock.Calls {
		if strings.HasPrefix(call, "DeleteNamespace:") && call != "DeleteNamespace:org1-"+settleTarget {
			t.Errorf("a namespace that is not the restore's was deleted: %s", call)
		}
	}
}

func TestAnAbandonedRestoreWhoseRowIsRestoringRemovesTheCopyWithTheProjectTeardown(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.svc.store.Create(f.targetRow(domain.StatusRestoring, settleSource)); err != nil {
		t.Fatal(err)
	}
	f.mock.SetupPostgreSQLMock(settleTarget, "org1-"+settleTarget, 1)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)

	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.svc.store.FindByProjectID(settleTarget); row != nil {
		t.Errorf("the half-restored copy is still listed: %s", row.Status)
	}
	if f.mock.Namespaces["org1-"+settleTarget] {
		t.Error("the namespace stayed")
	}
	if row, _ := f.svc.store.FindByProjectID(settleSource); row == nil || row.Status != string(domain.StatusActive) {
		t.Error("the source changed")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || got.FailureReason != abandonedNewProjectReason {
		t.Fatalf("job %s / %q", got.Status, got.FailureReason)
	}
}

func TestAnAbandonedRestoreWhoseCopyWasCompleteIsLeftRunning(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.svc.store.Create(f.targetRow(domain.StatusActive, settleSource)); err != nil {
		t.Fatal(err)
	}
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)

	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.svc.store.FindByProjectID(settleTarget); row == nil || row.Status != string(domain.StatusActive) {
		t.Fatal("a complete, checked copy was removed")
	}
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Error("the running copy's namespace was removed")
	}
	if got := f.job(t); got.FailureReason != abandonedServingReason {
		t.Errorf("reason %q", got.FailureReason)
	}
}

func TestAnAbandonedRestoreWhoseRemovalFailsIsTriedAgainByTheNextSweep(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)

	f.mock.DeleteNamespaceError = errors.New("api server unreachable")
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusRunning {
		t.Fatalf("a job whose removal did not finish was failed: %s", got.Status)
	}
	f.mock.DeleteNamespaceError = nil
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatalf("the next pass left job %s, namespace %v", got.Status, f.mock.Namespaces["org1-"+settleTarget])
	}
}

func TestARestoreAliveOnAnotherPodIsNeverSettled(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	err := f.jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: "job1", SourceProjectID: settleSource,
		NewProjectID: settleTarget, Mode: domain.RestoreModeNewProject, Status: domain.RestoreStatusRunning, Owner: "peer-replica"})
	if err != nil {
		t.Fatal(err)
	}
	f.clock.advance(defaultRestoreHeartbeatStale / 3) // its heartbeat is fresh
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.mock.Namespaces["org1-"+settleTarget] || f.job(t).Status != domain.RestoreStatusRunning {
		t.Fatal("a restore a live pod beats for was touched")
	}
}

func TestAnAbandonedInPlaceRestoreKeepsTheCarefulHandling(t *testing.T) {
	f := newSettleFixture(t)
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeInPlace)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Error("an in-place restore must not have anything removed by the sweep")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed || got.FailureReason != abandonedRestoreReason {
		t.Fatalf("job %s / %q", got.Status, got.FailureReason)
	}
}

func TestSettlingNeverRemovesAProjectThatIsNotThisRestoresCopy(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.svc.store.Create(f.targetRow(domain.StatusRestoring, "someone-else")); err != nil {
		t.Fatal(err)
	}
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.svc.store.FindByProjectID(settleTarget); row == nil || !f.mock.Namespaces["org1-"+settleTarget] {
		t.Fatal("a project this job did not make was removed")
	}
	if f.job(t).Status != domain.RestoreStatusRunning {
		t.Error("the job was failed over a target it could not settle")
	}
}

func TestSettlingLeavesATargetThatIsBeingDeletedToTheDelete(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.svc.store.Create(f.targetRow(domain.StatusDeleting, settleSource)); err != nil {
		t.Fatal(err)
	}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.svc.store.FindByProjectID(settleTarget); row == nil || row.Status != string(domain.StatusDeleting) {
		t.Fatal("the delete's row was touched")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed {
		t.Errorf("job %s", got.Status)
	}
}

func TestSettlingWithASourceThatIsGoneRemovesNothingItCannotName(t *testing.T) {
	f := newSettleFixture(t)
	if err := f.svc.store.Delete(settleSource); err != nil {
		t.Fatal(err)
	}
	f.mock.Namespaces["org1-"+settleTarget] = true
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.mock.Namespaces["org1-"+settleTarget] {
		t.Error("a namespace was guessed at")
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed {
		t.Errorf("job %s", got.Status)
	}
}

func TestSettlingAJobWithNoTargetIsAnError(t *testing.T) {
	f := newSettleFixture(t)
	if _, err := f.svc.SettleAbandonedRestore(context.Background(), domain.RestoreJob{ID: "x", SourceProjectID: settleSource}); err == nil {
		t.Fatal("a job that names no new project was settled")
	}
}

// stubDocker is a single host's provisioner that records what it was asked to remove.
type stubDocker struct {
	provisioner.DatabaseProvisioner
	removed [][2]string
	err     error
}

func (s *stubDocker) Deprovision(_ context.Context, namespace, projectID string) error {
	s.removed = append(s.removed, [2]string{namespace, projectID})
	return s.err
}
func (s *stubDocker) SupportedType() domain.DatabaseType { return domain.PostgreSQL }

func TestAnAbandonedSingleHostRestoreRemovesItsContainersAndPortBeforeItsRow(t *testing.T) {
	f := newSettleFixture(t)
	docker := &stubDocker{}
	f.svc.factory = provisioner.NewFactory(docker)
	src := f.source.Clone()
	src.DeploymentMode = domain.ModeDocker
	if err := f.svc.store.Update(src); err != nil {
		t.Fatal(err)
	}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(docker.removed) != 1 || docker.removed[0][1] != settleTarget {
		t.Fatalf("removed %v", docker.removed)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusFailed {
		t.Errorf("job %s", got.Status)
	}
}

func TestASingleHostRemovalThatFailsLeavesTheJobForTheNextSweep(t *testing.T) {
	f := newSettleFixture(t)
	f.svc.factory = provisioner.NewFactory(&stubDocker{err: errors.New("daemon busy")})
	src := f.source.Clone()
	src.DeploymentMode = domain.ModeDocker
	if err := f.svc.store.Update(src); err != nil {
		t.Fatal(err)
	}
	f.abandoned(t, domain.RestoreModeNewProject)
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.job(t); got.Status != domain.RestoreStatusRunning {
		t.Fatalf("job %s", got.Status)
	}
}

func TestSettlingAnUnknownDeploymentModeIsAnErrorAndRemovesNothing(t *testing.T) {
	f := newSettleFixture(t)
	src := f.source.Clone()
	src.DeploymentMode = "elsewhere"
	if err := f.svc.store.Update(src); err != nil {
		t.Fatal(err)
	}
	f.abandoned(t, domain.RestoreModeNewProject)
	f.mock.Namespaces["org1-"+settleTarget] = true
	if err := f.orch.SweepAbandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.mock.Namespaces["org1-"+settleTarget] || f.job(t).Status != domain.RestoreStatusRunning {
		t.Fatal("something was removed for a mode the platform does not operate")
	}
}

func TestSettlingWithoutAClusterClientIsAnError(t *testing.T) {
	f := newSettleFixture(t)
	f.svc.k8sClient = nil
	if _, err := f.svc.SettleAbandonedRestore(context.Background(), domain.RestoreJob{ID: "j", SourceProjectID: settleSource, NewProjectID: settleTarget}); err == nil {
		t.Fatal("no client, no removal, and no error")
	}
}

func TestSettlingWithASingleHostSourceThatHasNoProvisionerIsAnError(t *testing.T) {
	f := newSettleFixture(t)
	f.svc.factory = provisioner.NewFactory()
	src := f.source.Clone()
	src.DeploymentMode = domain.ModeDocker
	if err := f.svc.store.Update(src); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SettleAbandonedRestore(context.Background(), domain.RestoreJob{ID: "j", SourceProjectID: settleSource, NewProjectID: settleTarget}); err == nil {
		t.Fatal("no provisioner, and no error")
	}
}

// jobsThatFail is a job store whose look or whose failing write is refused.
type jobsThatFail struct {
	*fakeRestoreJobStore
	findErr, failErr error
	failedNothing    bool
}

func (j jobsThatFail) FindAbandonedRestoreJobs(ctx context.Context, owner string, stale time.Duration) ([]domain.RestoreJob, error) {
	if j.findErr != nil {
		return nil, j.findErr
	}
	return j.fakeRestoreJobStore.FindAbandonedRestoreJobs(ctx, owner, stale)
}

func (j jobsThatFail) FailAbandonedRestoreJob(ctx context.Context, id, owner string, stale time.Duration, reason string) (bool, error) {
	if j.failErr != nil {
		return false, j.failErr
	}
	if j.failedNothing {
		return false, nil
	}
	return j.fakeRestoreJobStore.FailAbandonedRestoreJob(ctx, id, owner, stale, reason)
}

func TestASweepThatCannotLookAtTheJobsReportsIt(t *testing.T) {
	f := newSettleFixture(t)
	f.orch.jobs = jobsThatFail{fakeRestoreJobStore: f.jobs, findErr: errors.New("db down")}
	if err := f.orch.SweepAbandoned(context.Background()); err == nil {
		t.Fatal("a store that could not be read was not reported")
	}
}

func TestAJobThatMovedOnOrCannotBeWrittenIsLeftAlone(t *testing.T) {
	for name, jobs := range map[string]func(*fakeRestoreJobStore) jobsThatFail{
		"write refused": func(j *fakeRestoreJobStore) jobsThatFail {
			return jobsThatFail{fakeRestoreJobStore: j, failErr: errors.New("db down")}
		},
		"moved on": func(j *fakeRestoreJobStore) jobsThatFail {
			return jobsThatFail{fakeRestoreJobStore: j, failedNothing: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettleFixture(t)
			f.mock.Namespaces["org1-"+settleTarget] = true
			f.abandoned(t, domain.RestoreModeNewProject)
			f.orch.jobs = jobs(f.jobs)
			if err := f.orch.SweepAbandoned(context.Background()); err != nil {
				t.Fatal(err)
			}
			if f.job(t).Status != domain.RestoreStatusRunning {
				t.Fatal("the job was failed")
			}
		})
	}
}

func TestSettlingWithAStoreThatCannotBeReadIsAnError(t *testing.T) {
	f := newSettleFixture(t)
	job := domain.RestoreJob{ID: "j", SourceProjectID: settleSource, NewProjectID: settleTarget}
	f.svc.store = flakyIDReadFails{f.svc.store}
	if _, err := f.svc.SettleAbandonedRestore(context.Background(), job); err == nil {
		t.Fatal("an unreadable target was settled")
	}
}

// flakyIDReadFails cannot read a project by id.
type flakyIDReadFails struct{ storage.InstanceStore }

func (flakyIDReadFails) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("store down")
}

func TestSettlingWithASourceThatCannotBeReadIsAnError(t *testing.T) {
	f := newSettleFixture(t)
	job := domain.RestoreJob{ID: "j", SourceProjectID: settleSource, NewProjectID: settleTarget}
	f.svc.store = sourceReadFails{f.svc.store}
	if err := f.svc.removeUnfiledRestore(context.Background(), job); err == nil {
		t.Fatal("an unreadable source was settled")
	}
}

// sourceReadFails cannot read the restore's source row.
type sourceReadFails struct{ storage.InstanceStore }

func (sourceReadFails) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if id == settleSource {
		return nil, errors.New("store down")
	}
	return nil, nil
}
