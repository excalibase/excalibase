package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func smartShutdownCluster(documentDB bool) *unstructured.Unstructured {
	return BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		ProjectID: "p1", Infra: domain.NewInfraNames("p1"), Namespace: "ns", DocumentDB: documentDB,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"},
	})
}

func smartShutdownOf(t *testing.T, cluster *unstructured.Unstructured) (int64, bool) {
	t.Helper()
	value, found, err := unstructured.NestedInt64(cluster.Object, "spec", "smartShutdownTimeout")
	if err != nil {
		t.Fatal(err)
	}
	return value, found
}

// EXC-1086: CloudNativePG waits 180 s by default for every session to end
// before it stops an instance, which is most of a one-copy database's restart.
func TestBuildPostgreSQLCluster_StopsSmartShutdownEarly(t *testing.T) {
	cluster := smartShutdownCluster(false)
	if got, _ := smartShutdownOf(t, cluster); got != 15 {
		t.Errorf("smartShutdownTimeout = %d, want 15", got)
	}
	if _, set, _ := unstructured.NestedFieldNoCopy(cluster.Object, "spec", "stopDelay"); set {
		t.Error("stopDelay must stay the operator's: it bounds the clean stop")
	}
}

func TestWithTierShortensSmartShutdownOnAnOlderCluster(t *testing.T) {
	cluster := smartShutdownCluster(false)
	_ = unstructured.SetNestedField(cluster.Object, int64(180), "spec", "smartShutdownTimeout")
	moved := WithTier(cluster, config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "4Gi", CPU: "2"}, "5Gi")
	if got, _ := smartShutdownOf(t, moved); got != 15 {
		t.Errorf("smartShutdownTimeout = %d, want 15", got)
	}
}

func TestWithSmartShutdownReportsWhetherItChanged(t *testing.T) {
	old := smartShutdownCluster(false)
	unstructured.RemoveNestedField(old.Object, "spec", "smartShutdownTimeout")
	changed, differs := WithSmartShutdown(old)
	if got, _ := smartShutdownOf(t, changed); !differs || got != 15 {
		t.Errorf("differs = %v, value = %d", differs, got)
	}
	if _, set := smartShutdownOf(t, old); set {
		t.Error("the input was mutated")
	}
	if _, differs := WithSmartShutdown(changed); differs {
		t.Error("a second pass must change nothing")
	}
}
