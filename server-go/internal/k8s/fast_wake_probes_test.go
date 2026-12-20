package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func probeField(t *testing.T, cluster *unstructured.Unstructured, probe, field string) (int64, bool) {
	t.Helper()
	value, found, err := unstructured.NestedInt64(cluster.Object, "spec", "probes", probe, field)
	if err != nil {
		t.Fatalf("spec.probes.%s.%s: %v", probe, field, err)
	}
	return value, found
}

// assertFastWakeProbes pins what the 12.5 s -> 4 s wake rests on: both probes
// tick every second, the startup budget is still derived by the operator from
// its start delay (one hour), and readiness tolerates 5 s.
func assertFastWakeProbes(t *testing.T, cluster *unstructured.Unstructured) {
	t.Helper()
	if period, _ := probeField(t, cluster, "startup", "periodSeconds"); period != 1 {
		t.Errorf("startup periodSeconds = %d, want 1", period)
	}
	if threshold, found := probeField(t, cluster, "startup", "failureThreshold"); found {
		t.Errorf("startup failureThreshold = %d, want unset so the operator derives it from the start delay", threshold)
	}
	if period, _ := probeField(t, cluster, "readiness", "periodSeconds"); period != 1 {
		t.Errorf("readiness periodSeconds = %d, want 1", period)
	}
	if threshold, _ := probeField(t, cluster, "readiness", "failureThreshold"); threshold != 5 {
		t.Errorf("readiness failureThreshold = %d, want 5 (five missed 1 s probes)", threshold)
	}
	// Its period and threshold stay the operator's; only the grace period of a
	// kill is set (liveness_kill_grace_test.go).
	liveness, _, _ := unstructured.NestedMap(cluster.Object, "spec", "probes", "liveness")
	for field := range liveness {
		if field != "terminationGracePeriodSeconds" {
			t.Errorf("liveness probe sets %s: it must stay on the operator's defaults", field)
		}
	}
}

func fastWakeTestOpts(documentDB bool) PostgreSQLClusterOpts {
	return PostgreSQLClusterOpts{
		ProjectID: "wake", Infra: domain.NewInfraNames("wake"), Namespace: "org-wake",
		Tier:       config.TierConfig{Instances: 1, StorageSize: "1Gi", Memory: "512Mi", CPU: "500m"},
		DocumentDB: documentDB,
	}
}

func TestBuildPostgreSQLCluster_ProbesTickEverySecond(t *testing.T) {
	assertFastWakeProbes(t, BuildPostgreSQLCluster(fastWakeTestOpts(false)))
}

func TestBuildPostgreSQLCluster_DocumentDBClusterAlsoGetsFastProbes(t *testing.T) {
	assertFastWakeProbes(t, BuildPostgreSQLCluster(fastWakeTestOpts(true)))
}

func legacyCluster() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1",
		"kind":       "Cluster",
		"metadata":   map[string]interface{}{"name": "wake-postgres", "namespace": "org-wake"},
		"spec":       map[string]interface{}{"instances": int64(1)},
	}}
}

func TestWithFastWakeProbes_AddsProbesToAClusterMadeBefore(t *testing.T) {
	before := legacyCluster()

	changed, differs := WithFastWakeProbes(before)

	if !differs {
		t.Fatal("a cluster without the probes must report a difference")
	}
	assertFastWakeProbes(t, changed)
	if _, found, _ := unstructured.NestedMap(before.Object, "spec", "probes"); found {
		t.Error("the input cluster was mutated")
	}
}

func TestWithFastWakeProbes_NoChangeWhenAlreadySet(t *testing.T) {
	current := BuildPostgreSQLCluster(fastWakeTestOpts(false))

	if _, differs := WithFastWakeProbes(current); differs {
		t.Error("a cluster that already carries the probes must not differ, or it would roll for nothing")
	}
}

func TestWithFastWakeProbes_KeepsALivenessSettingAlreadyThere(t *testing.T) {
	current := legacyCluster()
	_ = unstructured.SetNestedField(current.Object, int64(20), "spec", "probes", "liveness", "periodSeconds")

	changed, _ := WithFastWakeProbes(current)

	if period, _ := probeField(t, changed, "liveness", "periodSeconds"); period != 20 {
		t.Errorf("liveness periodSeconds = %d, want the 20 already set", period)
	}
}

func TestWithTierReady_GivesAClusterMadeBeforeTheFastProbes(t *testing.T) {
	tier := config.TierConfig{Instances: 1, StorageSize: "1Gi", Memory: "512Mi", CPU: "500m"}

	assertFastWakeProbes(t, WithTierReady(legacyCluster(), tier, "1Gi", 1))
}
