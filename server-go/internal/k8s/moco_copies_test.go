package k8s

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func mysqlPlanWithCopies(copies int) config.TierConfig {
	return config.TierConfig{Instances: copies, StorageSize: "5Gi", Memory: "1Gi", CPU: "0.5", StatementTimeout: "15s"}
}

func mysqlClusterWithCopies(t *testing.T, copies int) *unstructured.Unstructured {
	t.Helper()
	cluster, err := BuildMySQLCluster(MySQLClusterOpts{
		ProjectID: "p1", Namespace: "ns", Image: "mysql:8.4.10", Tier: mysqlPlanWithCopies(copies),
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return cluster
}

// EXC-953: growing MOCO from one copy to three sets the replicas and the one-per-node spread, and nothing else moves.
func TestWithMySQLCopiesGrowsToThreeSpreadAcrossNodes(t *testing.T) {
	before := mysqlClusterWithCopies(t, 1)
	grown, err := WithMySQLCopies(before, 3)
	if err != nil {
		t.Fatalf("WithMySQLCopies: %v", err)
	}
	if replicas, _, _ := unstructured.NestedInt64(grown.Object, "spec", "replicas"); replicas != 3 {
		t.Errorf("replicas = %d, want 3", replicas)
	}
	if _, found, _ := unstructured.NestedMap(grown.Object, "spec", "podTemplate", "spec", "affinity"); !found {
		t.Error("three copies need the one-per-node affinity")
	}
	if replicas, _, _ := unstructured.NestedInt64(before.Object, "spec", "replicas"); replicas != 1 {
		t.Error("the original was changed")
	}
	disk, _ := MySQLClusterDisk(grown)
	was, _ := MySQLClusterDisk(before)
	if disk.Cmp(was) != 0 {
		t.Errorf("a copies change moved each copy's disk from %s to %s", was.String(), disk.String())
	}
}

func TestWithMySQLCopiesRefusals(t *testing.T) {
	three := mysqlClusterWithCopies(t, 3)
	if _, err := WithMySQLCopies(three, 1); !errors.Is(err, ErrMySQLScaleDown) {
		t.Errorf("3 to 1: err = %v, want ErrMySQLScaleDown", err)
	}
	if _, err := WithMySQLCopies(mysqlClusterWithCopies(t, 1), 2); err == nil {
		t.Error("an even count was accepted: MOCO elects by majority")
	}
}

func TestWithMySQLCopiesNeedsAPodTemplateAndKeepsOneCopyUnspread(t *testing.T) {
	bare := mysqlClusterWithCopies(t, 1)
	unstructured.RemoveNestedField(bare.Object, "spec", "podTemplate")
	if _, err := WithMySQLCopies(bare, 3); err == nil {
		t.Error("a cluster with no pod template was grown")
	}
	same, err := WithMySQLCopies(mysqlClusterWithCopies(t, 1), 1)
	if err != nil {
		t.Fatalf("one to one: %v", err)
	}
	if _, found, _ := unstructured.NestedMap(same.Object, "spec", "podTemplate", "spec", "affinity"); found {
		t.Error("one copy carries a spread it cannot use")
	}
}
