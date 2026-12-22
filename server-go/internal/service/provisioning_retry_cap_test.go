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
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// refusedAfterTheNamespace makes the new database be refused once the retry
// has its namespace, so the project goes back to FAILED and can be retried.
func (f *retryFixture) refuseTheBuild() { f.mock.Capacity = tinyCluster() }

// tinyCluster has no node a database fits on.
func tinyCluster() k8s.ClusterCapacity {
	return k8s.ClusterCapacity{
		Nodes:               []k8s.NodeCapacity{{Name: "node-0", AllocatableCPUMilli: 10, AllocatableMemBytes: 1 << 20}},
		AllocatableCPUMilli: 10, AllocatableMemBytes: 1 << 20,
	}
}

func (f *retryFixture) allowTheBuild() { f.mock.Capacity = roomyNodes(5) }

func TestARetryIsCappedAtThreeAnHourAndCoolsDownBetweenAttempts(t *testing.T) {
	f := newRetryFixture(t)
	f.refuseTheBuild()

	f.useUpTheAttempts(t)
	if f.attempts(t) != 3 {
		t.Fatalf("%d attempts recorded, want 3 (a refusal is not an attempt)", f.attempts(t))
	}

	f.now = f.now.Add(RetryCooldown + time.Second)
	var limit *RetryLimitError
	_, err := f.retry()
	if !errors.As(err, &limit) {
		t.Fatalf("the 4th attempt in the hour: got %v, want *RetryLimitError", err)
	}
	first := f.now.Add(-(3*RetryCooldown + 3*time.Second))
	if want := first.Add(RetryAttemptWindow); !limit.RetryAfter.Equal(want) {
		t.Fatalf("told to retry at %v, want %v (when the oldest attempt leaves the hour)", limit.RetryAfter, want)
	}
	if namespaceCreations(f.mock) != 3 {
		t.Fatalf("namespaces created %d times, want 3", namespaceCreations(f.mock))
	}

	f.now = limit.RetryAfter.Add(time.Second)
	f.allowTheBuild()
	if resp, err := f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("once the hour has passed: %+v %v", resp, err)
	}
}

// The cap is the ledger's, not the process's: a second service on the same
// database (a restart, or another replica) still refuses.
func TestTheCapSurvivesARestart(t *testing.T) {
	f := newRetryFixture(t)
	f.refuseTheBuild()
	for i := 0; i < 3; i++ {
		if _, err := f.retry(); err == nil {
			t.Fatal("the build was not refused")
		}
		f.now = f.now.Add(RetryCooldown + time.Second)
	}

	restarted := NewProvisioningService(f.store, f.svc.factory, f.mock)
	restarted.SetOrgStore(f.svc.orgStore)
	restarted.SetVault(f.svc.vault)
	restarted.SetFailedRetry(f.ledger, f.ledger)
	restarted.SetRetryClock(func() time.Time { return f.now })

	var limit *RetryLimitError
	if _, err := restarted.RetryFailedProject(context.Background(), f.projectID, retryActor, ""); !errors.As(err, &limit) {
		t.Fatalf("a restarted service: got %v, want *RetryLimitError", err)
	}
}

// Another project's attempts are not this one's.
func TestTheCapIsPerProject(t *testing.T) {
	f := newRetryFixture(t)
	for i := 0; i < 3; i++ {
		if err := f.ledger.RecordRetryAttempt(context.Background(), "another-project", f.now.Add(-time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if resp, err := f.retry(); err != nil || resp.Status != rowActive {
		t.Fatalf("got %+v %v", resp, err)
	}
}

// A request the cap refuses writes no audit row: a caller hammering the route
// must not grow the table without bound. The refusals are counted in a metric.
func TestARetryRefusedByTheCapWritesNoAuditRow(t *testing.T) {
	f := newRetryFixture(t)
	for i := 0; i < 3; i++ {
		f.ledger.RecordRetryAttempt(context.Background(), f.projectID, f.now.Add(-time.Duration(10+i)*time.Minute))
	}
	for range 5 {
		var limit *RetryLimitError
		if _, err := f.retry(); !errors.As(err, &limit) {
			t.Fatalf("got %v", err)
		}
	}
	if got := f.auditActions(t); len(got) != 0 {
		t.Fatalf("audit %v, want no row for a refusal by the cap", got)
	}
	assertNothingStartedOnTheCluster(t, f)
}

func assertNothingStartedOnTheCluster(t *testing.T, f *retryFixture) {
	t.Helper()
	if namespaceCreations(f.mock) != 0 || f.namespaceDeletes() != 0 {
		t.Fatalf("the cluster was touched: %v", f.mock.Calls)
	}
}

// One of two simultaneous retries wins the project's lease; the other is
// refused and creates nothing.
func TestTwoSimultaneousRetriesBuildOnce(t *testing.T) {
	f := newRetryFixture(t)
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i] = f.retry()
		}()
	}
	wg.Wait()
	wins := 0
	for _, err := range results {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("results %v, want exactly one retry to build", results)
	}
	if namespaceCreations(f.mock) != 1 || f.attempts(t) != 1 {
		t.Fatalf("namespaces %d, attempts %d, want one each", namespaceCreations(f.mock), f.attempts(t))
	}
}

