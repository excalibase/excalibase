package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// Bug 65: a create runs in the pod that took the request. When that pod stops, the row stays PROVISIONING
// for good. A create holds the project's lease for its whole life, and whichever pod is alive settles a
// create whose lease nobody holds: FAILED with a plain reason, the build undone, the customer's retry open.

// deathClaimer is the lease the pods share, with a way to stop a holder the way a dead process stops: its
// lease is gone and its release never runs.
type deathClaimer struct {
	inner    ProjectOperationClaimer
	mu       sync.Mutex
	releases map[string]func()
	claims   []string
}

func newDeathClaimer() *deathClaimer {
	return &deathClaimer{inner: newInProcessOperationClaimer(), releases: map[string]func(){}}
}

func (c *deathClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	release, ok, err := c.inner.Claim(ctx, projectID, op)
	if ok {
		c.mu.Lock()
		c.releases[projectID] = release
		c.claims = append(c.claims, string(op)+":"+projectID)
		c.mu.Unlock()
	}
	return release, ok, err
}

// die drops the project's lease without the holder's release running.
func (c *deathClaimer) die(projectID string) {
	c.mu.Lock()
	release := c.releases[projectID]
	c.mu.Unlock()
	if release != nil {
		release()
	}
}

func (c *deathClaimer) held(projectID string) bool {
	release, ok, _ := c.inner.Claim(context.Background(), projectID, OperationDeletion)
	if ok {
		release()
	}
	return !ok
}

type createFixture struct {
	svc    *ProvisioningService
	store  *storage.FileSystemStore
	mock   *k8s.MockClient
	claims *deathClaimer
	builds []func()
}

func newCreateFixture(t *testing.T) *createFixture {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	return wireCreateFixture(svc, store, mock)
}

func wireCreateFixture(svc *ProvisioningService, store *storage.FileSystemStore, mock *k8s.MockClient) *createFixture {
	f := &createFixture{svc: svc, store: store, mock: mock, claims: newDeathClaimer()}
	svc.SetOperationClaimer(f.claims)
	svc.SetBackgroundRunner(func(run func()) { f.builds = append(f.builds, run) })
	return f
}

// otherPod is a second replica over the same platform database, cluster and lease.
func (f *createFixture) otherPod() *ProvisioningService {
	pod := NewProvisioningService(f.store, f.svc.factory, f.mock)
	pod.SetOrgStore(f.svc.orgStore)
	pod.SetVault(f.svc.vault)
	pod.SetOperationClaimer(f.claims)
	pod.SetDocumentDBEnabled(f.svc.documentDBEnabled)
	pod.SetBackupSchedules(f.svc.backupSchedules)
	return pod
}

func postgresCreate() domain.ProvisioningRequest {
	return domain.ProvisioningRequest{ProjectName: "shop", OrgID: "org1", OwnerID: testUser1,
		DBType: domain.PostgreSQL, PostgresVersion: "17"}
}

// startCut admits a create and lets its pod die before the build did anything.
func (f *createFixture) startCut(t *testing.T, req domain.ProvisioningRequest) *domain.DatabaseInstance {
	t.Helper()
	accepted, err := f.svc.ProvisionInBackground(context.Background(), req)
	if err != nil || accepted.Status != string(domain.StatusProvisioning) {
		t.Fatalf("accept: %+v %v", accepted, err)
	}
	row := f.row(t, accepted.ProjectID)
	if len(f.builds) != 1 {
		t.Fatalf("%d builds started, want 1", len(f.builds))
	}
	f.builds = nil // the pod stopped: its build never runs
	return row
}

// dieAt leaves what a build that stopped at a stage had made.
func (f *createFixture) dieAt(t *testing.T, row *domain.DatabaseInstance, stage domain.ProvisioningStage, withCluster, withLogins bool) {
	t.Helper()
	if withCluster {
		f.mock.Namespaces[row.Namespace] = true
	}
	if withLogins {
		f.svc.vault.(*fakeVault).data["projects/"+row.ProjectID+"/credentials/excalibase_app"] = map[string]string{"password": "x"}
	}
	row.CurrentStage = stage
	if err := f.store.Update(row); err != nil {
		t.Fatal(err)
	}
	f.claims.die(row.ProjectID)
}

