package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// setupCopiesTest is the cluster-change project on a Standard org with the
// feature on and three roomy nodes.
func setupCopiesTest(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient) {
	t.Helper()
	svc, store, mock := setupClusterChangeTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	svc.flags = features.NewStatic()
	mock.Capacity = roomyNodes(3)
	if filled, err := store.FillCopiesIfUnset(testOpsDB, 1); err != nil || !filled {
		t.Fatalf("record the project's copies: filled=%v err=%v", filled, err)
	}
	return svc, store, mock
}

// onSingleHost makes the project a single-host (Docker) one.
func onSingleHost(svc *ProvisioningService) {
	inst, _ := svc.store.FindByProjectID(testOpsDB)
	inst.DeploymentMode = domain.ModeDocker
	_ = svc.store.Update(inst)
}

func opsInstances(t *testing.T, mock *k8s.MockClient) int64 {
	t.Helper()
	instances, _, _ := unstructured.NestedInt64(opsCluster(t, mock).Object, "spec", "instances")
	return instances
}

func recordedCopies(t *testing.T, store *storage.FileSystemStore) int {
	t.Helper()
	inst, _ := store.FindByProjectID(testOpsDB)
	if inst == nil || inst.Copies == nil {
		t.Fatal("the project has no recorded copies")
	}
	return *inst.Copies
}

func TestSetCopies_GrowsTheClusterAndRecordsIt(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	cluster := opsCluster(t, mock)
	if got := opsInstances(t, mock); got != 3 {
		t.Errorf("instances = %d, want 3", got)
	}
	if _, found, _ := unstructured.NestedMap(cluster.Object, "spec", "affinity"); !found {
		t.Error("three copies need the one-per-node affinity")
	}
	if got := recordedCopies(t, store); got != 3 {
		t.Errorf("recorded copies = %d, want 3", got)
	}
	if clusterField(t, cluster, "resources", "limits", "memory") != "512Mi" {
		t.Error("a copies change must not resize the copies' memory")
	}
}

func TestSetCopies_ShrinkToOneDropsTheStandbys(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCopies(context.Background(), testOpsDB, 1); err != nil {
		t.Fatalf("SetCopies down: %v", err)
	}
	if got := opsInstances(t, mock); got != 1 {
		t.Errorf("instances = %d, want 1", got)
	}
	if _, found, _ := unstructured.NestedMap(opsCluster(t, mock).Object, "spec", "postgresql", "synchronous"); found {
		t.Error("one copy kept a synchronous rule")
	}
	if got := recordedCopies(t, store); got != 1 {
		t.Errorf("recorded copies = %d, want 1", got)
	}
}

func TestSetCopies_RefusalsChangeNothing(t *testing.T) {
	cases := map[string]struct {
		prepare func(*ProvisioningService, *k8s.MockClient)
		copies  int
		check   func(error) bool
	}{
		"too few nodes": {func(_ *ProvisioningService, m *k8s.MockClient) { m.Capacity = roomyNodes(2) }, 3,
			func(err error) bool { var n *NotEnoughNodesError; return errors.As(err, &n) }},
		"above the plan": {func(s *ProvisioningService, _ *k8s.MockClient) { setOrgTier(s, "org1", domain.Free) }, 2,
			func(err error) bool { return errors.Is(err, ErrCopiesAbovePlan) }},
		"four copies": {func(*ProvisioningService, *k8s.MockClient) {}, 4,
			func(err error) bool { return errors.Is(err, ErrInvalidCopies) }},
		"single host": {func(s *ProvisioningService, _ *k8s.MockClient) { onSingleHost(s) }, 2,
			func(err error) bool { return errors.Is(err, ErrCopiesSingleHost) }},
	}
	for name, c := range cases {
		svc, store, mock := setupCopiesTest(t)
		c.prepare(svc, mock)
		err := svc.SetCopies(context.Background(), testOpsDB, c.copies)
		if err == nil || !c.check(err) {
			t.Errorf("%s: err = %v", name, err)
		}
		if got := opsInstances(t, mock); got != 1 {
			t.Errorf("%s: a refusal changed the cluster to %d instances", name, got)
		}
		if got := recordedCopies(t, store); got != 1 {
			t.Errorf("%s: a refusal changed the record to %d", name, got)
		}
	}
}