func TestARetryRefusedWhileAnotherOperationHoldsTheProject(t *testing.T) {
	f := newRetryFixture(t)
	release, claimed, err := f.svc.claimer().Claim(context.Background(), f.projectID, OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()

	if _, err := f.retry(); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v, want ErrProjectOperationRunning", err)
	}
	assertNothingStarted(t, f)
}

// A store whose row moves between the lease and the write: the write is pinned
// to the status the retry read, and the namespace made for it goes again.
type rowMovesFirst struct {
	*storage.FileSystemStore
	move func()
}

func (r rowMovesFirst) ReopenFailedForDatabase(projectID string, tier domain.TierType, maxProjects int) error {
	r.move()
	return r.FileSystemStore.ReopenFailedForDatabase(projectID, tier, maxProjects)
}

func TestARetryDoesNotBuildOntoAProjectThatChangedUnderIt(t *testing.T) {
	f := newRetryFixture(t)
	f.svc.store = rowMovesFirst{FileSystemStore: f.store, move: func() {
		f.change(t, func(row *domain.DatabaseInstance) { row.Status, row.CurrentStage = rowActive, domain.StageCompleted })
	}}

	if _, err := f.retry(); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if f.mock.Namespaces[f.namespace] {
		t.Fatal("the namespace the retry made was left behind")
	}
	if _, ok := f.mock.CRDs[f.namespace+"/"+f.projectID+"-postgres"]; ok {
		t.Fatal("a cluster was built onto a project that moved")
	}
}

// What the retry audits is plain: who, which project, what happened.
func TestTheAuditHoldsNoFailureTextNamespaceOrSecret(t *testing.T) {
	f := newRetryFixture(t)
	reason := f.row(t).FailureReason
	if _, err := f.retry(); err != nil {
		t.Fatal(err)
	}
	entries, _ := f.ledger.ProjectAudit(context.Background(), f.projectID)
	if len(entries) != 2 {
		t.Fatalf("%d entries, want 2", len(entries))
	}
	for _, entry := range entries {
		if entry.ProjectID != f.projectID || entry.OrgID != "org1" || entry.ActorUserID != retryActor || entry.At.IsZero() {
			t.Fatalf("entry %+v", entry)
		}
		text := strings.Join([]string{entry.Action, entry.Outcome, entry.DetailKind}, " ")
		if strings.Contains(text, reason) || strings.Contains(text, f.namespace) || strings.Contains(text, "password") {
			t.Fatalf("entry %+v carries raw text", entry)
		}
	}
	if entries[0].DetailKind != string(domain.ClassifyFailure(reason)) {
		t.Fatalf("detail kind %q, want the plain class of the failure", entries[0].DetailKind)
	}
}

// A retry whose build fails ends ACTIVE without a database, with the failure,
// namespace intact; the audit says so.
func TestAFailedRetryLeavesTheProjectRunningWithoutADatabase(t *testing.T) {
	f := newRetryFixture(t)
	f.mock.CRDError = errors.New("cluster rejected again")

	resp, err := f.retry()
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if resp.Status != rowActive || !resp.NoDatabase {
		t.Fatalf("response %+v, want ACTIVE without a database", resp)
	}
	row := f.row(t)
	if row.Status != rowActive || !row.NoDatabase || row.FailureReason == "" || row.Namespace != f.namespace {
		t.Fatalf("row %+v, want ACTIVE without a database and the failure named", row)
	}
	if !f.mock.Namespaces[f.namespace] {
		t.Fatal("the namespace of the project was removed")
	}
	if got := f.auditActions(t); len(got) != 2 || got[1] != "retry_finished:failed_no_database" {
		t.Fatalf("audit %v", got)
	}
	// "Add a database" is the way on, not another retry.
	if _, err := f.retry(); !errors.Is(err, ErrProjectNotFailed) {
		t.Fatalf("a second retry: got %v, want ErrProjectNotFailed", err)
	}
}

func TestARetryInTheBackgroundAnswersOnceTheBuildIsRecorded(t *testing.T) {
	f := newRetryFixture(t)
	var build func()
	f.svc.runInBackground = func(work func()) { build = work }

	resp, err := f.svc.RetryFailedProjectInBackground(context.Background(), f.projectID, retryActor, "")
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	if resp.Status != "PROVISIONING" || resp.NoDatabase != true {
		t.Fatalf("response %+v, want PROVISIONING", resp)
	}
	// The lease is held for the build: nothing else starts on the project.
	if _, err := f.retry(); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("during the build: %v", err)
	}
	build()
	if row := f.row(t); row.Status != rowActive || row.NoDatabase {
		t.Fatalf("after the build: %+v", row)
	}
	if got := f.auditActions(t); len(got) != 2 || got[1] != "retry_finished:active" {
		t.Fatalf("audit %v", got)
	}
}