func (f *createFixture) row(t *testing.T, id string) *domain.DatabaseInstance {
	t.Helper()
	row, err := f.store.FindByProjectID(id)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return row
}

func TestACreateHoldsTheProjectLeaseFromAdmissionToTheEndOfTheBuild(t *testing.T) {
	f := newCreateFixture(t)
	accepted, err := f.svc.ProvisionInBackground(context.Background(), postgresCreate())
	if err != nil {
		t.Fatal(err)
	}
	// The build has not started: the image pull of a first create is still ahead of it.
	if !f.claims.held(accepted.ProjectID) {
		t.Fatal("the create holds no lease before its build runs, so a pull in progress looks like a dead build")
	}
	f.builds[0]()
	if f.claims.held(accepted.ProjectID) {
		t.Fatal("the lease outlived the build")
	}
	if got := f.row(t, accepted.ProjectID).Status; got != "ACTIVE" {
		t.Fatalf("status %s", got)
	}
}

func TestASynchronousCreateHoldsAndReleasesItsLease(t *testing.T) {
	f := newCreateFixture(t)
	resp, err := f.svc.Provision(context.Background(), postgresCreate())
	if err != nil || resp.Status != "ACTIVE" {
		t.Fatalf("%+v %v", resp, err)
	}
	if f.claims.held(resp.ProjectID) {
		t.Fatal("the lease outlived the create")
	}
	if !slices.Contains(f.claims.claims, string(OperationCreate)+":"+resp.ProjectID) {
		t.Fatalf("claims %v: the create never took its lease", f.claims.claims)
	}
}

func TestAFailedBuildReleasesItsLease(t *testing.T) {
	f := newCreateFixture(t)
	f.mock.CRDError = errors.New("cluster rejected")
	accepted, _ := f.svc.ProvisionInBackground(context.Background(), postgresCreate())
	f.builds[0]()
	if f.claims.held(accepted.ProjectID) {
		t.Fatal("a failed build kept its lease")
	}
	if got := f.row(t, accepted.ProjectID).Status; got != "FAILED" {
		t.Fatalf("status %s", got)
	}
}

func TestACreateWhoseProcessDiedIsSettledAsFailedAndUndone(t *testing.T) {
	stages := map[string]struct {
		stage                   domain.ProvisioningStage
		withCluster, withLogins bool
	}{
		"before the cluster exists": {domain.StageValidating, false, false},
		"while it waits for ready":  {domain.StageWaitingForReady, true, false},
		"during the registration":   {domain.StageRoleCreation, true, true},
	}
	for name, at := range stages {
		t.Run(name, func(t *testing.T) {
			f := newCreateFixture(t)
			row := f.startCut(t, postgresCreate())
			f.dieAt(t, row, at.stage, at.withCluster, at.withLogins)

			recovered := f.svc.RecoverInterruptedCreates(context.Background())
			if !slices.Equal(recovered, []string{row.ProjectID}) {
				t.Fatalf("recovered %v", recovered)
			}
			f.requireSettled(t, row, at.stage)
			if again := f.svc.RecoverInterruptedCreates(context.Background()); len(again) != 0 {
				t.Fatalf("a settled project was recovered again: %v", again)
			}
		})
	}
}