func TestSetCopies_SameCountTouchesNothing(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	before := len(mock.Calls)
	if err := svc.SetCopies(context.Background(), testOpsDB, 1); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	for _, call := range mock.Calls[before:] {
		if len(call) >= 9 && call[:9] == "UpdateCRD" {
			t.Errorf("an unchanged count wrote the cluster: %s", call)
		}
	}
}

// A failed patch puts the record back, so the row never says more than runs.
func TestSetCopies_ARefusedPatchLeavesTheRecordAlone(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	mock.UpdateCRDError = errors.New("conflict")
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err == nil {
		t.Fatal("a failed patch must fail the change")
	}
	if got := recordedCopies(t, store); got != 1 {
		t.Errorf("recorded copies = %d after a failed patch, want 1", got)
	}
}

// D7: with the feature on a plan change keeps the database's copies.
func TestApplyOrgTier_KeepsTheDatabasesCopies(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatalf("ApplyOrgTier: %v", err)
	}
	if got := opsInstances(t, mock); got != 1 {
		t.Errorf("a plan change moved a 1-copy database to %d instances", got)
	}
	if got := recordedCopies(t, store); got != 1 {
		t.Errorf("recorded copies = %d, want 1", got)
	}
}

func TestApplyOrgTier_RefusesAPlanBelowTheDatabasesCopies(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatal(err)
	}
	setOrgTier(svc, "org1", domain.Free)
	err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Free, AcceptRestart)
	if !errors.Is(err, ErrCopiesAbovePlan) {
		t.Fatalf("err = %v, want ErrCopiesAbovePlan", err)
	}
	if got := opsInstances(t, mock); got != 3 {
		t.Errorf("a refused plan change left %d instances", got)
	}
}

// R1: a row an older server wrote has no copies; they are read from the cluster once, never from the plan.
func TestCopiesOf_ReadsAnUnrecordedRowFromTheClusterOnce(t *testing.T) {
	svc, store, mock := setupClusterChangeTest(t)
	svc.flags = features.NewStatic()
	setOrgTier(svc, "org1", domain.Enterprise)
	cluster := opsCluster(t, mock)
	_ = unstructured.SetNestedField(cluster.Object, int64(2), "spec", "instances")
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	inst, _ := store.FindByProjectID(testOpsDB)
	got, err := svc.copiesOf(context.Background(), inst)
	if err != nil || got != 2 {
		t.Fatalf("copies = %d, %v; want the cluster's 2, not the plan's 5", got, err)
	}
	if recordedCopies(t, store) != 2 {
		t.Error("the resolved copies were not recorded")
	}
}

// The budget holds size x copies while the cluster is patched, and gives it
// back when the patch fails, so an org is never charged for copies that do not run.
func TestSetCopies_HoldsTheBudgetForTheNewCopiesAndPutsItBackOnAFailure(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	reserver := &recordingReserver{held: planbudget.Reservation{PerCopy: planbudget.Size{CPUMilli: 500}, Copies: 1}}
	svc.reserver = reserver
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	if len(reserver.asked) != 1 || reserver.asked[0].Copies != 3 {
		t.Fatalf("reservations asked = %+v, want one for 3 copies", reserver.asked)
	}

	mock.UpdateCRDError = errors.New("conflict")
	if err := svc.SetCopies(context.Background(), testOpsDB, 1); err == nil {
		t.Fatal("a failed patch must fail the change")
	}
	if len(reserver.restored) != 1 || reserver.restored[0].Copies != 3 {
		t.Errorf("restored = %+v, want the 3 copies put back after the failed patch", reserver.restored)
	}
}

// An org's plan cannot drop below the copies one of its databases runs; the
// platform answers before the plan changes, naming what is in the way.
func TestRequireOrgCopiesWithin(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatal(err)
	}
	err := svc.RequireOrgCopiesWithin(context.Background(), "org1", domain.Free)
	if !errors.Is(err, ErrCopiesAbovePlan) || !strings.Contains(err.Error(), testOpsDB) {
		t.Fatalf("err = %v, want ErrCopiesAbovePlan naming the database", err)
	}
	if err := svc.RequireOrgCopiesWithin(context.Background(), "org1", domain.Standard); err != nil {
		t.Errorf("a plan that allows 3 copies refused: %v", err)
	}
	if err := svc.RequireOrgCopiesWithin(context.Background(), "other-org", domain.Free); err != nil {
		t.Errorf("another org's databases are not in the way: %v", err)
	}
}

