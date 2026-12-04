package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func reconcilerFor(store storage.InstanceStore, mock *k8s.MockClient, on bool) *CopiesReconciler {
	return reconcilerClaiming(store, mock, on, newInProcessOperationClaimer())
}

func reconcilerClaiming(store storage.InstanceStore, mock *k8s.MockClient, on bool, claimer ProjectOperationClaimer) *CopiesReconciler {
	return NewCopiesReconciler(CopiesReconcilerConfig{
		Instances: store, Kube: mock, Claimer: claimer,
		CopiesOn: func(context.Context) bool { return on },
	})
}

// shapeCluster puts the ops project's cluster at copies instances with ready of
// them up and the given rule.
func shapeCluster(t *testing.T, mock *k8s.MockClient, copies, ready int64, durability string) {
	t.Helper()
	cluster := opsCluster(t, mock)
	_ = unstructured.SetNestedField(cluster.Object, copies, "spec", "instances")
	_ = unstructured.SetNestedField(cluster.Object, ready, "status", "readyInstances")
	if durability == "" {
		unstructured.RemoveNestedField(cluster.Object, "spec", "postgresql", "synchronous")
	} else {
		_ = unstructured.SetNestedMap(cluster.Object, map[string]interface{}{"method": "any", "number": int64(1), "dataDurability": durability}, "spec", "postgresql", "synchronous")
	}
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
}

func ruleOf(t *testing.T, mock *k8s.MockClient) string {
	t.Helper()
	sync, _, _ := unstructured.NestedMap(opsCluster(t, mock).Object, "spec", "postgresql", "synchronous")
	rule, _ := sync["dataDurability"].(string)
	return rule
}

func TestCopiesReconciler_RaisesPreferredToRequiredOnlyWhenAllThreeAreReady(t *testing.T) {
	cases := []struct {
		name              string
		copies, ready     int64
		before, wantAfter string
		raised            int
	}{
		{"all ready", 3, 3, "preferred", "required", 1},
		{"one still joining", 3, 2, "preferred", "preferred", 0},
		{"required is never lowered", 3, 1, "required", "required", 0},
		{"two copies stay preferred", 2, 2, "preferred", "preferred", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, store, mock := setupClusterChangeTest(t)
			_ = store.UpdateStorageSizeIfStatus(testOpsDB, "2Gi", "ACTIVE")
			_, _ = store.FillCopiesIfUnset(testOpsDB, int(c.copies))
			shapeCluster(t, mock, c.copies, c.ready, c.before)
			report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background())
			if report.Raised != c.raised || ruleOf(t, mock) != c.wantAfter {
				t.Errorf("%s: raised %d rule %q; want %d %q (failed: %v)", c.name, report.Raised, ruleOf(t, mock), c.raised, c.wantAfter, report.Failed)
			}
		})
	}
}

func TestCopiesReconciler_LeavesAPausedProjectAlone(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	shapeCluster(t, mock, 3, 3, "preferred")
	inst, _ := store.FindByProjectID(testOpsDB)
	inst.Status = "PAUSED"
	_ = store.Update(inst)
	if report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background()); report.Raised != 0 || ruleOf(t, mock) != "preferred" {
		t.Errorf("a paused project was touched: %+v rule %q", report, ruleOf(t, mock))
	}
}

// M-B: a row that disagrees with its cluster is repaired from the cluster while
// copies are off (an older pod rescaled it) and only reported while they are on.
func TestCopiesReconciler_RowDrift(t *testing.T) {
	for _, on := range []bool{false, true} {
		_, store, mock := setupClusterChangeTest(t)
		_, _ = store.FillCopiesIfUnset(testOpsDB, 1)
		shapeCluster(t, mock, 3, 3, "required")
		report := reconcilerFor(store, mock, on).ReconcileOnce(context.Background())
		inst, _ := store.FindByProjectID(testOpsDB)
		if on {
			if *inst.Copies != 1 || len(report.Drift) != 1 {
				t.Errorf("on: copies %d drift %v; want the row left at 1 and one drift reported", *inst.Copies, report.Drift)
			}
		} else if *inst.Copies != 3 || report.Repaired != 1 {
			t.Errorf("off: copies %d repaired %d; want the row repaired to 3", *inst.Copies, report.Repaired)
		}
	}
}

func TestCopiesReconciler_FillsAnUnrecordedRowFromTheCluster(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	shapeCluster(t, mock, 2, 2, "preferred")
	report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background())
	if inst, _ := store.FindByProjectID(testOpsDB); inst.Copies == nil || *inst.Copies != 2 || report.Repaired != 0 {
		t.Errorf("copies %v repaired %d; want 2 recorded as a fill, not a repair", inst.Copies, report.Repaired)
	}
}

// With per-database copies off nothing is raised: only a plan change or a copies
// change may move a cluster's rule, as before this reconcile existed.
func TestCopiesReconciler_RaisesNothingWhileCopiesAreOff(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	shapeCluster(t, mock, 3, 3, "preferred")
	if report := reconcilerFor(store, mock, false).ReconcileOnce(context.Background()); report.Raised != 0 || ruleOf(t, mock) != "preferred" {
		t.Errorf("raised %d, rule %q; want the rule untouched", report.Raised, ruleOf(t, mock))
	}
}