// requireSettled checks the end state of a recovered create: FAILED with the plain reason, the same project,
// and nothing of the half-built one left.
func (f *createFixture) requireSettled(t *testing.T, row *domain.DatabaseInstance, stoppedAt domain.ProvisioningStage) {
	t.Helper()
	got := f.row(t, row.ProjectID)
	if got.Status != "FAILED" || got.CurrentStage != domain.StageFailed || got.FailureReason != CreateInterruptedReason {
		t.Fatalf("row %s/%s %q", got.Status, got.CurrentStage, got.FailureReason)
	}
	if got.FailureStage != stoppedAt {
		t.Fatalf("failure stage %q, want where it stopped: %q", got.FailureStage, stoppedAt)
	}
	if got.OrgID != "org1" {
		t.Fatalf("the project changed identity: %+v", got)
	}
	if f.mock.Namespaces[row.Namespace] {
		t.Fatal("the half-built namespace was left")
	}
	for path := range f.svc.vault.(*fakeVault).data {
		if strings.Contains(path, row.ProjectID) {
			t.Fatalf("a login of the half-built project was left: %s", path)
		}
	}
	if !rollbackProven(got, deleteNamespaceCleanup(got.Namespace)) {
		t.Fatalf("the rollback log %q does not prove the removal, so a retry would be refused", got.RollbackLog)
	}
}

func TestACreateWhoseLeaseIsHeldIsLeftAlone(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate()) // the lease is still held: the build is alive somewhere
	f.mock.Namespaces[row.Namespace] = true

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("recovered a live build: %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "PROVISIONING" || got.FailureReason != "" {
		t.Fatalf("a live build's row was written: %+v", got)
	}
	if !f.mock.Namespaces[row.Namespace] {
		t.Fatal("a live build's namespace was deleted")
	}
	if slices.ContainsFunc(f.mock.Calls, func(c string) bool { return strings.HasPrefix(c, "DeleteNamespace:") }) {
		t.Fatal("the cluster was touched")
	}
}

func TestTwoPodsOnlyTheLeaseHolderSurvivesAndTheOtherSettlesAfterItsDeath(t *testing.T) {
	f := newCreateFixture(t)
	other := f.otherPod()
	row := f.startCut(t, postgresCreate())

	if got := other.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("the other pod settled a build that is alive: %v", got)
	}
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)

	var wg sync.WaitGroup
	results := make([][]string, 2)
	for i, pod := range []*ProvisioningService{f.svc, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = pod.RecoverInterruptedCreates(context.Background())
		}()
	}
	wg.Wait()
	if len(results[0])+len(results[1]) != 1 {
		t.Fatalf("both pods settled it, or neither: %v", results)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" {
		t.Fatalf("status %s", got.Status)
	}
}

