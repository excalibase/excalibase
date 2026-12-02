package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func reconcilerFor(store storage.InstanceStore, mock *k8s.MockClient, on bool) *CopiesReconciler {
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.DBHA)
	}
	return NewCopiesReconciler(CopiesReconcilerConfig{Instances: store, Kube: mock, Flags: flags})
}

// shape puts the ops project's cluster at copies instances with ready of them
// up and the given rule, and returns the project's row.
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
		_, store, mock := setupClusterChangeTest(t)
		_ = store.UpdateStorageSizeIfStatus(testOpsDB, "2Gi", "ACTIVE")
		_, _ = store.FillCopiesIfUnset(testOpsDB, int(c.copies))
		shapeCluster(t, mock, c.copies, c.ready, c.before)
		report := reconcilerFor(store, mock, true).ReconcileOnce(context.Background())
		if report.Raised != c.raised || ruleOf(t, mock) != c.wantAfter {
			t.Errorf("%s: raised %d rule %q; want %d %q (failed: %v)", c.name, report.Raised, ruleOf(t, mock), c.raised, c.wantAfter, report.Failed)
		}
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

var _ = domain.PostgreSQL