// A restore or a copy comes back with the copies the source runs, not the plan's count.
func TestRestorePlan_KeepsTheSourcesCopies(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	withBackupTarget(t, svc)
	source, _ := store.FindByProjectID(testOpsDB)
	plan, err := svc.RestorePlan(context.Background(), source)
	if err != nil || plan.Config.Instances != 1 {
		t.Fatalf("a 1-copy source restored with %d copies (%v), want 1", plan.Config.Instances, err)
	}
	three := 3
	source.Copies = &three
	if plan, err = svc.RestorePlan(context.Background(), source); err != nil || plan.Config.Instances != 3 {
		t.Fatalf("a 3-copy source restored with %d copies (%v), want 3", plan.Config.Instances, err)
	}
}

func TestRestorePlan_ACapLowerThanTheSourceCapsTheRestore(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	withBackupTarget(t, svc)
	setOrgTier(svc, "org1", domain.Free)
	source, _ := store.FindByProjectID(testOpsDB)
	three := 3
	source.Copies = &three
	plan, err := svc.RestorePlan(context.Background(), source)
	if err != nil || plan.Config.Instances != 1 {
		t.Fatalf("a Free org restored a 3-copy source with %d copies (%v), want 1", plan.Config.Instances, err)
	}
}

func TestRestorePlan_ASingleHostRestoresOneCopy(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	withBackupTarget(t, svc)
	onSingleHost(svc)
	source, _ := store.FindByProjectID(testOpsDB)
	three := 3
	source.Copies = &three
	plan, err := svc.RestorePlan(context.Background(), source)
	if err != nil || plan.Config.Instances != 1 {
		t.Fatalf("a single host restored with %d copies (%v), want 1", plan.Config.Instances, err)
	}
}

// A row written before copies were recorded is read from its cluster, not skipped:
// a plan cannot drop under a database whose copies nobody wrote down yet.
func TestRequireOrgCopiesWithin_ReadsADatabaseWhoseCopiesAreNotRecorded(t *testing.T) {
	svc, store, mock := setupClusterChangeTest(t)
	svc.flags = features.NewStatic()
	setOrgTier(svc, "org1", domain.Standard)
	cluster := opsCluster(t, mock)
	_ = unstructured.SetNestedField(cluster.Object, int64(3), "spec", "instances")
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	if inst, _ := store.FindByProjectID(testOpsDB); inst.Copies != nil {
		t.Fatal("precondition: the row records no copies")
	}
	err := svc.RequireOrgCopiesWithin(context.Background(), "org1", domain.Free)
	if !errors.Is(err, ErrCopiesAbovePlan) {
		t.Fatalf("err = %v, want ErrCopiesAbovePlan for a database running 3 copies", err)
	}
}

// A database whose copies cannot be read stops the plan change instead of being skipped.
func TestRequireOrgCopiesWithin_RefusesWhenACopiesCountCannotBeRead(t *testing.T) {
	svc, store, _ := setupClusterChangeTest(t)
	svc.flags = features.NewStatic()
	setOrgTier(svc, "org1", domain.Standard)
	inst, _ := store.FindByProjectID(testOpsDB)
	inst.Status = string(domain.StatusProvisioning)
	_ = store.Update(inst)
	if err := svc.RequireOrgCopiesWithin(context.Background(), "org1", domain.Free); !errors.Is(err, ErrCopiesUnknown) {
		t.Fatalf("err = %v, want ErrCopiesUnknown", err)
	}
}