func TestARecoveryCutBeforeTheClusterIsRemovedRunsAgain(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, true)

	f.mock.DeleteNamespaceError = errors.New("api server gone")
	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("settled with the cluster still there: %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" || !removalPending(got, createRemovalCleanup) {
		t.Fatalf("%s %q: a project whose removal stopped must be fenced and owed to the next pass", got.Status, got.RollbackLog)
	}
	if f.claims.held(row.ProjectID) {
		t.Fatal("the stopped recovery kept the lease")
	}
	f.mock.DeleteNamespaceError = nil
	if got := f.svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("second pass recovered %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" || f.mock.Namespaces[row.Namespace] {
		t.Fatalf("after the second pass: %s, namespace present %v", got.Status, f.mock.Namespaces[row.Namespace])
	}
}

func TestARecoveryThatCannotFenceRemovesNothing(t *testing.T) {
	f := newCreateFixture(t)
	flaky := &failingWrites{FileSystemStore: f.store, failures: 1}
	f.svc.store = flaky
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("reported a recovery whose write failed: %v", got)
	}
	if !f.mock.Namespaces[row.Namespace] {
		t.Fatal("the cluster was removed before the row was fenced")
	}
	if got := f.svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("second pass recovered %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" || !rollbackProven(got, deleteNamespaceCleanup(got.Namespace)) {
		t.Fatalf("row %s %q", got.Status, got.RollbackLog)
	}
}

// failingWrites refuses the first conditional writes, the way a database that blinks does.
type failingWrites struct {
	*storage.FileSystemStore
	failures int
}

func (f *failingWrites) UpdateIfStatus(inst *domain.DatabaseInstance, status string) error {
	if f.failures > 0 {
		f.failures--
		return errors.New("platform database unreachable")
	}
	return f.FileSystemStore.UpdateIfStatus(inst, status)
}

// A delete that comes while the recovery works is refused for its lease; one that came first keeps the row.
func TestADeleteDuringTheRecoveryIsRefusedAndOneBeforeItKeepsItsRow(t *testing.T) {
	t.Run("arrives while the recovery holds the project", func(t *testing.T) {
		f := newCreateFixture(t)
		row := f.startCut(t, postgresCreate())
		f.dieAt(t, row, domain.StageWaitingForReady, true, false)
		var during error
		f.svc.k8sClient = &hookedCluster{MockClient: f.mock, onDelete: func() {
			_, during = f.svc.ScheduleDeletion(context.Background(), row.ProjectID, DeprovisionOptions{})
		}}

		if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 1 {
			t.Fatalf("recovered %v", got)
		}
		if !errors.Is(during, storage.ErrProjectBusy) {
			t.Fatalf("a delete during the recovery answered %v, want busy", during)
		}
		if got := f.row(t, row.ProjectID); got.Status != "FAILED" {
			t.Fatalf("status %s", got.Status)
		}
		// Settled, the project can be deleted at once: it is no longer a build.
		if _, err := f.svc.ScheduleDeletion(context.Background(), row.ProjectID, DeprovisionOptions{}); err != nil {
			t.Fatalf("delete of the settled project: %v", err)
		}
	})
	t.Run("took the row before the recovery looked", func(t *testing.T) {
		f := newCreateFixture(t)
		row := f.startCut(t, postgresCreate())
		f.dieAt(t, row, domain.StageWaitingForReady, true, false)
		claimed := f.row(t, row.ProjectID)
		claimed.Status = string(domain.StatusDeleting)
		if err := f.store.Update(claimed); err != nil {
			t.Fatal(err)
		}
		if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
			t.Fatalf("recovered a project being deleted: %v", got)
		}
		if got := f.row(t, row.ProjectID); got.Status != string(domain.StatusDeleting) || got.FailureReason != "" {
			t.Fatalf("the recovery wrote a row a teardown owns: %+v", got)
		}
	})
}

// hookedCluster runs a hook when the cluster is told to delete a namespace.
type hookedCluster struct {
	*k8s.MockClient
	onDelete func()
}

func (h *hookedCluster) DeleteNamespace(ctx context.Context, name string) error {
	if h.onDelete != nil {
		h.onDelete()
	}
	return h.MockClient.DeleteNamespace(ctx, name)
}

func TestRecoveryLeavesEveryOtherRowAlone(t *testing.T) {
	f := newCreateFixture(t)
	insert := func(id string, edit func(*domain.DatabaseInstance)) {
		row := &domain.DatabaseInstance{ProjectID: id, Infra: domain.NewInfraNames(id), OrgID: "org1", Namespace: "org1-" + id,
			Status: string(domain.StatusProvisioning), CurrentStage: domain.StageWaitingForReady, DBType: domain.PostgreSQL,
			DeploymentMode: domain.ModeK8s, CreatedAt: &domain.FlexTime{Time: time.Now()}}
		edit(row)
		if err := f.store.Create(row); err != nil {
			t.Fatal(err)
		}
		f.mock.Namespaces[row.Namespace] = true
	}
	insert("proj-active", func(r *domain.DatabaseInstance) { r.Status, r.CurrentStage = "ACTIVE", domain.StageCompleted })
	insert("proj-failed", func(r *domain.DatabaseInstance) { r.Status, r.CurrentStage = "FAILED", domain.StageFailed })
	insert("proj-nodb", func(r *domain.DatabaseInstance) { r.NoDatabase = true }) // an add has its own recovery
	insert("proj-restore", func(r *domain.DatabaseInstance) { r.RestoredFromProjectID = "proj-source" })
	insert("proj-replica", func(r *domain.DatabaseInstance) { r.Kind = domain.KindReadReplica })

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("recovered %v", got)
	}
	for _, id := range []string{"proj-active", "proj-failed", "proj-nodb", "proj-restore", "proj-replica"} {
		if !f.mock.Namespaces["org1-"+id] {
			t.Errorf("%s: its namespace was deleted", id)
		}
	}
}