// A project a user operation holds is left for the next pass.
func TestCopiesReconciler_SkipsAProjectAnOperationHolds(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	shapeCluster(t, mock, 3, 3, "preferred")
	claimer := newInProcessOperationClaimer()
	release, claimed, _ := claimer.Claim(context.Background(), testOpsDB, OperationResize)
	if !claimed {
		t.Fatal("could not hold the project")
	}
	report := reconcilerClaiming(store, mock, true, claimer).ReconcileOnce(context.Background())
	if report.Raised != 0 || len(report.Failed) != 0 || ruleOf(t, mock) != "preferred" {
		t.Errorf("busy project: raised %d failed %v rule %q", report.Raised, report.Failed, ruleOf(t, mock))
	}
	release()
	if report := reconcilerClaiming(store, mock, true, claimer).ReconcileOnce(context.Background()); report.Raised != 1 {
		t.Errorf("once free: raised %d, want 1", report.Raised)
	}
}

// Only a running Kubernetes database has a cluster to visit.
func TestRunsOwnCluster(t *testing.T) {
	active := string(domain.StatusActive)
	cases := map[string]struct {
		inst *domain.DatabaseInstance
		want bool
	}{
		"running":     {&domain.DatabaseInstance{Status: active}, true},
		"docker":      {&domain.DatabaseInstance{Status: active, DeploymentMode: domain.ModeDocker}, false},
		"no database": {&domain.DatabaseInstance{Status: active, NoDatabase: true}, false},
		"paused":      {&domain.DatabaseInstance{Status: "PAUSED"}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := runsOwnCluster(c.inst); got != c.want {
				t.Errorf("runsOwnCluster = %v, want %v", got, c.want)
			}
		})
	}
}

// A cluster that cannot be read is reported, not swallowed.
func TestCopiesReconciler_ReportsAClusterItCannotRead(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	if err := mock.DeleteCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, testOpsDBPostgres); err != nil {
		t.Fatal(err)
	}
	if report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background()); len(report.Failed) != 1 {
		t.Errorf("failed %v; want the missing cluster reported", report.Failed)
	}
}

type listFails struct{ storage.InstanceStore }

func (listFails) FindAll() ([]*domain.DatabaseInstance, error) { return nil, errors.New("store down") }

// A store that cannot list is reported; one that cannot record copies is not touched for them.
func TestCopiesReconciler_ReportsAStoreThatCannotList(t *testing.T) {
	_, _, mock := setupClusterChangeTest(t)
	if report := reconcilerFor(listFails{}, mock, true).ReconcileOnce(context.Background()); len(report.Failed) != 1 {
		t.Errorf("failed %v; want the listing error", report.Failed)
	}
}

type noRecorder struct{ storage.InstanceStore }

func TestCopiesReconciler_StoreWithoutACopiesRecordIsOnlyRaised(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	shapeCluster(t, mock, 3, 3, "preferred")
	if report := reconcilerFor(noRecorder{store}, mock, true).ReconcileOnce(context.Background()); report.Raised != 1 || len(report.Failed) != 0 {
		t.Errorf("%+v; want the rule raised and nothing failed", report)
	}
}

func TestCopiesReconciler_ReportsARaiseThatIsRefused(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	shapeCluster(t, mock, 3, 3, "preferred")
	mock.UpdateCRDError = errors.New("conflict")
	report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background())
	if report.Raised != 0 || len(report.Failed) != 1 {
		t.Errorf("%+v; want the refused raise reported, not counted", report)
	}
}

type claimFails struct{}

func (claimFails) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	return nil, false, errors.New("lock store down")
}

func TestCopiesReconciler_ReportsALeaseItCannotAsk(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	if report := reconcilerClaiming(store, mock, true, claimFails{}).ReconcileOnce(context.Background()); len(report.Failed) != 1 {
		t.Errorf("failed %v; want the claim error", report.Failed)
	}
}

type copiesLeader struct {
	leads bool
	err   error
}

func (l copiesLeader) IsLeader(context.Context) (bool, error) { return l.leads, l.err }

func TestCopiesReconciler_OnlyTheLeaderRaises(t *testing.T) {
	cases := map[string]struct {
		leader copiesLeader
		want   string
	}{
		"leader":       {copiesLeader{leads: true}, "required"},
		"not leader":   {copiesLeader{}, "preferred"},
		"check failed": {copiesLeader{err: errors.New("lock store down")}, "preferred"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, store, mock := setupClusterChangeTest(t)
			_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
			shapeCluster(t, mock, 3, 3, "preferred")
			reconcilerFor(store, mock, true).reconcileIfLeader(context.Background(), c.leader)
			if got := ruleOf(t, mock); got != c.want {
				t.Errorf("rule %q, want %q", got, c.want)
			}
		})
	}
}

// Start reconciles at once, without waiting for the first tick.
func TestCopiesReconciler_StartReconcilesAtOnce(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	_, _ = store.FillCopiesIfUnset(testOpsDB, 3)
	shapeCluster(t, mock, 3, 3, "preferred")
	stop := reconcilerFor(store, mock, true).Start(context.Background(), copiesLeader{leads: true}, time.Hour)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for ruleOf(t, mock) != "required" {
		if time.Now().After(deadline) {
			t.Fatal("the first pass never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTheCopiesReconcileAsksTheServicesQuestionAndHoldsItsLease(t *testing.T) {
	svc, _, _ := setupClusterChangeTest(t)
	if svc.PerDatabaseCopies(context.Background()) != svc.perDatabaseCopies(context.Background()) {
		t.Error("the exported predicate differs from the service's own")
	}
	release, claimed, err := svc.Claim(context.Background(), testOpsDB, OperationCopiesReconcile)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	if _, again, _ := svc.Claim(context.Background(), testOpsDB, OperationResize); again {
		t.Error("a second claim was granted while the first is held")
	}
}