func TestADowngradedOrganisationBuildsOnItsCurrentPlan(t *testing.T) {
	svc, store, mock := setupProvisioningTest(t)
	ledger := fakestoreLedger()
	svc.SetFailedRetry(ledger, ledger)
	deleter := newFakeObjectDeleter()
	svc.SetBackupPurger(newTestPurger(deleter))
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, deleter))
	setOrgTier(svc, "org1", domain.Standard)
	mock.CRDError = errors.New("cluster rejected")
	failed, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: "was-standard", OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: %+v %v", failed, err)
	}
	if before, _ := store.FindByProjectID(failed.ProjectID); before.Tier != domain.Standard {
		t.Fatalf("setup: the failed row is on %s", before.Tier)
	}
	mock.CRDError = nil
	setOrgTier(svc, "org1", domain.Free)

	resp, err := svc.RetryFailedProject(context.Background(), failed.ProjectID, retryActor, "")
	if err != nil || resp.Status != rowActive {
		t.Fatalf("retry: %+v %v", resp, err)
	}
	row, _ := store.FindByProjectID(failed.ProjectID)
	freeSize := mustTier(t, domain.Free).StorageSize
	if row.Tier != domain.Free || row.StorageSize != freeSize {
		t.Fatalf("row is on %s with %s, want the plan the organisation is on now (%s, %s)", row.Tier, row.StorageSize, domain.Free, freeSize)
	}
}

// A failed create never purged the files it archived, and a database is
// admitted only onto an empty prefix: the retry clears them first.
func TestTheFailedAttemptsBackupsAreClearedBeforeTheBuild(t *testing.T) {
	f := newRetryFixture(t)
	f.deleter.keys = append(f.deleter.keys, f.projectID+"/cloud/wals/0001/000000010000000000000001.gz")

	resp, err := f.retry()
	if err != nil || resp.Status != rowActive {
		t.Fatalf("retry: %+v %v", resp, err)
	}
	if len(f.deleter.remaining()) != 0 {
		t.Fatalf("the failed attempt's files were left: %v", f.deleter.remaining())
	}
}

func TestARetryIsRefusedWhileTheFailedAttemptsBackupsCannotBeCleared(t *testing.T) {
	for name, stage := range map[string]func(*retryFixture){
		"no purger is wired":      func(f *retryFixture) { f.svc.SetBackupPurger(nil) },
		"the object store errors": func(f *retryFixture) { f.deleter.listErr = errors.New("object store down") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			f.deleter.keys = append(f.deleter.keys, f.projectID+"/cloud/wals/1")
			stage(f)

			if _, err := f.retry(); !errors.Is(err, ErrRetryBackupsPending) {
				t.Fatalf("got %v, want ErrRetryBackupsPending", err)
			}
			if f.attempts(t) != 0 {
				t.Fatalf("a refusal for backups not cleared counted as %d attempts", f.attempts(t))
			}
			if f.mock.Namespaces[f.namespace] || f.row(t).Status != rowFailed {
				t.Fatal("the refused retry left the cluster or the row changed")
			}
			if got := f.auditActions(t); len(got) != 0 {
				t.Fatalf("audit %v, want nothing for a refusal that was not counted", got)
			}
		})
	}
}

// useUpTheAttempts makes the three attempts of the hour, each a build the
// platform refuses, and checks the cooldown between them.
func (f *retryFixture) useUpTheAttempts(t *testing.T) {
	t.Helper()
	for i := 1; i <= RetryAttemptLimit; i++ {
		if _, err := f.retry(); err == nil || errors.As(err, new(*RetryLimitError)) {
			t.Fatalf("attempt %d: got %v, want the build refused", i, err)
		}
		if i == RetryAttemptLimit {
			return
		}
		var limit *RetryLimitError
		if _, err := f.retry(); !errors.As(err, &limit) || !limit.RetryAfter.Equal(f.now.Add(RetryCooldown)) {
			t.Fatalf("during the cooldown: got %v, want it to name when to try again", err)
		}
		f.now = f.now.Add(RetryCooldown + time.Second)
	}
}

// A retry that was audited as requested but never started is audited as ended
// too, so the trail never holds a request with no outcome.
func TestARetryThatDoesNotStartIsAuditedAsRefused(t *testing.T) {
	f := newRetryFixture(t)
	f.svc.store = rowMovesFirst{FileSystemStore: f.store, move: func() {
		f.change(t, func(row *domain.DatabaseInstance) { row.Status, row.CurrentStage = rowActive, domain.StageCompleted })
	}}
	if _, err := f.retry(); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if got, want := f.auditActions(t), []string{"retry_requested:", "retry_finished:refused"}; !slices.Equal(got, want) {
		t.Fatalf("audit %v, want %v", got, want)
	}
}