func TestAnInterruptedMySQLCreateIsSettled(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	f := wireCreateFixture(svc, store, mock)
	row := f.startCut(t, mysqlProvisionRequest(""))
	if row.DBType != domain.MySQL {
		t.Fatalf("row %+v", row)
	}
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)
	mock.CRDs[row.Namespace+"/"+row.ProjectID+"-mysql"] = nil

	if got := svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("recovered %v", got)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" || got.DBType != domain.MySQL || got.FailureReason != CreateInterruptedReason {
		t.Fatalf("row %+v", got)
	}
	if mock.Namespaces[row.Namespace] {
		t.Fatal("the MySQL project's namespace was left")
	}
}

func TestAnInterruptedDocumentDBCreateIsSettled(t *testing.T) {
	f := newCreateFixture(t)
	f.svc.SetDocumentDBEnabled(true)
	req := postgresCreate()
	req.DocumentDB = true
	row := f.startCut(t, req)
	if !row.DocumentDB {
		t.Fatalf("row %+v", row)
	}
	f.dieAt(t, row, domain.StageRoleCreation, true, true)
	vault := f.svc.vault.(*fakeVault)
	vault.data["projects/"+row.ProjectID+"/credentials/"+domain.DocumentRecordCredential] = map[string]string{"k": "v"}
	vault.data["projects/"+row.ProjectID+"/credentials/"+docBrowserCredential] = map[string]string{"k": "v"}

	if got := f.svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("recovered %v", got)
	}
	for path := range vault.data {
		if strings.Contains(path, row.ProjectID) {
			t.Fatalf("a login of the half-built DocumentDB project was left: %s", path)
		}
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" || !got.DocumentDB {
		t.Fatalf("row %+v", got)
	}
}

func TestASingleHostCreateWhoseProcessDiedRemovesItsBuild(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	host := &hostProvisioner{}
	svc.factory = provisioner.NewFactory(host)
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	svc.SetBackupSchedules(newRecordingSchedules())
	f := wireCreateFixture(svc, store, mock)
	row := f.startCut(t, postgresCreate())
	f.claims.die(row.ProjectID)

	if got := svc.RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{row.ProjectID}) {
		t.Fatalf("recovered %v", got)
	}
	if !slices.Contains(host.removed, row.ProjectID) {
		t.Fatalf("the single host's build was not removed: %v", host.removed)
	}
	got := f.row(t, row.ProjectID)
	if got.Status != "FAILED" || !rollbackProven(got, removeFailedBuildCleanup(row.ProjectID)) {
		t.Fatalf("row %s %q", got.Status, got.RollbackLog)
	}
}

// After the recovery the project is what a failed create is: the customer's retry builds it again under
// the same id, with no second slot.
func TestARecoveredCreateCanBeRetriedUnderTheSameId(t *testing.T) {
	f := newCreateFixture(t)
	ledger := fakestore.NewRetryLedger()
	f.svc.SetFailedRetry(ledger, ledger)
	f.svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	f.svc.SetBackgroundRunner(func(run func()) { run() })
	f.svc.SetBackgroundRunner(func(run func()) { f.builds = append(f.builds, run) })
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)
	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 1 {
		t.Fatalf("recovered %v", got)
	}

	resp, err := f.svc.RetryFailedProject(context.Background(), row.ProjectID, retryActor, "")
	if err != nil || resp.Status != "ACTIVE" || resp.ProjectID != row.ProjectID {
		t.Fatalf("retry: %+v %v", resp, err)
	}
	all, _ := f.store.FindAll()
	if len(all) != 1 {
		t.Fatalf("%d project rows after the retry, want the one", len(all))
	}
}