// Databases that run nothing count as one copy and never hold an org's plan change.
func TestRequireOrgCopiesWithin_SkipsDatabasesThatRunNothing(t *testing.T) {
	for _, status := range []string{string(domain.StageFailed), string(domain.StatusPendingDeletion), "BACKUPS_PENDING_DELETE"} {
		svc, store, _ := setupClusterChangeTest(t)
		svc.flags = features.NewStatic()
		setOrgTier(svc, "org1", domain.Standard)
		inst, _ := store.FindByProjectID(testOpsDB)
		inst.Status = status
		_ = store.Update(inst)
		if err := svc.RequireOrgCopiesWithin(context.Background(), "org1", domain.Free); err != nil {
			t.Errorf("%s: a database with no cluster held the plan change: %v", status, err)
		}
	}
}

func TestRestorePlan_ASourceWithNoCountedCopiesRestoresWithOne(t *testing.T) {
	svc, store, _ := setupCopiesTest(t)
	withBackupTarget(t, svc)
	source, _ := store.FindByProjectID(testOpsDB)
	source.Copies = nil
	source.Status = string(domain.StatusRestoring)
	plan, err := svc.RestorePlan(context.Background(), source)
	if err != nil || plan.Config.Instances != 1 {
		t.Fatalf("restored with %d copies (%v), want 1", plan.Config.Instances, err)
	}
}

// A single host runs one copy, and a restored row records it, so the budget does not bill the plan's three.
func TestSingleHostRestoredRowsRecordOneCopy(t *testing.T) {
	src := &domain.DatabaseInstance{ProjectID: "src", OrgID: "org1", DBType: domain.PostgreSQL, DatabaseName: "app"}
	docker := restoredDockerInstance(src, restoredDockerSpec{projectID: "dst", containerID: "c", containerName: "n", dbName: "app"})
	if docker.Copies == nil || *docker.Copies != 1 {
		t.Errorf("a restored Postgres container records %v copies, want 1", docker.Copies)
	}
	mysqlRow := hostMySQLRestoredRow(src, domain.RestoreRequest{TargetProjectID: "dst2", NewProjectName: "n"}, "c", RestorePlan{})
	if mysqlRow.Copies == nil || *mysqlRow.Copies != 1 {
		t.Errorf("a restored MySQL container records %v copies, want 1", mysqlRow.Copies)
	}
}

// A count that cannot be recorded puts the cluster and the budget back to what they were.
func TestSetCopies_PostgresRecordFailureRevertsTheClusterAndTheBudget(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	reserver := &recordingReserver{held: planbudget.Reservation{PerCopy: planbudget.Size{CPUMilli: 500}, Copies: 1}}
	svc.reserver = reserver
	svc.store = &copiesRecorderFailing{copiesStore: svc.store.(copiesStore), failFrom: 1}
	err := svc.SetCopies(context.Background(), testOpsDB, 3)
	if err == nil || !strings.Contains(err.Error(), "record 3 copies") {
		t.Fatalf("err = %v, want the record failure", err)
	}
	if got := opsInstances(t, mock); got != 1 {
		t.Errorf("instances = %d, want the cluster back at 1", got)
	}
	if len(reserver.restored) != 1 || reserver.restored[0].Copies != 1 {
		t.Errorf("restored = %+v, want the one copy put back", reserver.restored)
	}
}

// copiesFollower records what a copies change told the read address.
type copiesFollower struct {
	PublicEndpointReconciler
	followed []int
	err      error
}

func (f *copiesFollower) FollowCopies(_ context.Context, _ *domain.DatabaseInstance, copies int) error {
	f.followed = append(f.followed, copies)
	return f.err
}

func TestSetCopies_TellsTheReadAddressAboutTheNewCount(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	follower := &copiesFollower{}
	svc.endpoints = follower
	ctx := context.Background()
	if err := svc.SetCopies(ctx, testOpsDB, 3); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCopies(ctx, testOpsDB, 1); err != nil {
		t.Fatal(err)
	}
	if len(follower.followed) != 2 || follower.followed[0] != 3 || follower.followed[1] != 1 {
		t.Fatalf("followed %v, want [3 1]", follower.followed)
	}
}

func TestSetCopies_ARetryAtTheSameCountLetsTheReadAddressCatchUp(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	follower := &copiesFollower{err: errors.New("service not observed")}
	svc.endpoints = follower
	ctx := context.Background()
	if err := svc.SetCopies(ctx, testOpsDB, 3); !errors.Is(err, ErrReadAddressNotFollowed) {
		t.Fatalf("a read address that could not follow must be reported: %v", err)
	}
	follower.err = nil
	if err := svc.SetCopies(ctx, testOpsDB, 3); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(follower.followed) != 2 {
		t.Fatalf("the retry must follow again, followed %v", follower.followed)
	}
}

func TestSetCopies_NoReadAddressWiredIsNotAnError(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	svc.endpoints = nil
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
}

// A change that did not happen tells the read address nothing.
func TestSetCopies_ARefusedOrFailedChangeDoesNotFollow(t *testing.T) {
	cases := map[string]func(*ProvisioningService, *k8s.MockClient) int{
		"above the plan": func(*ProvisioningService, *k8s.MockClient) int { return 4 },
		"cluster patch refused": func(_ *ProvisioningService, mock *k8s.MockClient) int {
			mock.UpdateCRDError = errors.New("conflict")
			return 3
		},
		"count not recorded": func(svc *ProvisioningService, _ *k8s.MockClient) int {
			svc.store = &copiesRecorderFailing{copiesStore: svc.store.(copiesStore), failFrom: 1}
			return 3
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupCopiesTest(t)
			follower := &copiesFollower{}
			svc.endpoints = follower
			copies := arrange(svc, mock)
			if err := svc.SetCopies(context.Background(), testOpsDB, copies); err == nil {
				t.Fatal("the change should have failed")
			}
			if len(follower.followed) != 0 {
				t.Errorf("the read address was told %v for a change that did not happen", follower.followed)
			}
		})
	}
}

// The error a caller gets names the retry without the platform's inner words.
func TestSetCopies_AReadAddressThatCannotFollowIsReportedAsRetryable(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	svc.endpoints = &copiesFollower{err: errors.New("namespace tenant-x service not observed")}
	err := svc.SetCopies(context.Background(), testOpsDB, 3)
	if !errors.Is(err, ErrReadAddressNotFollowed) || strings.Contains(err.Error(), "tenant-x") {
		t.Fatalf("err = %v, want the retryable error without the inner detail", err)
	}
}

// EXC-1025: Studio warns about a restart only where growing really restarts the primary:
// a cluster made before the one-per-node rule was set at the first copy.
func TestClusterSettings_SaysWhetherGrowingRestartsThePrimary(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	got, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil {
		t.Fatalf("ClusterSettings: %v", err)
	}
	if got.GrowRestartsPrimary {
		t.Error("a cluster that carries the rule from its first copy was reported as restarting when it grows")
	}
	legacy := opsCluster(t, mock)
	unstructured.RemoveNestedField(legacy.Object, "spec", "affinity")
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, legacy); err != nil {
		t.Fatal(err)
	}
	got, err = svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil {
		t.Fatalf("ClusterSettings: %v", err)
	}
	if !got.GrowRestartsPrimary {
		t.Error("a one-copy cluster without the rule was not reported as restarting when it grows")
	}
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("SetCopies: %v", err)
	}
	if got, _ = svc.ClusterSettings(context.Background(), testOpsDB); got.GrowRestartsPrimary {
		t.Error("a cluster that already runs three copies was reported as restarting when it grows")
	}
}

// EXC-1153: the operator or another loop touching the cluster between our read
// and our write answers a conflict; the change reads again and goes through.
func TestSetCopies_RetriesAConflictOnTheClusterWrite(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	mock.UpdateCRDConflicts = 2
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatalf("a conflicting write must be retried, got: %v", err)
	}
	if got := opsInstances(t, mock); got != 3 {
		t.Errorf("instances = %d, want 3", got)
	}
	if got := recordedCopies(t, store); got != 3 {
		t.Errorf("recorded copies = %d, want 3", got)
	}
}

func TestSetCopies_AClusterThatKeepsConflictingFailsAndLeavesTheRecordAlone(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	mock.UpdateCRDConflicts = clusterUpdateAttempts + 1
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err == nil {
		t.Fatal("a cluster that always conflicts must fail the change")
	}
	if got := recordedCopies(t, store); got != 1 {
		t.Errorf("recorded copies = %d, want 1", got)
	}
}