func TestRunCreateRecoverySettlesAtStartAndKeepsLooking(t *testing.T) {
	f := newCreateFixture(t)
	first := f.startCut(t, postgresCreate())
	f.dieAt(t, first, domain.StageWaitingForReady, true, false)

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.svc.RunCreateRecovery(ctx, 10*time.Millisecond); close(done) }()
	waitUntilTrue(t, func() bool { return f.row(t, first.ProjectID).Status == "FAILED" })

	// A pod that stops after the first look leaves another, which a later look finds.
	again := postgresCreate()
	again.OrgID = "org2"
	second := f.startCut(t, again)
	f.dieAt(t, second, domain.StageWaitingForReady, true, false)
	waitUntilTrue(t, func() bool { return f.row(t, second.ProjectID).Status == "FAILED" })
	stop()
	<-done
}

func waitUntilTrue(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out")
}

var _ = provisioner.NewFactory

// A sealed vault cannot give back the logins a half-built project may hold, so the pass waits for it to open
// and touches nothing: the cluster stays, and the row stays in the build for the pass after.
func TestARecoveryWaitsForASealedVault(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	f.dieAt(t, row, domain.StageWaitingForReady, true, false)
	open := f.svc.vault
	sealed := &sealedVault{}
	f.svc.vault = sealed

	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 0 {
		t.Fatalf("settled with the vault sealed: %v", got)
	}
	if !f.mock.Namespaces[row.Namespace] || f.row(t, row.ProjectID).Status != "PROVISIONING" {
		t.Fatal("a pass that could not clear the logins went on")
	}
	if sealed.deleteCalls != 0 {
		t.Fatal("a sealed vault was written to")
	}
	f.svc.vault = open
	if got := f.svc.RecoverInterruptedCreates(context.Background()); len(got) != 1 {
		t.Fatalf("after the vault opened: %v", got)
	}
}

// A pod that is alive can lose its lease: the platform database switched servers, or the connection broke.
// Another pod then settles the build, and the build that still runs may not write over what it recorded.
func TestABuildThatLostItsLeaseNeverWritesOverTheSettledProject(t *testing.T) {
	f := newCreateFixture(t)
	accepted, err := f.svc.ProvisionInBackground(context.Background(), postgresCreate())
	if err != nil {
		t.Fatal(err)
	}
	f.claims.die(accepted.ProjectID)
	if got := f.otherPod().RecoverInterruptedCreates(context.Background()); !slices.Equal(got, []string{accepted.ProjectID}) {
		t.Fatalf("recovered %v", got)
	}

	f.builds[0]() // the first pod was alive all along and goes on

	got := f.row(t, accepted.ProjectID)
	if got.Status != "FAILED" || got.FailureReason != CreateInterruptedReason {
		t.Fatalf("the build wrote over the settled project: %s %q", got.Status, got.FailureReason)
	}
	if f.mock.Namespaces[got.Namespace] {
		t.Fatal("the build left a namespace behind a failed project")
	}
}

func TestRegistrationRefusesARowThatIsNoLongerBuilding(t *testing.T) {
	f := newCreateFixture(t)
	row := f.startCut(t, postgresCreate())
	settled := row.Clone()
	settled.Status, settled.CurrentStage = "FAILED", domain.StageFailed
	if err := f.store.Update(settled); err != nil {
		t.Fatal(err)
	}
	row.Status, row.CurrentStage = string(domain.StatusActive), domain.StageCompleted
	err := f.svc.persistProjectRow(context.Background(), row, RegistrationOptions{RowAlreadyCreated: true})
	if !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("err = %v, want the status refusal", err)
	}
	if got := f.row(t, row.ProjectID); got.Status != "FAILED" {
		t.Fatalf("status = %s", got.Status)
	}
}
